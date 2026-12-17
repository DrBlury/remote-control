//! Durable record of completed jobs, used to avoid running a job twice when
//! the control plane redelivers it after a reconnect.
//!
//! The file format matches the original Go agent, so an upgraded agent keeps
//! its history: `{"completed": {"<job id>": {"status": 4, "exit_code": 0,
//! "error_reason": "", "completed_at": "<RFC 3339>"}}}`.

use std::collections::HashMap;
use std::io::Write;
use std::path::{Path, PathBuf};
use std::sync::Mutex;

use anyhow::{Context, Result};
use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};

use crate::pb::ReconcileCompletedJob;

/// Bounds the file and the reconcile message sent on every reconnect. The
/// oldest entries go first; the control plane recorded them long ago.
pub const MAX_ENTRIES: usize = 2000;

#[derive(Clone, Debug, PartialEq, Serialize, Deserialize)]
pub struct CompletedJob {
    /// A `CommandTargetStatus` value.
    pub status: i32,
    #[serde(default)]
    pub exit_code: i32,
    #[serde(default)]
    pub error_reason: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub completed_at: Option<DateTime<Utc>>,
}

#[derive(Default, Serialize, Deserialize)]
struct State {
    #[serde(default, deserialize_with = "null_as_default")]
    completed: HashMap<String, CompletedJob>,
}

fn null_as_default<'de, D, T>(deserializer: D) -> std::result::Result<T, D::Error>
where
    D: serde::Deserializer<'de>,
    T: Default + Deserialize<'de>,
{
    Ok(Option::<T>::deserialize(deserializer)?.unwrap_or_default())
}

pub struct CheckpointStore {
    path: PathBuf,
    state: Mutex<State>,
}

impl CheckpointStore {
    pub fn open(path: impl Into<PathBuf>) -> Result<Self> {
        let path = path.into();
        let state = match std::fs::read(&path) {
            Ok(bytes) if bytes.iter().all(u8::is_ascii_whitespace) => State::default(),
            Ok(bytes) => serde_json::from_slice(&bytes).context("unmarshal checkpoint state")?,
            Err(err) if err.kind() == std::io::ErrorKind::NotFound => State::default(),
            Err(err) => return Err(err).context("read checkpoint file"),
        };
        Ok(Self {
            path,
            state: Mutex::new(state),
        })
    }

    pub fn get(&self, job_id: &str) -> Option<CompletedJob> {
        self.lock().completed.get(job_id).cloned()
    }

    /// Records a terminal result and persists it before returning.
    pub fn mark(&self, job_id: &str, mut job: CompletedJob) -> Result<()> {
        let mut state = self.lock();
        if job.completed_at.is_none() {
            job.completed_at = Some(Utc::now());
        }
        state.completed.insert(job_id.to_string(), job);
        prune(&mut state.completed, MAX_ENTRIES);
        save(&self.path, &state)
    }

    pub fn completed_jobs(&self) -> Vec<ReconcileCompletedJob> {
        self.lock()
            .completed
            .iter()
            .map(|(id, job)| ReconcileCompletedJob {
                job_id: id.clone(),
                status: job.status,
                exit_code: job.exit_code,
                error_reason: job.error_reason.clone(),
            })
            .collect()
    }

    pub fn len(&self) -> usize {
        self.lock().completed.len()
    }

    pub fn is_empty(&self) -> bool {
        self.len() == 0
    }

    fn lock(&self) -> std::sync::MutexGuard<'_, State> {
        // A panic while holding the lock cannot leave the map inconsistent.
        self.state
            .lock()
            .unwrap_or_else(|poisoned| poisoned.into_inner())
    }
}

