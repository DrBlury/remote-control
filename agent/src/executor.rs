//! Runs a command spec as a child process and streams its output.

use std::process::{ExitStatus, Stdio};
use std::time::Duration;

use tokio::io::{AsyncRead, AsyncReadExt};
use tokio::process::{Child, Command};
use tokio::sync::mpsc;
use tokio_util::sync::CancellationToken;

use crate::BoxFuture;
use crate::pb::{CommandSpec, CommandTargetStatus};

pub const DEFAULT_CHUNK_SIZE: usize = 16 * 1024;

/// How long output readers may keep draining after the process exited. A
/// grandchild that escaped the process group can hold the pipes open forever.
const DRAIN_GRACE: Duration = Duration::from_secs(2);

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct ExecResult {
    pub status: CommandTargetStatus,
    pub exit_code: i32,
    pub error_reason: String,
}

impl ExecResult {
    fn failed(reason: impl Into<String>) -> Self {
        Self {
            status: CommandTargetStatus::Failed,
            exit_code: -1,
            error_reason: reason.into(),
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq)]
pub struct OutputChunk {
    pub stream: &'static str,
    pub data: Vec<u8>,
}

/// Executes command specs. Implemented by [`ProcessExecutor`]; tests swap in
/// scripted executors.
pub trait CommandExecutor: Send + Sync + 'static {
    fn execute(
        &self,
        spec: CommandSpec,
        cancel: CancellationToken,
        output: mpsc::Sender<OutputChunk>,
    ) -> BoxFuture<'static, ExecResult>;
}

pub struct ProcessExecutor {
    pub chunk_size: usize,
}

impl Default for ProcessExecutor {
    fn default() -> Self {
        Self {
            chunk_size: DEFAULT_CHUNK_SIZE,
        }
    }
}

impl CommandExecutor for ProcessExecutor {
    fn execute(
        &self,
        spec: CommandSpec,
        cancel: CancellationToken,
        output: mpsc::Sender<OutputChunk>,
    ) -> BoxFuture<'static, ExecResult> {
        Box::pin(run(spec, cancel, output, self.chunk_size.max(1)))
    }
}

enum Outcome {
    Exited(std::io::Result<ExitStatus>),
    Cancelled,
    TimedOut,
}

async fn run(
    spec: CommandSpec,
    cancel: CancellationToken,
    output: mpsc::Sender<OutputChunk>,
    chunk_size: usize,
) -> ExecResult {
    let mut command = match command_from_spec(&spec) {
        Ok(command) => command,
        Err(reason) => return ExecResult::failed(reason),
    };
    let mut child = match command.spawn() {
        Ok(child) => child,
        Err(err) => return ExecResult::failed(format!("start command: {err}")),
    };

    let readers = [
        child
            .stdout
            .take()
            .map(|pipe| tokio::spawn(pump(pipe, "stdout", chunk_size, output.clone()))),
        child
            .stderr
            .take()
            .map(|pipe| tokio::spawn(pump(pipe, "stderr", chunk_size, output.clone()))),
    ];
    drop(output);

    let timeout = async {
        if spec.timeout_seconds > 0 {
            tokio::time::sleep(Duration::from_secs(u64::from(spec.timeout_seconds))).await;
        } else {
            std::future::pending::<()>().await;
        }
    };

    let outcome = tokio::select! {
        status = child.wait() => Outcome::Exited(status),
        _ = cancel.cancelled() => Outcome::Cancelled,
        _ = timeout => Outcome::TimedOut,
    };
    if !matches!(outcome, Outcome::Exited(_)) {
        kill_process_tree(&mut child);
        let _ = child.wait().await;
    }

    for reader in readers.into_iter().flatten() {
        let abort = reader.abort_handle();
        if tokio::time::timeout(DRAIN_GRACE, reader).await.is_err() {
            abort.abort();
        }
    }

    match outcome {
        Outcome::Cancelled => ExecResult {
            status: CommandTargetStatus::Cancelled,
            exit_code: -1,
            error_reason: "command cancelled".into(),
        },
        Outcome::TimedOut => ExecResult {
            status: CommandTargetStatus::TimedOut,
            exit_code: -1,
            error_reason: "command timed out".into(),
        },
        Outcome::Exited(Err(err)) => ExecResult::failed(format!("wait for command: {err}")),
        Outcome::Exited(Ok(status)) if status.success() => ExecResult {
            status: CommandTargetStatus::Succeeded,
            exit_code: 0,
            error_reason: String::new(),
        },
        Outcome::Exited(Ok(status)) => ExecResult {
            status: CommandTargetStatus::Failed,
            exit_code: status.code().unwrap_or(-1),
            error_reason: describe_exit(status),
        },
    }
}

