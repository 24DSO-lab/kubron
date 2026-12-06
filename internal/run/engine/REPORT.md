# Shared Execution Engine — Phase 4 implementation report

## Scope

This package implements the orchestration boundary for immutable committed Plans. It owns no persistence implementation and does not import File Store, PostgreSQL, Kubernetes clients, or application/server packages.

## Boundaries

- `Engine` claims one Step at a time and coordinates Plan integrity, security revalidation, preconditions, Critical Audit, durable dispatch, typed Runner calls, fresh verification, outcome persistence, and recovery.
- `Repository` exposes semantic operations only. Its contract owns CAS/version checks, tenant-scoped reads, leases, fencing, durable intent/dispatch markers, cancellation linearization, provisional outcomes, and atomic Run aggregation.
- `PlanReader` supplies only committed immutable Plans. Every claimed Step is checked against the canonical Plan digest, action order/input digest, target snapshot, and exact identity binding.
- `SecurityGate` re-resolves current approval, identity, credential-binding version, authorization, delegation, tenant ownership, policy and target facts. It returns a short-lived decision reference, never credentials.
- `Runner` is a narrow typed port. `StaticRunner` delegates to a compiled-in `ActionAdapter`; no reflection, dynamic plugin loading, or repository access is available to adapters.
- `CriticalRecorder` is the existing `internal/audit.CriticalRecorder`, not a second audit store.

## Ordering and failure semantics

1. Claim and validate current fencing/Plan integrity.
2. Resolve a catalog Action contract and reject anything not explicitly read-only and side-effect-free.
3. Revalidate security and observe fresh preconditions.
4. Revalidate security again immediately before dispatch.
5. Persist Step intent/Attempt, then durably append Critical Audit intent.
6. Cross the repository's fenced, cancellation-linearized dispatch boundary.
7. Invoke the typed Runner and require a fresh definitive postcondition observation.
8. Persist a provisional verified outcome, append Critical Audit outcome, then finalize Step.

A failed/ambiguous audit intent prevents dispatch. Once dispatch may have begun, ambiguous transport, verification, persistence, or audit outcomes become `unknown`. Recovery can reconcile with a fresh read or retry only the idempotent audit-outcome append for an already persisted provisional result; it never repeats `Invoke`.

Cancellation is cooperative. Repository CAS decides whether cancellation or dispatch linearizes first. A worker that loses its fencing token cannot proceed to Runner invocation. The Engine does not claim that cancellation retracts an already dispatched request.

## Phase 4 restrictions

Only Action contracts marked both read-only and side-effect-free are accepted. No Kubernetes writes, shell/kubectl/scripts, dynamic adapters, compensation, autonomous execution, scheduler, or cross-cluster orchestration are implemented.

## Tests

The package tests cover audit-intent blocking, missing durable Step intent, ambiguous dispatch to unknown, fresh verification, audit-outcome recovery without Action replay, stale fencing, cancellation/dispatch race, per-Step security revalidation, retry proof classification, Phase 4 Action classification, and safe persisted record shapes. Ports and Runner are exercised through in-memory fakes; no persistence implementation is introduced.

## Validation status

The source is committed against the current `refactor` base. A local `go test`/race run has not been performed in this execution environment; CI results should be treated as the authoritative compile/test verification before merge.
