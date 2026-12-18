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
| trigger_sources | internal/pgstore/trigger.go | PutSource FOR UPDATE; processing validation FOR SHARE; proposal 0035 protects raw SQL. |


- BEFORE trigger writers: memberships, group_mappings and helm_repositories use kubron_fence_team_owned_row_change; argo_tokens and principal_credentials use kubron_fence_cluster_owned_row_change; cluster_credentials uses kubron_fence_row_change as a BEFORE trigger.
- AFTER trigger writers: target_groups, autonomy_heads, clusters, trigger_sources (proposal 0035), technical_identities, identity_credential_bindings, authorization_grants and authorization_delegations use kubron_fence_row_change. Users and Teams have security/ownership triggers. Organizations use a dedicated AFTER INSERT / BEFORE DELETE lifecycle trigger.
- Trigger Source has trigger_sources_revision_fence in the non-active proposal migration-proposals/0035_trigger_ingress.up.sql; PutSource also takes the fence FOR UPDATE, while ValidateProcessingContextTx takes FOR SHARE and holds Source/principal/inbox locks through Plan commit. Trigger inbox receipt changes are not Plan-vector facts.
- Cascades: Organization/Team/Cluster parent triggers advance the fence; child trigger functions skip only cascade DELETE paths where the parent owner is already invisible. Unknown owner on INSERT/UPDATE raises an error. Parent deletes and their cascades are part of the same PostgreSQL transaction.
- Maintenance and reconciliation re-encryption update cluster_credentials, argo_tokens or principal_credentials and therefore execute the same DB triggers. TargetSnapshot publication takes the fence FOR SHARE; snapshots are immutable and UPDATE/DELETE are rejected. New snapshots do not change a Plan that references a fixed SnapshotRef+digest.
- Critical Audit intent/outcome rows are append-only and immutable. Action catalog is code/catalog version. External Kubernetes RBAC/provider facts are outside PostgreSQL and require bounded-age preflight; they cannot be covered by the Organization fence.

PostgreSQL concurrency tests use independent connections against the real `CommitPlan`. The matrix now covers INSERT, DELETE, cascade (user, team, cluster), maintenance/raw-SQL re-encryption and upsert writers on every fenced table, in three checks each: writer-first (CommitPlan waits on the same fence row, then conflicts), plan-first (CommitPlan parked after taking the fence; the writer waits and cannot slip in before commit) and fence-missing (writer and CommitPlan fail closed; no fence row is recreated). Extra tests cover an unavailable (locked) fence, Organization cascade delete and insert, and real `Store.Rekey`. Paths that do not change a Plan vector are listed with reasons in ADR-0074. **Gap G-1 (TRUNCATE bypassed row-level triggers) is closed** by active migration `0032_revision_fence_truncate`: a statement-level `BEFORE TRUNCATE` trigger advances every Organization fence, fails closed on a missing fence row, and `TRUNCATE` of the fence table is rejected. The Trigger Ingress proposal is now `0035` (0033 is the active G-2 migration). Remaining out-of-model risk: owner-level `DISABLE TRIGGER` / `session_replication_role=replica`.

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

| Version | Name | Status | Closes |
| --- | --- | --- | --- |
| 0032 | `revision_fence_truncate` | active (loaded by `pgstore.Migrations()`) | G-1 |
| 0033 | `immutable_evidence_truncate` | active (loaded by `pgstore.Migrations()`) | G-2 |
| 0034 | `immutable_rollout_binding` | active, loaded | D0 P1 | PostgreSQL immutable Run/Step binding guards |
| 0035 | `trigger_ingress` (Lane A) | proposal, `migration-proposals/`, **not** loaded | — |

- Actual loader: `migrate.Load` over `migrations/*.sql` requires contiguous versions, so active migrations are 0001..0034. 0033 was taken for G-2 and 0034 for immutable Rollout Binding; the Trigger Ingress proposal was therefore renumbered from 0034 to 0035 and owns its own triggers (`trigger_sources_revision_fence_truncate`, `trigger_inbox_no_truncate`). Tests: `TestEmbeddedMigrationsAreValid`, `TestTriggerIngressMigrationIsProposedButNotExecutable`.
- Object ownership: 0032, 0033 and 0034 down each remove only their own objects; proposal 0035 down removes its own triggers/tables before its referenced 0032/0033 functions are rolled back. Rollback order is **proposal 0035 → active 0034 → 0033 → 0032**. Tests: `TestMigrationOwnershipOf0032And0033AndTriggerIngressProposal`, `TestMigration0033DownThenUpRestoresProtection`, `TestMigration0034DownThenUpRestoresRolloutBindingProtection`.
- D0 P1: migration 0034 freezes Run `rollout_scope` + `rollout_revision` + `rollout_binding_required` and the complete Step `rollout_binding` + `rollout_binding_required` JSONB fields with PostgreSQL `BEFORE UPDATE OF snapshot` triggers. The marker is backfilled for existing bound rows and validated by `RestoreRun`/`RestoreStep`, so missing binding cannot fall back to Phase 5. All other snapshot state remains updateable (CAS/version/state, lease, fencing, cancellation, Attempt and reconciliation lifecycle). Raw SQL mutation/deletion/substitution is rejected with SQLSTATE 23514; ordinary Phase 5 rows remain unchanged. The table owner can still disable triggers, which is an explicit DBA-level threat-model limit.
- Lane C autonomy-control SQL (`proposals/lane_c_autonomy_controls.proposal.*`, with versioned Step outcomes and monotonic stop state) and the Lane B ledger proposal remain inactive; D0 allocates no number for them and they are outside G-2.
- Lane E owns final migration ordering/integration after architecture review.

