//! Interactive sessions opened by the control plane: terminals, remote
//! desktops and file transfers.
//!
//! The control plane sends `OpenSession` on the control stream. The agent
//! then opens a dedicated `SessionStream`, whose first frame attaches to the
//! session or, when the session cannot be served, carries the reason.

#[cfg(feature = "desktop")]
pub mod desktop;
pub mod files;
pub mod terminal;

use std::collections::BTreeSet;
use std::sync::Arc;
use std::time::Duration;

use anyhow::Result;
use serde::Serialize;
use serde::de::DeserializeOwned;
use tokio::sync::mpsc;
use tokio_stream::wrappers::ReceiverStream;
use tokio_util::sync::CancellationToken;
use tokio_util::task::TaskTracker;
use tonic::transport::Channel;

use crate::pb::agent_channel_client::AgentChannelClient;
use crate::pb::session_frame::Payload;
use crate::pb::{OpenSession, SessionAttach, SessionEnd, SessionFrame, SessionKind};

pub const FEATURE_TERMINAL: &str = "terminal";
pub const FEATURE_FILES: &str = "files";
pub const FEATURE_DESKTOP: &str = "desktop";
pub const KNOWN_FEATURES: &[&str] = &[FEATURE_TERMINAL, FEATURE_FILES, FEATURE_DESKTOP];

/// How long a finished session waits for the control plane to close it.
const FINISH_GRACE: Duration = Duration::from_secs(10);

/// Largest payload of one data frame.
pub const CHUNK_SIZE: usize = 256 * 1024;

/// The interactive features this agent serves.
#[derive(Clone, Debug)]
pub struct Features(Arc<BTreeSet<String>>);

impl Features {
    pub fn new(disabled: &[String]) -> Self {
        #[allow(unused_mut)]
        let mut available = vec![FEATURE_TERMINAL, FEATURE_FILES];
        #[cfg(feature = "desktop")]
        if !disabled.iter().any(|d| d == FEATURE_DESKTOP) {
            match desktop::capture::unavailable_reason() {
                None => available.push(FEATURE_DESKTOP),
                Some(reason) => tracing::info!(reason = %reason, "remote desktop unavailable"),
            }
        }
        Self::from_list(&available, disabled)
    }

    fn from_list(available: &[&str], disabled: &[String]) -> Self {
        Self(Arc::new(
            available
                .iter()
                .filter(|f| !disabled.iter().any(|d| d == *f))
                .map(|f| f.to_string())
                .collect(),
        ))
    }

    pub fn enabled(&self, feature: &str) -> bool {
        self.0.contains(feature)
    }

    pub fn list(&self) -> Vec<String> {
        self.0.iter().cloned().collect()
    }
}

/// Sends frames to the control plane; cheap to clone.
#[derive(Clone)]
pub struct FrameSender(mpsc::Sender<SessionFrame>);

impl FrameSender {
    fn frame(payload: Payload) -> SessionFrame {
        SessionFrame {
            payload: Some(payload),
        }
    }

    /// Returns false once the session stream is gone.
    pub async fn data(&self, data: Vec<u8>) -> bool {
        self.0.send(Self::frame(Payload::Data(data))).await.is_ok()
    }

    /// For blocking threads, such as a PTY reader.
    pub fn blocking_data(&self, data: Vec<u8>) -> bool {
        self.0
            .blocking_send(Self::frame(Payload::Data(data)))
            .is_ok()
    }

    /// For blocking threads, such as the screen capturer.
    pub fn blocking_control(&self, message: &impl Serialize) -> bool {
        match serde_json::to_string(message) {
            Ok(json) => self
                .0
                .blocking_send(Self::frame(Payload::Control(json)))
                .is_ok(),
            Err(_) => false,
        }
    }

    pub async fn control(&self, message: &impl Serialize) -> bool {
        match serde_json::to_string(message) {
            Ok(json) => self
                .0
                .send(Self::frame(Payload::Control(json)))
                .await
                .is_ok(),
            Err(_) => false,
        }
    }

    pub async fn end(&self, end: SessionEnd) -> bool {
        self.0.send(Self::frame(Payload::End(end))).await.is_ok()
    }

    /// Ends the session with an error code (such as `not_found`) and message.
    pub async fn fail(&self, code: &str, message: impl Into<String>) -> bool {
        self.end(SessionEnd {
            reason: code.to_string(),
            exit_code: 0,
            error: message.into(),
        })
        .await
    }

    pub async fn complete(&self) -> bool {
        self.end(SessionEnd {
            reason: "complete".into(),
            exit_code: 0,
            error: String::new(),
        })
        .await
    }
}

/// A message from the operator side.
#[derive(Debug)]
pub enum Inbound {
    Data(Vec<u8>),
    Control(String),
    End(SessionEnd),
}

/// Both directions of an attached session.
pub struct SessionIo {
    pub out: FrameSender,
    inbound: tonic::Streaming<SessionFrame>,
}

impl SessionIo {
    /// Waits for the control plane to close the stream. Dropping the stream
    /// early resets it, and the control plane would discard frames it has
    /// not read yet, including the final ones.
    async fn finish(mut self) {
        let _ = tokio::time::timeout(FINISH_GRACE, async {
            while let Ok(Some(_)) = self.inbound.message().await {}
        })
        .await;
    }