fn command_from_spec(spec: &CommandSpec) -> Result<Command, String> {
    let mut command = if spec.shell {
        if spec.shell_command.is_empty() {
            return Err("shell command is required when shell mode is enabled".into());
        }
        if cfg!(windows) {
            let mut c = Command::new("cmd.exe");
            c.arg("/C").arg(&spec.shell_command);
            c
        } else {
            let mut c = Command::new("/bin/sh");
            c.arg("-c").arg(&spec.shell_command);
            c
        }
    } else {
        if spec.executable.is_empty() {
            return Err("executable is required".into());
        }
        let mut c = Command::new(&spec.executable);
        c.args(&spec.args);
        c
    };

    if !spec.working_dir.is_empty() {
        command.current_dir(&spec.working_dir);
    }
    command.envs(&spec.environment);
    command
        .stdin(Stdio::null())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .kill_on_drop(true);
    #[cfg(unix)]
    command.process_group(0);
    #[cfg(windows)]
    {
        // CREATE_NO_WINDOW: never pop up a console for background jobs.
        command.creation_flags(0x0800_0000);
    }
    Ok(command)
}

async fn pump(
    mut pipe: impl AsyncRead + Unpin,
    stream: &'static str,
    chunk_size: usize,
    output: mpsc::Sender<OutputChunk>,
) {
    let mut buf = vec![0u8; chunk_size];
    loop {
        match pipe.read(&mut buf).await {
            Ok(0) | Err(_) => return,
            Ok(n) => {
                if output
                    .send(OutputChunk {
                        stream,
                        data: buf[..n].to_vec(),
                    })
                    .await
                    .is_err()
                {
                    return;
                }
            }
        }
    }
}

/// Kills the child and everything it spawned.
pub(crate) fn kill_process_tree(child: &mut Child) {
    let Some(pid) = child.id() else { return };
    #[cfg(unix)]
    {
        // The child leads its own process group (process_group(0)).
        // SAFETY: plain syscall on a pid we own; failure is handled below.
        let rc = unsafe { libc::killpg(pid as libc::pid_t, libc::SIGKILL) };
        if rc == 0 {
            return;
        }
    }
    #[cfg(windows)]
    {
        let killed = std::process::Command::new("taskkill")
            .args(["/T", "/F", "/PID", &pid.to_string()])
            .stdout(Stdio::null())
            .stderr(Stdio::null())
            .status()
            .map(|s| s.success())
            .unwrap_or(false);
        if killed {
            return;
        }
    }
    let _ = pid;
    let _ = child.start_kill();
}

fn describe_exit(status: ExitStatus) -> String {
    if let Some(code) = status.code() {
        return format!("exit status {code}");
    }
    #[cfg(unix)]
    {
        use std::os::unix::process::ExitStatusExt;
        if let Some(signal) = status.signal() {
            let name = match signal {
                1 => "hangup",
                2 => "interrupt",
                6 => "aborted",
                9 => "killed",
                11 => "segmentation fault",
                13 => "broken pipe",
                15 => "terminated",
                _ => return format!("signal: {signal}"),
            };
            return format!("signal: {name}");
        }
    }
    status.to_string()
}

#[cfg(all(test, unix))]
mod tests {
    use super::*;
    use std::collections::HashMap;
    use std::time::Instant;

    fn shell(cmd: &str) -> CommandSpec {
        CommandSpec {
            shell: true,
            shell_command: cmd.into(),
            ..Default::default()
        }
    }

    async fn run_collect(
        spec: CommandSpec,
        cancel: CancellationToken,
    ) -> (ExecResult, Vec<OutputChunk>) {
        let (tx, mut rx) = mpsc::channel(64);
        let collector = tokio::spawn(async move {
            let mut chunks = Vec::new();
            while let Some(chunk) = rx.recv().await {
                chunks.push(chunk);
            }
            chunks
        });
        let result = ProcessExecutor::default().execute(spec, cancel, tx).await;
        (result, collector.await.unwrap())
    }

