# Remote Controller - Detailed Implementation Plan

## 1. Objectives

Build a production-ready remote command execution platform with these properties:

1. A lightweight Go agent runs as a background service on managed hosts.
2. Managed hosts may sit behind NAT/VPN/firewalls; all connectivity is outbound from agents.
3. A remotely hosted Go control plane accepts agent connections and orchestrates command execution.
4. A local Wails desktop console (React + shadcn/ui) is used by operators and can be closed/reopened without disrupting agents.
5. Agent reconnection is automatic if network/control plane is interrupted.
6. Commands are auditable, durable, and safe to retry without accidental duplicate execution.

## 2. Scope and Non-Goals

### In scope (MVP)

1. Fleet registration and presence tracking.
2. Secure bidirectional agent/control communication over gRPC.
3. Remote command dispatch and output collection (stdout/stderr, exit code).
4. Multi-tenant-safe foundations (org/team model can be single-tenant in MVP but schema-ready).
5. Audit logging and RBAC for operators.
6. Linux/macOS/Windows agent service support.

### Out of scope (MVP)

1. Full terminal emulation and interactive shell multiplexing.
2. File transfer/sync.
3. Remote desktop/VNC.
4. Peer-to-peer connectivity between agents.
5. Complex workflow automation engine.

## 3. High-Level Architecture

## 3.1 Components

1. `agent` (Go daemon)
- Runs on managed hosts.
- Maintains long-lived outbound gRPC stream to control plane.
- Sends heartbeat/host metadata.
- Receives command jobs, executes locally, streams status/output.

2. `control-plane` (Go service, always on)
- Publicly reachable endpoint (`443`) with TLS/mTLS.
- Maintains connected-agent sessions.
- Persists commands/results/audit in PostgreSQL.
- Exposes operator APIs consumed by Wails UI.

3. `console` (Wails desktop app)
- Local UI for operators.
- Authenticates with control plane.
- Submits commands and views status/output/history.
- No requirement to stay online for agents to function.

4. `postgres` (durable state)
- Source of truth for agents, commands, outputs, audit records, RBAC.

5. Optional `nats-jetstream` (phase 2+)
- Durable event bus for large fleets and backpressure isolation.

## 3.2 Connection Model

1. Agent dials control plane using outbound TLS connection.
2. Agent opens `ControlStream` bidi gRPC stream.
3. Control plane pushes command assignments through the stream.
4. Agent sends acknowledgments, output chunks, and final result events back through stream.
5. If stream drops, agent reconnects with exponential backoff + jitter and resumes.

This model avoids inbound connectivity requirements for clients behind NAT/VPN.

## 3.3 Control Plane + Wails Split

1. Control plane is deployed remotely on stable infra.
2. Wails app is local-only operator UX.
3. Wails communicates with control plane over secure API (gRPC-gateway REST or gRPC-web layer, plus auth token).
4. Wails can be stopped without affecting command queue durability or agent connectivity.

## 4. Repository Layout (from empty directory)

```text
.
├── Makefile
├── README.md
├── go.work
├── buf.yaml
├── buf.gen.yaml
├── proto/
│   └── remotecontroller/v1/
│       ├── agent.proto
│       ├── control.proto
│       └── common.proto
├── agent/
│   ├── cmd/agent/main.go
│   ├── internal/{config,grpcclient,executor,service,reconnect,identity}/
│   ├── packaging/{systemd,launchd,windows}/
│   └── go.mod
├── control-plane/
│   ├── cmd/control-plane/main.go
│   ├── internal/{api,grpcserver,dispatch,store,auth,rbac,audit,presence}/
│   ├── migrations/
│   ├── openapi/
│   └── go.mod
├── console/
│   ├── frontend/ (React + shadcn/ui)
│   ├── app.go (Wails bindings)
│   ├── wails.json
│   └── go.mod
├── deploy/
│   ├── docker-compose.yml
│   ├── dev-certs/
│   ├── k8s/ (optional)
│   └── terraform/ (optional)
├── scripts/
│   ├── dev-up.sh
│   ├── dev-down.sh
│   ├── gen-proto.sh
│   └── seed-dev.sh
└── docs/
    ├── architecture.md
    ├── threat-model.md
    ├── runbook.md
    └── api.md
```