    /// The next operator message, or `None` once the stream has ended.
    pub async fn recv(&mut self) -> Option<Inbound> {
        loop {
            match self.inbound.message().await {
                Ok(Some(frame)) => match frame.payload {
                    Some(Payload::Data(data)) => return Some(Inbound::Data(data)),
                    Some(Payload::Control(control)) => return Some(Inbound::Control(control)),
                    Some(Payload::End(end)) => return Some(Inbound::End(end)),
                    Some(Payload::Attach(_)) | None => continue,
                },
                Ok(None) | Err(_) => return None,
            }
        }
    }
}

/// Parses session parameters, reporting problems the way the operator sees
/// them.
pub fn parse_params<T: DeserializeOwned>(json: &str) -> Result<T, String> {
    let json = if json.trim().is_empty() { "{}" } else { json };
    serde_json::from_str(json).map_err(|err| format!("invalid session parameters: {err}"))
}

/// Starts and tracks sessions.
pub struct SessionManager {
    features: Features,
    tracker: TaskTracker,
    shutdown: CancellationToken,
}

impl SessionManager {
    pub fn new(features: Features) -> Self {
        Self {
            features,
            tracker: TaskTracker::new(),
            shutdown: CancellationToken::new(),
        }
    }

    pub fn features(&self) -> &Features {
        &self.features
    }

    /// Opens the session in the background.
    pub fn open(&self, client: AgentChannelClient<Channel>, open: OpenSession) {
        let features = self.features.clone();
        let cancel = self.shutdown.child_token();
        self.tracker.spawn(async move {
            let session_id = open.session_id.clone();
            let kind = SessionKind::try_from(open.kind).unwrap_or(SessionKind::Unspecified);
            tracing::info!(session_id = %session_id, kind = kind.as_str_name(), operator_id = %open.operator_id, "session requested");
            match run(client, open, kind, features, cancel).await {
                Ok(()) => tracing::info!(session_id = %session_id, "session ended"),
                Err(err) => {
                    tracing::warn!(session_id = %session_id, error = format!("{err:#}"), "session failed")
                }
            }
        });
    }

    /// Stops all sessions, waiting up to `grace` for them to clean up.
    pub async fn shutdown(&self, grace: Duration) {
        self.shutdown.cancel();
        self.tracker.close();
        let _ = tokio::time::timeout(grace, self.tracker.wait()).await;
    }
}

enum Prepared {
    Terminal(terminal::Terminal),
    #[cfg(feature = "desktop")]
    Desktop(desktop::DesktopParams),
    Upload(files::UploadParams),
    Download(files::DownloadParams),
}

fn require(features: &Features, feature: &str) -> Result<(), String> {
    if features.enabled(feature) {
        Ok(())
    } else {
        Err(format!("{feature} access is disabled on this agent"))
    }
}

fn prepare(kind: SessionKind, params: &str, features: &Features) -> Result<Prepared, String> {
    match kind {
        SessionKind::Terminal => {
            require(features, FEATURE_TERMINAL)?;
            terminal::Terminal::spawn(parse_params(params)?).map(Prepared::Terminal)
        }
        SessionKind::FileUpload => {
            require(features, FEATURE_FILES)?;
            parse_params(params).map(Prepared::Upload)
        }
        SessionKind::FileDownload => {
            require(features, FEATURE_FILES)?;
            parse_params(params).map(Prepared::Download)
        }
        #[cfg(feature = "desktop")]
        SessionKind::Desktop => {
            require(features, FEATURE_DESKTOP)?;
            parse_params(params).map(Prepared::Desktop)
        }
        #[cfg(not(feature = "desktop"))]
        SessionKind::Desktop => Err("this agent was built without remote desktop support".into()),
        SessionKind::Unspecified => Err("unknown session kind".into()),
    }
}

async fn run(
    mut client: AgentChannelClient<Channel>,
    open: OpenSession,
    kind: SessionKind,
    features: Features,
    cancel: CancellationToken,
) -> Result<()> {
    let prepared = prepare(kind, &open.params_json, &features);
    let (tx, rx) = mpsc::channel(32);
    let error = prepared.as_ref().err().cloned().unwrap_or_default();
    tx.send(FrameSender::frame(Payload::Attach(SessionAttach {
        session_id: open.session_id.clone(),
        error: error.clone(),
    })))
    .await?;

    let response = tokio::select! {
        response = client.session_stream(ReceiverStream::new(rx)) => response?,
        _ = cancel.cancelled() => return Ok(()),
    };
    let prepared = match prepared {
        Ok(prepared) => prepared,
        Err(_) => {
            tracing::warn!(session_id = %open.session_id, error = %error, "refused session");
            return Ok(());
        }
    };
    let mut io = SessionIo {
        out: FrameSender(tx),
        inbound: response.into_inner(),
    };
    let result = match prepared {
        Prepared::Terminal(terminal) => terminal.run(&mut io, cancel).await,
        #[cfg(feature = "desktop")]
        Prepared::Desktop(params) => desktop::run(params, &mut io, cancel).await,
        Prepared::Upload(params) => files::run_upload(params, &mut io, cancel).await,
        Prepared::Download(params) => files::run_download(params, &mut io, cancel).await,
    };
    io.finish().await;
    result
}