### G-2 protections added by 0033 (full list and limits in ADR-0074)

- `BEFORE TRUNCATE` guard (SQLSTATE 23514, also through `TRUNCATE ... CASCADE`) on 14 tables: `committed_plans`, `plan_approval_events`, `plan_approval_idempotency`, `plan_idempotency`, `target_snapshots`, `critical_intents`, `critical_outcomes`, `autonomy_revisions`, `audit_events`, `durable_runs`, `durable_steps`, `durable_attempts`, `durable_attempt_reservations`, `durable_run_commands`.
- Append-only (UPDATE and DELETE rejected): `autonomy_revisions`, `plan_idempotency`, `plan_approval_idempotency`, `durable_run_commands`.
- Durable guard on `durable_runs`, `durable_steps`, `durable_attempts`, `durable_attempt_reservations`: identity columns frozen, client DELETE rejected, rows disappear only through a referential cascade; CAS writers keep working. Migration 0034 additionally freezes Run `rollout_scope`/`rollout_revision` and the complete Step `rollout_binding` JSONB fields while allowing all other snapshot state transitions.
- `audit_events` gets the TRUNCATE guard only.
- Tests: `TestImmutableEvidenceTruncateIsRejectedOnEveryEvidenceTable`, `TestImmutableEvidenceRowGuards`, `TestImmutableEvidenceTruncateInventoryFromCatalog`.

### Rollout replay regression status

- `TestPostgresReconcileInterruptedReplayRejectsDamagedRolloutBinding`: initial reconciliation, unchanged idempotent replay, privileged test-only Step binding corruption, then rejected replay; Run/Step/Attempt/command/outcome/audit counts remain unchanged on rejection.
- `TestPostgresUpdateOutcomeSummaryReplayRejectsDamagedRolloutBinding`: initial summary update, unchanged idempotent replay, privileged test-only Step binding corruption, then rejected replay; Run summary, command receipt, rollout outcomes, StopCriteria rows and audit count remain unchanged.
- These close the two replay limitations previously listed in ADR-0074. Test-only corruption explicitly disables user triggers to model privileged tampering; regular direct SQL UPDATE is rejected by migration 0034.

### Known limits of the database guards

- The table owner can run `ALTER TABLE ... DISABLE TRIGGER` (or use `session_replication_role = replica`); this disables every guard and fence trigger.
- Cascade deletion of `durable_*` rows when a team is deleted is kept on purpose.
- UPDATE of `snapshot` remains allowed for CAS/state transitions, but migration 0034 rejects changes to Run `rollout_scope`/`rollout_revision` and Step `rollout_binding`; remaining snapshot integrity is checked on read (`validateRunSnapshots`).
- Lane C tables (`autonomy_rollouts` and the others) stay in the inactive proposal and are not covered by G-2.

## Validation performed

Local, PostgreSQL 16.15, Go 1.27.5, vendored dependencies, `-p 1` (the suites recreate the schema), this working tree:

- `go vet` clean for `./internal/pgstore ./internal/app ./internal/run/... ./internal/testsupport/...`.
- `go test -count=1` passed for `./internal/pgstore ./internal/migrate ./internal/app ./internal/run/... ./internal/autonomy/... ./internal/trigger/... ./internal/plan/... ./internal/store/...`.
- `go test -race` passed for the new Run/Step replay/read, rollout-provenance and Budget tests in `./internal/pgstore`.
- Mutation check: disabling `verifyStepReplayTx` makes 39 subtests of `TestPostgresClaimStepReplayRevalidatesCurrentState` fail.
- `go build ./...` fails only because `frontend/dist` (embedded assets) is absent; this is unrelated to the change.

