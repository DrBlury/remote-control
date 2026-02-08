# Build Prompt - Remote Controller Polish, Missing Features, and Bug Fixing

Use this prompt with Codex to execute a full polish/reliability pass on the existing implementation in this repository.

---

## Prompt

You are continuing implementation of an existing project in this repository: **Remote Controller**.

The codebase already has agent/control-plane/console/builder modules and initial end-to-end behavior.  
Your job is to deliver a **production-grade polish pass** focused on:

1. correctness under reconnect/redelivery/cancel races,
2. missing critical runtime pieces,
3. hardening security defaults,
4. console build/runtime completeness,
5. builder and packaging quality,
6. test coverage for all critical fixes.

Do not stop at analysis. Implement code, tests, and docs until all acceptance criteria are met.

---

## Current known issues (must be fixed)

Treat the following as mandatory fixes with high priority:

1. **Console binary does not build** (`console` has `package main` without a `main()` entrypoint).
2. **Potential panic in presence registry** from sends racing with channel close.
3. **Redelivery while a job is already running can be misclassified as failure** (agent busy reject path + dispatcher handling).
4. **Cancel command does not actively cancel running agent process** (state is updated in DB but no cancel message is sent to online agent).
5. **Reconnect resume flow is incomplete** (`ResumeInstruction` is not acted on in the agent).
6. **mTLS/security defaults are too permissive for production** (control plane can run without TLS materials; enforce explicit dev-only opt-out).
7. **Frontend type-check is not clean** (`npm run check` fails due missing Svelte type declarations).
8. **CI misses important checks** (no console Go build, no frontend type-check).
9. **Builder profile defaulting prevents explicit jitter=0** (zero value is overwritten by default).

---

## Scope and priorities

### P0 - Reliability and correctness

Implement these first:

1. Fix duplicate/redelivery semantics so the same target is never failed due to transient duplicate delivery while already running.
2. Make registry send path safe under concurrent unregister/re-register; no panic allowed.
3. Implement true cancel propagation from control-plane API -> dispatcher/presence -> agent `CancelJob` handling.
4. Ensure reconnect reconciliation does not trigger duplicate execution or incorrect terminal state transitions.
5. Keep state transitions CAS-safe and deterministic under concurrent events.

### P0 - Console runtime completeness

1. Add proper Wails entrypoint (`console/main.go`) and wire `App` startup.
2. Ensure `cd console && go build ./...` succeeds.
3. Add missing frontend typing glue (for `.svelte` modules, env types, and any generated bindings assumptions).
4. Ensure `cd console/frontend && npm run check && npm run build` both pass.

### P0 - Security baseline

1. Enforce secure-by-default control-plane startup:
   - require TLS materials unless explicitly running in a documented dev mode flag.
   - if insecure/dev mode is enabled, log loudly and mark it clearly.
2. Keep agent mTLS enforcement strict and explicit.
3. Validate this behavior with tests.

### P1 - Dispatch/reconnect hardening

1. Implement robust retry strategy for assigned targets when send fails (offline/full queue/transient errors).
2. Improve resume instruction semantics:
   - reconcile local in-flight with server-known running list,
   - resolve mismatch policy clearly (resume, report terminal, or cancel stale).
3. Add stale presence handling (online -> stale/offline) based on heartbeat timeout.

### P1 - Builder and configurability polish

Builder exists; improve it to be operationally complete:

1. Preserve explicit zero values (e.g., reconnect jitter 0.0).
2. Add stronger profile validation:
   - duration parsing validation,
   - required path/URL/listen sanity checks,
   - clear error messages.
3. Improve cross-platform output naming (`.exe` on Windows targets).
4. Ensure builder artifacts fully cover customized **agent** and **remote host** deployment:
   - env files,
   - systemd units,
   - install scripts,
   - compose override.
5. Add/expand tests for profile parsing/defaulting/rendering/build argument composition.

### P2 - API/data model and operational quality

1. Revisit cancel semantics so final command status cannot regress unexpectedly.
2. Clarify idempotency behavior on payload mismatch for same key (return existing with clear semantics or explicit conflict error).
3. Expand metrics beyond request-level to include:
   - connected agents,
   - queue depth,
   - command terminal outcomes.
4. Improve docs/runbook for:
   - cancellation flow,
   - reconnect reconciliation behavior,
   - strict TLS/insecure dev mode behavior,
   - builder profile examples for real deployments.

---

## Implementation requirements

1. Keep protobuf contracts compatible when possible; if changed, regenerate code and update callers/tests/docs.
2. Do not remove existing working features.
3. Keep command idempotency and duplicate-delivery protection intact and stronger than before.
4. Preserve one-command-at-a-time default on agent unless explicitly made configurable with safe defaults.
5. Avoid introducing data races; add synchronization where required.
6. Keep structured logging and include correlation IDs on critical paths.

---

## Testing requirements (must add/extend)

Add or update tests to cover all critical fixes:

1. Redelivery while original execution is still running does not cause target failure and does not re-execute.
2. Registry send/unregister race cannot panic (unit/concurrency test).
3. Cancel command for online running target sends cancel envelope and agent process is actually terminated.
4. Reconnect with in-flight + completed checkpoint state leads to one terminal result only.
5. TLS enforcement mode tests:
   - secure mode requires cert/key/CA,
   - insecure mode only when explicit dev flag is set.
6. Builder tests for:
   - explicit zero jitter retention,
   - Windows output naming,
   - invalid profile rejection with clear messages.
7. Console build/type-check smoke:
   - Go build for console module,
   - frontend check/build in CI.

Where integration tests require Postgres, use existing `TEST_DATABASE_URL` pattern and skip gracefully if missing.

---

## CI and developer workflow updates

Update CI to include:

1. `make proto`
2. `make lint`
3. `make test`
4. `cd console && go build ./...`
5. `cd console/frontend && npm ci && npm run check && npm run build`

If command ordering or caching can optimize runtime, apply it.

---

## Acceptance criteria

All of the following must be true:

1. All P0 items are implemented and verified.
2. `make lint` and `make test` pass.
3. `cd console && go build ./...` passes.
4. `cd console/frontend && npm run check && npm run build` pass.
5. New/updated tests for the listed reliability/security paths exist and pass.
6. Docs reflect final behavior changes (especially cancel/reconcile/TLS/builder).
7. No regressions in idempotency, reconnect, and duplicate execution protection.

---

## Output format requirements for Codex

When done, provide:

1. A concise summary of fixes grouped by P0/P1/P2.
2. File-by-file change list.
3. Test commands run and outcomes.
4. Remaining risks (if any) with clear rationale.
5. Suggested next follow-up tasks only if truly needed.

