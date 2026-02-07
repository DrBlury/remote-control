# Build Prompt - Remote Controller (Go + gRPC + Wails + shadcn/ui)

Use this prompt with Codex to implement the project from an empty repository.

---

## Prompt

You are implementing a new project from scratch in this repository: **Remote Controller**.

### Product intent

Build an agent-based remote command execution platform:

1. **Agent** (`Go`): runs as a background daemon on managed hosts.
2. **Control plane** (`Go`): deployed remotely, always-on API + dispatcher.
3. **Console** (`Wails + Svelte 5 + TypeScript + shadcn/ui`): local operator desktop app.

### Core behavior

1. Agents must maintain an outbound long-lived connection to control plane (works behind NAT/VPN/firewall).
2. Operators submit commands from the console.
3. Control plane dispatches commands to targeted agents.
4. Agents execute commands locally and stream stdout/stderr + exit code back.
5. Control plane persistence is durable (PostgreSQL).
6. If control plane or network drops, agents auto-reconnect and continue safely.
7. Console can be closed/reopened without affecting fleet connectivity or command durability.

### Non-negotiable constraints

1. Use **gRPC** for agent/control-plane communication (bidi stream).
2. Use **protobuf + buf** for API contracts and codegen.
3. Use **mTLS** between agents and control plane.
4. Use **PostgreSQL** for persistent state.
5. Implement command idempotency and duplicate-delivery protection.
6. Add tests for reconnect and duplicate-execution protection.

### Repo and implementation structure

Create this layout:

```text
.
├── Makefile
├── README.md
├── go.work
├── buf.yaml
├── buf.gen.yaml
├── proto/remotecontroller/v1/{common.proto,agent.proto,control.proto}
├── agent/
│   ├── cmd/agent/main.go
│   ├── internal/{config,grpcclient,reconnect,executor,service,identity}/
│   ├── packaging/{systemd,launchd,windows}/
│   └── go.mod
├── control-plane/
│   ├── cmd/control-plane/main.go
│   ├── internal/{api,grpcserver,dispatch,store,auth,rbac,audit,presence}/
│   ├── migrations/
│   └── go.mod
├── console/
│   ├── frontend/ (Svelte 5 + shadcn/ui)
│   ├── app.go
│   ├── wails.json
│   └── go.mod
├── deploy/docker-compose.yml
├── scripts/{gen-proto.sh,dev-up.sh,dev-down.sh,seed-dev.sh}
└── docs/{architecture.md,api.md,runbook.md,threat-model.md}
```

### Delivery process (must follow)

Work in phases. At the end of each phase:
1. run tests/lint for changed components,
2. summarize what was added,
3. list remaining risks,
4. then move to next phase automatically unless blocked.

Do not stop after planning only. Implement code.

---

## Phase 0 - Bootstrap

1. Initialize Go modules (`agent`, `control-plane`, `console`) and `go.work`.
2. Add `Makefile` targets:
- `proto`
- `lint`
- `test`
- `dev-up`
- `dev-down`
3. Add `buf` config and proto generation pipeline.
4. Add minimal CI workflow (lint + test).
5. Add initial `README.md` with architecture diagram and quickstart.

Acceptance:
1. `make proto` runs.
2. `make test` runs.

---

## Phase 1 - Contracts and Persistence

1. Define protobuf messages/services for:
- Agent control stream.
- Operator control API.
- Command output streaming.
2. Add PostgreSQL migrations for:
- agents
- agent_sessions
- commands
- command_targets
- command_output_chunks
- audit_events
- operators/roles/role_bindings
3. Add typed store layer (prefer `sqlc` if practical).
4. Add integration test to verify migrations apply cleanly.

Acceptance:
1. gRPC stubs generated.
2. Schema migration test passes.

---

## Phase 2 - Agent Connectivity and Presence

1. Implement control-plane gRPC server with mTLS enforcement.
2. Implement agent bootstrap with cert loading and server dial.
3. Implement `ControlStream` hello + heartbeat protocol.
4. Persist session lifecycle and online status updates.
5. Add reconnect loop with exponential backoff + jitter.