NOT run locally and therefore not claimed: the full `go test ./...` and `-race` over the whole repository, E2E HA two replicas, Web PostgreSQL/teams, Web Playwright/kind, CodeQL, Credential integration, DCO CI, frontend tests/lint/i18n. That pass was local only; the G-2 pass below was pushed to PR #393, where CI runs.


## D0 completion pass — Rollout Binding over the complete Step set and G-2

Rollout Binding is now decided over the **complete** Step set of a Run: `verifyRunSnapshots` returns the verified Plan context and `validateDurableRolloutBinding(ctx, q, run, steps, stepID)` classifies the Run from all Steps, so a Run whose Run-level binding and selected Step's binding were stripped while a sibling Step stays bound is no longer served as an ordinary Phase 5 Run. The writers in `TransitionStep` and `ReconcileInterrupted` take the Run → all Steps row locks and re-validate the set under them. Tests (`run_rollout_complete_binding_test.go`): `TestPostgresRolloutBindingIsDecidedOverTheCompleteStepSet`, `TestPostgresPartialBindingIsNotClassifiedAsPhase5`, `TestPostgresCompleteBindingAndOrdinaryPhase5RunsStillTransition`, `TestPostgresBindingIsRevalidatedUnderLocksAfterConcurrentChange`.

G-2 is closed by migration 0033 (protections and limits above). Test fixtures that emulate a privileged writer now lift the guards explicitly with `withUserTriggersDisabled`, including the forged `durable_run_commands` receipts in `TestPostgresClaimStepReplayRevalidatesCurrentState`.

Local validation of this pass (PostgreSQL 16.16, Go 1.27.5, vendored, `-p 1`): `gofmt -l` and `go vet ./...` clean; the full `internal/pgstore` suite passed except the forged-receipt cases fixed in this pass, which then passed; `go test -race` over `internal/...` passed for the packages up to `internal/logging` in alphabetical order. The remaining race packages and `go test ./...` were deferred to CI and are not claimed as run locally.

## D0 completion pass — Run/Step replay/read integrity

Status: implemented and verified locally on PostgreSQL 16.15; **D0 is not declared closed** (see "Open items"). Details and the full per-API table are in ADR-0074, section "Run/Step read, replay и mutation paths".

Correction of an earlier statement: this handoff previously said one `validateRunSnapshots` covered GetRun, GetStep, ListRuns, ListSteps, ResolveCreateRunIdempotency and ClaimStep. That was not accurate for command-receipt replay, `CreateRun` replay (manifest only, READ COMMITTED), `ListSteps`/`ListRuns` (validation and returned rows in different snapshots), `GetAttempt` and `RenewLease`.

| Blocker | Root cause | Fix | Regression tests |
| --- | --- | --- | --- |
| P1 CreateRun replay | existing Run validated by manifest only, in the write tx (statement-level snapshots) | write tx rolled back on key conflict; existing Run resolved in one RR read-only snapshot with full validation and Plan ID/digest match; new Run validated before commit | `TestPostgresCreateRunReplayRevalidatesCompleteAuthority` (ordinary + rollout-bound, 13 plan-side and 7 binding tamperings, positive controls), `...Concurrent`, `...DoesNotCrossTenantsOrChangedRequests` |
| P1 ClaimStep replay | stored receipt Step returned as truth | full validation under Run→Steps row locks, receipt compared with current Step, stale → `ErrVersionConflict`, current Step returned | `TestPostgresClaimStepReplayRevalidatesCurrentState` (tampers, forged receipts, moved-on Step, foreign Organization, 16-way concurrent replay, no extra reservation) |
| P1 ListSteps | validation and Step query in separate snapshots | one RR read-only tx, page cut from the validated set | `TestPostgresReadersReturnOnlyRowsOfTheValidatedSnapshot` (concurrent binding flipping), `...ValidateEveryReturnedRow`, `...PagesFromOneValidatedSet` |
| Audit: ListRuns | candidates and per-Run validation in separate snapshots; candidates returned | single RR tx, validated objects returned | same as above |
| Audit: GetAttempt, RenewLease, RecordStepIntent, TransitionRun, RequestCancel, UpdateOutcomeSummary, TransitionStep/Reconcile replay | no parent validation / stored receipt returned unchecked | `verifyStepReplayTx`/`verifyRunReplayTx`, fresh-path validation | `TestPostgresCommandReplayPathsRevalidateRollout` |
| Audit: authoritative "rollout-bound" marker | binding fields alone could be removed together with a recomputed manifest | committed Plan trigger kind outside `user\|manual\|api` requires a binding | `TestPostgresRolloutBindingRequiredByPlanProvenance` |
| Budget | identity check validated manifest only | full `validateRunSnapshots` before first reservation | `TestPostgresBudgetReservationRejectsDamagedRolloutBinding` |

