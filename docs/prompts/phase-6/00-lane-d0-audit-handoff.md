# Phase 6 — Lane D0 implementation and audit handoff

Status: implementation slice complete; Draft PR pending architect review and PostgreSQL CI. This document records actual code contracts and validation limits. It is not an acceptance sign-off for Lane D.

## Exact audited revisions

- `refactor` base: `12e5b097b0d99e0ce6d0f3d6889bfa18987bfd35`.
- Lane A PR #389: head `6d7675b838659658675b243303f874ca81ce647d`; merge `a36e4f30fb4bb4e24b9b3d48c818b07814fc9af6`.
- Lane B PR #391: head `9d1db2a10f020082d211320dd640e092ce031f7e`; merge `9d887ae1a7f505799ba626866e12e862f572857c`.
- Lane C PR #390: head `ae586d9991845cb042dadcad6d8b514dd98f6486`; merge `dff284c26a8b0213ecf7178b54b6a86f204c6457`.
- D0 implementation branch: `phase6/lane-d0-cross-lane-corrections`.

## Lane A — durable trigger provenance

Implemented:

- `internal/trigger/types.go`: `Receipt` carries the accepted `SourceRevision`, canonical SHA-256 digest of `Source.Mappings`, principal reference, source MutationID, successful source and principal Critical Audit event IDs, KeyID and safe event metadata. Mappings remain in Source revision domain; no MappingRevision was added.
- `Source.MappingDigest()` uses deterministic JSON encoding (Go sorts string map keys) and SHA-256.
- `TriggerBackend.Accept` locks authoritative Source and principal, validates current state/audit evidence, and stores the immutable snapshot in the same durable inbox document.
- `TriggerBackend.Claim` first reads the receipt without locking, then locks Source/principal and verifies exact revision/principal/mutation/audit/mapping digest, then locks the inbox row. This preserves source/principal → inbox order and rejects stale/revoked/disabled events.
- `Ingress.ProcessingContext` reloads the durable receipt and current authoritative Source; it verifies the inbox fencing epoch and exact snapshot, returns copied mapping candidates and no mutable Source object. `ValidateProcessingContext` is a preflight; `TriggerBackend.ValidateProcessingContextTx` is the final same-transaction check, taking Organization fence `FOR SHARE`, Source/principal and inbox row locks through Plan commit, and checking the lease against DB `clock_timestamp()`. This prevents source/principal mutation and claim takeover between validation and Plan commit.
- Tests cover mapping mutation between acceptance and processing, disable/revoke after acceptance, duplicate dedup key after mutation, durable snapshot persistence, restart receipt processing and claim takeover through an independent pool.

Boundary: the current repository has no Trigger-to-Plan orchestration writer. Lane D must call `ValidateProcessingContext` immediately before Plan creation; D0 provides the typed contract and fail-closed validation but cannot wire a Plan writer that does not exist.

## Lane B — atomic budget and settlement

Implemented:

- PostgreSQL `ReservationKey` v2 binds tenant, budget owner and Run owner separately, Plan ID+digest, Run/Step/Attempt IDs, Budget ID+revision+dimension, Action ID+version and full target identity digest.
- `loadBudgetReservation` verifies every stored identity column and the rule snapshot against the supplied key. A mismatched Action, target or Run owner cannot resolve the original reservation.
- Action-attempt reservation requires an existing `durable_attempts` row joined to `durable_attempt_reservations` in `recorded` state, with exact Run/Step/Attempt, Run owner and Plan digest. The read is non-locking to preserve Budget → Run → Step → Attempt lock order.
- `ReserveInTransaction`, `SettleInTransaction` and `ConsumeAttemptInTransaction` remain caller-owned and savepoint-atomic; no nested transaction or commit is opened.
- `SettlementReceipt.Replayed` is set only when all requested reservations were already in the requested state.
- `SettlementUnknown`: Action-attempt reservation becomes `Consumed`; Concurrent Run capacity remains `HeldUnknown`. `SettlementReconciledNotDispatched` never refunds a committed Action attempt.
- `ReserveInTransactionAtDatabaseTime` uses PostgreSQL `clock_timestamp()`, resolves the budget window from DB time, and rechecks after budget locks. If a window boundary is crossed, the savepoint is rolled back. `ReadDatabaseTimeTx` is the final clock source after all decision-relevant locks.
- File ledger key canonicalization remains backward-compatible; legacy file records continue to use their prior canonical key.

