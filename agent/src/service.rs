//! Connection lifecycle: dial, handshake, reconcile, heartbeat, dispatch.

use std::sync::Arc;
use std::time::Duration;

use anyhow::{Context, Result, anyhow};
use tokio::sync::mpsc;
use tokio_stream::wrappers::ReceiverStream;
use tokio_util::sync::CancellationToken;
use tonic::transport::{Certificate, Channel, ClientTlsConfig, Endpoint, Identity};

use crate::BoxFuture;
use crate::backoff::Policy;
use crate::checkpoint::CheckpointStore;
use crate::config::Config;
use crate::executor::{CommandExecutor, ProcessExecutor};
use crate::identity;
use crate::jobs::{JobController, envelope};
use crate::outbox::Outbox;
use crate::pb::agent_channel_client::AgentChannelClient;
use crate::pb::agent_envelope::Payload;
use crate::pb::server_envelope::Payload as ServerPayload;
use crate::pb::{
    AgentHeartbeat, AgentHello, AgentIdentity, FileRequest, FileResponse, ReconcileState,
    ServerEnvelope,
};
use crate::session::{FEATURE_FILES, Features, SessionManager, files};

/// How long the control plane may take to answer the hello.
const HELLO_TIMEOUT: Duration = Duration::from_secs(30);
/// How long running jobs get to record their results on shutdown.
const SHUTDOWN_GRACE: Duration = Duration::from_secs(5);

/// Opens gRPC channels to the control plane.
pub trait Connector: Send + Sync + 'static {
    fn connect(&self) -> BoxFuture<'_, Result<Channel>>;
}

/// Dials the control plane with mutual TLS, re-reading the key material on
/// every attempt so rotated certificates are picked up.
pub struct TlsConnector {
    config: Config,
}

impl TlsConnector {
    pub fn new(config: Config) -> Self {
        Self { config }
    }
}

impl Connector for TlsConnector {
    fn connect(&self) -> BoxFuture<'_, Result<Channel>> {
        Box::pin(async move {
            let cfg = &self.config;
            let ca = tokio::fs::read(&cfg.ca_cert_file)
                .await
                .context("read CA cert")?;
            let cert = tokio::fs::read(&cfg.client_cert_file)
                .await
                .context("read client cert")?;
            let key = tokio::fs::read(&cfg.client_key_file)
                .await
                .context("read client key")?;
            let tls = ClientTlsConfig::new()
                .ca_certificate(Certificate::from_pem(ca))
                .identity(Identity::from_pem(cert, key))
                .domain_name(server_name(&cfg.control_plane_address));
            let channel = Endpoint::from_shared(format!("https://{}", cfg.control_plane_address))
                .context("invalid CONTROL_PLANE_ADDR")?
                .tls_config(tls)
                .context("configure TLS")?
                .connect_timeout(Duration::from_secs(10))
                .tcp_keepalive(Some(Duration::from_secs(30)))
                .http2_keep_alive_interval(Duration::from_secs(30))
                .keep_alive_timeout(Duration::from_secs(10))
                .keep_alive_while_idle(true)
                .connect()
                .await
                .context("connect to control plane")?;
            Ok(channel)
        })
    }
}

/// The TLS server name for `host:port`, `[v6]:port` or a bare host.
fn server_name(address: &str) -> String {
    if let Some(rest) = address.strip_prefix('[') {
        return rest.split(']').next().unwrap_or(rest).to_string();
    }
    match address.rsplit_once(':') {
        Some((host, port)) if !host.contains(':') && port.chars().all(|c| c.is_ascii_digit()) => {
            host.to_string()
        }
        _ => address.to_string(),
    }
}

pub struct AgentService {
    config: Config,
    connector: Box<dyn Connector>,
    outbox: Arc<Outbox>,
    jobs: Arc<JobController>,
    sessions: SessionManager,
}

impl AgentService {
    pub fn new(config: Config) -> Result<Self> {
        let connector = Box::new(TlsConnector::new(config.clone()));
        Self::with_parts(config, connector, Arc::new(ProcessExecutor::default()))
    }