Mutation/dispatch re-audit: generic TransitionStep/ReconcileInterrupted already took the durable rollout path (D0 earlier); this pass added replay verification and fresh validation. No code in this pass changes Kill Switch, Budget, Time Window or StopCriteria semantics, the Action allowlist or any dispatch authorization; replay never authorizes `Runner.Invoke`. Not re-proved in this pass beyond running the existing suites: StopCriteria counting by terminal Step, Failed/Unknown outcome under active Kill Switch, ambiguous-commit readback.

Organization Revision Fence: row-fenced table inventory is now derived from the database and required to equal the TRUNCATE-fenced set (`TestOrganizationRevisionFenceTruncateCoversEveryRowFencedTable`); `trigger_sources` added to the TRUNCATE matrix; migration 0032 load/rollback test added. `CommitPlan` takes the fence `FOR UPDATE` (stricter than the share-side lock the task text assumed); documented, not changed.

Test fixtures: PostgreSQL-backed tests in `internal/app` and `internal/run/engine/domainrepo` created Runs from in-memory Plans that were never committed and referenced a non-existent TargetSnapshot. That shape cannot occur in production (the Web runtime reads Plans from `committed_plans`), and full validation correctly refuses it. They now commit the Plan through `internal/testsupport/planseed` (test support only).

Behavior change to review: `ListSteps` for a missing or foreign-tenant Run now returns `ErrNotFound`; it previously returned an empty page without error.

## Open items (D0 must not be called complete while these stand)

1. **G-2: closed** by active migration `0033_immutable_evidence_truncate` (see Migrations). `autonomy_revisions`, `durable_*`, `plan_idempotency` and `plan_approval_idempotency` were examined and are now guarded. Residual limits are listed under "Known limits of the database guards".
2. **DCO:** see PR report; several commits authored by `Boss devops` carry `Signed-off-by: Vadim <vmilyash@mts.ru>`, which the project rule forbids. Not changed here (no history rewrite / authorship change).
3. **CI:** E2E HA two replicas, Web PostgreSQL/teams, Web Playwright/kind, CodeQL and Credential integration run only on GitHub; their result on the current PR head is the acceptance evidence and is not claimed here.
4. No dedicated regression tests for `ReconcileInterrupted` and `UpdateOutcomeSummary` replay tampering.
5. Frontend tests/lint/i18n not run.

## P1 state at this revision

1. **Durable Rollout Binding / generic API bypass:** implemented; read, replay and fresh-mutation validation completed in this pass (see above).
2. **Authoritative Budget identity:** implemented; now uses the same full validation.
3. **Organization Revision Fence inventory:** INSERT/DELETE/cascade/maintenance/raw-SQL/TRUNCATE coverage with independent-connection tests; G-1 closed by migration 0032; G-2 closed by migration 0033.

No P1 is declared closed in the merge sense until the PostgreSQL tests pass on the final HEAD and full CI is green.

## Remaining gates before merge / Lane D

1. Architect reviews ADR-0074 and the lock/transaction contracts.
2. CI runs all PostgreSQL integration tests on independent connections, including source mutation/revoke/restart/fencing, last-unit budget contention, ambiguous commit/readback, rollout StopCriteria, lock-order and deadlock tests.
3. Full Go tests, race tests, frontend build/tests, i18n/lint and repository CI pass.
4. Keep Lane D blocked until all three P1s below are closed by implementation/tests and current-head CI is green. Rollout-bound dispatch remains intentionally refused until Lane D provides the final GuardDispatchTx boundary.
5. Lane D consumes the typed Trigger context, DB-clock budget API and rollout-aware Step APIs; no Plan/dispatch integration is claimed by D0.

No production Autonomous dispatch or Action allowlist change was made.

### Final D0 corrections — validation status

- Added PostgreSQL regression coverage for immutable Run/Step Rollout Binding, allowed state-machine updates, migration 0034 backfill and down/up, and separate `ReconcileInterrupted` / `UpdateOutcomeSummary` replay integrity paths.
- `gofmt` is clean and the changed-file whitespace check is clean.
- Local Go tests/vet could not execute: Go 1.27.5 is available, but required Go modules are absent from the module cache and outbound DNS to `proxy.golang.org` is unavailable. The uploaded PostgreSQL 16 packages also cannot be configured in this environment because `libicu74`, `libllvm17t64`, `postgresql-common` and `postgresql-client-common` are unavailable; the installed host has ICU 76, which is not ABI-compatible with the PostgreSQL 16 package.
- CI, CodeQL, E2E Firefox/CSP and Credential integration on the final correction commit remain **pending**. The previously green CI recorded above applies to the earlier PR head `c4dcf7c`, not these final corrections.
