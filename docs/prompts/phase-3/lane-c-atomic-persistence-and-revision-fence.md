# Phase 3 — Developer C: Atomic Persistence and Revision Fence

## Goal

Implement durable PostgreSQL/Web and File/Desktop persistence for the Plan domain and prove the cross-domain Revision Fence required by ADR-0045. This is the highest-risk lane. It must fail closed if any required mutable security-relevant writer cannot be included in the fence.

## Dependencies

Start implementation only after Developers A and B have published stable interfaces and their domain PRs are merged into `refactor` (or the user explicitly authorizes working against pinned PR commits). Do not guess their APIs or create temporary duplicate contracts.

## Read first

- ADR-0045 in full, especially the accepted Organization Revision Fence, File Revision Coordinator, idempotency, and Critical Audit reconciliation protocol.
- ADR-0043 and ADR-0044.
- ADR-0052 Phase 3 exit gates.
- Existing Target/Autonomy repositories, store composition, PostgreSQL and File backends, migrations, critical audit recorder, and all mutation entry points.

## In scope

1. Perform and document in the PR description (not a new permanent file) a writer inventory of every mutable fact that can affect authorization, effective policy, identity, ownership, delegation, or target scope. At minimum include Target Groups/ownership, Policy/Profile/Binding, Principal/Identity/CredentialBinding, Grants, Delegation, and all other applicable facts found in code.
2. Implement the Organization Revision Fence for PostgreSQL. All relevant mutations must update the fence in the same transaction as the domain write. Prefer database-enforced coverage where compatible with the existing schema; otherwise use a shared transaction helper and prove no writer path bypasses it. Include phantom create/delete coverage.
3. Implement a single shared per-store Revision Coordinator for File/Desktop. Target, Autonomy, identity/grant/delegation, and Plan writers must use the same coordinator. Hold the exclusive lock from before the durable mutation through confirmed durable completion. CommitPlan must use that same coordinator.
4. Implement Plan persistence against Developer B's storage-neutral ports for both PostgreSQL and File backends, preserving tenant scoping and immutable committed payloads.
5. Implement CommitPlan as one consistency boundary: verify the complete expected revision vector and Target Snapshot binding; verify all required fence coverage; atomically persist immutable Plan + unique tenant-scoped idempotency record. A missing/unverifiable source means unavailable/fail closed and no committed Plan.
6. Implement idempotency reconciliation exactly as ADR-0045: same key/same canonical request digest returns the original Plan only after confirming the original Critical Audit outcome; same key/different digest conflicts; unknown outcome returns `audit.ErrOutcomeUnknown`; never repeat the commit mutation blindly.
7. Critical Audit intent must be durable before commit. Plan + fence check + idempotency record commit atomically. Durable outcome follows. If outcome confirmation fails, return unknown and reconcile the original audit event on retry; do not return Plan as success prematurely.
8. Keep File guarantees explicitly single-process. Do not introduce a Desktop daemon or claim multi-process File coordination.
9. Add migration and storage contract tests as required. Preserve existing file format compatibility and migration/versioning conventions.
10. Add concurrency tests for all scenarios below. Tests must exercise real backends where feasible, not only mocked mutexes.

## Required concurrency and failure tests

- Writer completes before CommitPlan obtains fence → stale vector rejected.
- CommitPlan obtains fence first → concurrent writer cannot complete until Plan commit linearizes.
- Phantom Policy/Binding create and delete are fenced.
- Target Group and ownership change are fenced.
- Principal/Identity/CredentialBinding, Grant, and Delegation change are fenced.
- Every identified writer path increments the correct fence in the same durable transaction/critical section.
- Failure before durable commit leaves no committed Plan/idempotency success.
- Durable commit followed by lost/failed audit outcome returns `audit.ErrOutcomeUnknown`.
- Retry with same key reconciles the original Plan and original audit event without second mutation.
- Same key with different digest conflicts.
- Any File writer bypassing the shared coordinator makes commit unavailable/fail closed; add a regression test for bypass detection.
- Restart/reopen behavior preserves committed Plan and idempotency reconciliation.

## Hard boundaries

- No Kubernetes API calls or side effects.
- No Run/Step engine, scheduler, leases, retry worker, or autonomous execution.
- No shell/kubectl/script runner.
- No new long-running Desktop daemon or multi-process File guarantee.
- Do not weaken existing audit guarantees or convert unknown outcome into ordinary failure/success.
- Do not edit ADRs or create permanent architecture documents.

## File ownership / collision avoidance

Own persistence and storage integration only: `internal/store/**`, `internal/pgstore/**`, `internal/filestore/**`, relevant migrations, and their tests. Do not edit A/B domain packages, `internal/app/**`, transport handlers, frontend, or ADR files. If a change outside this allowlist is essential, stop and request coordination rather than silently expanding scope.

## Completion report

Report:
1. Complete writer inventory and how every source is fenced.
2. PostgreSQL linearization and same-transaction proof.
3. File coordinator wiring and single-process guarantee.
4. Idempotency + Critical Audit reconciliation state machine.
5. Concurrency/failure tests and exact commands/results.
6. Migration/compatibility impact.
7. Any source not covered (if any, explain why CommitPlan remains disabled).
8. PR link and head SHA.

Do not merge. This lane cannot declare success if any required writer path is outside the fence.
