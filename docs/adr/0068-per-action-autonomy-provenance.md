# ADR-0068: Per-action autonomy provenance and restrictive Plan composition

- Status: Accepted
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
8. The extended per-Action provenance is `PolicyDecision` version 2. Version-1 single-Action decisions remain readable; version-1 multi-Action decisions are rejected because that shape was never emitted by the production resolver.
7. Existing single-Action version-1 Plans without per-Action reference lists remain readable. New resolutions emit version-2 decisions and populate per-Action references; existing version-1 single-Action decisions remain readable.

## Consequences

- The resolver cannot stop after the first Action or silently discard later results.
- Every Action's policy provenance is auditable without guessing from the operation-level union.
- No Kubernetes execution or action scheduling is introduced.
