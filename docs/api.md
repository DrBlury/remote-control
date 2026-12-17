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
5. `open_session`: ask the agent to open a `SessionStream` for an interactive session (kind + JSON params)
6. `file_request`: a one-shot file operation; the agent answers with a `file_response` envelope

#### `SessionStream(stream SessionFrame) returns (stream SessionFrame)`

One stream per interactive session (terminal, desktop, file download or upload). The agent opens it with an
`attach` frame naming the session; then both sides exchange `data` (raw bytes), `control` (JSON) and `end`
frames. See [interactive.md](interactive.md).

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
Transitions pending/assigned/running targets to cancelled and sends `CancelJob` to connected agents.

## Auth and RBAC

1. Send `authorization: Bearer <token>` metadata on `ControlAPI` calls, or the `Authorization` header on HTTP calls.
2. Dev token mode: `DEV_OPERATOR_TOKEN` (default `dev-token`) maps to `dev-admin`. Set it to an empty value to
   disable it; it is also off by default when OIDC or an operator tokens file is configured.
3. Static tokens: `OPERATOR_TOKENS_FILE`, one `<operator-id>:<role>[,<role>]:<token>` per line.
4. OIDC mode: configure `OIDC_ISSUER_URL` and `OIDC_AUDIENCE`; JWTs are verified against issuer metadata/JWKS.
5. Roles:
- `viewer`: read APIs
- `operator`: command create/cancel, interactive sessions (terminal, files, desktop) + reads
- `admin`: full access including audit APIs

## HTTP API (web client)

The control plane serves a JSON API under `/api/v1` on `CONTROL_PLANE_HTTP_LISTEN` (default `:8080`), together
with the web client at `/`. Every endpoint requires `Authorization: Bearer <token>`; tokens are never accepted
in query strings. Mutations go through the same code path as the gRPC `ControlAPI`, so validation, RBAC and audit
records are identical.

Errors use the shape `{"error": {"code": "...", "message": "..."}}` with these statuses: 400 `invalid_argument`,
401 `unauthenticated`, 403 `permission_denied`, 404 `not_found`, 409 `conflict`, 503 `unavailable`, 500 `internal`.
Every response carries an `X-Request-Id` header (echoed when the client sends one).

| Method | Path | Role | Description |
|---|---|---|---|
| GET | `/api/v1/session` | viewer | The signed-in operator, roles, permission flags and server version. |
| GET | `/api/v1/overview` | viewer | Agent and command counts, queue depth and recent commands. |
| GET | `/api/v1/agents` | viewer | All agents (online first) with status, labels and identity binding. |
| GET | `/api/v1/agents/{id}` | viewer | One agent with recent sessions and recent jobs. |
| POST | `/api/v1/agents/{id}/reset-identity` | admin | Clear the certificate binding; the next connection re-binds. Audited as `agent.reset_identity`. |
| GET | `/api/v1/commands?status=&agent_id=&page=&page_size=` | viewer | Paginated commands (newest first), filterable by status or target agent. |
| POST | `/api/v1/commands` | operator | Create a command. `201` when created, `200` when deduplicated. |
| GET | `/api/v1/commands/{id}` | viewer | Command with spec, targets and per-status target counts. |
| POST | `/api/v1/commands/{id}/cancel` | operator | Cancel active targets. Body `{"reason": "..."}` is optional. |
| GET | `/api/v1/targets/{id}/output?from_seq=&limit=` | viewer | Persisted output chunks (`data` is UTF-8 text). |
| GET | `/api/v1/targets/{id}/output/stream?from_seq=` | viewer | SSE: replay plus live output for one target. |
| GET | `/api/v1/events` | viewer | SSE: live agent and command changes. |
| GET | `/api/v1/audit?page=&page_size=` | admin | Paginated audit log (newest first). |

`page` is zero-based. `page_size` defaults to 25 for commands (max 200) and 50 for audit events (max 500).

Interactive endpoints (operator role; see [interactive.md](interactive.md) for parameters and close codes):

| Method | Path | Description |
|---|---|---|
| POST | `/api/v1/agents/{id}/sessions` | Open a terminal or desktop session. Returns the session id and a single-use ticket (60 s). |
| GET | `/api/v1/sessions/{id}/socket` | WebSocket for an open session; the first message carries the ticket. |
| GET | `/api/v1/agents/{id}/files?path=` | List a folder. |
| POST | `/api/v1/agents/{id}/files/ops` | `stat`, `mkdir`, `rename`, `copy`, `move`, `delete`. |
| PUT | `/api/v1/agents/{id}/files/content?path=&overwrite=` | Streamed upload. |
| POST | `/api/v1/agents/{id}/files/downloads` | Prepare a single-use download link (60 s). |
| GET | `/api/v1/downloads/{id}` | Fetch a prepared download (the unguessable id is the credential). |

### Creating a command

```http
POST /api/v1/commands
Authorization: Bearer <token>
Content-Type: application/json

{
  "idempotency_key": "deploy-2026-12-17-1",
  "agent_ids": ["dev-agent-1", "dev-agent-2"],
  "spec": {
    "shell": true,
    "shell_command": "uname -a && uptime",
    "timeout_seconds": 300,
    "working_dir": "",
    "environment": {"LOG_LEVEL": "debug"}
  }
}
```

For direct execution set `"shell": false`, `"executable": "/usr/bin/systemctl"` and `"args": ["status", "nginx"]`.
The idempotency key may also be sent as an `Idempotency-Key` header. Validation: at least one known agent
(at most 1000), a non-empty command, `timeout_seconds` between 0 and 604800, environment names without `=`.

### Server-Sent Events

Both streams are `text/event-stream` responses with periodic `: keep-alive` comments. Browsers'
`EventSource` cannot send an `Authorization` header, so the web client reads them with `fetch`.

`/api/v1/events`:

- `ready` - the subscription is active.
- `agent` - `{"type":"agent","agent_id","status","at"}` when an agent connects, disconnects or changes presence.
- `command` - `{"type":"command","command_id","target_id","agent_id","status","at"}` on every target transition
  (`target_id` is empty for command-wide changes such as creation).
- `resync` - events were dropped because the client fell behind; reload state.
- `unauthorized` - the token stopped being valid (checked every 5 minutes); the stream closes.

`/api/v1/targets/{id}/output/stream?from_seq=N`:

- `status` - the target (`status`, `exit_code`, `error`, timestamps), sent first and on every change.
- `chunks` - an array of `{"seq","stream","data","created_at"}` with `seq > from_seq`, in order, without duplicates.
- `end` - the target reached a terminal status and all output was delivered; the stream closes.

To resume after a disconnect, reconnect with `from_seq` set to the highest `seq` received.

## HTTP operational endpoints

Served on the same listener:

1. `GET /healthz` - process liveness.
2. `GET /readyz` - readiness (includes DB ping).
3. `GET /metrics` - Prometheus metrics.
