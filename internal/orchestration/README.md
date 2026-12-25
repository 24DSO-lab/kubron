# Parent/Child orchestration handoff

## Observation

The authenticated Web API exposes read-only `GET /api/parents`,
`GET /api/parents/{id}`, `GET /api/parents/{id}/children` and
`GET /api/parents/{id}/evidence?slot={slotId}`. Parent and child lists use
bounded `limit` and opaque `cursor` parameters. Evidence accepts a cursor
for additional approval and Step audit references. Existing Run Step endpoints provide
Step details.

Parent access is checked against its persisted owner. Each slot and linked
Run is independently authorized against the slot owner. Inaccessible slots
are omitted, including from pagination. The aggregate state is withheld
when the caller cannot read every slot. A missing, mismatched or unavailable
linked Run is shown as Unknown and requires reconciliation. Evidence includes
scoped identifiers only, without credentials or raw Plan payloads.

Web and Desktop share the observation panel. Desktop reads through the
authenticated server bridge. These endpoints require no schema migration.

`ParentSnapshot` is a distinct aggregate. It has no `run.Run`, Plan, Steps, credential binding, or Kubernetes execution identity. `Manifest` is immutable after `Repository.Create`; the digest is canonical over slot/dependency order.

`Repository` is the durability boundary used by `Coordinator.Reconcile`. File uses the existing process lock and shared revision fence. PostgreSQL uses owner-scoped rows, `FOR UPDATE` coordinator claims, and uniqueness constraints for parent idempotency and child links. PostgreSQL also checks that the linked Run belongs to the slot owner. The caller must pass the trusted owner scope resolved at the application boundary. Repository snapshots are internal and must not be returned directly to an API caller without separately filtering child visibility.

Use `ParentService.Create` with an authenticated actor and a `ParentAuthorizer` that independently checks each slot reference. The request digest binds the owner and manifest. Supply a unique worker ID and a trusted clock to the coordinator. Each pass refreshes linked Runs, recovers a lost creation response, and may create one eligible child. `ChildService` uses the ordinary authorized Run creation service. Supply `ChildPlanResolver` with a durable mapping from each slot to its independently approved Plan command. The resolver returns `ErrChildPlanNotPrepared` only when no command has been committed for the slot. A named gate requires a `GateVerifier` that can establish its evidence.

The coordinator must use the following flow:

1. Create parent and complete manifest atomically with a tenant-scoped idempotency key.
2. Claim or renew its lease. Every mutation after claim supplies the returned full lease tuple. Takeover increments the fencing epoch and stale coordinators are rejected.
3. Check dependency slots and gates against durable child outcomes. Reserve the child slot under the current fence before invoking the existing Run service. The durable intent contains the stable child idempotency key and counts toward concurrency limits.
4. Bind the resulting ordinary `run.RunID` to one immutable manifest slot. After a lost response, look up the Run using the reserved key and recover the link before retrying creation.
5. Update per-child outcomes and derive aggregate state. `unknown` stays visible and cancellation never claims an already dispatched child stopped.

#07 supplies per-cluster Plan and Execution Identity binding. #08 supplies wave/concurrency policy enforcement. #09 supplies coordinator recovery and reconciliation loops. #10 supplies aggregate read models. None may make Parent an executable Run or pass credentials through it.

## Waves and blast radius

New parents use manifest version 2. Each slot fixes an exact Kubernetes target
identity, including UID, and a cluster and owner scope. The manifest bounds the
total number of clusters, Teams and targets, and targets per Team. The current
child contract permits one target per cluster. These limits cover the entire
manifest, including completed slots. Changing any scope, gate, dependency or
limit requires a new parent. Version 1 remains readable for recovery of existing
links and intents, but cannot authorize new launches.

The repository checks capacity and dependencies while holding its write lock.
Unlinked launch intents and blocked Runs retain capacity. Unknown outcomes
prevent further launches. A wave waits for all earlier waves to reach definitive
outcomes, and each dependency must have succeeded. The failure policy controls
whether independent slots may continue after a definitive failure.

The built-in `verified` gate requires a successful durable Run and complete
successful outcome counts for every earlier-wave slot. Missing, mismatched,
unknown or unavailable evidence never opens it. Other named gates require a
trusted GateVerifier. Configure the same verifier on Coordinator and ChildService,
and supply ChildService.RunReader for built-in gates. ChildService rechecks the
gate, reservation and lease before creating an ordinary Run. Existing Run
idempotency keys protect retries after a lost response.

The version 2 target is checked against the independently resolved snapshot
during Plan preparation and again before child creation. Existing persistence
tables and JSON snapshots support these fields without a database migration.

## Per-cluster Plan handoff

Construct a CommittedChildPlans with the existing commit repository, target service,
cluster ownership resolver, trusted identity resolver, grant evaluator, critical audit outcome reader, execution fact validator and trusted
Plan facts resolver. Supply it as ChildService.Plans. Use the existing PostgreSQL PlanRepository.ValidateForExecution or the Desktop fact revalidator for the execution fact validator. The ordinary Run service and
SecurityGate remain responsible for approval and execution checks.

ChildPlanPreparer accepts an authenticated actor, parent and slot identifiers, an
exact snapshot reference, an explicit technical principal selector and an operation.
It authorizes the parent and slot, creates a draft through Plan Service, verifies
current evidence and commits with the deterministic child key. Repeated requests
must match the original operation, actor, snapshot and principal selector. Approve
the resulting Plan through the ordinary approval service. The coordinator can
create the child only after the Run service accepts its effective approval.

The supported Scale snapshot has exactly one cluster and one target. The existing
Scale contract enforces this in `internal/plan/web_facts.go`,
`internal/planidentity/resolver.go`, `internal/run/engine/preflight.go` and
`internal/k8s/scale/scale_adapter.go`. The target domain itself permits multiple
objects. Its group
owner must match the independently resolved cluster owner so that the Plan's
owner-scoped policy evaluation covers the target Team. A ServicePrincipal acting
on a Team-owned cluster requires a current delegation from that Team. A Parent
owner has no implicit child permissions. A change to credentials, identity,
delegation, target or policy requires a new Plan and approval. The immutable
Plan digest binds the credential version and binding in every approval.

The current manifest fixes one Plan per slot. If a committed Plan becomes stale,
it remains immutable. Prepare and approve a new Parent/slot for a replacement
Plan. In-place replacement requires a separately designed lifecycle contract.
Technical selection currently follows the existing Scale Plan contract.