Tests added/updated:

- dimension-specific Unknown accounting and no-refund reconciliation;
- durable Attempt/recorded reservation prerequisite;
- full key binding for Action, target and Run owner;
- caller-owned rollback for reservation and settlement;
- typed settlement replay;
- PostgreSQL clock/window API.

## Lane C — rollout outcome and StopCriteria

Implemented:

- `LockRolloutOutcomeTx(ctx, tx, scope)` acquires the same rollout advisory lock used by dispatch (rank 4), is caller-owned, lock-only, and never evaluates Kill Switch.
- `RecordRolloutStepOutcomeTx` requires the caller to have acquired that lock in the same transaction before Run/Step/Attempt row locks. It appends a versioned outcome per Step (`failed`, `unknown`, `resolved`) and never opens a nested transaction.
- StopCriteria counts the latest outcome version per Step, not Attempts. A later resolved/reconciled version supersedes an earlier Unknown/Failed in the rolling count. A stop latch already tripped remains monotonic for that rollout revision.
- The window uses PostgreSQL `clock_timestamp()` and half-open `(now-window, now]`. Outcome and stop rows are bound by composite FK to the exact rollout history revision.
- `GuardDispatchTx` denies dispatch when the current rollout revision has a durable stop latch. Outcome/reconciliation writers do not call `GuardDispatchTx` and remain able to persist outcomes while Kill Switch is active.
- `RunRepository.TransitionStepWithRollout` and `ReconcileInterruptedWithRollout` take the rollout advisory lock before command/Run/Step locks, verify a server-owned `RolloutBinding` against Plan digest and exact Step/action/target/identity bindings, then persist outcome version with Step CAS in one transaction.
- Stop/outcome tables remain in `internal/pgstore/proposals/lane_c_autonomy_controls.proposal.up.sql`; no active migration number was allocated.

Tests added:

- terminal Step threshold and dispatch denial;
- duplicate Step replay counted once;
- conflicting same-version replay rejected;
- latest Step outcome version supersedes prior Unknown;
- cross-connection dispatch/outcome advisory-lock serialization;
- rollout-aware Step transition and interrupted-dispatch reconciliation integration paths.

Lane D must construct `RolloutBinding` from the server-validated committed Plan and use `TransitionStepWithRolloutTx` / `ReconcileInterruptedWithRolloutTx` for every Step transition/reconciliation belonging to a rollout, in the same tx as guard, revision validation, budget and CAS. Generic Run methods remain for non-rollout/manual Runs.

## Shared organization revision fence — writer inventory

The common helper `lockOrganizationRevisionFence(ctx, tx, orgID, mode)` provides only literal `FOR SHARE` / `FOR UPDATE` modes; exported `LockOrganizationRevisionFenceTx` exposes safe `RevisionFenceShare` / `RevisionFenceUpdate` modes to Lane D. Writers acquire `FOR UPDATE` before domain row locks/mutations; read-side snapshot publication uses `FOR SHARE` before its row read.

Application writers explicitly pre-lock the fence in:

- `internal/pgstore/autonomy.go`: Policy/Profile/Binding create, update and deactivate before current-row/profile locks.
- `internal/pgstore/target.go`: TargetGroup create/update/deactivate (`FOR UPDATE`); target snapshot publication (`FOR SHARE`) before Group row lock.
- `internal/pgstore/users.go`: user Save/Upsert/Delete/first-user insert; password-hash update in TouchLogin. Login timestamp-only and user settings writes are not Plan-vector facts.
- `internal/pgstore/directory.go`: team create/rename/delete, membership add/remove and cluster-team move.
- `internal/pgstore/helm.go`: Helm repository create/charts/delete and credential rekey.
- `internal/pgstore/clusters.go`: cluster save/secret update/delete.
- `internal/pgstore/maintenance.go` and `credentials.go`: cluster secret, Argo token, cluster credential and principal credential re-encryption.
- `internal/pgstore/identity.go` and `authorization.go`: Identity, credential binding, Grant and Delegation mutations already take the fence before row locks.
- `internal/pgstore/trigger.go`: Source mutation takes the Organization fence before Source/principal rows.

