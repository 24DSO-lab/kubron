# Phase 6 — Lane D0 implementation and audit handoff

Status: corrective hardening in progress; Draft PR only. D0 acceptance is NOT established. The fixes listed below are limited to the exact paths changed in this revision; unresolved cross-lane transaction boundaries remain explicit. CI must validate the new commits.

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
- `TriggerBackend.Accept` serializes the tenant/source/trigger idempotency key and looks up an existing receipt before reading mutable Source/principal state. An identical retry returns the original receipt as an acknowledgement only; it does not create a Plan or authorize processing. A new receipt still validates current Source/principal state and stores the immutable snapshot atomically.
- `TriggerBackend.Claim` first reads the receipt without locking, then locks Source/principal and verifies exact revision/principal/mutation/audit/mapping digest, then locks the inbox row. This preserves source/principal → inbox order and rejects stale/revoked/disabled events.
- `Ingress.ProcessingContext` reloads the durable receipt and current authoritative Source; it verifies the inbox fencing epoch and exact snapshot, returns copied mapping candidates and no mutable Source object. `ValidateProcessingContext` is a preflight; `TriggerBackend.ValidateProcessingContextTx` is the final same-transaction check, taking Organization fence `FOR SHARE`, Source/principal and inbox row locks through Plan commit, and checking the lease against DB `clock_timestamp()`. This prevents source/principal mutation and claim takeover between validation and Plan commit.
- Tests cover mapping mutation between acceptance and processing, disable/revoke after acceptance, duplicate dedup key after mutation, durable snapshot persistence, restart receipt processing and claim takeover through an independent pool.

Boundary: the current repository has no Trigger-to-Plan orchestration writer. Lane D must call `ValidateProcessingContext` immediately before Plan creation; D0 provides the typed contract and fail-closed validation but cannot wire a Plan writer that does not exist.

## Lane B — atomic budget and settlement

Implemented:

- PostgreSQL `ReservationKey` v2 binds tenant, budget owner and Run owner separately, Plan ID+digest, Run/Step/Attempt IDs, Budget ID+revision+dimension, Action ID+version and full target identity digest.
- `loadBudgetReservation` verifies every stored identity column and the rule snapshot against the supplied key. A mismatched Action, target or Run owner cannot resolve the original reservation.
- Action-attempt reservation requires a committed Plan loaded by Organization/owner/Plan ID in the reservation transaction. It validates Plan owner and digest, Run owner/Plan membership, full Step manifest, Action ID/version/input digest, immutable TargetSnapshot owner/canonical digest and all eight TargetIdentity fields. The durable Attempt snapshot must match Step/Action/input and the recorded reservation row (Attempt ID/number, worker, fencing token, intent timestamp); already-dispatched or completed Attempts are rejected. The read is non-locking to preserve Budget → Run → Step → Attempt lock order. Budget fixtures now create a committed Plan and immutable TargetSnapshot rather than synthetic Plan IDs.
- `ReserveInTransaction`, `SettleInTransaction` and `ConsumeAttemptInTransaction` remain caller-owned and savepoint-atomic; no nested transaction or commit is opened. `ConsumeAttemptInTransaction` now returns `AttemptConsumptionFresh` or `AttemptConsumptionReplay` from `SettlementReceipt.Replayed`; the caller must treat Replay as acknowledgement only, commit before invoking Runner, and classify an ambiguous outer commit as Unknown (never Fresh).
- `SettlementReceipt.Replayed` is set only when all requested reservations were already in the requested state.
- `SettlementUnknown`: Action-attempt reservation becomes `Consumed`; Concurrent Run capacity remains `HeldUnknown`. `SettlementReconciledNotDispatched` never refunds a committed Action attempt.
- `ReserveInTransactionAtDatabaseTime` uses PostgreSQL `clock_timestamp()`, resolves the budget window from DB time, and rechecks after budget locks. If a window boundary is crossed, the savepoint is rolled back. `ReadDatabaseTimeTx` is the final clock source after all decision-relevant locks.
- File ledger key canonicalization remains backward-compatible; legacy file records continue to use their prior canonical key.

Tests added/updated:

- dimension-specific Unknown accounting and no-refund reconciliation;
- durable Attempt/recorded reservation prerequisite;
- full key binding for Action, target and Run owner;
- caller-owned rollback for reservation and settlement;
- typed settlement replay, plus Fresh/Replay consumption result and a PostgreSQL test asserting only one consumed transition;
- PostgreSQL clock/window API.

## Lane C — rollout outcome and StopCriteria

Implemented:

- `LockRolloutOutcomeTx(ctx, tx, scope)` acquires the same rollout advisory lock used by dispatch (rank 4), is caller-owned, lock-only, and never evaluates Kill Switch.
- `RecordRolloutStepOutcomeTx` requires the caller to have acquired that lock in the same transaction before Run/Step/Attempt row locks. It appends a versioned outcome per Step (`failed`, `unknown`, `resolved`) and never opens a nested transaction.
- StopCriteria counts the latest outcome version per Step, not Attempts. A later resolved/reconciled version supersedes an earlier Unknown/Failed in the rolling count. A stop latch already tripped remains monotonic for that rollout revision.
- The window uses PostgreSQL `clock_timestamp()` and half-open `(now-window, now]`. Outcome and stop rows are bound by composite FK to the exact rollout history revision.
- `GuardDispatchTx` denies dispatch when the current rollout revision has a durable stop latch. Outcome/reconciliation writers do not call `GuardDispatchTx` and remain able to persist outcomes while Kill Switch is active.
- - Run and Step JSON snapshots now persist durable Rollout Binding. Run stores DeploymentID/OrganizationID/ClusterID/Revision and its existing PlanDigest; each Step stores the full RolloutBinding including Action ID/version, full eight-field TargetRef, TargetSnapshot ref/digest and identity binding ref/digest. No SQL schema change was needed.
- Generic TransitionStep / ReconcileInterrupted and rollout-aware variants share one transaction-local resolver. It validates Run/Step snapshots, the immutable Step manifest, committed Plan, Action ordinal/version, immutable TargetSnapshot owner/digest and exact TargetRef. It reads durable binding before the rollout advisory lock and revalidates after Run/Step row locks; caller nil never means ordinary Run.
- Missing, partial, corrupted or mismatched binding fails closed. Removing both Run and Step binding fields without changing the original manifest digest is detected by manifest verification. Existing Phase 5 snapshots retain the legacy manifest encoding when no rollout binding exists.
- Generic and rollout-aware transitions write the Step outcome and StopCriteria in the same transaction. Generic ReconcileInterrupted discovers the durable binding and records terminal outcome/stop latch. A rollout-bound transition to executing is refused until a same-transaction GuardDispatchTx boundary can supply DispatchFacts, ControlsProof and DispatchAuditTrust; this prevents generic API dispatch bypass and does not start Lane D.
- Stop/outcome tables remain in internal/pgstore/proposals/lane_c_autonomy_controls.proposal.up.sql; no active migration number was allocated.

Tests added:

- generic TransitionStep auto-discovers durable binding and writes the rollout outcome;
- generic ReconcileInterrupted records Unknown and trips StopCriteria stop latch;
- missing Step binding, missing Run binding, missing both, revision mismatch and damaged TargetRef fail closed;
- rollout-bound StepExecuting is refused without GuardDispatchTx and causes no Step mutation/outcome;
- ordinary Phase 5 Run uses the legacy manifest and generic transition path;
- existing terminal Step threshold, duplicate replay, latest outcome, and cross-connection rollout-lock tests remain.

Production call sites in internal/run/engine/domainrepo/repository.go and recovery.go continue to use generic repository interfaces. They now pass through the same durable resolver automatically. The dispatch transition remains refused for rollout-bound Runs until Lane D supplies the required guard proof in the same caller-owned tx; no Production Action allowlist or Kubernetes side effect was added.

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

Database trigger inventory and serialization coverage:
Go repository/service writer mapping:

| Fact | Go writer | Mechanism |
|---|---|---|
| target_groups | internal/pgstore/target.go | FOR UPDATE Organization fence before group writes; snapshot publication FOR SHARE. |
| autonomy_heads | internal/pgstore/autonomy.go | FOR UPDATE Organization fence before head CAS/write. |
| clusters | internal/pgstore/clusters.go | FOR UPDATE Organization fence before ownership mutations. |
| users | internal/pgstore/users.go | FOR UPDATE Organization fence before user/security-role writes. |
| teams, memberships, group_mappings | internal/pgstore/directory.go | FOR UPDATE Organization fence before writes. |
| helm_repositories | internal/pgstore/helm.go | lockTeamOrganizationFence FOR UPDATE. |
| cluster_credentials, argo_tokens | internal/pgstore/credentials.go | FOR UPDATE Organization fence before writes; DB triggers cover direct SQL. |
| technical_identities, identity_credential_bindings | internal/pgstore/identity.go | FOR UPDATE Organization fence in the write transaction. |
| authorization_grants, authorization_delegations | internal/pgstore/authorization.go | FOR UPDATE Organization fence in the write transaction. |
| principal_credentials | internal/pgstore/principal_credentials.go | DB BEFORE trigger is the common fence boundary for Go and raw SQL writers. |
| credential re-key/reconciliation | internal/pgstore/maintenance.go | FOR UPDATE Organization fence plus underlying table triggers. |
| trigger_sources | internal/pgstore/trigger.go | PutSource FOR UPDATE; processing validation FOR SHARE; proposal 0033 protects raw SQL. |


- BEFORE trigger writers: memberships, group_mappings and helm_repositories use kubron_fence_team_owned_row_change; argo_tokens and principal_credentials use kubron_fence_cluster_owned_row_change; cluster_credentials uses kubron_fence_row_change as a BEFORE trigger.
- AFTER trigger writers: target_groups, autonomy_heads, clusters, trigger_sources (proposal 0033), technical_identities, identity_credential_bindings, authorization_grants and authorization_delegations use kubron_fence_row_change. Users and Teams have security/ownership triggers. Organizations use a dedicated AFTER INSERT / BEFORE DELETE lifecycle trigger.
- Trigger Source has trigger_sources_revision_fence in the existing non-active proposal migration-proposals/0033_trigger_ingress.up.sql; PutSource also takes the fence FOR UPDATE, while ValidateProcessingContextTx takes FOR SHARE and holds Source/principal/inbox locks through Plan commit. Trigger inbox receipt changes are not Plan-vector facts.
- Cascades: Organization/Team/Cluster parent triggers advance the fence; child trigger functions skip only cascade DELETE paths where the parent owner is already invisible. Unknown owner on INSERT/UPDATE raises an error. Parent deletes and their cascades are part of the same PostgreSQL transaction.
- Maintenance and reconciliation re-encryption update cluster_credentials, argo_tokens or principal_credentials and therefore execute the same DB triggers. TargetSnapshot publication takes the fence FOR SHARE; snapshots are immutable and UPDATE/DELETE are rejected. New snapshots do not change a Plan that references a fixed SnapshotRef+digest.
- Critical Audit intent/outcome rows are append-only and immutable. Action catalog is code/catalog version. External Kubernetes RBAC/provider facts are outside PostgreSQL and require bounded-age preflight; they cannot be covered by the Organization fence.

PostgreSQL concurrency tests use independent connections against the real `CommitPlan`. The matrix now covers INSERT, DELETE, cascade (user, team, cluster), maintenance/raw-SQL re-encryption and upsert writers on every fenced table, in three checks each: writer-first (CommitPlan waits on the same fence row, then conflicts), plan-first (CommitPlan parked after taking the fence; the writer waits and cannot slip in before commit) and fence-missing (writer and CommitPlan fail closed; no fence row is recreated). Extra tests cover an unavailable (locked) fence, Organization cascade delete and insert, and real `Store.Rekey`. Paths that do not change a Plan vector are listed with reasons in ADR-0074. **Gap G-1 (TRUNCATE bypassed row-level triggers) is closed** by active migration `0032_revision_fence_truncate`: a statement-level `BEFORE TRUNCATE` trigger advances every Organization fence, fails closed on a missing fence row, and `TRUNCATE` of the fence table is rejected. The Trigger Ingress proposal was renumbered to `0033`. Remaining out-of-model risk: owner-level `DISABLE TRIGGER` / `session_replication_role=replica`.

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
- Lane A `0033_trigger_ingress.*` and Lane C autonomy-control SQL remain proposals. D0 updates the Lane C proposal with versioned Step outcomes and monotonic stop state; it does not allocate/activate a migration number.
- Lane E owns final migration ordering/integration after architecture review.

