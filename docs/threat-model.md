# Threat Model

## Assets

1. Command payloads and outputs
2. Agent identity and certificates
3. Operator credentials and roles
4. Audit trail integrity
5. Interactive access to managed hosts: shells, files, and the screen and input of the logged-in user

## Threats

1. Unauthorized operator command submission.
- Mitigation: OIDC JWT validation (or dev token in local mode) + RBAC checks + audit records.

2. Rogue agent impersonation.
- Mitigation: mTLS with client cert verification; each agent id is bound to its certificate fingerprint on first
  connect (trust on first use), so another valid certificate cannot take over an existing agent id. Admin-only,
  audited reset for certificate rotation.

3. Replay / duplicate execution after reconnect races.
- Mitigation: idempotency keys, target CAS transitions, local checkpoint dedup.

4. Data tampering in transit.
- Mitigation: TLS 1.3 transport encryption.

5. Excessive output causing resource exhaustion.
- Mitigation: bounded chunk size and server-side persisted sequencing; the web client caps rendered output and offers a download instead.

6. Operator token theft through the browser.
- Mitigation: tokens are sent only in the `Authorization` header (never in URLs or cookies, so no CSRF surface),
  stored in session storage unless the operator opts in to "remember me", strict CSP (`default-src 'self'`, no
  inline script), output rendered as text (never HTML). `operator:<id>` impersonation tokens require insecure dev mode.

7. Token interception on the HTTP listener.
- Mitigation: `HTTP_TLS_CERT_FILE`/`HTTP_TLS_KEY_FILE` for HTTPS, or a TLS-terminating proxy; the server warns at
  startup when serving the web client over plain HTTP.

8. Event-stream abuse (slow or many SSE clients).
- Mitigation: authenticated streams, bounded per-subscriber buffers that drop to `resync` instead of blocking,
  periodic re-authentication of long-lived streams.

9. Hijacking an interactive session or a download link.
- Mitigation: the browser never puts its token in a URL. Opening a session returns a reservation id and a random
  ticket; the WebSocket sends the ticket as its first message. Tickets and download links are single-use, expire
  after 60 s and are compared in constant time. The WebSocket upgrade checks `Origin` against the serving origin
  (plus `WEB_ALLOWED_ORIGINS`), which blocks cross-site WebSocket hijacking.

10. Operators reaching more of a host than intended.
- Mitigation: terminal, files and desktop require the `operator` role; every session open/close and every file
  change or download is audited with the operator id. Agents refuse features listed in `AGENT_DISABLED_FEATURES`
  and a build profile can compile remote desktop out entirely (`agent.disabled_features: ["desktop"]`). On macOS
  the OS additionally requires the Screen Recording and Accessibility grants.

11. File operations clobbering data.
- Mitigation: uploads stream into a temporary file next to the destination and are moved into place only when
  complete; existing files are kept unless the operator chooses Replace; rename and move refuse to overwrite and
  copies pick a free name (`name copy.ext`).

12. Resource exhaustion through sessions.
- Mitigation: at most 16 concurrent sessions per agent (`4429` beyond that); one gRPC stream per session so a busy
  session cannot starve command dispatch; the desktop stream is flow-controlled by viewer acknowledgements
  (3 frames in flight), so a slow viewer lowers the frame rate instead of growing buffers.

## Residual risks

1. Dev token mode is not production-safe (disable it with `DEV_OPERATOR_TOKEN=` or by configuring OIDC/a tokens file).
2. No command allowlist/denylist policy enforcement yet.
3. No tamper-evident audit chaining yet.
4. Static operator tokens do not expire; rotate them by editing the tokens file and restarting.
5. Trust on first use: the very first certificate presented for a new agent id is accepted.
6. Interactive sessions act with the agent's OS permissions (often root or SYSTEM); there are no per-path or
   per-operator file restrictions.
7. Remote desktop shows the local user no indicator or consent prompt; the audit log is the only record. Disable or
   compile out the feature where that is not acceptable.
8. Interactive session content (keystrokes, screen, file data) is not recorded, only that a session happened.
