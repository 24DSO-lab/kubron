# Parent/Child orchestration handoff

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
