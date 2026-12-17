# Interactive access: desktop, terminal and files

Besides queued commands, operators can work on a connected agent directly from the browser:

| Feature | What it does | Agent capability |
|---|---|---|
| Remote desktop | Live view of a screen with mouse and keyboard control, several displays, quality and resolution controls | `desktop` |
| Terminal | A full interactive shell in a PTY (colours, resize, TUI programs) | `terminal` |
| Files | Browse, upload (drag and drop, folders), download (folders as zip), rename, copy, move, delete | `files` |

All three require the `operator` or `admin` role and an online agent that reports the capability. Agents report
their capabilities in `AgentIdentity.capabilities`; the web client only shows the tabs an agent offers. Every
open, close (with duration and bytes moved), file change, upload and download is written to the audit log.

## How a session is wired

Agents only ever dial out, so interactive traffic rides the same mTLS connection as commands:

```mermaid
sequenceDiagram
    participant B as Browser
    participant C as Control plane
    participant A as Agent
    B->>C: POST /api/v1/agents/{id}/sessions (bearer token)
    C-->>B: session_id + one-time ticket
    B->>C: WebSocket /api/v1/sessions/{id}/socket, first message {"ticket": ...}
    C->>A: OpenSession on the control stream
    A->>C: SessionStream (new gRPC stream), first frame attaches
    C-->>B: {"type":"ready"}
    B-->>A: binary = data, text = control JSON (relayed both ways)
```

1. **Reservation.** `POST /api/v1/agents/{id}/sessions` with `{"kind": "terminal" | "desktop", "params": {...}}`
   returns `{"session_id", "ticket", "expires_at"}`. Reservations are single use, bound to their kind and expire
   after 60 seconds.
2. **Socket.** The browser opens `GET /api/v1/sessions/{id}/socket` and sends `{"ticket": "..."}` as its first
   message within 10 seconds. No credential ever appears in a URL. The origin must be the control plane itself
   or one listed in `WEB_ALLOWED_ORIGINS`.
3. **Attach.** The control plane sends `OpenSession` to the agent, which opens a dedicated
   `AgentChannel.SessionStream` and attaches with the session id (the agent certificate must match the bound
   identity). The agent has 15 seconds to attach. At most 16 sessions run per agent.
4. **Relay.** Binary WebSocket messages map to `SessionFrame.data`, text messages to `SessionFrame.control`
   (JSON). The control plane sends `{"type":"ready"}` once attached and `{"type":"end","reason","error",
   "exit_code"}` when the agent ends the session.

WebSocket close codes: `4400` malformed request, `4401` ticket missing, wrong or expired, `4409` agent offline or
feature unavailable, `4429` too many sessions, `4502` the agent refused or failed, `4504` the agent did not attach
in time.

## Terminal

Parameters: `{"cols": 80, "rows": 24}`. The agent starts the user's login shell in a PTY with
`TERM=xterm-256color` in the home directory of the account the agent runs as. Data frames carry raw terminal
bytes both ways; the viewer sends `{"type":"resize","cols","rows"}`. Closing the view hangs up the shell
(SIGHUP to its process group, SIGKILL after 2 seconds). When the shell exits, the session ends with
`reason: "exited"` and its exit code.

## Files

File operations are plain HTTP calls; the control plane forwards them to the agent as `FileRequest`s.

| Method | Path | Description |
|---|---|---|
| GET | `/api/v1/agents/{id}/files?path=` | List a folder (empty path: the agent's home). Returns `path`, `parent`, `separator`, `home`, `roots`, `entries`, `truncated` (more than 20 000 entries). |
| POST | `/api/v1/agents/{id}/files/ops` | `{"op": "stat" \| "mkdir" \| "rename" \| "copy" \| "move" \| "delete", ...}`. Everything except `stat` is audited as `file.<op>`. |
| PUT | `/api/v1/agents/{id}/files/content?path=&overwrite=` | Streamed upload of the request body. `201` with `{path, size}`; `409 already_exists` unless `overwrite=true`. Missing parent folders are created. |
| POST | `/api/v1/agents/{id}/files/downloads` | `{"paths": [...]}` returns a single-use link (60 s). One file downloads as itself, anything else as a zip. |
| GET | `/api/v1/downloads/{id}` | Fetch a prepared download. The unguessable id is the credential, so the browser can save it natively. |

Paths are absolute in the agent's native syntax. Uploads are written to a hidden temporary file in the target
folder, flushed and renamed into place, so a reader never sees a half-written file and a cancelled upload leaves
nothing behind. Copies never overwrite: a clash becomes `name copy.ext`, `name copy 2.ext` and so on. Moving
falls back to copy-and-delete across file systems. Folders are zipped on the fly (already compressed formats are
stored, everything else is deflated) and links are kept as links.

Agent error codes map to statuses: `not_found` 404, `permission_denied` 403, `already_exists` 409,
`invalid_argument` 400, `busy` 429, `unsupported` / `unavailable` 409, anything else 502.

The browser client offers multi-select (click, Ctrl/Cmd+click, Shift+click and Shift+arrows), area selection by
dragging over empty space, drag and drop of files and folders from the operating system, drag-to-move onto folders
and breadcrumbs (Alt/Ctrl copies), copy/cut/paste between folders, inline rename (F2), keyboard navigation and
type-ahead, and an upload queue with three parallel uploads, progress, cancel and replace-or-skip on conflicts.

## Remote desktop

Parameters (all optional): `{"display": id, "quality": 10-95, "fps": 1-60, "scale": "auto" | "full" | "half",
"view_only": bool}`. Defaults: the primary display, quality 70, 30 fps, `auto` (half resolution on screens wider
than 1920 physical pixels).

### Pipeline

1. **Capture.**
   - On Linux the agent reads the X server's root window through MIT-SHM (shared memory, falling back to
     `GetImage`) and draws the pointer in from XFixes.
   - On macOS it uses a ScreenCaptureKit stream. On Retina screens, half resolution is produced by the compositor.
   - On Windows it uses DXGI desktop duplication.
