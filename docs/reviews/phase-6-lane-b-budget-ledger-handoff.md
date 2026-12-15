# Phase 6 — Lane B handoff: Durable Budget & Time Enforcement

Status: implementation contract for Lane D integration. This document does not authorize or change the production Action allowlist.

## Ownership boundary

Lane B supplies declarative constraints, pure time-window evaluation, durable budget repositories, and transaction-scoped PostgreSQL entry points. Lane B does not own the Worker, dispatcher, Run/Step state machine, Action allowlist, SecurityGate, or final dispatch serialization.

The File adapter is a single-process reference/contract adapter only. It is not a Web Autonomous budget authority and makes no cross-process or HA guarantee.

## Policy and time-window types

- `autonomy.BudgetRule` is schema-versioned and immutable by `(ID, Revision)`. It carries owner scope, domain scope, metric, limit, window, provenance, lifecycle, and optional exact Action `ImpactContractRef`.
- `Constraints.BudgetRules` are composed restrictively: all applicable parent and child rules remain in the effective set. The reservation command must include every applicable rule; a child rule never replaces or widens its parent.
- `autonomy.TimeWindowRule` uses an IANA zone, local weekdays/minutes, explicit cross-midnight policy, and revision.
- Time-window sets use OR within one Policy/Profile and AND across Policy/Profile sources.
- `autonomy.LoadTimeZone` reads the embedded Go 1.27.5 zoneinfo archive. `autonomy.PinnedTimeZoneDatabaseID` is the recorded evaluator identity; host tzdata is not consulted.
- `guardrails.ResolveBudgetWindow` persists fixed-duration UTC buckets or calendar UTC boundaries computed from the pinned IANA database. Calendar day/week/month lengths may therefore be 23, 24, or 25 hours.
- `guardrails.EvaluateWindowSets` fails closed on unknown timezone/evaluation facts. Callers must re-evaluate at Trigger processing, Plan Commit/Run creation, and immediately before every side effect; a previous positive result is not a dispatch token.

## Reservation identity and accounting

`guardrails.ReservationKey` is derived from Organization ID, Budget OwnerScope, Plan ID+digest, Run ID, Step ID, Attempt ID, Budget ID+revision, and dimension. A retry/replay with the same key returns the existing reservation; a new Attempt has a new key.

`guardrails.ReservationCommand` carries the exact Action ID/version, exact target identity `(ClusterID, APIGroup, APIVersion, Kind, APIResource, Namespace, Name, UID)`, policy revision, decision instant, and every applicable budget charge.

Accounting behavior:

| Dimension | Reservation/charge behavior |
|---|---|
| Runs/window | Consumed atomically with durable Run creation; never refunded on terminal state. |
| Action attempts/window | Reserved before dispatch; consumed at the final dispatch boundary. Unknown remains charged. Only a proven pre-boundary block releases the reservation. |
| Concurrent Runs | Reserved with Run creation; held through Unknown/reconciliation; released only after durable terminal settlement proves no further Step can dispatch. |
| Unique targets/window | Exact UID tuple; first admission consumes one distinct target. Replays or another Run for the same exact target do not add another unit. |
| Blast radius | Per-Run amount checked against the exact immutable Action ImpactContract; no inferred target-count estimate and no refund. |
| Minimum interval | Durable last-admitted instant keyed by source ID, owner scope, and exact Action ID/version. |

Unknown external outcomes are never refunded. For Action attempts, even a later action-specific `not dispatched` reconciliation does not undo consumption after the boundary. The separate `charged` projection preserves this distinction when a reservation state transitions to `released` after reconciliation.

## Lane D PostgreSQL integration API

`(*pgstore.Store).BudgetRepositories()` returns the PostgreSQL/Web repository. The important methods are:

```go
ReserveInTransaction(ctx, tx, command)
ConsumeAttemptInTransaction(ctx, tx, reservationKeys, databaseInstant, evidenceRef)
SettleInTransaction(ctx, tx, settlement)
```

- Call `ReserveInTransaction` inside the same transaction that inserts the durable Run/Step manifest. Pass all parent and child rules in one command. The method does not commit or open a nested transaction.
- At the final dispatch boundary, after the caller has acquired the existing lease/fencing, security, and Kill Switch locks in the established lock order, sample the authoritative database instant and call `ConsumeAttemptInTransaction` in the same transaction that durably commits the dispatch boundary. Pass only exact `action_attempts_per_window` reservation keys.
- `SettleInTransaction` is for reconciliation/terminal settlement in the caller's existing transaction. `SettlementRunTerminal` must only be issued after durable state proves no further Step dispatch is possible.
- Any repository error, timeout, conflict, or ambiguous commit result blocks dispatch. Retry with the same reservation key and read back the original receipt before taking another action.
- Do not use the standalone `Reserve` call as a substitute for atomic Run creation or the standalone `Settle` call as a substitute for atomic dispatch-boundary consumption.

The repository serializes budget counter updates by budget/window row locks and deterministic key order. It does not advance the Organization Plan revision fence for usage writes.

## PostgreSQL schema handoff

The isolated proposal is in:

- `internal/pgstore/migrations/proposals/budget_ledger.up.sql`
- `internal/pgstore/migrations/proposals/budget_ledger.down.sql`

It defines reservation projections, usage counters, exact-target uniqueness, frequency keys, and append-only transition history. These files are deliberately outside `migrations/*.sql`; they are not registered or applied by `pgstore.Migrations()`.

The Lane E migration integrator must assign the next contiguous migration number, review dependencies and rollback/retention semantics, move the approved pair into the ordered migration directory, and add fresh-install/upgrade/checksum/rollback tests. Lane B does not allocate `0032` independently.

## Tests and guarantees

- Pure contract tests cover UTC fixed windows, 25-hour calendar days, IANA validation, DST gap/fold decisions, parent/child composition, exact target identity, blast-radius limit, minimum interval, and idempotent reservation keys.
- File tests cover concurrent reservations, Unknown retention across reopen, pre-dispatch release, no refund after boundary reconciliation, concurrency held until terminal settlement, parent/child strictness, and ambiguous atomic-file commit fail-closed behavior.
- PostgreSQL contract tests apply the isolated schema proposal to the disposable test database and cover parallel distinct Attempt reservations, replay, Unknown, and reconciliation without refund. They require `KUBRON_TEST_DATABASE_URL`.

Lane D must add the actual Run-creation and final-dispatch-boundary integration tests in its owned transaction/state-machine code. This Lane B PR does not claim that dispatch is enabled or that Phase 6 is complete.
