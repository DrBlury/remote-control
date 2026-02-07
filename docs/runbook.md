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

## Stuck job recovery

1. Inspect command/target status in DB (`command_targets`).
2. If a target is stuck in `assigned` or `running`, cancel command via API.
3. Agent reconnect reconciliation will prevent re-executing completed jobs.

## OIDC configuration

For production operator auth, configure:

1. `OIDC_ISSUER_URL` with your identity provider issuer.
2. `OIDC_AUDIENCE` matching the expected API audience/client id.
3. Disable shared dev token distribution outside local development.

## Control-plane restart

1. Restart service/container.
2. Agents auto-reconnect with exponential backoff.
3. Dispatcher attempts pending target delivery on reconnect.
