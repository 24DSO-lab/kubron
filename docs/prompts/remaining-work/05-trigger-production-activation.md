# 05 — Trigger Production Activation and Acceptance

Complete production readiness of the existing Trigger ingress, durable Inbox and worker. Do not rewrite them.

1. Inspect Trigger README, ingress, PostgreSQL store, worker, AutonomousService and current production composition.
2. Verify Source registry → ingress → durable Inbox → worker → ReceiptProcessor wiring.
3. Prove ingress and worker share the intended PostgreSQL store and transaction boundaries.
4. Resolve Source, ServicePrincipal, Mapping and Target facts only from trusted server-side sources.
5. Require explicit Organization-to-ServicePrincipal configuration.
6. Worker must not possess Runner/Action-adapter capability and must not execute Kubernetes Actions itself.
7. Plan creation must use AutonomousService and retain complete provenance, revision and fencing evidence.
8. Verify receipt processing and Plan commit idempotency, lease/fencing and transaction semantics.
9. Enable worker only when all required dependencies and configuration are present; missing dependencies fail closed with an observable disabled reason.
10. Until #04 is accepted and implemented, positive mutating execution remains blocked. Keep production Action allowlist empty.
11. Add metrics, diagnostics and safe recovery after restart.

Tests: full ingress-to-receipt path, duplicate/conflicting digest, invalid signature, revoked Source, expiry, lease takeover, worker crash, commit ambiguity, repeated processing, missing config/facts and revocation during processing. Prove denial does not create an executable Run.

Deliver production-readiness evidence and fixes, distinguishing verified behavior from disabled-by-design behavior.
