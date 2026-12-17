//! Accepts, deduplicates, runs and cancels dispatched jobs.

use std::collections::{HashMap, HashSet};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use tokio::sync::{Semaphore, mpsc};
use tokio_util::sync::CancellationToken;
use tokio_util::task::TaskTracker;

use crate::checkpoint::{CheckpointStore, CompletedJob};
use crate::executor::{CommandExecutor, OutputChunk};
use crate::outbox::Outbox;
use crate::pb::{
    AgentEnvelope, CommandTargetStatus, JobAck, JobOutput, JobStatus, RunJob,
    agent_envelope::Payload,
};

pub struct JobController {
    executor: Arc<dyn CommandExecutor>,
    checkpoint: Arc<CheckpointStore>,
    outbox: Arc<Outbox>,
    slots: Arc<Semaphore>,
    running: Mutex<HashMap<String, CancellationToken>>,
    /// Parent of every job's cancellation token; cancelled on shutdown.
    root: CancellationToken,
    tasks: TaskTracker,
}

impl JobController {
    pub fn new(
        executor: Arc<dyn CommandExecutor>,
        checkpoint: Arc<CheckpointStore>,
        outbox: Arc<Outbox>,
        max_concurrent: usize,
    ) -> Arc<Self> {
        Arc::new(Self {
            executor,
            checkpoint,
            outbox,
            slots: Arc::new(Semaphore::new(max_concurrent.max(1))),
            running: Mutex::new(HashMap::new()),
            root: CancellationToken::new(),
            tasks: TaskTracker::new(),
        })
    }

    pub async fn handle_run_job(self: &Arc<Self>, run: RunJob) {
        let job_id = if run.job_id.is_empty() {
            run.command_target_id.clone()
        } else {
            run.job_id.clone()
        };
        if job_id.is_empty() {
            return;
        }
        let target_id = run.command_target_id.clone();

        if let Some(done) = self.checkpoint.get(&job_id) {
            self.send_ack(&job_id, &target_id, true, "deduplicated by checkpoint")
                .await;
            let _ = self
                .outbox
                .send(envelope(Payload::JobStatus(JobStatus {
                    job_id: job_id.clone(),
                    command_target_id: target_id,
                    status: done.status,
                    exit_code: done.exit_code,
                    error_reason: done.error_reason,
                    deduplicated: true,
                })))
                .await;
            return;
        }

        if self.lock_running().contains_key(&job_id) {
            self.send_ack(&job_id, &target_id, true, "already running")
                .await;
            return;
        }

        let Ok(permit) = self.slots.clone().try_acquire_owned() else {
            self.send_ack(&job_id, &target_id, false, "agent busy")
                .await;
            return;
        };

        let cancel = self.root.child_token();
        self.lock_running().insert(job_id.clone(), cancel.clone());
        self.send_ack(&job_id, &target_id, true, "").await;

        let this = Arc::clone(self);
        let spec = run.spec.unwrap_or_default();
        self.tasks.spawn(async move {
            let _permit = permit;
            this.run_job(job_id, target_id, spec, cancel).await;
        });
    }

    async fn run_job(
        &self,
        job_id: String,
        target_id: String,
        spec: crate::pb::CommandSpec,
        cancel: CancellationToken,
    ) {
        let (output_tx, mut output_rx) = mpsc::channel::<OutputChunk>(64);
        let outbox = Arc::clone(&self.outbox);
        let (forward_job, forward_target) = (job_id.clone(), target_id.clone());
        let forwarder = tokio::spawn(async move {
            let mut seq = 0u64;
            while let Some(chunk) = output_rx.recv().await {
                seq += 1;
                let sent = outbox
                    .send(envelope(Payload::JobOutput(JobOutput {
                        job_id: forward_job.clone(),
                        command_target_id: forward_target.clone(),
                        seq,
                        stream: chunk.stream.to_string(),
                        payload: chunk.data,
                    })))
                    .await;
                if let Err(err) = sent {
                    tracing::warn!(job_id = %forward_job, error = %err, "failed to send job output");
                }
            }
        });

        let result = self.executor.execute(spec, cancel, output_tx).await;
        let _ = forwarder.await;

        // Checkpoint before reporting: if the report cannot be delivered (for
        // example while reconnecting) the next reconcile replays it.
        if is_terminal(result.status) {
            let done = CompletedJob {
                status: result.status as i32,
                exit_code: result.exit_code,
                error_reason: result.error_reason.clone(),
                completed_at: None,
            };
            if let Err(err) = self.checkpoint.mark(&job_id, done) {
                tracing::error!(job_id = %job_id, error = %err, "failed to persist checkpoint");
            }
        }

        let sent = self
            .outbox
            .send(envelope(Payload::JobStatus(JobStatus {
                job_id: job_id.clone(),
                command_target_id: target_id,
                status: result.status as i32,
                exit_code: result.exit_code,
                error_reason: result.error_reason,
                deduplicated: false,
            })))
            .await;
        if let Err(err) = sent {
            tracing::warn!(job_id = %job_id, error = %err, "failed to send job status; it will be reconciled on reconnect");
        }
        self.lock_running().remove(&job_id);
    }

