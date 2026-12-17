//! Sends envelopes on whichever control stream is currently connected.
//!
//! Jobs outlive individual streams, so they never hold a stream themselves.
//! While disconnected, sends fail; terminal job results are then replayed from
//! the checkpoint in the next reconcile, so nothing is lost.

use tokio::sync::{Mutex, MutexGuard, mpsc};

use crate::pb::AgentEnvelope;

#[derive(Debug, Clone, Copy, PartialEq, Eq, thiserror::Error)]
#[error("agent is not connected to the control plane")]
pub struct NotConnected;

#[derive(Default)]
pub struct Outbox {
    current: Mutex<Option<mpsc::Sender<AgentEnvelope>>>,
}

impl Outbox {
    pub fn new() -> Self {
        Self::default()
    }

    pub async fn send(&self, envelope: AgentEnvelope) -> Result<(), NotConnected> {
        // Clone the sender under the lock, then send without holding it.
        let sender = self.current.lock().await.clone();
        match sender {
            Some(sender) => sender.send(envelope).await.map_err(|_| NotConnected),
            None => Err(NotConnected),
        }
    }

    /// Locks the outbox so a caller can enqueue messages on a new stream and
    /// publish it atomically with respect to concurrent [`Outbox::send`]s.
    pub async fn lock(&self) -> OutboxGuard<'_> {
        OutboxGuard(self.current.lock().await)
    }

    /// Detaches `sender` if it is still the current stream.
    pub async fn detach(&self, sender: &mpsc::Sender<AgentEnvelope>) {
        let mut current = self.current.lock().await;
        if current.as_ref().is_some_and(|c| c.same_channel(sender)) {
            *current = None;
        }
    }

    pub async fn is_connected(&self) -> bool {
        self.current.lock().await.is_some()
    }
}

pub struct OutboxGuard<'a>(MutexGuard<'a, Option<mpsc::Sender<AgentEnvelope>>>);

impl OutboxGuard<'_> {
    pub fn attach(&mut self, sender: mpsc::Sender<AgentEnvelope>) {
        *self.0 = Some(sender);
    }
}
