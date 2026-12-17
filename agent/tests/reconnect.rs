//! End-to-end reconnect behaviour against an in-process mTLS control plane.

use std::collections::HashMap;
use std::net::SocketAddr;
use std::path::{Path, PathBuf};
use std::sync::Arc;
use std::sync::atomic::{AtomicUsize, Ordering};
use std::time::Duration;

use remote_controller_agent::BoxFuture;
use remote_controller_agent::config::Config;
use remote_controller_agent::executor::{CommandExecutor, ExecResult, OutputChunk};
use remote_controller_agent::pb::agent_channel_server::{AgentChannel, AgentChannelServer};
use remote_controller_agent::pb::agent_envelope::Payload;
use remote_controller_agent::pb::server_envelope::Payload as ServerPayload;
use remote_controller_agent::pb::{
    AgentEnvelope, CommandSpec, CommandTargetStatus, ResumeInstruction, RunJob, ServerEnvelope,
    ServerHelloAck, SessionFrame,
};
use remote_controller_agent::service::{AgentService, TlsConnector};
use tokio::sync::mpsc;
use tokio_stream::wrappers::{ReceiverStream, TcpListenerStream};
use tokio_util::sync::CancellationToken;
use tonic::transport::{Certificate, Identity, Server, ServerTlsConfig};
use tonic::{Request, Response, Status, Streaming};

struct Certs {
    ca: PathBuf,
    server_cert: String,
    server_key: String,
    client_cert: PathBuf,
    client_key: PathBuf,
}

fn generate_certs(dir: &Path) -> Certs {
    use rcgen::{BasicConstraints, CertificateParams, DnType, IsCa, Issuer, KeyPair, SanType};

    let ca_key = KeyPair::generate().unwrap();
    let mut ca_params = CertificateParams::new(Vec::<String>::new()).unwrap();
    ca_params.is_ca = IsCa::Ca(BasicConstraints::Unconstrained);
    ca_params
        .distinguished_name
        .push(DnType::CommonName, "test ca");
    let ca_cert = ca_params.self_signed(&ca_key).unwrap();
    let issuer = Issuer::new(ca_params, ca_key);

    let server_key = KeyPair::generate().unwrap();
    let mut server_params = CertificateParams::new(vec!["localhost".to_string()]).unwrap();
    server_params
        .subject_alt_names
        .push(SanType::IpAddress("127.0.0.1".parse().unwrap()));
    let server_cert = server_params.signed_by(&server_key, &issuer).unwrap();

    let client_key = KeyPair::generate().unwrap();
    let mut client_params = CertificateParams::new(Vec::<String>::new()).unwrap();
    client_params
        .distinguished_name
        .push(DnType::CommonName, "agent");
    let client_cert = client_params.signed_by(&client_key, &issuer).unwrap();

    let write = |name: &str, contents: String| {
        let path = dir.join(name);
        std::fs::write(&path, contents).unwrap();
        path
    };
    Certs {
        ca: write("ca.crt", ca_cert.pem()),
        server_cert: server_cert.pem(),
        server_key: server_key.serialize_pem(),
        client_cert: write("agent.crt", client_cert.pem()),
        client_key: write("agent.key", client_key.serialize_pem()),
    }
}

/// A control plane that answers the hello, optionally dispatches one job,
/// acknowledges in-flight jobs on reconcile, and records everything received.
#[derive(Clone)]
struct ScriptedControlPlane {
    run_job: Option<RunJob>,
    received: mpsc::UnboundedSender<Payload>,
    kill: CancellationToken,
}

#[tonic::async_trait]
impl AgentChannel for ScriptedControlPlane {
    type ControlStreamStream = ReceiverStream<Result<ServerEnvelope, Status>>;
    type SessionStreamStream = ReceiverStream<Result<SessionFrame, Status>>;

    async fn control_stream(
        &self,
        request: Request<Streaming<AgentEnvelope>>,
    ) -> Result<Response<Self::ControlStreamStream>, Status> {
        let mut inbound = request.into_inner();
        let (tx, rx) = mpsc::channel(64);
        let script = self.clone();
        tokio::spawn(async move {
            let send = |payload| {
                let tx = tx.clone();
                async move {
                    tx.send(Ok(ServerEnvelope {
                        payload: Some(payload),
                    }))
                    .await
                }
            };
            loop {
                let message = tokio::select! {
                    m = inbound.message() => m,
                    _ = script.kill.cancelled() => {
                        let _ = tx.send(Err(Status::unavailable("control plane stopped"))).await;
                        return;
                    }
                };
                let Ok(Some(AgentEnvelope {
                    payload: Some(payload),
                })) = message
                else {
                    return;
                };
                match &payload {
                    Payload::Hello(_) => {
                        let _ = send(ServerPayload::HelloAck(ServerHelloAck {
                            session_id: "test-session".into(),
                            server_time: None,
                        }))
                        .await;
                    }
                    Payload::ReconcileState(state) => {
                        let _ = send(ServerPayload::ResumeInstruction(ResumeInstruction {
                            known_running_job_ids: state.inflight_job_ids.clone(),
                        }))
                        .await;
                        if let Some(run) = script.run_job.clone() {
                            let _ = send(ServerPayload::RunJob(run)).await;
                        }
                    }
                    _ => {}
                }
                let _ = script.received.send(payload);
            }
        });
        Ok(Response::new(ReceiverStream::new(rx)))
    }

