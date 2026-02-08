# Deep Analysis Prompt - Remote Controller

Use this prompt with Codex for a full technical audit and remediation pass on this repository.

---

## Prompt

You are performing a deep, adversarial engineering analysis of this repository: **Remote Controller**.

Do not stop at review.  
If you find a defect, race, regression risk, or weak assumption, you must:
1. explain it with evidence,
2. implement a fix,
3. add/extend tests,
4. re-run validation and report results.

Assume this system is production-facing and security-sensitive.

---

## Primary goals

1. Validate **correctness under concurrency and failures**.
2. Validate **protocol/state-machine consistency** across agent, control-plane, and store.
3. Validate **security hardening** (TLS/mTLS, authn/authz, idempotency, input handling).
4. Validate **operational resilience** (reconnect, retries, heartbeats, liveness, cancellation).
5. Validate **build/release integrity** (console, builder, CI coverage).
6. Deliver a **clean final state** with no known critical risks.

---

## Deep analysis checklist

### A. Concurrency and race safety

1. Review lock ordering and channel lifecycle correctness.
2. Stress test register/unregister/send races.
3. Validate duplicate delivery + reconnect + cancel interleavings.
4. Run race detector on all modules (`go test -race ./...` per module).
5. Add tests for every race-prone path found.

### B. State-machine and idempotency correctness

1. Verify command + target status transitions are monotonic and CAS-safe.
2. Verify duplicate terminal events cannot regress state.
3. Verify idempotency behavior for:
   - identical payload,
   - payload mismatch,
   - agent-set mismatch.
4. Verify retry and redelivery cannot cause double execution.

### C. Reconnect/reconciliation semantics

1. Validate reconcile behavior for:
   - completed checkpointed jobs,
   - in-flight local jobs,
   - stale local jobs not known by server.
2. Ensure exactly one terminal outcome per target.
3. Ensure reconnect cannot silently lose cancellations.

### D. Cancellation end-to-end

1. Validate control-plane cancel API updates state correctly.
2. Validate active cancel envelope propagation to online agents.
3. Validate agent process-tree termination behavior.
4. Validate terminal status emission after cancellation.

### E. Security analysis

1. Verify TLS defaults are secure-by-default.
2. Verify insecure/dev mode requires explicit opt-in and is loudly logged.
3. Verify strict agent mTLS validation.
4. Verify authn/authz enforcement on all control API methods.
5. Verify correlation/audit trails are not skipped on critical operations.

### F. Operational metrics and liveness

1. Validate heartbeat-driven liveness transitions (`online -> stale -> offline`).
2. Validate connected agent, queue depth, and terminal outcome metrics.
3. Verify metrics are consistent with DB-backed truth.
4. Verify maintenance loops have bounded query timeouts and safe shutdown.

### G. Console + frontend + CI completeness

1. Verify `console` Go binary builds in normal and desktop-tag modes.
2. Verify frontend type-check and production build.
3. Verify CI runs proto generation, lint, tests, console build, and frontend checks.

### H. Builder and packaging quality

1. Validate profile parsing/defaulting semantics (including explicit zero values).
2. Validate profile validation quality/error messages.
3. Validate cross-platform output naming (Windows `.exe`).
4. Validate rendered deployment artifacts are complete and internally consistent.

---

## Required validation commands

Run and report outcomes for all:

1. `make proto`
2. `make lint`
3. `make test`
4. `cd agent && go test -race ./...`
5. `cd control-plane && go test -race ./...`
6. `cd console && go build ./...`
7. `cd console && go build -tags desktop ./...`
8. `cd console/frontend && npm ci && npm run check && npm run build`

If any command fails, fix root cause and rerun until green.

---

## Implementation rules

1. Do not break existing working behavior.
2. Prefer minimal, surgical fixes with strong tests.
3. Keep protobuf/API compatibility unless change is truly required.
4. If proto changes occur, regenerate code and update all callers/tests/docs.
5. Keep logs structured and include correlation IDs on critical paths.

---

## Required output format

Return all of the following:

1. **Findings first**, ordered by severity, with file/line references.
2. **Fixes applied** for each finding.
3. **New/updated tests** and what each test proves.
4. **Exact commands run** and pass/fail results.
5. **Residual risks** (only if truly unresolved) with rationale.
6. **Short next steps** only if needed.

