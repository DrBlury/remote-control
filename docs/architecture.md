# Architecture

## Components

1. Agent (`/agent`)
- Rust daemon (tokio + tonic), one static binary per platform.
- Outbound mTLS gRPC stream to control plane.
- Receives run/cancel messages.
- Executes commands with bounded output chunking.
- Persists completed jobs in local checkpoint file for dedup.
- Serves interactive sessions over a second, per-session stream (`SessionStream`): a PTY terminal,
  file operations and transfers, and remote desktop (built-in screen capture, tile diffing, parallel
  JPEG encoding and input injection). It advertises what it supports in `AgentIdentity.capabilities`.

2. Control Plane (`/control-plane`)
- Hosts `AgentChannel` (agent stream) and `ControlAPI` (operator gRPC API) on the gRPC listener.
- Hosts the REST + SSE API (`internal/webapi`) and the embedded web client (`internal/webui`) on the HTTP listener.
- Persists durable state in PostgreSQL.
- Dispatches queued targets to online agents.
- Maintains presence/session tracking and audit logs.
- Publishes agent, command and output changes on an in-process event broker (`internal/events`) that feeds the SSE streams.
- Brokers interactive sessions (`internal/sessions`): it authorizes the operator, asks the agent to open a
  `SessionStream`, and relays bytes between that stream and the browser's WebSocket or HTTP transfer.

3. Web client (`/web`)
- Svelte 5 + TypeScript single-page app built with Vite into `control-plane/internal/webui/dist` and embedded with `go:embed`.
- Pages: overview, agents and agent detail, commands and command detail (live output terminal, cancel, run again), run command, audit log.
- Agent detail has interactive tabs: remote desktop (canvas viewer), terminal (xterm.js) and a file browser
  (multi and area select, keyboard shortcuts, clipboard, drag-and-drop upload and move, zip downloads).
- Talks only to `/api/v1` on its own origin; live updates arrive over SSE and trigger targeted reloads;
  interactive sessions use a WebSocket on the same origin.

4. Builder (`/builder`)
- Profile-driven build tool for generating customized agent and remote-host binaries.
- Renders deployment artifacts (`.env`, systemd units, install scripts, compose override).

## Core flow

1. Agent connects and sends `AgentHello`.
2. Control plane validates peer cert fingerprint and marks agent online.
3. Operator creates command with idempotency key.
4. Control plane creates `command_targets` and dispatches to online streams.
5. Agent acks, executes, streams output chunks (`seq` ordered), then terminal status.
6. Control plane persists output/status, recomputes command aggregate status and publishes events.
7. The web client receives `command` events and output chunks over SSE and updates without polling.

```mermaid
sequenceDiagram
    participant B as Browser
    participant H as HTTP API
    participant G as gRPC server
    participant D as Postgres
    participant A as Agent
    B->>H: POST /api/v1/commands
    H->>G: CreateCommand (same auth, RBAC, audit)
    G->>D: insert command + targets
    G->>A: RunJob (online agents)
    A-->>G: JobAck, JobOutput*, JobStatus
    G->>D: persist output + status
    G-->>H: events (broker)
    H-->>B: SSE command / chunks / end
```

## Interactive sessions

Commands are durable and replayable. Interactive sessions are the opposite: live, one operator, gone when
either side disconnects. They therefore run on their own gRPC stream per session, so a busy desktop never
delays command dispatch on the control stream. See [interactive.md](interactive.md) for the wiring, the
desktop wire format and the platform matrix.

## Reliability primitives

1. Client reconnect policy: exponential backoff (base/max) + jitter.
2. Server dedup: unique `(created_by, idempotency_key)`.
3. Target CAS transitions: final status can only be written once.
4. Agent checkpoint: completed jobs replay as deduplicated status on redelivery.
5. Reconcile protocol: reconnect sends completed job snapshots + in-flight IDs so control plane can reconcile state and resume dispatch safely.
6. Dispatch only to connected agents; a failed send returns the target to `pending` for the next connection.
7. The agent records completion in its checkpoint before reporting the terminal status, and only ever sends on its current stream.
8. Event delivery is best effort: slow SSE subscribers are told to `resync` instead of blocking the dispatcher.

## Operational endpoints

The control plane exposes HTTP operational endpoints alongside gRPC (on the same listener as the web client):

1. `/healthz` for liveness.
2. `/readyz` for DB-backed readiness.
3. `/metrics` for Prometheus scraping.

## Security model

1. mTLS required for agent stream (client cert required for `ControlStream`); an agent id is bound to its certificate fingerprint on first connect.
2. Operator APIs (gRPC and HTTP) use bearer tokens (OIDC, static tokens file or dev token) and RBAC role checks.
3. Auditable operations (`command.create`, `command.cancel`, `agent.reset_identity`, `audit.list`, `session.open`/`session.close`,
   `file.*` changes and downloads) recorded in `audit_events`.
4. Interactive sessions need the `operator` role, are opened with single-use tickets, and agents refuse
   features disabled locally (`AGENT_DISABLED_FEATURES`) or compiled out.
5. The web client is served with a strict Content-Security-Policy (`default-src 'self'`), `X-Frame-Options: DENY` and `no-store` API responses.
