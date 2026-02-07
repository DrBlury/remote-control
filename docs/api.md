# API

## gRPC services

### `remotecontroller.v1.AgentChannel`

#### `ControlStream(stream AgentEnvelope) returns (stream ServerEnvelope)`

Agent -> server envelopes:

1. `hello`: identity handshake (`agent_id`, versions, host metadata, fingerprint)
2. `heartbeat`: liveness signal
3. `job_ack`: accept/reject assignment
4. `job_output`: ordered chunk stream (`seq`, `stdout|stderr`, payload)
5. `job_status`: terminal/running status and exit code
6. `reconcile_state`: completed-job snapshots + in-flight IDs on reconnect

Server -> agent envelopes:

1. `hello_ack`: session id and server time
2. `run_job`: command spec + target id
3. `cancel_job`: cancel by job id
4. `resume_instruction`: known in-flight IDs to reconcile

### `remotecontroller.v1.ControlAPI`

#### `ListAgents(ListAgentsRequest) returns (ListAgentsResponse)`
Returns paginated fleet presence summary.

#### `GetAgent(GetAgentRequest) returns (GetAgentResponse)`
Returns one agent by id.

#### `CreateCommand(CreateCommandRequest) returns (CreateCommandResponse)`
Creates durable command row and target rows.

- Requires `idempotency_key`.
- Duplicate key for same operator returns existing command (`deduplicated=true`).

#### `GetCommand(GetCommandRequest) returns (GetCommandResponse)`
Fetches command and all targets.

#### `ListCommands(ListCommandsRequest) returns (ListCommandsResponse)`
Lists commands ordered by creation time.

#### `StreamCommandOutput(StreamCommandOutputRequest) returns (stream CommandOutputChunk)`
Streams persisted output chunks from `from_seq`.

#### `ListAuditEvents(ListAuditEventsRequest) returns (ListAuditEventsResponse)`
Lists audit events (admin only).

#### `CancelCommand(CancelCommandRequest) returns (CancelCommandResponse)`
Transitions pending/running targets to cancelled.

## Auth and RBAC

1. Send `authorization: Bearer <token>` metadata on `ControlAPI` calls.
2. Dev token mode: `dev-token` maps to `dev-admin`.
3. OIDC mode: configure `OIDC_ISSUER_URL` and `OIDC_AUDIENCE`; JWTs are verified against issuer metadata/JWKS.
4. Roles:
- `viewer`: read APIs
- `operator`: command create/cancel + reads
- `admin`: full access including audit APIs

## HTTP operational endpoints

Control plane also serves HTTP endpoints on `CONTROL_PLANE_HTTP_LISTEN` (default `:8080`):

1. `GET /healthz` - process liveness.
2. `GET /readyz` - readiness (includes DB ping).
3. `GET /metrics` - Prometheus metrics.