    async fn session_stream(
        &self,
        _request: Request<Streaming<SessionFrame>>,
    ) -> Result<Response<Self::SessionStreamStream>, Status> {
        Err(Status::unimplemented("not used in this test"))
    }
}

struct RunningServer {
    kill: CancellationToken,
    shutdown: CancellationToken,
    handle: tokio::task::JoinHandle<()>,
}

impl RunningServer {
    async fn stop(self) {
        self.kill.cancel();
        self.shutdown.cancel();
        if tokio::time::timeout(Duration::from_secs(2), self.handle)
            .await
            .is_err()
        {
            // Graceful shutdown waits for connections; the test only needs the
            // listener gone, which aborting guarantees.
        }
    }
}

async fn start_server(
    addr: SocketAddr,
    certs: &Certs,
    script: ScriptedControlPlane,
) -> RunningServer {
    let listener = loop {
        match tokio::net::TcpListener::bind(addr).await {
            Ok(listener) => break listener,
            Err(_) => tokio::time::sleep(Duration::from_millis(20)).await,
        }
    };
    let tls = ServerTlsConfig::new()
        .identity(Identity::from_pem(&certs.server_cert, &certs.server_key))
        .client_ca_root(Certificate::from_pem(std::fs::read(&certs.ca).unwrap()));
    let kill = script.kill.clone();
    let shutdown = CancellationToken::new();
    let signal = shutdown.clone();
    let handle = tokio::spawn(async move {
        let _ = Server::builder()
            .tls_config(tls)
            .unwrap()
            .add_service(AgentChannelServer::new(script))
            .serve_with_incoming_shutdown(
                TcpListenerStream::new(listener),
                signal.cancelled_owned(),
            )
            .await;
    });
    RunningServer {
        kill,
        shutdown,
        handle,
    }
}

struct CountingExecutor {
    runs: AtomicUsize,
    delay: Duration,
}

impl CommandExecutor for CountingExecutor {
    fn execute(
        &self,
        _: CommandSpec,
        cancel: CancellationToken,
        output: mpsc::Sender<OutputChunk>,
    ) -> BoxFuture<'static, ExecResult> {
        self.runs.fetch_add(1, Ordering::SeqCst);
        let delay = self.delay;
        Box::pin(async move {
            let _ = output
                .send(OutputChunk {
                    stream: "stdout",
                    data: b"working\n".to_vec(),
                })
                .await;
            tokio::select! {
                _ = tokio::time::sleep(delay) => ExecResult { status: CommandTargetStatus::Succeeded, exit_code: 0, error_reason: String::new() },
                _ = cancel.cancelled() => ExecResult { status: CommandTargetStatus::Cancelled, exit_code: -1, error_reason: "command cancelled".into() },
            }
        })
    }
}

fn agent_config(addr: SocketAddr, certs: &Certs, dir: &Path) -> Config {
    Config {
        control_plane_address: format!("localhost:{}", addr.port()),
        agent_id: "agent-reconnect-test".into(),
        agent_version: "test".into(),
        api_version: "v1".into(),
        ca_cert_file: certs.ca.clone(),
        client_cert_file: certs.client_cert.clone(),
        client_key_file: certs.client_key.clone(),
        heartbeat_interval: Duration::from_millis(100),
        backoff_base: Duration::from_millis(50),
        backoff_max: Duration::from_millis(200),
        backoff_jitter: 0.0,
        checkpoint_path: dir.join("checkpoint.json"),
        labels: HashMap::new(),
        max_concurrent_jobs: 4,
        disabled_features: Vec::new(),
    }
}

fn run_job(id: &str) -> RunJob {
    RunJob {
        job_id: id.into(),
        command_target_id: id.into(),
        spec: Some(CommandSpec {
            executable: "/bin/echo".into(),
            ..Default::default()
        }),
        issued_at: None,
    }
}

async fn wait_for<T>(
    rx: &mut mpsc::UnboundedReceiver<Payload>,
    what: &str,
    mut pick: impl FnMut(Payload) -> Option<T>,
) -> T {
    let deadline = tokio::time::Instant::now() + Duration::from_secs(10);
    loop {
        let payload = tokio::time::timeout_at(deadline, rx.recv())
            .await
            .unwrap_or_else(|_| panic!("timed out waiting for {what}"))
            .expect("server channel closed");
        if let Some(value) = pick(payload) {
            return value;
        }
    }
}

async fn free_addr() -> SocketAddr {
    tokio::net::TcpListener::bind("127.0.0.1:0")
        .await
        .unwrap()
        .local_addr()
        .unwrap()
}