    fn text(chunks: &[OutputChunk], stream: &str) -> String {
        chunks
            .iter()
            .filter(|c| c.stream == stream)
            .map(|c| String::from_utf8_lossy(&c.data).into_owned())
            .collect()
    }

    #[tokio::test]
    async fn captures_stdout_stderr_and_exit_code() {
        let (result, chunks) = run_collect(
            shell("echo out; echo err >&2; exit 3"),
            CancellationToken::new(),
        )
        .await;
        assert_eq!(result.status, CommandTargetStatus::Failed);
        assert_eq!(result.exit_code, 3);
        assert_eq!(result.error_reason, "exit status 3");
        assert_eq!(text(&chunks, "stdout"), "out\n");
        assert_eq!(text(&chunks, "stderr"), "err\n");
    }

    #[tokio::test]
    async fn runs_executables_with_env_and_working_dir() {
        let dir = tempfile::tempdir().unwrap();
        let spec = CommandSpec {
            executable: "/bin/sh".into(),
            args: vec!["-c".into(), "pwd; printf %s \"$GREETING\"".into()],
            working_dir: dir.path().to_string_lossy().into_owned(),
            environment: HashMap::from([("GREETING".to_string(), "hello world".to_string())]),
            ..Default::default()
        };
        let (result, chunks) = run_collect(spec, CancellationToken::new()).await;
        assert_eq!(result.status, CommandTargetStatus::Succeeded);
        let out = text(&chunks, "stdout");
        let canonical = dir.path().canonicalize().unwrap();
        assert!(
            out.starts_with(canonical.to_str().unwrap())
                || out.starts_with(dir.path().to_str().unwrap()),
            "{out}"
        );
        assert!(out.ends_with("hello world"), "{out}");
    }

    #[tokio::test]
    async fn reports_spawn_failures() {
        let spec = CommandSpec {
            executable: "/definitely/not/here".into(),
            ..Default::default()
        };
        let (result, _) = run_collect(spec, CancellationToken::new()).await;
        assert_eq!(result.status, CommandTargetStatus::Failed);
        assert!(
            result.error_reason.starts_with("start command:"),
            "{}",
            result.error_reason
        );
        let (empty, _) = run_collect(shell(""), CancellationToken::new()).await;
        assert_eq!(empty.status, CommandTargetStatus::Failed);
    }

    #[tokio::test]
    async fn times_out_and_kills_the_process_group() {
        let started = Instant::now();
        let mut spec = shell("sleep 30 & sleep 30; echo never");
        spec.timeout_seconds = 1;
        let (result, chunks) = run_collect(spec, CancellationToken::new()).await;
        assert_eq!(result.status, CommandTargetStatus::TimedOut);
        assert!(
            started.elapsed() < Duration::from_secs(5),
            "took {:?}",
            started.elapsed()
        );
        assert!(!text(&chunks, "stdout").contains("never"));
    }

    #[tokio::test]
    async fn cancellation_kills_children_and_returns_quickly() {
        let marker = tempfile::tempdir().unwrap();
        let pidfile = marker.path().join("child.pid");
        let cancel = CancellationToken::new();
        let trigger = cancel.clone();
        tokio::spawn(async move {
            tokio::time::sleep(Duration::from_millis(300)).await;
            trigger.cancel();
        });
        let started = Instant::now();
        let spec = shell(&format!("sleep 60 & echo $! > {}; wait", pidfile.display()));
        let (result, _) = run_collect(spec, cancel).await;
        assert_eq!(result.status, CommandTargetStatus::Cancelled);
        assert!(
            started.elapsed() < Duration::from_secs(5),
            "took {:?}",
            started.elapsed()
        );

        let pid: i32 = std::fs::read_to_string(&pidfile)
            .unwrap()
            .trim()
            .parse()
            .unwrap();
        tokio::time::sleep(Duration::from_millis(100)).await;
        // SAFETY: signal 0 only checks whether the process exists.
        let alive = unsafe { libc::kill(pid, 0) } == 0;
        assert!(!alive, "background child {pid} survived cancellation");
    }
}