## 5. Technology Choices

## 5.1 Required Stack

1. Language: Go 1.23+.
2. Transport: gRPC (bidi streaming for agent channel).
3. Serialization: Protobuf (`buf` for lint/breaking checks).
4. Database: PostgreSQL 16+.
5. Desktop UI: Wails + React + TypeScript + shadcn/ui.
6. Authentication:
- Agent <-> control plane: mTLS (per-agent client cert).
- Operator <-> control plane: OIDC (JWT) or local admin token in MVP.

## 5.2 Recommended Additions

1. `connectrpc` or `grpc-gateway` for browser-friendly API to console.
2. `sqlc` for typed SQL access.
3. `golang-migrate` for schema migration.
4. `zap` or `slog` for structured logging.
5. OpenTelemetry SDK + Prometheus exporter.
6. `age`/KMS-backed secret encryption for stored sensitive values.

## 6. Protobuf Contract Design

Define core services in `proto/remotecontroller/v1`.

## 6.1 Agent Channel Service

```proto
service AgentChannel {
  rpc ControlStream(stream AgentEnvelope) returns (stream ServerEnvelope);
}
```

`AgentEnvelope` (agent -> server):
1. `hello` (agent id, cert fingerprint, host info, version, capabilities)
2. `heartbeat` (timestamp, load, health)
3. `job_ack` (job id, accepted/rejected reason)
4. `job_output` (job id, seq, stream, bytes chunk)
5. `job_status` (job id, running/succeeded/failed/timed_out, exit code)

`ServerEnvelope` (server -> agent):
1. `hello_ack` (session id, server time, policy version)
2. `run_job` (job id, command, args, env policy, timeout, working dir)
3. `cancel_job` (job id, reason)
4. `policy_update` (optional future)

## 6.2 Operator API Service

```proto
service ControlAPI {
  rpc ListAgents(ListAgentsRequest) returns (ListAgentsResponse);
  rpc GetAgent(GetAgentRequest) returns (GetAgentResponse);
  rpc CreateCommand(CreateCommandRequest) returns (CreateCommandResponse);
  rpc GetCommand(GetCommandRequest) returns (GetCommandResponse);
  rpc StreamCommandOutput(StreamCommandOutputRequest) returns (stream CommandOutputChunk);
  rpc ListCommands(ListCommandsRequest) returns (ListCommandsResponse);
}
```

## 6.3 Idempotency and Ordering

1. `CreateCommand` requires `idempotency_key`.
2. Per-command output chunks include monotonic sequence numbers.
3. Agent persists local in-flight command record (tiny local bolt/sqlite file) to avoid duplicate rerun after reconnect race.
4. Server treats `(agent_id, job_id)` status transitions as compare-and-set operations.

## 7. Data Model (PostgreSQL)

### Core tables

1. `agents`
- `id` (uuid, pk)
- `fingerprint` (text unique)
- `hostname`, `os`, `arch`, `version`
- `status` (online/offline/stale)
- `last_seen_at`, `last_ip`, `labels` (jsonb)

2. `agent_sessions`
- `id` (uuid, pk)
- `agent_id` (fk agents)
- `connected_at`, `disconnected_at`
- `disconnect_reason`

3. `commands`
- `id` (uuid, pk)
- `idempotency_key` (text unique per operator scope)
- `created_by` (operator id)
- `target_selector` (jsonb)
- `command`, `args` (jsonb), `timeout_sec`, `working_dir`
- `status` (pending/running/succeeded/failed/timed_out/cancelled)
- `created_at`, `updated_at`

4. `command_targets`
- `id` (uuid, pk)
- `command_id` (fk commands)
- `agent_id` (fk agents)
- `status`
- `scheduled_at`, `started_at`, `finished_at`
- `exit_code`, `error_reason`

5. `command_output_chunks`
- `id` (bigserial, pk)
- `command_target_id` (fk command_targets)
- `seq` (bigint)
- `stream` (`stdout`/`stderr`)
- `payload` (bytea or text compressed)
- unique `(command_target_id, seq, stream)`