    pub fn cancel(&self, job_id: &str) {
        if let Some(token) = self.lock_running().get(job_id) {
            token.cancel();
        }
    }

    /// Cancels local jobs the control plane no longer considers active.
    pub fn reconcile_running(&self, known: &[String]) -> Vec<String> {
        let known: HashSet<&str> = known
            .iter()
            .map(String::as_str)
            .filter(|id| !id.is_empty())
            .collect();
        let running = self.lock_running();
        let mut cancelled = Vec::new();
        for (job_id, token) in running.iter() {
            if !known.contains(job_id.as_str()) {
                token.cancel();
                cancelled.push(job_id.clone());
            }
        }
        cancelled
    }

    pub fn inflight_ids(&self) -> Vec<String> {
        self.lock_running().keys().cloned().collect()
    }

    pub fn checkpoint(&self) -> &CheckpointStore {
        &self.checkpoint
    }

    /// Cancels every job and waits up to `grace` for them to record results.
    pub async fn shutdown(&self, grace: Duration) {
        self.root.cancel();
        self.tasks.close();
        if tokio::time::timeout(grace, self.tasks.wait())
            .await
            .is_err()
        {
            tracing::warn!("jobs did not finish before shutdown");
        }
    }

    async fn send_ack(&self, job_id: &str, target_id: &str, accepted: bool, reason: &str) {
        let _ = self
            .outbox
            .send(envelope(Payload::JobAck(JobAck {
                job_id: job_id.to_string(),
                command_target_id: target_id.to_string(),
                accepted,
                reason: reason.to_string(),
            })))
            .await;
    }

    fn lock_running(&self) -> std::sync::MutexGuard<'_, HashMap<String, CancellationToken>> {
        self.running
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }
}

pub fn envelope(payload: Payload) -> AgentEnvelope {
    AgentEnvelope {
        payload: Some(payload),
    }
}

pub fn is_terminal(status: CommandTargetStatus) -> bool {
    matches!(
        status,
        CommandTargetStatus::Succeeded
            | CommandTargetStatus::Failed
            | CommandTargetStatus::TimedOut
            | CommandTargetStatus::Cancelled
    )
}

#[cfg(test)]
mod tests {
    use super::*;
    use crate::BoxFuture;
    use crate::executor::ExecResult;
    use crate::pb::CommandSpec;
    use std::sync::atomic::{AtomicUsize, Ordering};

