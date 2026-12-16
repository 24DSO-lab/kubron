# Phase 6 — Lane D0 audit handoff

Status: corrective work in progress. This is an implementation audit, not an acceptance sign-off. Lane D must not start until the remaining blockers below are closed.

## Exact audited revisions

- refactor base: `12e5b097b0d99e0ce6d0f3d6889bfa18987bfd35`.
- Lane A PR #389: head `6d7675b838659658675b243303f874ca81ce647d`; merge `a36e4f30fb4bb4e24b9b3d48c818b07814fc9af6`.
- Lane B PR #391: head `9d1db2a10f020082d211320dd640e092ce031f7e`; merge `9d887ae1a7f505799ba626866e12e862f572857c`.
- Lane C PR #390: head `ae586d9991845cb042dadcad6d8b514dd98f6486`; merge `dff284c26a8b0213ecf7178b54b6a86f204c6457`.

## Lane A — actual behavior and gap

- `internal/trigger/types.go`: `Source` owns `Mappings`, `Principal`, lifecycle state and monotonic `Revision`; `Trigger` stores `SourceRevision` and `KeyID`, but no principal reference or mapping digest.
- `internal/pgstore/trigger.go:PutSource` persists the full Source under expected-revision CAS and organization revision fence, validating Critical Audit evidence.
- `TriggerBackend.Accept` re-reads/locks current source and principal and verifies their Critical Audit outcomes before creating the receipt. The inbox document stores `{trigger, receipt}`; restart recovery restores Trigger and Receipt but not mapping/principal provenance.
- `Lookup` requires the current source revision/key/state to equal the signed Trigger snapshot. That fails closed after mutation, but there is no immutable processing snapshot or typed processing context to carry accepted mapping provenance through Claim/Plan creation.
- Mappings remain in Source revision domain: they are serialized inside Source and source mutation digest; no independent MappingRevision is justified by current storage.

Required: persist a minimal immutable snapshot bound to the tenant-scoped dedup key: SourceRevision, canonical digest of Source.Mappings, principal reference and safe provenance. Expose a typed Claim/processing context. Before Plan creation re-read authoritative Source and require exact revision, principal, mapping digest, enabled state and successful source-mutation Critical Audit outcome. Reject any mismatch; never rebind an old event to new mappings. Add source/mapping mutation, revoke, replay, restart, fencing takeover, tenant-crossing and ambiguous-write tests.

## Lane B — actual behavior and correction

- `internal/pgstore/budget.go` already has caller-owned `ReserveInTransaction`, `SettleInTransaction`, and `ConsumeAttemptInTransaction`; operations use savepoints and do not commit the caller tx.
- Reservation keys bind Plan/Run/Step/Attempt and rule/action/target identity. `ReservationReceipt.Replayed` exists for reservation, but settlement does not explicitly distinguish a fresh transition from replay.
- Defect corrected in this branch: `SettlementUnknown` previously moved both Action-attempt and Concurrent-Run reservations to `HeldUnknown`. An Action attempt after committed dispatch must be `Consumed`; only dimensions whose capacity remains held (e.g. Concurrent Run) use `HeldUnknown`. Corresponding atomicity test expectations were updated.

Remaining: return typed fresh/replay settlement outcome; prove complete key binding at transition; add independent-connection PostgreSQL tests for last-unit contention, duplicate consume, different Attempt on same Step, rollback, ambiguous commit/readback and terminal capacity release. Confirm reservation is created only after durable Attempt identity exists.

## Lane C — actual behavior and correction

- `GuardDispatchTx` in `internal/pgstore/autonomy_controls.go` uses caller-owned tx and `observeControlsTx`; it takes all Kill Switch scopes plus rollout advisory locks in canonical rank/key order and verifies disable Critical Audit evidence using server-owned `DispatchAuditTrust`.
- `StopCriteria` is stored/validated in `internal/autonomy/rollout.go`, but counting/enforcement is explicitly delegated to a later layer. No durable terminal-Step count/stop-state enforcement exists in audited Lane C.
- Added `pgstore.LockRolloutOutcomeTx(ctx, tx, scope)`: lock-only, caller-owned tx, same rollout advisory lock (rank 4 + canonical `scope.Key()`), no Kill Switch evaluation and no nested transaction. Outcome writers must call it before Run/Step/Attempt row locks.

Remaining: wire this API into every terminal outcome/reconciliation writer. Implement durable terminal-Step-based StopCriteria counting, monotonic rollout stop state and threshold enforcement. Count each Step once (not attempts), use PostgreSQL UTC `clock_timestamp()` and half-open `(now-window, now]`, deny when facts/revision binding are incomplete. Add independent-connection concurrency/deadlock tests. Never call full `GuardDispatchTx` from outcome writers.

## Shared revision fence and migrations

- `PutSource`, `internal/pgstore/identity.go`, and `authorization.go` use `organization_revision_fences ... FOR UPDATE` for their mutations. Existing revision-fence tests cover selected Phase 3 security writers.
- This audit has not proven coverage for every exact Plan vector source (ownership/catalog/target-group, credential/grant/delegation). Build a symbol-level writer inventory and prove same organization fence `FOR UPDATE` or explicit tx-local row/version lock for each. External Kubernetes RBAC/provider state cannot be protected by PostgreSQL; require fresh bounded-age preflight bound to exact principal/cluster/action and fail closed.
- Active migrations end at `0031_authorization_principal_revision`. Lane A `0032_trigger_ingress.*` and Lane C proposal SQL remain in proposal directories. No proposal was activated and no number allocated.

## Lane D lock/transaction contract

1. First acquire Lane C advisory scopes: Deployment/Global → Organization → Cluster → Action → Rollout.
2. Acquire Organization revision fence `FOR SHARE`; revalidate every exact revision in committed Plan.
3. Acquire budget reservation/counter locks.
4. Lock Run → Step → Attempt/dispatch receipt.
5. Read PostgreSQL `clock_timestamp()` after all decision-relevant locks; perform final time-window/StopCriteria check immediately before fenced CAS/evidence writes.
6. One caller-owned `pgx.Tx` for guard, revision validation, budget consume, Step CAS and evidence. No nested transactions. No external Kubernetes/API call while tx is open; invoke only after confirmed commit.
7. Outcome writers acquire `LockRolloutOutcomeTx` before row locks and never call `GuardDispatchTx`.

## Validation and blockers

- Go 1.27.5: `go test -mod=vendor ./internal/trigger ./internal/autonomy` PASS.
- `go test -mod=vendor ./internal/pgstore` did not complete within the available command time limit; not a pass. PostgreSQL integration tests were not run (no `KUBRON_TEST_DATABASE_URL`).
- Acceptance blockers: (1) A immutable snapshot/context/revalidation/tests; (2) B explicit settlement replay result and concurrency/ambiguous-commit tests; (3) C wire outcome lock, implement StopCriteria/stop state/tests; (4) complete Plan-vector writer/fence inventory; (5) full Go/PostgreSQL/race/frontend/i18n/lint/CI validation.

No production Autonomous dispatch or Action allowlist change was made. Do not start Lane D until blockers are closed and A/B/C ports are frozen.