    pub fn with_parts(
        config: Config,
        connector: Box<dyn Connector>,
        executor: Arc<dyn CommandExecutor>,
    ) -> Result<Self> {
        let checkpoint = Arc::new(
            CheckpointStore::open(&config.checkpoint_path).context("init checkpoint store")?,
        );
        let outbox = Arc::new(Outbox::new());
        let jobs = JobController::new(
            executor,
            checkpoint,
            Arc::clone(&outbox),
            config.max_concurrent_jobs,
        );
        let sessions = SessionManager::new(Features::new(&config.disabled_features));
        Ok(Self {
            config,
            connector,
            outbox,
            jobs,
            sessions,
        })
    }

    pub fn jobs(&self) -> &Arc<JobController> {
        &self.jobs
    }

    /// Runs until `shutdown` is cancelled, reconnecting with backoff.
    pub async fn run(&self, shutdown: CancellationToken) {
        let mut backoff = Policy::new(
            self.config.backoff_base,
            self.config.backoff_max,
            self.config.backoff_jitter,
        );
        let mut attempt = 0u32;
        while !shutdown.is_cancelled() {
            match self.connect_and_serve(&shutdown).await {
                Ok(()) => attempt = 0,
                Err(err) => {
                    if shutdown.is_cancelled() {
                        break;
                    }
                    tracing::warn!(
                        attempt,
                        error = format!("{err:#}"),
                        "control stream unavailable"
                    );
                }
            }
            let delay = backoff.duration(attempt);
            attempt = attempt.saturating_add(1);
            tokio::select! {
                _ = tokio::time::sleep(delay) => {}
                _ = shutdown.cancelled() => break,
            }
        }
        tokio::join!(
            self.jobs.shutdown(SHUTDOWN_GRACE),
            self.sessions.shutdown(SHUTDOWN_GRACE)
        );
        tracing::info!("agent stopped");
    }

    /// Returns `Ok` once an established stream ends, `Err` if none could be
    /// established.
    async fn connect_and_serve(&self, shutdown: &CancellationToken) -> Result<()> {
        let channel = self.connector.connect().await?;
        let mut client = AgentChannelClient::new(channel);

        let fingerprint = identity::certificate_fingerprint(&self.config.client_cert_file)
            .context("read certificate fingerprint")?;
        let host = identity::current_host_info();
        let (tx, rx) = mpsc::channel(256);
        // The hello is queued before anything else can use this stream.
        tx.send(envelope(Payload::Hello(AgentHello {
            identity: Some(AgentIdentity {
                agent_id: self.config.agent_id.clone(),
                fingerprint,
                hostname: host.hostname,
                os: host.os.into(),
                arch: host.arch.into(),
                agent_version: self.config.agent_version.clone(),
                api_version: self.config.api_version.clone(),
                labels: self.config.labels.clone(),
                capabilities: self.sessions.features().list(),
            }),
        })))
        .await
        .map_err(|_| anyhow!("request stream closed"))?;

        let response = tokio::select! {
            response = client.control_stream(ReceiverStream::new(rx)) => response.context("open control stream")?,
            _ = shutdown.cancelled() => return Ok(()),
        };
        let mut inbound = response.into_inner();

        let ack = tokio::time::timeout(HELLO_TIMEOUT, inbound.message())
            .await
            .context("timed out waiting for hello ack")?
            .context("receive hello ack")?;
        match ack.and_then(|m| m.payload) {
            Some(ServerPayload::HelloAck(ack)) => {
                tracing::info!(session_id = %ack.session_id, "connected to control plane")
            }
            _ => return Err(anyhow!("expected hello ack from server")),
        }

        // Snapshot reconcile state and publish the stream atomically with
        // respect to job sends: a job either checkpointed its result before
        // the snapshot (and is reported as completed) or its status goes out
        // on this stream after the reconcile message.
        {
            let mut outbox = self.outbox.lock().await;
            let reconcile = ReconcileState {
                completed_jobs: self.jobs.checkpoint().completed_jobs(),
                inflight_job_ids: self.jobs.inflight_ids(),
            };
            if tx
                .send(envelope(Payload::ReconcileState(reconcile)))
                .await
                .is_err()
            {
                tracing::warn!("failed to send reconcile state");
            }
            outbox.attach(tx.clone());
        }

        let stream_done = shutdown.child_token();
        tokio::spawn(heartbeat_loop(
            Arc::clone(&self.outbox),
            self.config.heartbeat_interval,
            stream_done.clone(),
        ));
        let result = self.receive_loop(&mut inbound, &client, shutdown).await;
        stream_done.cancel();
        self.outbox.detach(&tx).await;
        if let Err(err) = result
            && !shutdown.is_cancelled()
        {
            tracing::warn!(error = format!("{err:#}"), "control stream ended");
        }
        Ok(())
    }

