# Architecture

## Components

1. Agent (`/agent`)
- Outbound mTLS gRPC stream to control plane.
- Receives run/cancel messages.
- Executes commands with bounded output chunking.
- Persists completed jobs in local checkpoint file for dedup.

2. Control Plane (`/control-plane`)
- Hosts `AgentChannel` (agent stream) and `ControlAPI` (operator APIs).
- Persists durable state in PostgreSQL.
- Dispatches queued targets to online agents.
- Maintains presence/session tracking and audit logs.

3. Console (`/console`)
- Wails backend + Svelte 5 frontend scaffold.
- Intended to invoke `ControlAPI` and render live output.

4. Builder (`/builder`)
- Profile-driven build tool for generating customized agent and remote-host binaries.
- Renders deployment artifacts (`.env`, systemd units, install scripts, compose override).

## Core flow

1. Agent connects and sends `AgentHello`.
2. Control plane validates peer cert fingerprint and marks agent online.
3. Operator creates command with idempotency key.
4. Control plane creates `command_targets` and dispatches to online streams.
5. Agent acks, executes, streams output chunks (`seq` ordered), then terminal status.
6. Control plane persists output/status and recomputes command aggregate status.

## Reliability primitives

1. Client reconnect policy: exponential backoff (base/max) + jitter.
2. Server dedup: unique `(created_by, idempotency_key)`.
3. Target CAS transitions: final status can only be written once.
4. Agent checkpoint: completed jobs replay as deduplicated status on redelivery.
5. Reconcile protocol: reconnect sends completed job snapshots + in-flight IDs so control plane can reconcile state and resume dispatch safely.

## Operational endpoints

The control plane exposes HTTP operational endpoints alongside gRPC:

1. `/healthz` for liveness.
2. `/readyz` for DB-backed readiness.
3. `/metrics` for Prometheus scraping.

## Security model

1. mTLS required for agent stream (client cert required for `ControlStream`).
2. Operator API uses bearer token (dev mode) and RBAC role checks.
3. Auditable write operations (`command.create`, `command.cancel`) recorded in `audit_events`.