fn prune(completed: &mut HashMap<String, CompletedJob>, limit: usize) {
    let excess = completed.len().saturating_sub(limit);
    if excess == 0 {
        return;
    }
    let mut entries: Vec<(Option<DateTime<Utc>>, String)> = completed
        .iter()
        .map(|(id, job)| (job.completed_at, id.clone()))
        .collect();
    entries.sort();
    for (_, id) in entries.into_iter().take(excess) {
        completed.remove(&id);
    }
}

/// Writes atomically (temp file + rename) so a crash cannot corrupt the file.
fn save(path: &Path, state: &State) -> Result<()> {
    if let Some(dir) = path.parent().filter(|d| !d.as_os_str().is_empty()) {
        std::fs::create_dir_all(dir).context("create checkpoint directory")?;
    }
    let payload = serde_json::to_vec_pretty(state).context("marshal checkpoint state")?;
    let tmp = path.with_extension("json.tmp");
    {
        let mut options = std::fs::OpenOptions::new();
        options.write(true).create(true).truncate(true);
        #[cfg(unix)]
        {
            use std::os::unix::fs::OpenOptionsExt;
            options.mode(0o600);
        }
        let mut file = options.open(&tmp).context("write checkpoint file")?;
        file.write_all(&payload).context("write checkpoint file")?;
        file.sync_all().context("sync checkpoint file")?;
    }
    std::fs::rename(&tmp, path).context("replace checkpoint file")?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;
    use chrono::TimeZone;

    #[test]
    fn reads_go_agent_format() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("checkpoint.json");
        std::fs::write(
            &path,
            r#"{
  "completed": {
    "t-1": {"status": 4, "exit_code": 0, "error_reason": "", "completed_at": "2026-12-17T11:22:33.123456789Z"},
    "t-2": {"status": 5, "exit_code": 3, "error_reason": "exit status 3", "completed_at": "0001-01-01T00:00:00Z"}
  }
}"#,
        )
        .unwrap();
        let store = CheckpointStore::open(&path).unwrap();
        assert_eq!(store.len(), 2);
        let job = store.get("t-2").unwrap();
        assert_eq!(
            (job.status, job.exit_code, job.error_reason.as_str()),
            (5, 3, "exit status 3")
        );

        let null_map = dir.path().join("null.json");
        std::fs::write(&null_map, r#"{"completed": null}"#).unwrap();
        assert!(CheckpointStore::open(&null_map).unwrap().is_empty());
        assert!(
            CheckpointStore::open(dir.path().join("missing.json"))
                .unwrap()
                .is_empty()
        );
    }

    #[test]
    fn persists_and_reloads() {
        let dir = tempfile::tempdir().unwrap();
        let path = dir.path().join("nested").join("checkpoint.json");
        let store = CheckpointStore::open(&path).unwrap();
        store
            .mark(
                "job-1",
                CompletedJob {
                    status: 4,
                    exit_code: 0,
                    error_reason: String::new(),
                    completed_at: None,
                },
            )
            .unwrap();
        let reloaded = CheckpointStore::open(&path).unwrap();
        let job = reloaded.get("job-1").unwrap();
        assert_eq!(job.status, 4);
        assert!(job.completed_at.is_some());
        assert!(!path.with_extension("json.tmp").exists());
        #[cfg(unix)]
        {
            use std::os::unix::fs::PermissionsExt;
            assert_eq!(
                std::fs::metadata(&path).unwrap().permissions().mode() & 0o777,
                0o600
            );
        }
    }

    #[test]
    fn prunes_oldest_entries() {
        let mut completed = HashMap::new();
        for i in 0..5 {
            completed.insert(
                format!("job-{i}"),
                CompletedJob {
                    status: 4,
                    exit_code: 0,
                    error_reason: String::new(),
                    completed_at: Some(Utc.timestamp_opt(1_000 + i, 0).unwrap()),
                },
            );
        }
        prune(&mut completed, 3);
        let mut left: Vec<_> = completed.keys().cloned().collect();
        left.sort();
        assert_eq!(left, vec!["job-2", "job-3", "job-4"]);
    }
}
