# Goal verification

The backend verifies the single Deployment replica criterion supported by the
Goal planner. The proposal binds the criterion to the exact snapshot,
Deployment UID, catalog version, Action input and postcondition version.
The planner rejects additional actions, dependencies and waves before Plan
commit. Plan revalidation repeats the trusted observation and security checks.
Call `CheckGoalFeasibility` immediately before requesting an ordinary Run to
recheck the committed proposal against current facts. The Run's own dispatch
gates must still independently enforce all Action preconditions.

`Service.VerifyGoal` accepts an existing Run ID. Supply a tenant-scoped
`VerificationRuns` reader backed by the ordinary Run repository and the
authorized read-only `kubeobserve.Observer`. No Run is created or dispatched
by verification. The caller must be the Goal initiator with current Plan
read access. The Run must reference the committed Plan ID and digest, and its
Step and Attempt must match the planned Action and target.

Verification requires a resolved execution outcome and a fresh Kubernetes
read after the Step finished. The observer checks current access, ownership,
credential binding and target UID. The predicate compares the Deployment's
desired replica count with the Goal. It does not assert pod readiness.
Evidence contains the observation, source/version, timestamp and digest.
Each decision and its reason is appended to the durable Goal record.

Unavailable, stale, contradictory or unresolved evidence leaves the Goal in
`verifying`. Call `VerifyGoal` again with the same Run ID after reconciliation
or restart. A verified mismatch produces `failed`. A met criterion with a
successful Run produces `succeeded`; a met criterion with a resolved
non-successful Run produces `partially_succeeded`. Terminal decisions are
immutable. Verification never invokes an adapter or performs compensation.

PostgreSQL migration 0040 extends the existing Goal record guards and preserves
prior records. Its down migration refuses rollback once verification history
exists. The file store uses the same compare-and-swap boundary as planning.
Migration 0041 checks the appended verification document and its outcome
against the Goal state at the PostgreSQL boundary. The repository also
validates the decision and evidence digests on reads and writes.
