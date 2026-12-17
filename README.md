<h1 align="center">
  <img src="assets/brand/banner.png" width="100%" alt="Remote Controller — Every host. One browser. A terminal chevron cut into the letter R">
</h1>

[![CI](https://github.com/DrBlury/remote-control/actions/workflows/ci.yml/badge.svg?branch=main)](https://github.com/DrBlury/remote-control/actions/workflows/ci.yml)
[![Go 1.26+](https://img.shields.io/badge/Go-1.26%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![Rust](https://img.shields.io/badge/Rust-stable-000000?logo=rust&logoColor=white)](https://www.rust-lang.org/)
[![Svelte 5](https://img.shields.io/badge/Svelte-5-FF3E00?logo=svelte&logoColor=white)](https://svelte.dev/)

**Every host. One browser.** Remote Controller is a durable remote operations platform for fleets behind NAT or firewalls. Run commands across hosts, follow live output, open a shell, move files and control a remote desktop from one operator console. Agents only dial out over mTLS, so managed machines never need an inbound port.

[Quick start](#quickstart) · [What you can do](#what-you-can-do) · [Interactive access](#interactive-access) · [Architecture](#how-it-fits-together) · [Security](#secure-by-default) · [Build and deploy](#build-and-deploy) · [Docs](docs/architecture.md) · [Brand kit](assets/brand/README.md)

[![Remote Controller console showing fleet health, recent commands and connected agents](assets/screenshots/console-overview.jpg)](assets/screenshots/console-overview.jpg)

## Quickstart

You need Docker with Compose v2. For building outside containers, use Go 1.26+, stable Rust and Node 22.

Start Postgres, the control plane (with the web client embedded), two agents and `dev-desktop-1` (an agent with a virtual Xfce desktop):

```sh
make dev-up
```

Open <http://localhost:8080> and sign in with the development token `dev-token`. The stack generates dev mTLS certificates, builds the images and starts everything on loopback.

```sh
curl http://localhost:8080/healthz
curl http://localhost:8080/readyz
curl http://localhost:8080/metrics
```

Stop the stack with `make dev-down`.

> [!WARNING]
> `dev-token` is public and the development stack has no network isolation. Never expose it beyond localhost. See [Operator auth](#operator-auth) and [TLS policy](#tls-policy) before deploying.

## What you can do

| Work | Start here |
| --- | --- |
| Watch fleet health and history | **Overview** shows online, stale and offline agents, queue depth, success rate and recent commands. |
| Run on one host or many | **Run command** targets agents by id or label, sets a timeout, working directory and environment, and uses an idempotency key. |
| Follow execution live | **Command detail** streams stdout/stderr over SSE, keeps chunks resumable, and lets you cancel, inspect exit status or run again. |
| Work interactively | **Agent → Desktop, Terminal or Files** opens a live session when the agent advertises that capability. |
| Review who did what | **Audit log** records commands, cancellations, session opens/closes, file changes and downloads, and identity resets. |

[![Command detail with live terminal output for a successful one-host run](assets/screenshots/command-output.jpg)](assets/screenshots/command-output.jpg)

## Interactive access

Commands are durable and replayable. Interactive sessions are live and owned by one operator: the control plane authorizes the operator, asks the agent to open a dedicated session stream, and relays bytes to the browser over a WebSocket. Every session is audited, and the web client only shows tabs the agent supports.

<table>
  <tr>
    <td width="50%" valign="top">
      <a href="assets/screenshots/remote-desktop.jpg"><img src="assets/screenshots/remote-desktop.jpg" alt="Remote desktop viewer with live controls for quality, resolution, frame rate and display"></a>
      <br><strong>Remote desktop without VNC</strong><br>
      The agent captures the screen, diffs 64×64 tiles, JPEG-encodes changed regions in parallel and injects mouse and keyboard input. Adjust quality, resolution and frame rate live; pick a display, send key combos or go full screen. Idle screens send nothing.
    </td>
    <td width="50%" valign="top">
      <a href="assets/screenshots/files.jpg"><img src="assets/screenshots/files.jpg" alt="Remote file browser showing folders and files with breadcrumbs, filter, upload and new folder controls"></a>
      <br><strong>Files in the browser</strong><br>
      Multi-select and area select, keyboard navigation, copy, cut, paste, rename, drag-to-move, drag-and-drop uploads of files and folders, an upload queue with conflict handling, and zip downloads for folders.
    </td>
  </tr>
</table>

- **Terminal.** A real PTY running the agent account's login shell, with xterm.js colours, resizing and copy/paste. TUIs and full-screen programs work; closing the view hangs up the shell.
- **Files.** Transfers are streamed and written atomically. Copies never overwrite; moving across file systems falls back to copy-and-delete. Folders zip on the fly and preserve links.
- **Remote desktop.** Linux uses X11 shared memory (pure Wayland sessions are not supported), macOS uses ScreenCaptureKit and Windows uses DXGI desktop duplication. See [interactive access](docs/interactive.md) for the wire format, permissions and platform matrix.
- **Capability controls.** `AGENT_DISABLED_FEATURES=desktop,terminal,files` makes an agent refuse features at runtime. Building with the `desktop` Cargo feature or builder profile disabled removes screen capture and input injection from the binary entirely.

> [!NOTE]
> Remote desktop has no on-screen indicator or consent prompt for the local user. Interactive sessions require the `operator` or `admin` role and are recorded in the audit log.

## How it fits together

| Component | Stack | Responsibility |
| --- | --- | --- |
| `agent` | Rust, tokio, tonic | Outbound mTLS streams, command execution with checkpointed deduplication, PTY, file operations and remote desktop capture/input. |
| `control-plane` | Go, gRPC, PostgreSQL | Agent presence, durable command dispatch, session brokering, REST/SSE API, auth, RBAC, audit, metrics and the embedded web client. |
| `web` | Svelte 5, TypeScript, Vite | Same-origin operator console built into `control-plane/internal/webui/dist` and embedded with `go:embed`. |
| `builder` | Go | Profile-driven builds of customized agent and remote-host binaries plus deployment artifacts. |

```mermaid
flowchart LR
    Browser["Operator (web browser)"] -->|"HTTPS: REST + SSE + WebSocket, bearer token"| Control["Control Plane (APIs + Dispatcher + Session broker + web client)"]
    CLI["Automation (gRPC client)"] -->|"gRPC ControlAPI, bearer token"| Control
    DB[("PostgreSQL")]
    Control <--> DB
    Agent1["Agent A"] -->|"mTLS gRPC ControlStream"| Control
    Agent2["Agent B"] -->|"mTLS gRPC ControlStream"| Control
    Control -->|"RunJob / CancelJob"| Agent1
    Control -->|"RunJob / CancelJob"| Agent2
    Agent1 -->|"Output + Status"| Control
    Agent2 -->|"Output + Status"| Control
    Agent1 <-->|"mTLS gRPC SessionStream: terminal, files, desktop"| Control
```

A command travels from browser to host like this:

1. The agent connects to `AgentChannel.ControlStream`, sends `AgentHello` and proves its identity with its client certificate.
2. The operator creates a command. The control plane rejects duplicate `(created_by, idempotency_key)` pairs, stores command targets and dispatches to online agents.
3. The agent acknowledges, executes and streams output chunks ordered by sequence, then reports terminal status.
4. The control plane persists output and status, recomputes the aggregate command state and publishes events without polling.
5. The web client receives updates over SSE and resumes output from the last received sequence after a reconnect.
6. Interactive sessions open a separate `SessionStream` per session, so a busy desktop never delays command dispatch.

### Durable execution

- **At-most-once effects, at-least-once delivery.** The agent writes completion to a local checkpoint before reporting terminal status. Redelivered jobs return the checkpointed result instead of running again.
- **Reconnect reconciliation.** On reconnect the agent sends completed job snapshots and in-flight ids so the control plane can reconcile state and resume safe dispatch.
- **Single terminal transition.** Target status changes use compare-and-set, so a final status is written once.
- **Dispatch safety.** Failed sends return a target to `pending` for the next connection. Slow SSE subscribers receive a `resync` signal instead of blocking dispatch.
- **Retention.** Completed output is pruned according to `OUTPUT_RETENTION` (default `168h`).

Health, readiness and Prometheus metrics are served on the HTTP listener at `/healthz`, `/readyz` and `/metrics`.

## Secure by default

- **Agent-initiated mTLS.** `CA_CERT_FILE`, `SERVER_CERT_FILE` and `SERVER_KEY_FILE` are required. Secure mode enforces `RequireAndVerifyClientCert` on the agent stream; insecure mode is development-only and must be enabled explicitly.
- **Certificate-bound agent identity.** On first connect, an agent id is bound to the SHA-256 fingerprint of its client certificate. A different certificate using the same id is rejected with `PermissionDenied`.
- **Operator authentication and RBAC.** The web/REST API and gRPC Control API require a bearer token from OIDC, a named operator tokens file or the development token. Roles are `viewer`, `operator` and `admin`.
- **Audited operations.** Command creation and cancellation, identity resets, audit reads, session open/close, file mutations, uploads and downloads are persisted as audit events.
- **Hardened browser sessions.** Interactive sessions need the `operator` role, open with single-use tickets bound to their kind and expire after 60 seconds. Credentials stay out of URLs. The web client is served with a strict Content-Security-Policy, `X-Frame-Options: DENY` and `no-store` API responses.
- **Least-privilege hosts.** Agents refuse features disabled by `AGENT_DISABLED_FEATURES`, and builds without the `desktop` feature contain no capture or input code.

### Operator auth

- Default dev token: `dev-token` (operator `dev-admin`, admin role). Replace it outside local development.
- Named tokens: `OPERATOR_TOKENS_FILE=<path>` contains one `<operator-id>:<role>[,<role>]:<token>` per line. Roles are `viewer`, `operator` and `admin`; tokens must be at least 16 characters; `#` starts a comment.

  ```text
  alice:admin:4f1c0a9e1d6b47b3a2e8c5d7f9013b62
  ci-bot:operator:9d2e7c41b0a34f5e8c6b1a7d3e5f9021
  ```

- `operator:<id>` impersonation tokens are accepted only with `DEV_ALLOW_OPERATOR_TOKENS=true`, which also requires `CONTROL_PLANE_ALLOW_INSECURE_DEV=true`.
- OIDC mode: set `OIDC_ISSUER_URL` and `OIDC_AUDIENCE`, then send the OIDC access token as `authorization` metadata for gRPC or in the `Authorization` header for HTTP.

### Agent identity and labels

After an agent certificate is rotated, an admin resets the binding from the agent page in the console or with `POST /api/v1/agents/{id}/reset-identity`; the next connection binds the new certificate. Each agent needs its own certificate. `scripts/gen-dev-certs.sh` creates `agent`, `agent-2` and `agent-desktop` by default; set `AGENT_CERTS` for more.

Agents can carry labels (`AGENT_LABELS=env=prod,role=web`). Labels appear in the console and can select command targets.

### TLS policy

1. `CA_CERT_FILE`, `SERVER_CERT_FILE` and `SERVER_KEY_FILE` are required for the control plane.
2. Insecure mode is development-only and must be enabled with `CONTROL_PLANE_ALLOW_INSECURE_DEV=true` or `--allow-insecure-dev`.
3. Secure mode enforces strict agent mTLS (`RequireAndVerifyClientCert`).
4. Presence transitions are configurable with `AGENT_STALE_AFTER` (default `30s`) and `AGENT_OFFLINE_AFTER` (default `2m`, which must exceed the stale threshold).
5. The HTTP listener serves the web client, REST/SSE API, health and metrics. Set `CONTROL_PLANE_HTTP_LISTEN` (default `:8080`), plus `HTTP_TLS_CERT_FILE` and `HTTP_TLS_KEY_FILE` to serve HTTPS. Without TLS on this listener, terminate TLS at a proxy for anything beyond localhost: operator tokens travel in the `Authorization` header.
6. `WEB_ALLOWED_ORIGINS` lists extra origins allowed to open session sockets when hosting the web client separately.

## Build and deploy

Generate protobuf code, run checks and build release binaries. `make build` builds the web client, embeds it in the control plane and writes `bin/control-plane` and `bin/agent`.

```sh
make proto
make lint
make test
make build
```

`make lint` runs buf lint, Go vet, Rust fmt/clippy (including a build without remote desktop) and the Svelte type-check. `make webui-dev` runs Vite on <http://localhost:5173> and proxies `/api` and session WebSockets to a control plane at `API_URL` (default `http://localhost:8080`).

### Web client hosting

- `make webui` builds `web/` into `control-plane/internal/webui/dist`; the next Go build embeds it.
- `WEBUI_DIR=<dir>` serves the client from a directory instead of the embedded copy.
- `DISABLE_WEBUI=true` turns off the web client and REST API while keeping gRPC and health endpoints available.
- The client stores the operator token in session storage, or local storage when **Keep me signed in** is ticked, and sends it only in the `Authorization` header.

### Custom builds with the builder

Create a profile, edit it, then build customized agent and remote-host binaries and deployment artifacts:

```sh
make builder-init
# edit builder/profile.json (or start from builder/profile.example.json)
make builder-build-all
```

Builder outputs:

- `build/<profile>/bin/remote-controller-agent`
- `build/<profile>/bin/control-plane`
- `build/<profile>/artifacts/agent/*`
- `build/<profile>/artifacts/remote-host/*`

Windows build profiles (`build.goos=windows`) emit `.exe` binaries automatically. The agent is compiled with Cargo for the matching Rust target: install it with `rustup target add`, or set `RC_CARGO`, for example to `cargo zigbuild`. Setting `agent.disabled_features: ["desktop"]` builds an agent without remote desktop and bakes that default into `AGENT_DISABLED_FEATURES`.

## Testing

Unit tests run with the normal Make targets. Integration tests in `control-plane/internal/store`, `grpcserver` and `webapi` require PostgreSQL; each test creates and drops its own database.

```sh
docker run -d --name rc-test-postgres -e POSTGRES_PASSWORD=postgres -e POSTGRES_DB=remote_controller \
  -p 127.0.0.1:55432:5432 postgres:16
export TEST_DATABASE_URL='postgres://postgres:postgres@127.0.0.1:55432/remote_controller?sslmode=disable'
make test
```

If `TEST_DATABASE_URL` is unset, those integration tests skip. Other focused checks:

- `make test-web` type-checks the Svelte client (`svelte-check`, warnings fail).
- `cd agent && cargo test --locked` runs the agent tests.
- CI runs the web type-check/build, control-plane build, agent release build, lint and tests (with race detection for the control plane).

## Repository layout

| Path | Contents |
| --- | --- |
| `proto/` | Protobuf contracts and `buf` generation config |
| `gen/proto/` | Generated gRPC/protobuf Go code |
| `agent/` | Rust daemon (tokio + tonic) |
| `control-plane/` | Go API, stream server, dispatcher, persistence, embedded web UI |
| `web/` | Svelte 5 + TypeScript operator console |
| `builder/` | Profile-driven custom build tool |
| `deploy/` | Docker Compose development stack and systemd unit |
| `scripts/` | Development helpers and certificate generation |
| `docs/` | Architecture, API, interactive access, runbook and threat model |
| `assets/` | Brand artwork and console screenshots |

## Known limitations

1. Live events are fanned out in-process: run a single control-plane replica (or use sticky sessions) until a shared broker is added.
2. Very large fleet optimizations such as agent list pagination in the web client and output compaction are not implemented.
3. The desktop (Wails) console was removed in favour of the web client.
4. Remote desktop supports X11 on Linux; pure Wayland sessions are not supported. The Windows backend is implemented but has not been compiled or tested on Windows yet.
5. Remote desktop has no on-screen indicator or consent prompt for the local user; sessions are audited.

## Documentation and brand

- [Architecture](docs/architecture.md)
- [Interactive access: desktop, terminal and files](docs/interactive.md)
- [REST, SSE and gRPC API](docs/api.md)
- [Operations runbook](docs/runbook.md)
- [Threat model](docs/threat-model.md)
- [Brand kit](assets/brand/README.md)