    async fn receive_loop(
        &self,
        inbound: &mut tonic::Streaming<ServerEnvelope>,
        client: &AgentChannelClient<Channel>,
        shutdown: &CancellationToken,
    ) -> Result<()> {
        loop {
            let message = tokio::select! {
                message = inbound.message() => message?,
                _ = shutdown.cancelled() => return Ok(()),
            };
            let Some(message) = message else {
                return Err(anyhow!("server closed the stream"));
            };
            match message.payload {
                Some(ServerPayload::RunJob(run)) => self.jobs.handle_run_job(run).await,
                Some(ServerPayload::CancelJob(cancel)) if !cancel.job_id.is_empty() => {
                    self.jobs.cancel(&cancel.job_id)
                }
                Some(ServerPayload::ResumeInstruction(resume)) => {
                    let cancelled = self.jobs.reconcile_running(&resume.known_running_job_ids);
                    tracing::info!(
                        known_running_jobs = resume.known_running_job_ids.len(),
                        cancelled_jobs = cancelled.len(),
                        "processed resume instruction"
                    );
                }
                Some(ServerPayload::OpenSession(open)) => self.sessions.open(client.clone(), open),
                Some(ServerPayload::FileRequest(request)) => self.handle_file_request(request),
                Some(ServerPayload::HelloAck(_)) | Some(ServerPayload::CancelJob(_)) => {}
                None => tracing::warn!("received unknown server message"),
            }
        }
    }
}

impl AgentService {
    /// Runs a file operation off the async runtime and answers on the
    /// control stream.
    fn handle_file_request(&self, request: FileRequest) {
        let outbox = Arc::clone(&self.outbox);
        let enabled = self.sessions.features().enabled(FEATURE_FILES);
        tokio::spawn(async move {
            let FileRequest {
                request_id,
                op,
                params_json,
                operator_id,
            } = request;
            let result = if enabled {
                let op = op.clone();
                tokio::task::spawn_blocking(move || files::handle_request(&op, &params_json))
                    .await
                    .unwrap_or_else(|_| Err(files::FileError::internal()))
            } else {
                Err(files::FileError::disabled())
            };
            let response = match result {
                Ok(value) => FileResponse {
                    request_id,
                    ok: true,
                    result_json: value.to_string(),
                    ..Default::default()
                },
                Err(err) => {
                    tracing::info!(op = %op, operator_id = %operator_id, code = err.code, error = %err.message, "file request failed");
                    FileResponse {
                        request_id,
                        ok: false,
                        error: err.message,
                        error_code: err.code.to_string(),
                        ..Default::default()
                    }
                }
            };
            if let Err(err) = outbox.send(envelope(Payload::FileResponse(response))).await {
                tracing::warn!(error = %err, "failed to send file response");
            }
        });
    }
}

async fn heartbeat_loop(outbox: Arc<Outbox>, interval: Duration, done: CancellationToken) {
    let mut ticker = tokio::time::interval(interval);
    ticker.set_missed_tick_behavior(tokio::time::MissedTickBehavior::Delay);
    ticker.tick().await;
    loop {
        tokio::select! {
            _ = ticker.tick() => {}
            _ = done.cancelled() => return,
        }
        let now = std::time::SystemTime::now()
            .duration_since(std::time::UNIX_EPOCH)
            .unwrap_or_default();
        let heartbeat = AgentHeartbeat {
            sent_at: Some(prost_types::Timestamp {
                seconds: now.as_secs() as i64,
                nanos: now.subsec_nanos() as i32,
            }),
        };
        if let Err(err) = outbox.send(envelope(Payload::Heartbeat(heartbeat))).await {
            tracing::warn!(error = %err, "failed to send heartbeat");
        }
    }
}

#[cfg(test)]
mod tests {
    use super::server_name;

    #[test]
    fn derives_tls_server_name() {
        assert_eq!(server_name("localhost:8443"), "localhost");
        assert_eq!(server_name("10.0.0.1:443"), "10.0.0.1");
        assert_eq!(server_name("[::1]:8443"), "::1");
        assert_eq!(server_name("cp.example.com"), "cp.example.com");
    }
}
