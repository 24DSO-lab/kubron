# ADR-0067: Exact workload scope and trusted Kubernetes owner chain

- Status: Accepted
- Date: 2026-12-04
- Scope: Phase 3 — Target and Trusted Plan Facts
- Related: ADR-0053, ADR-0055, ADR-0056, ADR-0062

## Context

A Workload policy or binding must be matched to the selected Kubernetes object without guessing from Kind or name. The prior Target snapshot did not preserve Kubernetes OwnerReferences, and the legacy autonomy `ScopeRef.Workload` is name-based and cannot prove workload identity.

## Decision

1. `ResolvedTarget.OwnerChain` stores the exact controller-owner chain nearest owner first. Each element is a full `TargetIdentity`, including cluster, GVK, exact API Resource, namespace/name, and UID.
2. The chain is collected only from Kubernetes OwnerReferences. Each reference is followed through the existing platform Reader, and the fetched object's UID must equal the reference UID. GVK-to-resource mapping uses the platform's explicit allowlist; Resource is never inferred from Kind.
3. `ScopeRef.WorkloadUID` identifies a workload by exact UID. The legacy `Workload` field remains readable but is not used to authorize or match a new Plan.
4. A Workload scope in another cluster or namespace is inapplicable and does not block resolution. For a scope in the selected cluster and namespace, an exact UID match against the selected object or its complete owner chain applies. Missing or ambiguous owner facts, or a legacy name-only scope, fail closed.
5. The owner chain is part of the immutable Target snapshot and therefore covered by its digest.

## Consequences

- Target readers must not fabricate owner identities. An inaccessible or ambiguous owner chain is represented as unavailable.
- Workload-scoped policy evaluation is exact and deterministic; no Kind/name heuristics are permitted.
- Existing Target and Autonomy records remain readable. No existing ADR is modified.
