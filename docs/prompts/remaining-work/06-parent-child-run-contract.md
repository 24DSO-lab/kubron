# 06 — Parent Run / Child Run Domain Contract

Implement durable multi-cluster orchestration using accepted ADR-0048.

1. Audit existing Run, Plan, Run Engine, File/PostgreSQL persistence and relevant ADRs.
2. Parent Run is a distinct aggregate, not a normal executable Run with a fake Plan; `durable_runs.plan_id` remains mandatory for executable Runs.
3. Parent owns immutable orchestration manifest, child-slot references and aggregate lifecycle.
4. Manifest defines child slots, cluster scopes, waves, dependencies, gates, concurrency/blast-radius limits and failure policy.
5. Persist parent-child links and tenant-scoped idempotency.
6. Create Parent and manifest atomically.
7. Parent has no Kubernetes Execution Identity and never passes credentials to children.
8. Every child is an ordinary executable Run with its own Plan, Approval and Execution Identity.
9. Parent owner scope does not grant visibility or authority over foreign Team-owned child resources.
10. Implement durable coordinator lease, fencing, claim, recovery and reconciliation.
11. Coordinator only creates/coordinates child Runs; existing Run Engine executes child Steps.
12. No second Run Engine or parallel Action state machine.

Test idempotency, duplicate child slot, crash/restart, lease takeover, stale coordinator, child creation failure, cross-Team visibility, PostgreSQL concurrent claims and File backend recovery.

Deliver domain contract, persistence, tests and API handoff for #07–#10.