6. `audit_events`
- `id` (bigserial, pk)
- `actor_type` (operator/system/agent)
- `actor_id`
- `event_type`
- `subject_type`, `subject_id`
- `metadata` (jsonb)
- `created_at`

7. `operators`, `roles`, `role_bindings` (RBAC)

### Indexing

1. `agents(status, last_seen_at desc)`
2. `commands(created_at desc, status)`
3. `command_targets(agent_id, created_at desc)`
4. `command_output_chunks(command_target_id, seq)`
5. GIN index on jsonb selector/labels if label targeting is required.

## 8. Security Model

## 8.1 Agent Identity

1. Bootstrap flow:
- Provision per-agent certificate signed by your CA.
- Agent stores client cert/key securely (OS keychain or file with strict perms).
2. mTLS required at control plane ingress.
3. Agent identity bound to cert fingerprint and enrolled agent record.

## 8.2 Operator Identity

1. Preferred: OIDC provider (Auth0/Okta/Keycloak/GitHub OIDC).
2. MVP fallback: static admin token for local testing only.
3. Every write operation audited with operator identity.

## 8.3 Authorization

Roles:
1. `viewer` (read-only)
2. `operator` (create/inspect commands)
3. `admin` (manage agents/policies/users)

Policy checks:
1. Command execution permissions by agent label/group.
2. Optional allow/deny command regex policy.

## 8.4 Transport and Secret Handling

1. TLS 1.3 minimum.
2. Disable weak cipher suites.
3. Encrypt sensitive DB fields at rest (if storing secrets).
4. Rotate certs and tokens with overlap period.

## 9. Agent Execution Engine

## 9.1 Process Execution Rules

1. Use `exec.CommandContext` with timeout context.
2. Capture stdout/stderr as streaming pipes.
3. Chunk output into bounded message sizes (for example 16KB).
4. Emit running status before first output chunk.
5. Emit final status exactly once.

## 9.2 Concurrency

1. Default one command at a time per agent (MVP safety).
2. Optional configurable parallelism later.
3. Reject job if agent busy and policy is single-slot.

## 9.3 Reconnect Behavior

1. Backoff schedule: 1s, 2s, 4s, 8s ... capped at 60s.
2. Add random jitter (20-30%).
3. On reconnect, send local in-flight state summary.
4. Server reconciles and prevents duplicate execution.

## 10. Control Plane Dispatch Semantics

1. Command created as `pending`.
2. Target resolver maps selectors -> concrete agent ids.
3. For each target, create `command_target` row.
4. Dispatcher sends `run_job` only to online session.
5. If offline, keep queued until online or TTL expires.
6. Status transitions guarded with transactional checks.

State machine per target:
1. `pending`
2. `assigned`
3. `running`
4. `succeeded | failed | timed_out | cancelled`

## 11. Wails Console Plan

## 11.1 Frontend Pages (React + shadcn/ui)

1. Login/session page.
2. Agents list (status, labels, version, last seen).
3. Agent detail (recent commands, metadata, connection timeline).
4. Command launch panel (target selector + command + timeout).
5. Command detail page (live output tail + final result).
6. Audit log viewer.

## 11.2 UX Requirements

1. Real-time updates via SSE/websocket bridge or streaming API.
2. Clear status colors and timing.
3. Copy-safe output with truncation controls.
4. Optimistic submit with durable backend acknowledgement.

## 11.3 Wails Bridge

1. Wails Go backend handles local token storage and API client setup.
2. React frontend calls exposed Wails methods (or direct remote API).
3. Keep control logic in control plane, not in desktop app.

## 12. Development Environments

## 12.1 Local Dev

Use `docker-compose` for:
1. PostgreSQL
2. Control plane
3. Optional NATS

Run locally:
1. One or more agents.
2. Wails console.

## 12.2 CI

Pipelines:
1. Lint (`golangci-lint`, `buf lint`, frontend lint).
2. Unit tests.
3. Integration tests (spin up postgres + control plane + fake agent).
4. Build artifacts for agent/control-plane/console.

