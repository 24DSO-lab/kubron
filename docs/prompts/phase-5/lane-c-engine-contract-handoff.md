# Phase 5 Lane C — Engine contract handoff (Lane B / D / E)

Status: shared contracts implemented; provider wiring intentionally pending. This document is the integration handoff for the Lane C PR.

## Scope and invariants

- No Phase 4 persistence fields, schema, state machine, lease/fencing, cancellation, Critical Audit or recovery semantics are changed.
- engine.Run now carries a transient projection of existing durable Run provenance. The source remains internal/run.Run; no storage schema change is made.
- The production registry remains production.Production() with zero entries. kubernetes.deployment.scale@1 is not registered and no production mutating adapter is wired.
- Shared Engine and shared SecurityGate remain the only execution path for Web and Desktop.
- No changes are made to internal/k8s/**, runtime providers, Plan/Approval contracts or Action Catalog.

## Explicit Assisted request — existing provenance is sufficient

The existing immutable Run already stores initiator, complete Plan provenance (trigger kind/ref/time), requested_by (part of the canonical CreateRun request digest), exact owner, Plan ID/digest and creation time.

The existing App.CreateRun application boundary derives RequestedBy from the backend auth.Current() principal (not an RPC argument), checks the authenticated user and operate permission, then calls CreateRunService. CreateRunService invokes the trusted backend RunAuthorizer for RequestedBy before persisting a Run, validates the exact committed Plan and stores provenance atomically with the Run. The Engine projection previously dropped these fields; Lane C now copies them from the domain Run without adding persistence.

engine.ValidateAssistedRun(run, plan) is called by the shared SecurityGate and requires:

1. exact Run owner, Plan ID and Plan digest;
2. Run provenance exactly equals the immutable committed Plan provenance;
3. Run initiator equals the Plan initiator;
4. authenticated requester equals the initiator;
5. trigger is one of user, manual or api;
6. Plan provenance timestamp is not later than Run creation.

Schedule, timer, event, autonomous and unknown trigger kinds fail closed. The worker uses persisted provenance and does not require an active browser/HTTP session.

Runtime integration requirement: Web and Desktop CreateRun application boundaries must continue resolving RequestedBy from their trusted authenticated principal/session, never from a client-supplied actor field. The existing authorizer must validate that actor at creation. A Run whose requester differs from the Plan initiator is blocked by the shared gate; no new client boolean or persistence field is permitted.

## Plan-bound Kubernetes RBAC — shared contract

Engine API:
- engine.PlanBoundKubernetesRBACReviewer
- engine.PlanBoundKubernetesRBACRequest
- engine.PlanBoundKubernetesRBACReview
- engine.ValidatePlanBoundKubernetesRBACReview
- engine.RequiredDeploymentScalePermissions(namespace)

Before RBAC review, the shared SecurityGate also requires a version-1 policy decision whose top-level and exact per-Action decision are both Assisted, Allowed and MutatingAllowed, with no unknown inputs and the Action allowed by effective constraints. Observe, Autonomous, legacy/incomplete policy decisions and denied Actions fail closed. A distinct human approval with quorum at least one is also mandatory.

The shared SecurityGate receives the reviewer through securitygate.Config.KubernetesRBAC. If it is absent, errors, returns a partial/ambiguous review, or any required permission is denied, the gate denies. The reviewer is invoked during both initial and final SecurityGate revalidation.

The reviewer MUST:

1. resolve the exact technical identity from the committed Plan;
2. resolve the exact credential binding reference, binding revision and credential-store version;
3. construct a Kubernetes client only from that exact Plan-bound credential;
4. resolve the Plan target snapshot by exact reference and digest, prove cardinality exactly one, and obtain its exact namespace/name/UID;
5. use that client for SelfSubjectAccessReview (or equivalent effective authorization review), not an initiator credential, active interactive connection, default kubeconfig or service account;
6. independently report all five exact checks below, including each individual Allowed result.

| API group | Resource | Verb |
|---|---|---|
| apps | deployments | get |
| apps | deployments/scale | get |
| apps | deployments/scale | update |
| autoscaling | horizontalpodautoscalers | get |
| autoscaling | horizontalpodautoscalers | list |

Every check is namespaced to the exact namespace from the Plan-bound target snapshot. The returned review must echo the exact owner, Plan ID/digest, Action ID/version, ClusterID, principal reference/revision, credential binding reference/revision/version, target snapshot ref/digest and exact Deployment identity. TargetCount must equal one. No credential bytes may enter the Engine contract, Run, Step, audit, logs or errors.

Lane D (Web): implement the reviewer using the server-side Plan-bound credential resolver. It must not use the Web server's ambient Kubernetes client/service account unless that is itself the exact credential binding in the committed Plan (and then it must be resolved explicitly as that binding, never as fallback).

Lane E (Desktop): implement the reviewer using the Plan-bound local credential resolver and exact credential-store record version. It must not use the interactive active connection or the currently signed-in user's credentials as a substitute.

Both lanes wire the reviewer into the existing shared SecurityGate composition. Neither lane creates a second Engine or SecurityGate.

## Typed Deployment Scale ActionPreflight — shared contract

Engine API:
- engine.ActionPreflight
- engine.DeploymentScalePreflight
- engine.ValidateDeploymentScalePreflight
- engine.Dependencies.Preflight
- engine.ActionCall.Preflight

The contract is selected only for exact Action ID/version kubernetes.deployment.scale@1. The Engine calls it as a side-effect-free pre-dispatch observation before Step/Audit intent. Missing implementation, error, stale evidence, mismatched Plan target binding, missing UID/ResourceVersion, incomplete HPA listing, matching HPA, changed expected replicas or invalid scale bounds deny before intent. The result is passed to the adapter as evidence, not as permission to skip adapter checks.

Lane B MUST implement engine.ActionPreflight.PreflightDeploymentScale(context.Context, engine.ActionCall) in its adapter-owned package and expose it for composition. The implementation must:

- resolve the exact Plan-bound target snapshot ref/digest and reject zero/multiple targets;
- require TargetCount exactly one and return both the immutable snapshot target tuple and the live Deployment tuple; both must be exact apps/v1 Deployment / deployments, and the fresh tuple (including UID) must equal the snapshot tuple;
- obtain a fresh Deployment read with UID, current replicas, ResourceVersion and deletion state;
- list HPAs in that exact namespace and mark the list complete only on a successful, unambiguous read;
- mark MatchingHPA only for an exact HPA targetRef identifying apps/v1, Kind Deployment and the exact target name; a matching HPA blocks;
- return the exact snapshot ref/digest, ClusterID, TargetCount=1, immutable Target tuple, matching ObservedTarget tuple, observed replicas/ResourceVersion/deletion state, HPA-list completeness/match and observation time;
- perform no writes and never resolve credentials through ambient clients.

The adapter MUST also repeat UID, replicas/expectedReplicas, ResourceVersion and exact HPA checks immediately before its typed deployments/scale mutation. This preflight is not a lock and does not remove the race between observation and mutation.

Lane B must not add another preflight interface or change internal/run/engine/**. Implement the exact interface above.

## Dispatch and Audit

The preflight is read-only and occurs before durable intent. Existing Engine ordering after that remains unchanged:

1. durable Step/Attempt intent;
2. durable Critical Audit intent;
3. final SecurityGate revalidation (including Plan-bound RBAC review);
4. fenced dispatch boundary and fence recheck;
5. adapter invocation, whose own immediate pre-mutation checks remain mandatory.

No provider is called for a denied/ambiguous preflight. Existing Audit-before-dispatch and unknown/recovery behavior are unchanged.

## Current implementation versus handoff

Implemented in shared Engine:
- immutable Run provenance projection and strict Assisted provenance validation;
- typed Plan-bound RBAC reviewer contract and exact permission-result validator;
- typed Deployment Scale ActionPreflight contract, exact Action/version selection and fail-closed validation;
- preflight is required by Engine for the exact scale Action and missing provider blocks before intent;
- SecurityGate allows only existing Phase 4 read-only Actions or the exact scale candidate; scale additionally requires distinct human approval and successful Plan-bound RBAC review;
- empty production allowlist remains the final production dispatch blocker.

Pending Lane B:
- Kubernetes target snapshot resolver and real Deployment/HPA preflight;
- adapter-side immediate revalidation and typed mutation/verification.

Pending Lane D:
- trusted Web Plan-bound credential resolver and RBAC reviewer implementation;
- composition wiring into the existing shared SecurityGate.

Pending Lane E:
- trusted Desktop Plan-bound credential resolver and RBAC reviewer implementation;
- composition wiring into the existing shared SecurityGate.

No Lane D/E runtime-specific source was modified by Lane C.