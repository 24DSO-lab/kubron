# Goal planning

The Task 12 backend is in `internal/goal`. It accepts a typed Goal and
constructs a Proposal for one exact Deployment replica change. Other outcomes,
multiple targets, arbitrary dependency graphs and Autonomous mode are rejected.
The principal selector is an explicit operator selection outside the Goal
schema. The existing Plan facts resolver independently resolves its identity,
grants, delegation, ownership and policy.

The planner reconstructs the Action inputs from the desired replica count and a
fresh trusted observation. It validates the exact catalog versions and input
digest, binds the target snapshot and postcondition, and checks the intersection
of Goal and validated profile limits. A supplied Proposal must match the
reconstruction. Evidence references from the caller are retained for provenance
and never establish a precondition. The read-only Kubernetes observer in
`internal/goal/kubeobserve` uses the existing technical identity provider and
grant evaluator. Its target authorization callback must enforce the current
actor's cluster permissions.

The service persists the immutable Goal, Proposal, profile and security
fingerprints, and the ordinary Plan correlation. It creates and commits a Draft
through the existing Plan service. Approval remains a separate Plan decision.
An uncertain commit is reconciled with the original idempotency key. A change to
the bound facts blocks a new commit. File storage uses the shared process lock
and revision coordinator. PostgreSQL uses owner-scoped rows, row locking and
database guards.

## Deployment dependencies

The shipped catalog has no calibrated cost units and the repository has no
validated Capacity Profile source. No profile or cost is synthesized from the
candidate numbers in ADR-0043. A deployment must supply a trusted, applicable
and revocation-aware profile source, a read-only observer with cluster
authorization, and catalog definitions with reviewed cost units. Until then,
mutating planning fails closed. Legacy catalog definitions keep their existing
digests when cost units are absent. New cost-bearing definitions require normal
catalog versioning and review of exact-version Plan eligibility.

The current planner also rejects policy budget rules it cannot prove and enforce
at planning time. The ordinary Plan and execution gates remain responsible for
their own checks. Task 12 supplies no dispatch, Run, Step, Runner, verifier,
trigger, adapter invocation or production write allowlist.

Migration 0039 stores Goal planning history for PostgreSQL and refuses rollback
when records exist. Existing Plan records and catalog digests are unchanged.
PostgreSQL integration tests require `KUBRON_TEST_DATABASE_URL` pointing to the
project's disposable test database.
