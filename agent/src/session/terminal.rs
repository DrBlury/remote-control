//! Interactive shell on a pseudo-terminal.

use std::io::{Read, Write};
use std::time::Duration;

use anyhow::Result;
use portable_pty::{Child, ChildKiller, CommandBuilder, MasterPty, PtySize, native_pty_system};
use serde::Deserialize;
use tokio_util::sync::CancellationToken;

use super::{Inbound, SessionIo};
use crate::pb::SessionEnd;

const READ_BUFFER: usize = 32 * 1024;
/// How long a shell gets to exit after a hangup before it is killed.
const HANGUP_GRACE: Duration = Duration::from_secs(2);
/// How long to wait for buffered output after the shell exits.
const DRAIN_GRACE: Duration = Duration::from_millis(500);

fn default_cols() -> u16 {
    80
}
fn default_rows() -> u16 {
    24
}

#[derive(Debug, Deserialize)]
pub struct TerminalParams {
    #[serde(default = "default_cols")]
    pub cols: u16,
    #[serde(default = "default_rows")]
    pub rows: u16,
}

#[derive(Debug, Deserialize)]
#[serde(tag = "type", rename_all = "snake_case")]
enum Control {
    Resize {
        cols: u16,
        rows: u16,
    },
    #[serde(other)]
    Unknown,
}

fn size(cols: u16, rows: u16) -> PtySize {
    PtySize {
        cols: cols.clamp(2, 1000),
        rows: rows.clamp(1, 500),
        pixel_width: 0,
        pixel_height: 0,
    }
}

pub struct Terminal {
    master: Box<dyn MasterPty + Send>,
    child: Box<dyn Child + Send + Sync>,
    reader: Box<dyn Read + Send>,
    writer: Box<dyn Write + Send>,
}

impl Terminal {
    /// Starts the user's default shell. Errors are shown to the operator.
    pub fn spawn(params: TerminalParams) -> Result<Self, String> {
        let pair = native_pty_system()
            .openpty(size(params.cols, params.rows))
            .map_err(|err| format!("open a pseudo-terminal: {err}"))?;
        let mut command = CommandBuilder::new_default_prog();
        command.env("TERM", "xterm-256color");
        command.env("COLORTERM", "truecolor");
        // Service managers start the agent without a locale, which leaves the
        // shell in the POSIX locale where non-ASCII input is dropped.
        #[cfg(unix)]
        if ["LC_ALL", "LC_CTYPE", "LANG"]
            .iter()
            .all(|var| std::env::var_os(var).is_none_or(|value| value.is_empty()))
        {
            command.env("LANG", "C.UTF-8");
        }
        if let Some(home) = home_dir() {
            command.cwd(home);
        }
        let child = pair
            .slave
            .spawn_command(command)
            .map_err(|err| format!("start a shell: {err}"))?;
        drop(pair.slave);
        let reader = pair
            .master
            .try_clone_reader()
            .map_err(|err| format!("read the terminal: {err}"))?;
        let writer = pair
            .master
            .take_writer()
            .map_err(|err| format!("write the terminal: {err}"))?;
        Ok(Self {
            master: pair.master,
            child,
            reader,
            writer,
        })
    }

    pub async fn run(self, io: &mut SessionIo, cancel: CancellationToken) -> Result<()> {
        let Terminal {
            master,
            mut child,
            mut reader,
            mut writer,
        } = self;
        let pid = child.process_id();
        tracing::info!(pid, "terminal started");

        let out = io.out.clone();
        let output = tokio::task::spawn_blocking(move || {
            let mut buf = vec![0u8; READ_BUFFER];
            loop {
                // Linux reports EIO once the shell and its children are gone.
                match reader.read(&mut buf) {
                    Ok(0) | Err(_) => break,
                    Ok(n) => {
                        if !out.blocking_data(buf[..n].to_vec()) {
                            break;
                        }
                    }
                }
            }
        });

        let (input_tx, input_rx) = std::sync::mpsc::channel::<Vec<u8>>();
        tokio::task::spawn_blocking(move || {
            while let Ok(bytes) = input_rx.recv() {
                if writer
                    .write_all(&bytes)
                    .and_then(|_| writer.flush())
                    .is_err()
                {
                    break;
                }
            }
        });

        let mut killer = child.clone_killer();
        let mut wait = tokio::task::spawn_blocking(move || child.wait());

        let exit = loop {
            tokio::select! {
                status = &mut wait => break Some(status),
                message = io.recv() => match message {
                    Some(Inbound::Data(bytes)) => {
                        let _ = input_tx.send(bytes);
                    }
                    Some(Inbound::Control(json)) => {
                        if let Ok(Control::Resize { cols, rows }) = serde_json::from_str(&json)
                            && let Err(err) = master.resize(size(cols, rows))
                        {
                            tracing::debug!(error = %err, "resize terminal");
                        }
                    }
                    Some(Inbound::End(_)) | None => break None,
                },
                _ = cancel.cancelled() => break None,
            }
        };
        drop(input_tx);

        let Some(status) = exit else {
            // The operator left: hang up like a closed terminal window would.
            hang_up(pid, &mut *killer);
            if tokio::time::timeout(HANGUP_GRACE, &mut wait).await.is_err() {
                force_kill(pid, &mut *killer);
                let _ = wait.await;
            }
            output.abort();
            drop(master);
            tracing::info!(pid, "terminal closed by operator");
            return Ok(());
        };

        // Background jobs may hold the terminal open; they get a hangup too.
        hang_up(pid, &mut *killer);
        let _ = tokio::time::timeout(DRAIN_GRACE, output).await;
        drop(master);
        let exit_code = match status {
            Ok(Ok(status)) => status.exit_code() as i32,
            _ => -1,
        };
        tracing::info!(pid, exit_code, "terminal exited");
        io.out
            .end(SessionEnd {
                reason: "exited".into(),
                exit_code,
                error: String::new(),
            })
            .await;
        Ok(())
    }
}

/// Sends SIGHUP to the shell's process group; the shell leads its own
/// session, so this reaches its jobs too.
fn hang_up(pid: Option<u32>, killer: &mut (dyn ChildKiller + Send + Sync)) {
    #[cfg(unix)]
    if let Some(pid) = pid {
        // SAFETY: killpg only sends a signal.
        unsafe {
            libc::killpg(pid as libc::pid_t, libc::SIGHUP);
        }
        return;
    }
    let _ = pid;
    let _ = killer.kill();
}

fn force_kill(pid: Option<u32>, killer: &mut (dyn ChildKiller + Send + Sync)) {
    #[cfg(unix)]
    if let Some(pid) = pid {
        // SAFETY: killpg only sends a signal.
        unsafe {
            libc::killpg(pid as libc::pid_t, libc::SIGKILL);
        }
        return;
    }
    let _ = pid;
    let _ = killer.kill();
}

pub(crate) fn home_dir() -> Option<std::path::PathBuf> {
    #[cfg(windows)]
    let var = "USERPROFILE";
    #[cfg(not(windows))]
    let var = "HOME";
    std::env::var_os(var)
        .filter(|v| !v.is_empty())
        .map(std::path::PathBuf::from)
}
