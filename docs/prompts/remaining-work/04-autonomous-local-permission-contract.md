# 04 — Autonomous Local Permission Contract (ADR-0077)

Resolve the security blocker preventing a legitimate positive Autonomous execution path. This is a security-contract task, not permission to enable production Actions.

Current constraint: the candidate mutating Action requires `RequiredLocalPermissions: operate`; an Autonomous ServicePrincipal cannot satisfy this using the current model. Action Grant is not a substitute. Production Action allowlist remains empty.

1. Audit every enforcement point: resolver, Plan commit, Run creation and dispatch boundary.
2. Produce a final ADR-0077 proposal defining Organization-scoped grant of an existing `auth.Permission` to a specific ServicePrincipal, bounded by cluster/Team scope.
3. Specify revision, expiry, revocation, Critical Audit, Organization revision fence and inclusion in Plan revision vector.
4. Preserve interactive-user `operate` semantics. Never infer permission from Action Grant, initiator, Organization Admin, credentials or ServicePrincipal existence.
5. If and only if the contract is accepted, implement it using existing authorization and revision-fenced persistence.
6. Revalidate at resolve, commit, Run creation and immediately before dispatch.
7. Revocation, expiry or scope change must invalidate stale plans/runs.
8. Do not enable any production mutating Action in this task.

Tests: absent/expired/revoked grant; wrong principal/cluster/Team/permission; stale revision; concurrent revoke vs dispatch; Action Grant without local permission and vice versa; all enforcement points.

Do not mark ADR-0077 Accepted yourself. Do not implement a security relaxation based on a Proposed ADR. Deliver the ADR proposal and evidence; implementation follows only an accepted contract.