2. **Diff.** Each frame is compared with the previous one in 64×64 tiles. Changed tiles are merged into
   rectangles: runs in a row, bridging one-tile gaps, then stacked up to four tiles high. An idle screen sends nothing.
3. **Encode.** Rectangles are JPEG-encoded in parallel on all cores, with 4:4:4 chroma from quality 85 so text
   stays sharp.
4. **Flow control.** The viewer acknowledges every frame once drawn. Capture pauses while three frames are
   unacknowledged, so a slow link lowers the frame rate instead of building up delay. After two seconds without an
   acknowledgement, frames are sent anyway.

### Wire format

Binary messages from the agent (little endian):

```text
u8 kind = 1 | u8 flags (bit 0: last message of the frame) | u32 seq | u16 count
count × ( u16 x | u16 y | u16 w | u16 h | u32 length | JPEG bytes )
```

Control messages from the agent:

- `{"type":"init","width","height","display","displays":[{id,name,x,y,width,height,scale,primary}],"quality","fps","scale","view_only"}`:
  sent first and whenever the frame size or display changes. A full frame follows.
- `{"type":"notice","message"}`: a non-fatal problem, such as input being unavailable.

Control messages from the viewer:

| Message | Meaning |
|---|---|
| `{"type":"ack","seq"}` | Frame `seq` was drawn. |
| `{"type":"refresh"}` | Send the whole screen with the next frame. |
| `{"type":"settings","quality"?,"fps"?,"scale"?,"display"?}` | Change settings live; the display, rate and scale restart capture. |
| `{"type":"pointer","x","y","buttons"}` | Pointer position in frame pixels; `buttons` is the DOM bit mask (1 left, 2 right, 4 middle, 8 back, 16 forward). |
| `{"type":"wheel","dx","dy"}` | Scroll by whole steps. |
| `{"type":"key","key","code","down","repeat"}` | A DOM `KeyboardEvent`. Printable keys are typed as characters, so the viewer's layout does not matter. |
| `{"type":"text","text"}` | Type a string (the viewer's "Type text…"). |
| `{"type":"release_all"}` | Release every held key and button (sent when the viewer loses focus). |

Input is ignored in `view_only` sessions. Keys and buttons still held when a session ends are released.

### Platform support and permissions

| Platform | Capture | Input | Notes |
|---|---|---|---|
| Linux (X11) | X server via MIT-SHM | XTEST | The agent needs `DISPLAY` and access to the X server (for example `XAUTHORITY`). Pure Wayland sessions are not supported; under XWayland only X11 windows are visible. |
| macOS | ScreenCaptureKit | CoreGraphics events | Grant **Screen & System Audio Recording** and **Accessibility** to the agent binary in System Settings → Privacy & Security. |
| Windows | DXGI desktop duplication | `SendInput` | The agent must run in the interactive user session (not as a session-0 service) to see and control the desktop. Not yet tested on Windows. |

Characters without a key on the remote layout (accents, symbols) are typed by binding them to spare key codes
(X11) or as Unicode input (macOS, Windows). On X11 the receiving applications must run in a UTF-8 locale: GTK
and shells in the POSIX locale silently drop non-ASCII input.

Without a display, an agent simply does not report the `desktop` capability. The development stack includes
`desktop-agent` (`dev-desktop-1`), a container with a virtual X display (Xvfb) and a small Xfce desktop, so the
feature can be tried without granting anything on the host.

### Performance

Diffing and encoding a full frame of dense text on a 16-core arm64 machine (macOS and Linux alike):

| Frame | Quality 40 | Quality 70 | Quality 90 | Unchanged frame |
|---|---|---|---|---|
| 1600×900 | 3.2 ms, 499 KiB | 3.2 ms, 691 KiB | 4.1 ms, 1058 KiB | 0.1 ms |
| 1920×1080 | 3.7 ms, 720 KiB | 3.7 ms, 998 KiB | 5.0 ms, 1528 KiB | 0.2 ms |
| 2560×1440 | 4.9 ms, 1280 KiB | 5.0 ms, 1774 KiB | 6.7 ms, 2717 KiB | 0.3 ms |

Real screens change in small regions, so frames are usually far smaller. Dragging a window over scrolling text on
the 1600×900 development desktop held 57–58 fps at the 60 fps limit (22–37 Mbit/s); an idle screen sends nothing.
Reproduce the numbers with
`cd agent && cargo test --release encode_benchmark -- --ignored --nocapture`.

## Configuration

| Setting | Where | Default | Meaning |
|---|---|---|---|
| `AGENT_DISABLED_FEATURES` | agent | empty | Comma-separated features this agent refuses: `desktop`, `terminal`, `files`. |
| `agent.disabled_features` | builder profile | `[]` | Bakes the default for `AGENT_DISABLED_FEATURES` into the binary. Listing `desktop` builds the agent without the `desktop` Cargo feature, so screen capture and input injection are not in the binary at all. |
| `WEB_ALLOWED_ORIGINS` / `--web-allowed-origins` | control plane | empty | Extra origins allowed to open session sockets (for example a separate web host). The control plane's own origin is always allowed. |
