# ADR-0068: Per-action autonomy provenance and restrictive Plan composition

- Status: Implemented (2026-12-26)
- Date: 2026-12-04
- Scope: Phase 3 — Trusted Plan Facts
- Related: ADR-0062, ADR-0056, ADR-0057

## Context

ADR-0062 requires every Action in a multi-Action Operation to be evaluated independently and the operation result to be composed restrictively. A single operation-level list of policy references is not enough to explain which policy/profile/binding revisions affected each Action.

## Decision

1. The resolver evaluates every exact Action ID/version in Operation order using its own catalog facts, inputs, action scope, and applicable Policy/Profile/Binding set.
2. Each `ActionPolicyDecision` carries its own complete Policy/Profile/Binding `(Ref, Revision)` sets in addition to the evaluator result, risk, effective constraints, reasons, and unknown inputs.
3. The operation-level reference lists are the exact union of per-Action references. A repeated Ref with a conflicting revision is unavailable and fails closed.
4. The operation-level decision is restrictive: any disallowed Action makes the Operation disallowed; the effective mode is the lowest mode, risk is the maximum action risk, risk ceiling is the minimum, approvals and requirements are unioned, allowed actions are intersected, denied actions and budgets are accumulated, and allowed time windows are intersected. An empty time-window intersection fails closed.
5. The selected TargetSnapshot currently binds one exact object. Every Action in that Operation must independently validate against that same object; an Action requiring a different target is rejected rather than evaluated against an unbound target.
6. Action decisions are canonicalized by exact Action ID/version, and all reference sets are canonicalized. This keeps Plan digests deterministic.
7. Per-Action Policy/Profile/Binding references are additive fields on `PolicyDecision` version 1. Existing version-1 decisions without per-Action references remain readable; new resolver output populates the complete per-Action reference sets and the operation-level reference union.
8. The Plan file store uses format version 2 for the additive fields; readers continue to accept version-1 Plan documents. The PolicyDecision contract itself remains version 1.

## Consequences

- The resolver cannot stop after the first Action or silently discard later results.
- Every Action's policy provenance is auditable without guessing from the operation-level union.
- No Kubernetes execution or action scheduling is introduced.