## Validation performed

- Earlier validation recorded for the pre-hardening PR revision: Go 1.27.5 and vendored dependencies.
- `go test -vet=off -mod=vendor` passed for `./internal/pgstore ./internal/trigger ./internal/autonomy ./internal/run ./internal/run/guardrails ./internal/run/guardrails/filestore` (unit tests and package compilation; PostgreSQL-dependent tests skip without a database URL).
- `go vet -mod=vendor` passed for the same affected packages.
- `go build -mod=vendor ./cmd/kubron-server` passed after temporarily supplying an empty `frontend/dist` embed directory; the generated binary was removed. Actual frontend assets were not built.
- Full `go test ./internal/...` and race-enabled tests exceeded the available command time limit; they are not reported as passing.
- The current D0 implementation adds PostgreSQL tests for authoritative reservation identity, durable rollout binding and generic API enforcement, plus the Organization fence concurrency matrix and Run/Step read-validation tests. Local PostgreSQL 16 execution on the PR head: `./internal/pgstore`, `./internal/app`, `./internal/run/...` and `./internal/autonomy/...` pass; CI on the current head is still required.
- PostgreSQL integration/concurrency tests on the current HEAD must pass, including Source mutation/disable and cross-tenant Critical Audit isolation, fresh-vs-replay consume, authoritative Plan/Step/Attempt/Target identity, generic rollout transition/reconciliation and StopCriteria, the complete SQL writer concurrency matrix, and missing-fence fail-closed.
- Frontend tests/lint/i18n were not run because `frontend/node_modules` is not present in the supplied archive.

## P1 state at this revision

1. **Durable Rollout Binding / generic API bypass:** implementation and PostgreSQL tests added. Read validation is now complete: one `validateRunSnapshots` is used by GetRun, GetStep, ListRuns, ListSteps, ResolveCreateRunIdempotency, ClaimStep and the budget readers; partial or contradictory bindings return an error (tests: Run/Step revision mismatch, DeploymentID mismatch, missing Run or Step binding, substituted PlanDigest, damaged TargetRef, ordinary Phase 5 Run unchanged). Local PostgreSQL run passes; CI execution on the current head is pending.
2. **Authoritative Budget identity:** implementation and PostgreSQL tests added. Reservation now validates committed Plan, Run/Step manifest, Action ID/version, TargetSnapshot and all eight TargetIdentity fields, Attempt snapshot and recorded reservation before insert. Tests cover each Action/Target component and mismatched Plan/Run/Step/Attempt/tenant/digest plus corrupted snapshots. CI execution is pending.
3. **Organization Revision Fence inventory:** INSERT/DELETE/cascade/maintenance/raw-SQL coverage with independent-connection tests (see above). The one real gap found, TRUNCATE bypassing the row-level fence (G-1), is closed by migration 0032 with a 15-table TRUNCATE matrix. Local PostgreSQL 16 run of `./internal/pgstore` and `./internal/migrate` passes; CI on the current head is pending.

All three P1 items are implemented and pass locally on PostgreSQL 16; no P1 is declared closed in the merge sense until its PostgreSQL tests pass on the current HEAD and the full CI/race/CodeQL/DCO checks are green.

## Remaining gates before merge / Lane D

1. Architect reviews ADR-0074 and the lock/transaction contracts.
2. CI runs all PostgreSQL integration tests on independent connections, including source mutation/revoke/restart/fencing, last-unit budget contention, ambiguous commit/readback, rollout StopCriteria, lock-order and deadlock tests.
3. Full Go tests, race tests, frontend build/tests, i18n/lint and repository CI pass.
4. Keep Lane D blocked until all three P1s below are closed by implementation/tests and current-head CI is green. Rollout-bound dispatch remains intentionally refused until Lane D provides the final GuardDispatchTx boundary.
5. Lane D consumes the typed Trigger context, DB-clock budget API and rollout-aware Step APIs; no Plan/dispatch integration is claimed by D0.

No production Autonomous dispatch or Action allowlist change was made.
