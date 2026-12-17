# Runbook

## Local environment

1. Start stack (Postgres, control plane with web client, two agents, and `dev-desktop-1`, an agent with a virtual
   Xfce desktop for trying remote desktop):

```bash
make dev-up
```

Open <http://localhost:8080> and sign in with `dev-token`.

2. Stop stack:

```bash
make dev-down
```

## Running from source

```bash
docker run -d --name rc-postgres -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=remote_controller \
  -p 127.0.0.1:5432:5432 postgres:16
./scripts/gen-dev-certs.sh
make build   # web client + bin/control-plane + bin/agent (needs Go, Node and a Rust toolchain)

DATABASE_URL='postgres://postgres:postgres@127.0.0.1:5432/remote_controller?sslmode=disable' \
MIGRATIONS_DIR=control-plane/migrations \
CA_CERT_FILE=deploy/dev-certs/ca.crt SERVER_CERT_FILE=deploy/dev-certs/server.crt SERVER_KEY_FILE=deploy/dev-certs/server.key \
  ./bin/control-plane

CONTROL_PLANE_ADDR=localhost:8443 AGENT_ID=laptop AGENT_LABELS=env=dev \
CA_CERT_FILE=deploy/dev-certs/ca.crt AGENT_CERT_FILE=deploy/dev-certs/agent.crt AGENT_KEY_FILE=deploy/dev-certs/agent.key \
CHECKPOINT_PATH=/tmp/rc-agent-checkpoint.json \
  ./bin/agent
```

For web client development run `make webui-dev` and open <http://localhost:5173>; changes reload instantly and
`/api` is proxied to the control plane on `:8080` (override with `API_URL`).

## Web client and operator access

1. The web client and REST/SSE API share `CONTROL_PLANE_HTTP_LISTEN` (default `:8080`) with `/healthz`, `/readyz`, `/metrics`.
2. Serve it over HTTPS with `HTTP_TLS_CERT_FILE` and `HTTP_TLS_KEY_FILE`, or behind a TLS-terminating reverse
   proxy. The proxy must not buffer `text/event-stream` responses (for nginx: `proxy_buffering off;` and a
   `proxy_read_timeout` above the 15 s keep-alive interval).
3. Grant access with OIDC or an operator tokens file (`OPERATOR_TOKENS_FILE`):

   ```text
   # <operator-id>:<role>[,<role>]:<token>   (roles: viewer, operator, admin)
   alice:admin:<random 32+ characters>
   oncall:operator:<random 32+ characters>
   ```

   Generate tokens with `openssl rand -hex 24`. Restart the control plane after editing the file; operators and
   role bindings are created at startup. Configuring OIDC or a tokens file turns the default dev token off.
4. `WEBUI_DIR=/path/to/dist` serves a client build from disk; `DISABLE_WEBUI=true` turns the web client and REST API off.
5. Live updates are delivered in-process. Run one control-plane replica, or route each browser to one replica.

## Interactive sessions (terminal, files, remote desktop)

1. Reverse proxies must pass WebSocket upgrades on `/api/v1/sessions/{id}/socket` (nginx: `proxy_http_version 1.1;`,
   `proxy_set_header Upgrade $http_upgrade;`, `proxy_set_header Connection "upgrade";`) and stream large uploads
   (`client_max_body_size 0;`, `proxy_request_buffering off;`).
2. The socket only accepts the control plane's own origin. If the web client is served from another origin, list it
   in `WEB_ALLOWED_ORIGINS`.
3. To turn a feature off on one host, set `AGENT_DISABLED_FEATURES=desktop` (or `terminal`, `files`, comma-separated)
   and restart the agent. To ship agents that cannot capture the screen at all, set
   `"disabled_features": ["desktop"]` in the builder profile.