## 13. Testing Strategy

## 13.1 Unit Tests

1. Agent reconnect backoff logic.
2. Command status state machine.
3. RBAC policy checks.
4. Selector resolution.

## 13.2 Integration Tests

1. Agent registers and heartbeats.
2. Command executes and output persists in order.
3. Control plane restart during running command.
4. Duplicate delivery does not rerun completed command.

## 13.3 E2E Scenario Tests

1. 10+ agents behind simulated NAT network.
2. Burst of commands with mixed success/failure.
3. Network partition and recovery.

## 13.4 Security Tests

1. Invalid cert rejected.
2. Expired token rejected.
3. Unauthorized command blocked and audited.

## 14. Observability and Operations

## 14.1 Metrics

1. Connected agents count.
2. Command queue depth.
3. Command latency percentiles.
4. Failure rate by agent/version.
5. Reconnect attempts per agent.

## 14.2 Logging

1. Structured JSON logs with correlation ids (`command_id`, `agent_id`, `session_id`).
2. Separate audit stream from debug logs.

## 14.3 Tracing

1. Trace from command submit -> dispatch -> execution -> persistence.
2. Propagate trace ids through gRPC metadata.

## 14.4 Runbooks

1. Lost control-plane node recovery.
2. Certificate rotation.
3. Stuck command cleanup.
4. Agent upgrade rollback.

## 15. Phased Delivery Plan

## Phase 0 - Bootstrap (Day 1-2)

1. Initialize mono-repo layout.
2. Add proto toolchain (`buf`, generators).
3. Add Makefile and dev scripts.
4. Add CI skeleton.

Exit criteria:
1. `make proto`, `make test`, `make lint` pass on empty scaffolds.

## Phase 1 - Minimal Agent Channel (Week 1)

1. Implement mTLS control stream.
2. Agent hello + heartbeat.
3. Presence tracking in DB.
4. Basic Wails page showing online agents.

Exit criteria:
1. Agent appears online/offline accurately.

## Phase 2 - Command Execution MVP (Week 2)

1. Implement `CreateCommand`.
2. Dispatch single-target command.
3. Stream output and final exit status.
4. Persist command history.

Exit criteria:
1. Run command from Wails and observe output + status end-to-end.

## Phase 3 - Reliability and Idempotency (Week 3)

1. Reconnect resume behavior.
2. Duplicate delivery protection.
3. Backoff/jitter hardening.
4. Timeout/cancel handling.

Exit criteria:
1. Control plane restart does not produce duplicate execution.

## Phase 4 - Security and RBAC (Week 4)

1. OIDC integration.
2. Role checks for command APIs.
3. Full audit coverage.

Exit criteria:
1. Unauthorized operator attempts are blocked and visible in audit log.

## Phase 5 - Production Hardening (Week 5+)

1. Scale testing and profiling.
2. Metrics dashboards and alerts.
3. Packaging/installers for all platforms.
4. Backup/restore verification.

Exit criteria:
1. Operational readiness review passed.

## 16. Risks and Mitigations

1. Duplicate command execution during reconnect race.
- Mitigation: idempotency keys + strict state transitions + local in-flight checkpoint.

2. Large output flooding channel.
- Mitigation: chunking, flow control, size limits, truncation policy.

3. Cert management complexity.
- Mitigation: start with simple internal CA tooling and documented rotation runbook.

4. Wails desktop auth token leakage.
- Mitigation: OS keychain storage and short token TTL with refresh.

## 17. MVP Acceptance Checklist

1. Agent service installs and auto-starts on all target OSes.
2. Agent behind NAT successfully connects outbound to control plane.
3. Operator can run command from Wails and receive live output.
4. Control plane restart causes automatic agent reconnection.
5. Command history and audit events persist across restarts.
6. Basic RBAC blocks unauthorized command execution.
7. CI pipeline green with unit + integration tests.

## 18. Immediate Next Step

Use `IMPLEMENTATION_PROMPT.md` to drive automated scaffolding and iterative implementation in this repository.
