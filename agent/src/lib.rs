//! Remote Controller agent: keeps an outbound mTLS gRPC stream to the control
//! plane, executes dispatched jobs and serves interactive sessions.

pub mod backoff;
pub mod checkpoint;
pub mod config;
pub mod executor;
pub mod identity;
pub mod jobs;
pub mod outbox;
pub mod service;
pub mod session;

/// Generated protobuf and gRPC types for `remotecontroller.v1`.
pub mod pb {
    tonic::include_proto!("remotecontroller.v1");
}

/// A boxed, sendable future, used for trait objects with async methods.
pub type BoxFuture<'a, T> = std::pin::Pin<Box<dyn std::future::Future<Output = T> + Send + 'a>>;