4. If the Desktop tab says remote desktop is unavailable, the agent log has a `remote desktop unavailable` line with
   the reason. Typical causes: no `DISPLAY`/`XAUTHORITY` (Linux; run the agent in the user's graphical session),
   a Wayland-only session, missing Screen Recording or Accessibility permission (macOS), or an agent running as a
   session-0 service (Windows). See [interactive.md](interactive.md#platform-support-and-permissions).
5. If accented characters typed in the remote desktop go missing on Linux, the remote session runs in the POSIX
   locale; start it with a UTF-8 locale (for example `LANG=C.UTF-8`). Terminal sessions default to `C.UTF-8` when
   the agent's environment sets no locale.

## Agent certificate rotation

Agent ids are bound to the fingerprint of the first client certificate they present. To rotate an agent's certificate:

1. Issue the new certificate from the same CA and install it on the host.
2. In the web client open the agent and choose **Reset certificate binding** (admin only), or
   `POST /api/v1/agents/{id}/reset-identity`.
3. Restart the agent; its next connection binds the new certificate.

If an agent logs `PermissionDenied: agent id is bound to a different client certificate`, either the certificate
changed without a reset or two hosts are using the same `AGENT_ID`.

## Custom builder workflow

1. Generate a profile:

```bash
make builder-init
```

2. Edit `builder/profile.json` with your agent/control-plane settings.

3. Build custom binaries and render deployment artifacts:

```bash
make builder-build-all
```

4. Use generated outputs under `build/<profile>/`.

### Builder profile notes

1. Durations must be valid Go duration strings (`5s`, `1m`, `168h`).
2. `agent.control_plane_address`, `remote_host.grpc_listen`, and `remote_host.http_listen` must be `host:port`.
3. `remote_host.database_url` must be a valid URL.
4. `agent.reconnect_jitter` can be explicitly set to `0` and is preserved (no implicit override).
5. Windows build profiles emit `.exe` binaries automatically.
6. The agent is built with cargo for the profile's Rust target (`build.rust_target`, derived from `goos`/`goarch`
   when unset). Cross-compiling needs that target installed (`rustup target add ...`) or a cross-compiling cargo in
   `RC_CARGO` (for example `RC_CARGO="cargo zigbuild"`).
7. `agent.disabled_features` (`desktop`, `terminal`, `files`) sets the agent's default refused features; listing
   `desktop` also compiles screen capture and input injection out of the binary.

## Production service template

A sample systemd unit for the control plane is available at:

`deploy/systemd/remote-controller-control-plane.service`

## Migration management

Migrations are raw SQL files in `/control-plane/migrations` and applied in lexical order at startup.

To verify migrations with tests:

```bash
export TEST_DATABASE_URL='postgres://postgres:postgres@localhost:5432/remote_controller?sslmode=disable'
cd control-plane && go test ./internal/store -run TestApplyMigrationsFromDir -v
```

## Output retention

Command output chunk retention is controlled by `OUTPUT_RETENTION` (default `168h`).

1. Set `OUTPUT_RETENTION=72h` to retain only 3 days of output.
2. Pruning runs periodically inside the control plane process.

## Certificate rotation (dev)

1. Regenerate dev certs:

```bash
rm -rf deploy/dev-certs
./scripts/gen-dev-certs.sh
```

2. Reset the agents' identity bindings (see "Agent certificate rotation"), or start from an empty database.

3. Restart stack:

```bash
make dev-down && make dev-up
```

## TLS / mTLS startup policy

Control-plane startup is secure-by-default.

1. In normal mode, all of these are required:
   `CA_CERT_FILE`, `SERVER_CERT_FILE`, `SERVER_KEY_FILE`.
2. Running without TLS is only allowed when explicitly enabled:
   `CONTROL_PLANE_ALLOW_INSECURE_DEV=true` or `--allow-insecure-dev`.
3. In insecure mode, startup logs a loud warning and should only be used for local development.
4. In secure mode, client auth is strict mTLS (`RequireAndVerifyClientCert`).
5. Agent status liveness windows are configurable:
   - `AGENT_STALE_AFTER` (default `30s`)
   - `AGENT_OFFLINE_AFTER` (default `2m`, must be greater than stale threshold)

## Stuck job recovery

1. Inspect command/target status in DB (`command_targets`).
2. If a target is stuck in `assigned` or `running`, cancel the command from the web client or via the API.
3. For connected agents, cancel sends an immediate `CancelJob` envelope to terminate the running process.
4. Agent reconnect reconciliation prevents duplicate execution of completed targets.

## Cancellation behavior

1. `CancelCommand` marks pending/assigned/running targets as `cancelled`.
2. Control-plane forwards `CancelJob` to online agents for targets that were assigned or running at cancel time.
   An agent that acknowledges a job after it was cancelled is told to cancel it immediately.
3. Agent cancellation uses process-tree termination via context cancellation.
4. Duplicate terminal updates are ignored with CAS-safe target completion.

## Reconnect reconciliation behavior

1. Agent reconnect sends:
   - checkpointed completed jobs,
   - current local in-flight job IDs.
2. Control-plane applies completed job statuses idempotently and marks reported in-flight targets as running.
3. Control-plane sends `ResumeInstruction` with server-known assigned and running target IDs for that agent.
4. Agent cancels any local in-flight jobs not present in `ResumeInstruction` to resolve stale execution.
5. Pending/assigned targets continue to be dispatched with duplicate-execution protection.

## Operational metrics

In addition to gRPC request metrics, `/metrics` exports:

1. `remote_controller_connected_agents`
2. `remote_controller_dispatch_queue_depth`
3. `remote_controller_command_terminal_outcomes_total{status="succeeded|failed|timed_out|cancelled"}`

## OIDC configuration

For production operator auth, configure:

1. `OIDC_ISSUER_URL` with your identity provider issuer.
2. `OIDC_AUDIENCE` matching the expected API audience/client id.
3. Disable shared dev token distribution outside local development.

## Control-plane restart

1. Restart service/container.
2. Agents auto-reconnect with exponential backoff.
3. Dispatcher attempts pending target delivery on reconnect.