    /// Counts executions; each run waits for `delay` or cancellation.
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
                        data: b"hi\n".to_vec(),
                    })
                    .await;
                tokio::select! {
                    _ = tokio::time::sleep(delay) => ExecResult { status: CommandTargetStatus::Succeeded, exit_code: 0, error_reason: String::new() },
                    _ = cancel.cancelled() => ExecResult { status: CommandTargetStatus::Cancelled, exit_code: -1, error_reason: "command cancelled".into() },
                }
            })
        }
    }

    struct Harness {
        jobs: Arc<JobController>,
        exec: Arc<CountingExecutor>,
        sent: mpsc::Receiver<AgentEnvelope>,
        _dir: tempfile::TempDir,
    }

    async fn harness(delay: Duration, slots: usize) -> Harness {
        let dir = tempfile::tempdir().unwrap();
        let checkpoint = Arc::new(CheckpointStore::open(dir.path().join("cp.json")).unwrap());
        let outbox = Arc::new(Outbox::new());
        let (tx, rx) = mpsc::channel(256);
        outbox.lock().await.attach(tx);
        let exec = Arc::new(CountingExecutor {
            runs: AtomicUsize::new(0),
            delay,
        });
        let jobs = JobController::new(exec.clone(), checkpoint, outbox, slots);
        Harness {
            jobs,
            exec,
            sent: rx,
            _dir: dir,
        }
    }

    fn run_job(id: &str) -> RunJob {
        RunJob {
            job_id: id.into(),
            command_target_id: id.into(),
            spec: Some(CommandSpec::default()),
            issued_at: None,
        }
    }

    async fn next(rx: &mut mpsc::Receiver<AgentEnvelope>) -> Payload {
        tokio::time::timeout(Duration::from_secs(5), rx.recv())
            .await
            .expect("timed out")
            .unwrap()
            .payload
            .unwrap()
    }

    async fn next_status(rx: &mut mpsc::Receiver<AgentEnvelope>) -> JobStatus {
        loop {
            if let Payload::JobStatus(status) = next(rx).await {
                return status;
            }
        }
    }

    #[tokio::test]
    async fn redelivery_does_not_execute_twice() {
        let mut h = harness(Duration::from_millis(10), 4).await;
        h.jobs.handle_run_job(run_job("t1")).await;
        let first = next_status(&mut h.sent).await;
        assert_eq!(first.status, CommandTargetStatus::Succeeded as i32);
        assert!(!first.deduplicated);

        h.jobs.handle_run_job(run_job("t1")).await;
        match next(&mut h.sent).await {
            Payload::JobAck(ack) => assert_eq!(ack.reason, "deduplicated by checkpoint"),
            other => panic!("unexpected {other:?}"),
        }
        let replay = next_status(&mut h.sent).await;
        assert!(replay.deduplicated);
        assert_eq!(replay.status, CommandTargetStatus::Succeeded as i32);
        assert_eq!(h.exec.runs.load(Ordering::SeqCst), 1);
    }

    #[tokio::test]
    async fn output_is_sequenced_before_status() {
        let mut h = harness(Duration::from_millis(10), 4).await;
        h.jobs.handle_run_job(run_job("t1")).await;
        assert!(matches!(next(&mut h.sent).await, Payload::JobAck(a) if a.accepted));
        match next(&mut h.sent).await {
            Payload::JobOutput(out) => {
                assert_eq!(out.seq, 1);
                assert_eq!(out.stream, "stdout");
            }
            other => panic!("expected output, got {other:?}"),
        }
        assert!(matches!(next(&mut h.sent).await, Payload::JobStatus(_)));
    }

    #[tokio::test]
    async fn duplicate_while_running_does_not_start_second_execution() {
        let mut h = harness(Duration::from_secs(30), 4).await;
        h.jobs.handle_run_job(run_job("t1")).await;
        h.jobs.handle_run_job(run_job("t1")).await;
        let mut reasons = Vec::new();
        for _ in 0..3 {
            if let Payload::JobAck(ack) = next(&mut h.sent).await {
                reasons.push(ack.reason);
            }
        }
        assert!(
            reasons.contains(&"already running".to_string()),
            "{reasons:?}"
        );
        assert_eq!(h.exec.runs.load(Ordering::SeqCst), 1);
        h.jobs.shutdown(Duration::from_secs(5)).await;
    }

    #[tokio::test]
    async fn rejects_jobs_when_all_slots_are_busy() {
        let mut h = harness(Duration::from_secs(30), 1).await;
        h.jobs.handle_run_job(run_job("t1")).await;
        h.jobs.handle_run_job(run_job("t2")).await;
        let mut rejected = None;
        for _ in 0..3 {
            if let Payload::JobAck(ack) = next(&mut h.sent).await
                && !ack.accepted
            {
                rejected = Some(ack);
                break;
            }
        }
        let rejected = rejected.expect("second job should be rejected");
        assert_eq!(
            (rejected.job_id.as_str(), rejected.reason.as_str()),
            ("t2", "agent busy")
        );
        h.jobs.shutdown(Duration::from_secs(5)).await;
    }

    #[tokio::test]
    async fn reconcile_cancels_unknown_jobs() {
        let mut h = harness(Duration::from_secs(30), 4).await;
        h.jobs.handle_run_job(run_job("keep")).await;
        h.jobs.handle_run_job(run_job("drop")).await;
        let cancelled = h.jobs.reconcile_running(&["keep".to_string()]);
        assert_eq!(cancelled, vec!["drop".to_string()]);
        let status = next_status(&mut h.sent).await;
        assert_eq!(
            (status.job_id.as_str(), status.status),
            ("drop", CommandTargetStatus::Cancelled as i32)
        );
        assert_eq!(h.jobs.inflight_ids(), vec!["keep".to_string()]);
        h.jobs.shutdown(Duration::from_secs(5)).await;
    }

    #[tokio::test]
    async fn cancel_stops_a_running_job() {
        let mut h = harness(Duration::from_secs(30), 4).await;
        h.jobs.handle_run_job(run_job("t1")).await;
        h.jobs.cancel("t1");
        let status = next_status(&mut h.sent).await;
        assert_eq!(status.status, CommandTargetStatus::Cancelled as i32);
        assert!(
            h.jobs.checkpoint().get("t1").is_some(),
            "cancellation is terminal and checkpointed"
        );
    }
}