Acceptance:
1. Start control plane + one agent locally; agent appears online.
2. Killing/restarting control plane leads to auto-reconnect.

---

## Phase 3 - Command Dispatch MVP

1. Implement operator API `CreateCommand`, `GetCommand`, `ListCommands`.
2. Implement dispatcher:
- Resolve target agent(s).
- Queue pending targets.
- Deliver via active stream.
3. Agent executor:
- Run command with timeout.
- Stream output chunks in sequence.
- Return final status and exit code.
4. Persist output and target status transitions atomically.
5. Implement basic cancellation and timeout handling.

Acceptance:
1. Submit command and observe end-to-end status + output.
2. Output order is preserved by sequence.

---

## Phase 4 - Reliability and Idempotency

1. Require idempotency key on command creation.
2. Add dedup logic for server-side command creation.
3. Add per-target dedup/compare-and-set state transitions.
4. Add agent-side in-flight checkpointing (small local file/db) so reconnect does not rerun completed tasks.
5. Add recovery logic after reconnect to reconcile in-flight jobs.

Tests required:
1. Duplicate create with same idempotency key returns original command.
2. Simulated redelivery does not execute command twice.
3. Restart control plane during execution and verify final single completion.

Acceptance:
1. Duplicate execution protection verified in automated tests.

---

## Phase 5 - Auth, RBAC, Audit

1. Implement operator auth:
- Prefer OIDC JWT validation.
- Add local dev fallback token mode.
2. Implement RBAC middleware:
- viewer/operator/admin roles.
3. Ensure all command mutations and privileged reads create audit records.
4. Add API tests for unauthorized/forbidden flows.

Acceptance:
1. Unauthorized writes fail.
2. Audit records include actor, action, target, timestamp.

---

## Phase 6 - Wails Console (MVP UI)

1. Initialize Wails app with Svelte 5 + TypeScript frontend.
2. Install and configure shadcn/ui components.
3. Implement pages:
- Agents list
- Command submit form
- Command detail with live output tail
- Audit log list
4. Add client API layer to call control-plane endpoints.
5. Add robust error states, loading states, and reconnect indicators.

Acceptance:
1. Operator can run command from desktop UI and view results.
2. Closing/reopening console does not break agent connectivity.

---

## Phase 7 - Ops and Hardening

1. Add structured logs and correlation IDs.
2. Add Prometheus metrics and health/readiness endpoints.
3. Add OpenTelemetry tracing (optional if time-limited).
4. Add deployment artifacts:
- Dockerfile(s)
- docker-compose dev stack
- sample systemd service for control plane
5. Add runbook docs for restart, cert rotation, and stuck job recovery.

Acceptance:
1. `docker compose up` yields a working local environment.
2. Metrics and health endpoints respond.

---

## Technical implementation notes

1. Keep command execution safe:
- Default shell off unless explicitly requested.
- Prefer direct binary execution with args.
- If shell mode is enabled, clearly mark in audit metadata.
2. Output chunking:
- Limit per chunk (for example 16KB).
- Throttle if consumer lags.
3. Timeouts:
- Per command timeout required.
- Hard kill process tree on timeout when possible.
4. Data retention:
- Add configurable retention policy for output chunks.
5. Versioning:
- Include `agent_version` and `api_version` in handshake.

---

## Quality bar

1. No placeholder TODO-only implementations for critical paths.
2. Include tests for:
- reconnect loop,
- command state machine,
- idempotency/dedup,
- RBAC checks.
3. Keep package boundaries clean (no circular deps).
4. Document every public API in `docs/api.md`.

---

## Final output format expected from Codex

After implementation, provide:

1. Summary of created files and architecture.
2. Commands to run locally (dev + test).
3. Known limitations.
4. Recommended next 3 improvements.

Also include a short checklist confirming each phase acceptance criterion.

---

## Optional stretch goals (only after MVP)

1. Label-based fleet targeting and saved groups.
2. Batched fanout execution across hundreds of agents.
3. Streaming compression for large output.
4. Agent auto-update channel with signed bundles.
5. Multi-tenant organization isolation.
