# 14 — Integrated Acceptance, Upgrade and Release Readiness

Run after applicable implementation assignments are complete.

## Scope

Desktop Scheduler; Desktop configuration writes; Team ownership/visibility; accepted Autonomous permission contract and Trigger activation; Parent/Child Runs; per-cluster identity; waves/concurrency/blast radius; cancellation/recovery/aggregate outcomes; Goal planner/verification if ADR-0051 is accepted.

## Requirements

1. Test integrated user journeys, not only isolated unit tests.
2. Exercise File and PostgreSQL backends wherever supported.
3. Test PostgreSQL 16 with independent connections and competing processes.
4. Prove in-place upgrade from prior production schema with retained data; clean install is not upgrade evidence.
5. Verify migration ordering, upgrade behavior and recovery from interrupted upgrade; document downgrade policy.
6. Verify Windows/macOS/Linux Desktop release packaging. OS Vault is already accepted; reopen only for a reproducible defect.
7. Verify Desktop without Web Server, process ownership and restart recovery.
8. Verify Web HA with multiple replicas.
9. Test Organization/Team authorization and tenant isolation.
10. Inject DB outage, process crash, lease loss, stale revision, commit ambiguity, network loss and Unknown side effects.
11. Prove Unknown never causes blind redispatch.
12. Run full CI, CodeQL, race, lint, frontend tests, E2E, migration tests and release builds.
13. Do not weaken security jobs or checks to obtain green CI.
14. Report exact tested SHA, CI run links, platforms, scenarios and limitations.
15. Explicitly separate verified results from unverified items.

Security acceptance: production Action allowlist stays empty until each Action passes its own security gate; no `operate` bypass; ServicePrincipal never inherits initiator rights; Parent has no Execution Identity; cross-Team delegation is independently checked; Goal has no privileged path; missing/stale/Unknown evidence denies or requires reconciliation.

Deliver an evidence-based acceptance report and a precise remaining-defects list. Do not claim release readiness for untested platforms or scenarios.
