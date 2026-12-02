# Phase 3 — Developer B: Immutable Plan and Approval Domain

## Goal

Implement the Plan and Approval domain lifecycle defined by ADR-0044. This lane owns domain types, validation, state transitions, and storage-neutral service contracts. It does not implement database/file persistence, Revision Fence, application wiring, or Action execution.

## Read first

- ADR-0044 (including the Phase 3 lifecycle clarification).
- ADR-0043 for exact catalog and normalized Action inputs.
- ADR-0045 for CommitPlan consistency, idempotency, and Critical Audit requirements.
- ADR-0052 for Phase 3 scope and exit gates.
- Existing identity, target, autonomy, audit, and domain service patterns in `refactor`.

Accepted ADRs are normative. Do not invent a weaker interpretation where a contract is difficult to implement.

## In scope

1. Implement a Plan domain package using repository conventions.
2. Distinguish mutable Draft/Preview from a durable committed Plan. Draft is not durable authorization, cannot be approved, and cannot be executed.
3. Define the immutable committed Plan payload. It must bind at least:
   - canonical normalized inputs and digest;
   - exact Action/Operation IDs and versions;
   - Catalog Version and schema/canonicalization versions;
   - immutable Target Snapshot reference/content binding;
   - Execution Identity references (not secret material);
   - initiator/trigger provenance;
   - complete revision vector including the Revision Fence;
   - backend policy decision, risk, approval requirements, and expiry constraints.
4. Define deterministic Plan canonicalization and digest. Do not include secrets or mutable presentation-only fields.
5. Define Approval as separate append-only decisions/events tied to exact Plan ID + digest. Support approve/reject/revoke/expire history without rewriting prior decisions. Derive effective approval state using backend requirements, quorum, and separation-of-duties rules.
6. Approval is not a grant, credential, capability token, or permission to cause side effects. A committed/approved Plan remains non-executable in Phase 3.
7. Enforce tenant/owner scoping in domain service contracts and reject cross-tenant references. Client-supplied owner/organization scope is never trusted; follow existing trusted ownership resolution patterns.
8. Define the storage-neutral interfaces needed by persistence lane C: create/read Draft as appropriate, atomic CommitPlan request/result, idempotency lookup/reconciliation, append Approval decision, tenant-scoped reads. Make contracts explicit about CAS, conflicts, not-found, unavailable, and unknown audit outcome.
9. Keep authorization and critical audit as explicit injected ports/dependencies; do not silently bypass them. Follow existing service ordering: validate → authorize → durable audit intent → atomic mutation/commit → confirmed audit outcome. If an outcome is unknown, surface the repository's `audit.ErrOutcomeUnknown` semantics and never return a success-shaped Plan.
10. Consume Developer A's catalog API through a narrow read-only dependency. Do not duplicate catalog definitions or create a circular import.
11. Add domain and contract tests, including immutable payload, wrong digest, append-only approval, quorum/separation-of-duties, tenant isolation, and idempotency key/digest behavior at the domain boundary.

## Hard boundaries

- No Kubernetes API calls or mutations.
- No execution adapters, Run/Step engine, scheduler, leases, retries, or background workers.
- No arbitrary command/shell/kubectl/script support.
- No durable persistence implementation or migrations; that belongs to Developer C.
- No app/HTTP/UI wiring; that belongs to Developer D.
- No ADR edits or permanent architecture documents.

## File ownership / collision avoidance

Own only the new Plan domain package and its tests. Do not edit `internal/store`, `internal/pgstore`, `internal/filestore`, `internal/app`, transport handlers, frontend, or ADR files. Do not modify Developer A's catalog package. If a shared type is genuinely needed, agree on the smallest interface with A and document it in the PR; do not edit the same file concurrently.

## Interface coordination

Developer C implements persistence against the storage-neutral contracts you publish. Keep persistence interfaces free of PostgreSQL/File implementation details. Publish exported types, methods, errors, and concurrency semantics in the PR description. Coordinate API compatibility with A and C before finalizing.

## Required tests and quality gates

- Draft cannot be approved or executed.
- Committed Plan payload is immutable and digest-bound.
- Approval events are append-only and bind exact Plan ID + digest.
- Reject stale/mismatched Plan digest, Target Snapshot, revision vector, identity/policy binding, or approval scope.
- Enforce quorum and separation of duties from trusted backend requirements, not client input.
- Same tenant + idempotency key + same request digest resolves to the same Plan; same key + different digest conflicts.
- Unknown/uncertain critical audit outcome returns `audit.ErrOutcomeUnknown`, never success.
- Tenant isolation and authorization-before-audit/write behavior.
- Run relevant Go tests, race tests where applicable, `go vet`, and repository formatting/lint commands for touched packages.

## Completion report

Report:
1. Files changed and public API / storage ports.
2. Plan and Approval lifecycle/state model.
3. Canonicalization/digest and idempotency semantics.
4. Authorization/audit integration contract.
5. Tests/commands and exact results.
6. Exact dependencies required from A/C and unresolved issues.
7. PR link and head SHA.

Do not merge. Do not delete this prompt until the entire Phase 3 implementation is accepted and ADR statuses are updated.