Database BEFORE triggers remain the pre-write fence for cluster credentials, principal credentials, Argo tokens, memberships, group mappings and other trigger-owned writers. AFTER-trigger-backed writers listed above now also pre-lock in the application transaction; the trigger advances the revision once in that same transaction. Plan commit continues to lock the fence and revalidate the exact revision vector.

Plan-vector source domains checked: Policy/Profile/Binding (`autonomy_heads`), Organization/Team/User/Membership/Group mapping, Cluster and TargetGroup ownership/snapshot, technical Identity and credential bindings, Cluster/Principal credentials, Authorization Grants/Delegations, Trigger Source. Built-in Action catalog versions are code/catalog revisions rather than mutable Organization rows.

External Kubernetes RBAC/provider state is not protected by a PostgreSQL fence. Lane D must use a fresh bounded-age preflight bound to exact principal/cluster/action and fail closed when missing or stale. A Plan-time result alone is insufficient.

## Lock and transaction contract for Lane D

1. Acquire Lane C advisory scopes in canonical order: Deployment/Global → Organization → Cluster → Action → Rollout.
2. Acquire Organization revision fence `FOR SHARE`; revalidate every exact revision in the committed Plan.
3. Acquire budget reservation/counter locks. For Action attempts, durable Attempt identity must already be recorded.
4. Lock Run → Step → Attempt/dispatch receipt.
5. Read `ReadDatabaseTimeTx` only after all decision-relevant locks; perform final TimeWindow and StopCriteria checks immediately before fenced CAS/evidence writes.
6. Use one caller-owned `pgx.Tx` for guard, revision validation, budget consume, Step CAS, outcome/stop state and evidence. No nested transactions. No external Kubernetes/API call while tx is open; invoke only after confirmed commit.
7. Outcome writers acquire `LockRolloutOutcomeTx` before row locks and never call `GuardDispatchTx`.
8. Reconciliation may persist outcome while Kill Switch is active; it must not create new dispatch permission.

## Migrations

- Active migrations still end at `0031_authorization_principal_revision`.
- Lane A `0032_trigger_ingress.*` and Lane C autonomy-control SQL remain proposals. D0 updates the Lane C proposal with versioned Step outcomes and monotonic stop state; it does not allocate/activate a migration number.
- Lane E owns final migration ordering/integration after architecture review.

## Validation performed

- Go 1.27.5 from the supplied toolchain archive; vendor dependencies from supplied `vendor.zip`.
- `go test -vet=off -mod=vendor` passed for `./internal/pgstore ./internal/trigger ./internal/autonomy ./internal/run ./internal/run/guardrails ./internal/run/guardrails/filestore` (unit tests and package compilation; PostgreSQL-dependent tests skip without a database URL).
- `go vet -mod=vendor` passed for the same affected packages.
- `go build -mod=vendor ./cmd/kubron-server` passed after temporarily supplying an empty `frontend/dist` embed directory; the generated binary was removed. Actual frontend assets were not built.
- Full `go test ./internal/...` and race-enabled tests exceeded the available command time limit; they are not reported as passing.
- PostgreSQL integration/concurrency tests were not executed because `KUBRON_TEST_DATABASE_URL` and a runnable PostgreSQL service were unavailable. This is a required pre-merge CI check.
- Frontend tests/lint/i18n were not run because `frontend/node_modules` is not present in the supplied archive.

## Remaining gates before merge / Lane D

1. Architect reviews ADR-0074 and the lock/transaction contracts.
2. CI runs all PostgreSQL integration tests on independent connections, including source mutation/revoke/restart/fencing, last-unit budget contention, ambiguous commit/readback, rollout StopCriteria, lock-order and deadlock tests.
3. Full Go tests, race tests, frontend build/tests, i18n/lint and repository CI pass.
4. Lane D consumes the new typed Trigger context, DB-clock budget API and rollout-aware Step APIs; no Plan/dispatch integration is claimed by D0.

No production Autonomous dispatch or Action allowlist change was made.
