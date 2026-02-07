# Threat Model

## Assets

1. Command payloads and outputs
2. Agent identity and certificates
3. Operator credentials and roles
4. Audit trail integrity

## Threats

1. Unauthorized operator command submission.
- Mitigation: OIDC JWT validation (or dev token in local mode) + RBAC checks + audit records.

2. Rogue agent impersonation.
- Mitigation: mTLS with client cert verification and fingerprint binding.

3. Replay / duplicate execution after reconnect races.
- Mitigation: idempotency keys, target CAS transitions, local checkpoint dedup.

4. Data tampering in transit.
- Mitigation: TLS 1.3 transport encryption.

5. Excessive output causing resource exhaustion.
- Mitigation: bounded chunk size and server-side persisted sequencing.

## Residual risks

1. Dev token mode is not production-safe.
2. No command allowlist/denylist policy enforcement yet.
3. No tamper-evident audit chaining yet.
