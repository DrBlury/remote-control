# Runbook

## Local environment

1. Start stack:

```bash
make dev-up
```

2. Stop stack:

```bash
make dev-down
```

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

2. Restart stack:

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
2. If a target is stuck in `assigned` or `running`, cancel command via API.
3. For connected agents, cancel sends an immediate `CancelJob` envelope to terminate the running process.
4. Agent reconnect reconciliation prevents duplicate execution of completed targets.

## Cancellation behavior

1. `CancelCommand` marks pending/assigned/running targets as `cancelled`.
2. Control-plane forwards `CancelJob` to online agents for targets that were running at cancel time.
3. Agent cancellation uses process-tree termination via context cancellation.
4. Duplicate terminal updates are ignored with CAS-safe target completion.

## Reconnect reconciliation behavior

1. Agent reconnect sends:
   - checkpointed completed jobs,
   - current local in-flight job IDs.
2. Control-plane applies completed job statuses idempotently and marks reported in-flight targets as running.
3. Control-plane sends `ResumeInstruction` with server-known running target IDs for that agent.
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