fn spawn_agent(
    config: Config,
    exec: Arc<CountingExecutor>,
) -> (CancellationToken, tokio::task::JoinHandle<()>) {
    let service =
        AgentService::with_parts(config.clone(), Box::new(TlsConnector::new(config)), exec)
            .unwrap();
    let stop = CancellationToken::new();
    let token = stop.clone();
    let handle = tokio::spawn(async move { service.run(token).await });
    (stop, handle)
}

#[tokio::test]
async fn restart_during_execution_completes_once_and_deduplicates_redelivery() {
    let dir = tempfile::tempdir().unwrap();
    let certs = generate_certs(dir.path());
    let addr = free_addr().await;

    let (events1, mut rx1) = mpsc::unbounded_channel();
    let server1 = start_server(
        addr,
        &certs,
        ScriptedControlPlane {
            run_job: Some(run_job("target-1")),
            received: events1,
            kill: CancellationToken::new(),
        },
    )
    .await;

    let exec = Arc::new(CountingExecutor {
        runs: AtomicUsize::new(0),
        delay: Duration::from_millis(400),
    });
    let (stop, agent) = spawn_agent(agent_config(addr, &certs, dir.path()), exec.clone());

    let hello = wait_for(&mut rx1, "hello", |p| match p {
        Payload::Hello(h) => Some(h),
        _ => None,
    })
    .await;
    let identity = hello.identity.unwrap();
    assert_eq!(identity.agent_id, "agent-reconnect-test");
    assert_eq!(identity.fingerprint.len(), 64);
    wait_for(&mut rx1, "job ack", |p| {
        matches!(p, Payload::JobAck(a) if a.accepted).then_some(())
    })
    .await;
    server1.stop().await;

    // The job finishes and is checkpointed while the control plane is down.
    tokio::time::sleep(Duration::from_millis(700)).await;

    let (events2, mut rx2) = mpsc::unbounded_channel();
    let server2 = start_server(
        addr,
        &certs,
        ScriptedControlPlane {
            run_job: Some(run_job("target-1")),
            received: events2,
            kill: CancellationToken::new(),
        },
    )
    .await;

    let reconcile = wait_for(&mut rx2, "reconcile", |p| match p {
        Payload::ReconcileState(r) => Some(r),
        _ => None,
    })
    .await;
    assert!(
        reconcile
            .completed_jobs
            .iter()
            .any(|j| j.job_id == "target-1"),
        "{reconcile:?}"
    );
    let status = wait_for(&mut rx2, "deduplicated status", |p| match p {
        Payload::JobStatus(s) => Some(s),
        _ => None,
    })
    .await;
    assert!(
        status.deduplicated,
        "redelivery must be answered from the checkpoint"
    );
    assert_eq!(status.status, CommandTargetStatus::Succeeded as i32);
    assert_eq!(
        exec.runs.load(Ordering::SeqCst),
        1,
        "job must run exactly once"
    );

    stop.cancel();
    let _ = agent.await;
    server2.stop().await;
}

#[tokio::test]
async fn job_spanning_reconnect_reports_status_on_new_stream() {
    let dir = tempfile::tempdir().unwrap();
    let certs = generate_certs(dir.path());
    let addr = free_addr().await;

    let (events1, mut rx1) = mpsc::unbounded_channel();
    let server1 = start_server(
        addr,
        &certs,
        ScriptedControlPlane {
            run_job: Some(run_job("target-2")),
            received: events1,
            kill: CancellationToken::new(),
        },
    )
    .await;
    let exec = Arc::new(CountingExecutor {
        runs: AtomicUsize::new(0),
        delay: Duration::from_millis(1500),
    });
    let (stop, agent) = spawn_agent(agent_config(addr, &certs, dir.path()), exec.clone());

    wait_for(&mut rx1, "job ack", |p| {
        matches!(p, Payload::JobAck(a) if a.accepted).then_some(())
    })
    .await;
    server1.stop().await;

    let (events2, mut rx2) = mpsc::unbounded_channel();
    let server2 = start_server(
        addr,
        &certs,
        ScriptedControlPlane {
            run_job: None,
            received: events2,
            kill: CancellationToken::new(),
        },
    )
    .await;

    let reconcile = wait_for(&mut rx2, "reconcile", |p| match p {
        Payload::ReconcileState(r) => Some(r),
        _ => None,
    })
    .await;
    assert_eq!(
        reconcile.inflight_job_ids,
        vec!["target-2".to_string()],
        "job is still running across the reconnect"
    );

    let status = wait_for(&mut rx2, "status on the new stream", |p| match p {
        Payload::JobStatus(s) => Some(s),
        _ => None,
    })
    .await;
    assert_eq!(status.job_id, "target-2");
    assert_eq!(status.status, CommandTargetStatus::Succeeded as i32);
    assert!(!status.deduplicated);
    assert_eq!(exec.runs.load(Ordering::SeqCst), 1);

    stop.cancel();
    let _ = agent.await;
    server2.stop().await;
}
