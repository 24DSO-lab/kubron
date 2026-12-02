# Phase 3 — Developer D: Application Integration and End-to-End Workflow

## Goal

Integrate the Typed Action Catalog, Plan/Approval domain, and atomic persistence into the existing Kubron Web and Desktop application composition. Deliver the Phase 3 user-facing planning/approval workflow without executing Actions.

## Dependencies

Start after A and B domain contracts are stable. Final persistence wiring and end-to-end acceptance must target Developer C's merged implementation. Do not invent temporary interfaces or duplicate domain logic. If parallel development is needed, pin exact A/B/C PR commits and keep integration changes isolated.

## Read first

- ADR-0043, ADR-0044, ADR-0045 in full.
- ADR-0052 Phase 3 scope and exit gates.
- Existing app/session composition, HTTP/API conventions, frontend patterns, Desktop integration, RBAC/access checks, Target/Autonomy services, and integration/E2E test infrastructure.

## In scope

1. Wire catalog, Plan, Approval, and CommitPlan services through the existing application composition for both Web/server and Desktop/File paths.
2. Ensure Web and Desktop use the correct persistence backend and tenant/local ownership semantics. Do not introduce a new daemon or change Desktop lifecycle.
3. Expose only the minimum API/use cases needed to:
   - inspect available trusted Action definitions and schemas;
   - validate/preview typed inputs and resolve targets;
   - create/update a non-durable Draft;
   - commit a Draft through the atomic CommitPlan path;
   - read immutable committed Plans;
   - append/read Approval decisions according to backend policy and access rules.
4. Enforce authorization and tenant scope server-side. Never trust client-supplied Organization/Team ownership, policy decision, risk, quorum, approver identity, Execution Identity, revision vector, or Target Snapshot.
5. Ensure Draft/Preview is clearly non-durable and cannot be approved or executed. Committed Plan payload is immutable. Approval binds exact Plan ID + digest and never grants execution permission.
6. Preserve Critical Audit ordering and surface `audit.ErrOutcomeUnknown` without presenting a success-shaped Plan or prompting a blind retry. Retry must use the same idempotency key and reconciliation path.
7. Provide a clear UI/API distinction between validation errors, stale revision/conflict, forbidden, unavailable/fail-closed, and unknown audit outcome. Do not leak cross-tenant resource existence.
8. Add Web and Desktop integration tests for the full Phase 3 lifecycle, including restart/reopen for File persistence and concurrent stale Draft commit where test infrastructure allows.
9. Add a negative end-to-end assertion that no Phase 3 route or UI action can trigger Kubernetes mutations, Run/Step creation, scheduler/lease acquisition, or execution adapters.
10. Keep user-facing terminology consistent with existing Kubron product language; do not add unrelated product redesign.

## Hard boundaries

- Absolutely no Kubernetes mutations or Action execution.
- No Run/Step engine, scheduler, leases, retries/background workers, autonomous execution, or daemon.
- No arbitrary shell/kubectl/script input or execution.
- No weakening of RBAC, policy, identity, ownership, target resolution, audit, or tenant isolation.
- Do not add a generic plugin runtime or user-managed Action catalog.
- Do not edit ADRs or create permanent architecture documents.

## File ownership / collision avoidance

Own application composition and integration only: `internal/app/**`, existing transport/API handler packages, Web frontend paths required for the workflow, Desktop integration paths required for the workflow, and corresponding integration/E2E tests. Do not edit A/B domain packages or C persistence/migration files. Do not edit ADRs. If a shared contract needs correction, raise it with the owning lane instead of editing its files.

## Required tests and quality gates

- Web/server and Desktop/File composition both construct the same domain behavior over their respective backends.
- Draft → preview/validation → CommitPlan → immutable Plan read → append-only Approval → effective approval read.
- Authorization and tenant isolation for every read/write endpoint.
- Client cannot forge owner, risk, policy, quorum, approver, target snapshot, execution identity, or revisions.
- Stale revisions and unavailable fence fail closed.
- Unknown Critical Audit outcome is represented distinctly and safely.
- Desktop restart/reopen preserves Plan/Approval state.
- No execution path, Kubernetes mutation, Run/Step, scheduler, lease, or mutating adapter can be reached.
- Run all relevant backend/frontend/desktop tests, typecheck, lint, E2E, and security checks available for touched areas.

## Completion report

Report:
1. Composition/API/UI surfaces changed.
2. Web vs Desktop backend behavior and ownership semantics.
3. Authorization/audit/error mapping.
4. E2E coverage and negative proof of no execution.
5. Exact test commands/results.
6. Dependencies or contract gaps found.
7. PR link and head SHA.

Do not merge. Do not delete this prompt until the entire Phase 3 implementation is accepted and ADR statuses are updated.
