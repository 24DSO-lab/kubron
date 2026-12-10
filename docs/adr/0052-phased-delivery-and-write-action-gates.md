# ADR-0052: Поэтапная реализация и gates для Kubernetes write actions

- Статус: принято (ретроспективная фиксация согласованной последовательности); Phase 4 — **Implemented** (доказательства PR #367 и PR #368; PR #368 ожидает merge в `refactor`); независимый Security Review — **Accepted**.
- Дата: 2026-11-28
- Связано: ADR-0035…0051

## Контекст

После v1.3.0 целевая архитектура включает техническую identity, authorization, target/policy foundation, planning, approvals, durable execution, recovery и постепенную автономность. Нельзя безопасно реализовывать Kubernetes write actions или Autonomous Mode до готовности всех необходимых security и execution foundations.

## Решение

Реализация идёт через последовательные фазы. Постоянные архитектурные решения и их статусы фиксируются в ADR; implementation handoff оформляется временными developer prompts:

1. **Architecture baseline / Phase 0:** границы доменов, package dependency graph, operation context, persistence/atomicity requirements, Desktop/Web parity, failure/threat model.
2. **Identity & Authorization / Phase 1:** User/Team/Service principals, subject-aware credentials, grants/delegation, durable critical audit. Phase 1 не разрешает новые Kubernetes write actions.
3. **Target & Policy Foundation / Phase 2:** Target Groups, ownership/revisions, bounded selector resolution, immutable target snapshots, Autonomy Policies и Profiles. Необходимо доказать restrictive inheritance и fail-closed evaluation.
4. **Assisted Planning / Phase 3:** typed Action Catalog, read-only/diagnostic Operations, immutable Plans, canonical digest, revision-bound approvals и atomic Plan Commit. До завершения revision consistency нельзя создавать исполнимые mutating Plans.
5. **Durable Run Engine / Phase 4:** Run/Step persistence, state machines, leases/fencing, idempotency, cancellation, recovery/reconciliation. Сначала read-only и side-effect-free действия.
6. **Restricted Assisted writes / Phase 5:** только ограниченный allowlist mutating Actions с action-specific preconditions, critical audit intent, verification, retry/recovery и security review.
7. **Policy-based Autonomy / Phase 6:** только ограниченные low-risk Actions, scopes, budgets, time windows и explicit policy enablement; staged rollout и kill switch.
8. **Cross-cluster and Goal-based / Phase 7:** parent/sub-runs, per-cluster identities, waves/blast-radius, partial outcomes и Goal decomposition в typed Actions.
9. Фазы могут иметь параллельные implementation lanes только после принятия общих ADR и явного file ownership. Параллельная работа не может менять принятые архитектурные решения независимо; изменения сначала вносятся в соответствующие ADR.
10. Переход между фазами требует acceptance evidence: unit/contract/integration/E2E tests, failure injection, security review, Desktop/Web parity и подтверждённый CI. Зелёный CI сам по себе не доказывает архитектурную полноту, но является обязательным gate.
11. Новая mutating Action не включается в production allowlist только потому, что её adapter реализован. Она должна пройти все применимые gates ADR-0043…0047 и иметь отдельный documented risk/verification/recovery contract.
12. Никакой phase completion не означает автоматического включения Autonomous mode. Observe остаётся default; Assisted/Autonomous включаются только явной политикой и в поддерживаемом scope.

## Альтернативы

- Реализовать полный execution engine до identity/authorization foundations.
- Разрешить write actions сразу после успешного Plan creation.
- Параллельно менять shared contracts в нескольких lanes.
- Включить глобальный Autonomous mode после завершения одной фазы.

Отклонены как создающие security gaps и неуправляемые интеграционные риски.

## Последствия

- Контракт фазы содержится в связанных принятых ADR. Отдельные Contract Freeze, Engineering Package и постоянные architecture documents не создаются.
- Для активной реализации используются временные developer prompts; после review, зелёного CI и интеграции prompts удаляются, а статусы ADR обновляются.
- Phase 3 включает задачу Atomic Plan Commit, но не подменяет Phase 2 prerequisites.
- Write actions и Autonomous Mode остаются заблокированными до прохождения всех соответствующих gates.

## Phase 4 status and exit gates (updated 2026-12-08)

- Phase 4 architecture contract is frozen by the Phase 4 implementation sections in ADR-0046/0047 and retention clarification in ADR-0050.
- PR #367 merged into `refactor` (base commit `886ad592`). The final transaction-abort evidence is covered by PR #368. All Phase 4 exit criteria are implemented and evidenced; Phase 4 is **Implemented** on the PR branch, with PR #368 pending merge.
- Parallel implementation is permitted only with package/file ownership in ADR-0046 §8 and shared contracts fixed before lane work. Shared domain contracts cannot be independently redefined by a lane.
- Phase 4 production execution allowlist remains empty: no production Action adapter is executable. Test-only adapters exercise the shared read-only/side-effect-free Engine contract. No Kubernetes write allowlist, autonomous execution, scheduler, periodic schedule, cross-cluster orchestration, parent/sub-runs, goal decomposition, general compensation, shell/kubectl/scripts, plugin runtime/dynamic Action loading or Desktop daemon.
- Exit requires: (1) Run/Step domain transition and idempotency contract tests; (2) File crash-recovery, single-process serialization and fail-closed tests; (3) PostgreSQL 16 multi-connection claim/fencing/DB-time/unique-key tests; (4) shared Engine audit-before-dispatch, verification, cancellation and failure-injection tests; (5) race detector, unit/contract/integration/E2E CI; (6) Desktop/Web runtime ownership and reconnect/restart tests, including dedicated failure-injection coverage for PostgreSQL connection loss while Web workers are active; (7) security review proving tenant isolation, Plan integrity and per-Step identity/authorization revalidation.
- Green CI alone is insufficient. No phase gate permits Kubernetes writes; those remain Phase 5 and require their own Action-specific security and verification gates.

## Phase 4 implementation evidence (updated 2026-12-08)

Status: **Implemented** (2026-12-10; final evidence on PR #368, pending merge into `refactor`). Criteria (1)–(7) are met: criteria (5)–(6) passed on the integrated PR #367 code and final PostgreSQL 16 transaction-abort coverage passed on PR #368; criterion (7) is covered by the independent Security Review (**Accepted**, 2026-12-10). PR #367 is merged into `refactor`. Nothing below widens the Phase 4 scope.

Integrated components: `internal/run/engine/domainrepo` (Engine port over the Run domain repositories, File and PostgreSQL), `internal/run/engine/production` (immutable execution allowlist, empty in Phase 4, fail-closed catalog and Runner), `internal/run/engine/securitygate` (production security gate), `internal/run/worker` (worker supervisor), the `run.WorkSource` discovery port, `app.NewWebRunRuntime` wired into `cmd/kubron-server`, and `app.NewDesktopRunRuntime` wired into `App.startup`/`App.shutdown`. A test adapter exists only in `_test.go` files; an architecture test fails the build if production code calls `production.NewRegistry`.

Exit criteria and evidence:

1. Domain transition and idempotency contracts: met. `internal/run` domain tests and the shared File/PostgreSQL contract tests in `internal/run/engine/domainrepo` (identical scenarios on both backends).
2. File crash recovery, single-process serialization and fail-closed behavior: met. `filestore` tests; `fileprocesslock` tests (exclusive across processes, released when a process exits without Close); Desktop lifecycle tests in `internal/app` (the data-root lock is held while workers run and until the process releases the graph).
3. PostgreSQL 16 multi-connection claim, fencing, DB time and unique keys: met. `internal/pgstore` run tests, including independent-connection claim serialization, renewed-lease revision, read-only revalidation of a committed Plan and the dispatch/outcome transitions. Each PostgreSQL integration test uses a private database because test packages run in parallel against one server.
4. Shared Engine audit-before-dispatch, verification, cancellation and failure injection: met. Contract tests: audit-intent failure blocks dispatch; audit-outcome failure never becomes success and recovery finalizes without a second dispatch; ambiguous dispatch becomes unknown and is never repeated; security denial blocks before any intent; cancellation before dispatch and a cancel/dispatch race are linear; a crash after dispatch recovers without repeating the Action; a live lease cannot be taken over; a stale worker is fenced for intent, fence validation and renewal; lease renewal during an Action keeps fencing valid.
5. Race detector and unit/contract/integration/E2E CI: **met on tested PR HEAD `e76eedb66a4c23c2b6c17cb75058b21190b0d9b0`**. The full CI workflow passed, including Go build/vet/test, race, Windows, lint, frontend, Web build, PostgreSQL 16 integration, Web/Teams/HA E2E and the `Record verified tree` gate. Separate Firefox E2E, Credential integration and CodeQL workflows also passed; see the current run evidence below.
6. Desktop/Web runtime ownership and restart: **met on the PR branch**. Desktop workers belong to the process, outlive the start context, stop with the process, recover at the next launch, and the data-root lock is held for the whole process lifetime. Web: two replicas sharing PostgreSQL arbitrate a Run exactly once; interrupted work is recovered after process restart without repeating the Action; startup/shutdown are deterministic and a failed start leaves nothing running. The deterministic outage suite cuts a TCP proxy at observation, claim, lease renewal, dispatch-boundary, fence-recheck, post-dispatch, provisional-outcome, Critical Audit outcome, Step finalization, reconciliation claim, recovered-outcome finalization and Run aggregate finalization boundaries. Post-commit hooks return explicit lost-acknowledgement errors. Recovery uses the proxy-backed replica pool. Every scenario checks the durable snapshot before outage, during outage and after recovery: Run/Step state, lease shape and fencing, Critical Audit intent/outcome consistency and dispatch count; scenario-specific assertions verify the expected state at each failure boundary. Dedicated tests cover lost acknowledgement after `ClaimReconciliation`, recovered-outcome finalization and Run aggregate finalization. Two-replica claim arbitration uses a channel barrier rather than timing sleeps. Expired reconciliation leases can be taken over only with a higher fencing token and revision; this is covered by the domain transition test and File/PostgreSQL backend tests. The outage runtime tests use barriers, channels and lease deadlines, not `time.Sleep`.

  CI execution evidence for the current PR head: `e76eedb66a4c23c2b6c17cb75058b21190b0d9b0`. CI run [48539316715](https://github.com/24DSO-lab/kubron/actions/runs/48539316715) passed. Its PostgreSQL 16 job [149129444733](https://github.com/24DSO-lab/kubron/actions/runs/48539316715/job/149129444733) passed PostgreSQL store/Web App integration and the production Run Engine outage group with `KUBRON_REQUIRE_POSTGRES=1`; the logs show every outage scenario passing, including `ClaimReconciliation`, recovered-outcome finalization and Run aggregate finalization. Separate successful runs: Firefox E2E [48539316515](https://github.com/24DSO-lab/kubron/actions/runs/48539316515), Credential integration [48539316324](https://github.com/24DSO-lab/kubron/actions/runs/48539316324), CodeQL [48539316419](https://github.com/24DSO-lab/kubron/actions/runs/48539316419).

7. Security review of tenant isolation, Plan integrity and per-Step identity/authorization revalidation: **met**. Tenant ownership, Plan integrity, Approval binding and the Phase 4 allowlist are enforced and tested. Per-fact revalidation exists for Web (`PlanRepository.ValidateForExecution`: catalog, target, policy/profile/binding, identity, credential binding, grants, delegations) and Desktop (`DesktopFactRevalidator`: exact TargetSnapshot/digest, Target Group and Autonomy revisions, identity/credential binding, local-user and RBAC state). The independent Security Review of the final Run creation/dispatch change returned **Accepted** on 2026-12-10; see «Independent Security Review» below.

Integration status:

- PR #367 is merged into `refactor`. PR #368 adds the final deterministic Claim/Recovery transaction-abort tests and this evidence update. Phase 4 is **Implemented** on the PR branch; PR #368 is pending merge so the final tests and status record enter `refactor` together.

Accepted residual test limitation:

- Full Web Plan-to-Run integration remains split across tests: the Web Run creation test uses the production `webRunAuthorizer`, immutable catalog validator and PostgreSQL RunRepository with a test Plan reader; separate integration tests exercise the full Web Plan/TrustedFacts graph, while the Web runtime worker test uses real PostgreSQL Run/Step persistence with test Plan/facts sources. The review assessed this as a test-fixture limitation, not a demonstrated security bypass; it is accepted as non-blocking and is not a separate Phase 4 exit criterion.





## Run creation / dispatch separation follow-up (2026-12-10)

Status: **Implemented** (included in the Phase 4 evidence integrated by PR #368; merge pending). This follow-up does not widen Phase 4 and does not change the empty production Action allowlist.

- Production `App.CreateRun` now uses one Web/Desktop CreateRunService contract. It validates the committed Plan/digest, owner scope, requester authorization, current Approval and idempotency, then checks every exact Operation/Action against the immutable catalog snapshot. Catalog membership is not execution permission; Run creation no longer requires a registered adapter.
- The production execution registry remains empty. No `incident.investigate@1`, `incident.open@1`, test adapter or Kubernetes write Action was registered. No dispatch bypass or Autonomous Mode was added.
- Worker discovery no longer silently leaves non-allowlisted Runs queued. A pending Step reaches the shared Engine; SecurityGate denies the empty production allowlist and the existing state machine records StepBlocked and RunBlocked before Step intent, Critical Audit intent, dispatch boundary or adapter invocation.
- SecurityGate checks the allowlist during initial execution revalidation and again after the durable Critical Audit intent immediately before the fenced dispatch boundary. The production registry Runner remains a separate fail-closed adapter boundary.
- Focused tests added/updated: Web durable Run creation with the production Web authorizer and PostgreSQL RunRepository; Desktop App.CreateRun through the real File graph; Web and Desktop production-worker blocking of known but non-allowlisted Actions; immutable catalog unknown/mismatched Action rejection; worker handoff to Engine; final allowlist revalidation denial after Critical Audit intent but before dispatch; ambiguous `audit.ErrOutcomeUnknown` handling without a second Action dispatch; unknown Action blocking before any intent or dispatch; single-identity/Action-cluster mismatch rejection.
- Web and Desktop share the same Engine/worker/allowlist and state transitions. Existing Run/Step states are reused; no new persisted state or migration is introduced.
- Independent Security Review: **Accepted** on 2026-12-10 after review of the actual code and tests; see «Independent Security Review» below.
- CI: **passed** on tested code HEAD `e76eedb66a4c23c2b6c17cb75058b21190b0d9b0`; all required CI jobs passed, including the `Record verified tree` gate. See the run links in «CI evidence» below.

The Security Review is Accepted and the required CI gate passed on tested code HEAD `e76eedb66a4c23c2b6c17cb75058b21190b0d9b0`. PR #367 is merged into `refactor`; the final Claim/Recovery pre-COMMIT rollback gap is closed by PR #368. Phase 4 is **Implemented**. The split Web full-chain test fixture remains an explicitly accepted, non-blocking residual limitation.


## CI evidence (2026-12-10)

Verified code HEAD: `e76eedb66a4c23c2b6c17cb75058b21190b0d9b0` on `phase4/web-worker-outage-coverage`, targeting `refactor`.

- [CI — all jobs successful](https://github.com/24DSO-lab/kubron/actions/runs/48539316715). Includes Go build/vet/test, Go race, Windows, golangci-lint, govulncheck, dependency/license checks, frontend test/type-check/build, Web server build, restore check, PostgreSQL 16 store/Web App and Run Engine integration, plus Web, Teams and HA Playwright E2E. The [PostgreSQL 16 job](https://github.com/24DSO-lab/kubron/actions/runs/48539316715/job/149129444733) passed both integration steps; its Run Engine logs show every outage scenario passing, including reconciliation-claim lost acknowledgement, recovered-outcome finalization and Run aggregate finalization. The [Record verified tree gate](https://github.com/24DSO-lab/kubron/actions/runs/48539316715/job/149134570485) also succeeded.
- [E2E (Firefox, CSP) — successful](https://github.com/24DSO-lab/kubron/actions/runs/48539316515).
- [Credential integration (Keycloak) — successful](https://github.com/24DSO-lab/kubron/actions/runs/48539316324), including Application regression tests.
- [CodeQL — successful](https://github.com/24DSO-lab/kubron/actions/runs/48539316419).
- [Mirror to GitLab — successful](https://github.com/24DSO-lab/kubron/actions/runs/48539308669).

The evidence is pinned to the tested code HEAD above. This ADR status update does not alter application code, security contracts, or the production Action allowlist.

## Security closure follow-up (2026-12-10)

The implementation follow-up closes two concrete gaps found while reviewing the Phase 4 production graph:

1. Desktop execution-time revalidation now checks the exact stored TargetSnapshot and its canonical digest, in addition to the current Target Group revision and the other Plan-bound fact domains. Missing/corrupt snapshot data is a denial.
2. Web Run creation now resolves the Plan owner from a committed Plan row constrained to the PostgreSQL runtime organization, rejects ambiguous IDs, then performs exact owner authorization. Organization-owned Plans require organization administration; Team-owned Plans require `PermOperate` in that Team. The Team identifier is no longer compared to the Organization identifier.

Both surfaces continue to use the common `run.CreateRunService`; their authorizers remain runtime-specific. Desktop additionally validates its local Plan-bound user through both the current session binding and the session-independent local-user directory/RBAC digest. Logout and a different signed-in user remain fail-closed, as required by the current Desktop policy.

The production execution allowlist remains empty. No Kubernetes write Action, autonomous execution path, scheduler, or daemon was added.

**Phase 4 exit status: Implemented.** The independent Security Review is **Accepted** and criterion (6) is evidenced by the PostgreSQL 16 outage suite on tested PR HEAD `e76eedb66a4c23c2b6c17cb75058b21190b0d9b0`. The final pre-COMMIT Claim/Recovery rollback gap is closed by PR #368 (see «Phase 4 closure evidence — PR #368»). The local `.test/vendor.tar.gz` archive was out of sync with `go.mod` (AWS SDK and Kubernetes modules differ), so a local canonical `-mod=vendor` run was unavailable; this did not block the authoritative GitHub Actions runs recorded below.


## Independent Security Review (2026-12-10)

Reviewed implementation commit: `5025becdb59312fdbeb88ba47039edca72ee5a2a`. At review time, the PR code HEAD was `2bd8d5b2bd7483ebb4275024f331771c0679c8b1`; the review/closure commit `07efcac037944e5ef3aac2f73de2c130b4a921de` changes only this ADR, not application code.

**Verdict: Accepted.** The review examined the implementation and tests for each requested area:

1. **Tenant isolation — accepted.** Web Plan resolution is constrained to the runtime organization; owner scope is resolved from the committed row, ambiguous IDs fail closed, and Team/Organization authorization is checked against the exact owner. Run/Step reads and transitions are owner-scoped; cross-tenant cases are tested.
2. **Plan integrity and digest — accepted.** Committed Plans are validated and cloned before Run creation; the Run binds the Plan ID/digest, and the Engine re-reads and validates the committed Plan and Step manifest before execution.
3. **Approval binding — accepted.** Approval events are evaluated for the exact Plan and owner both at Run creation and during execution revalidation. Approval is a precondition, not an execution grant.
4. **Identity and RBAC — accepted.** Web revalidates the Plan-bound identity, grants and delegations. Desktop revalidates the Plan user independently of ambient session state, checks the current sign-in binding and local-user/RBAC state, and fails closed on logout, user changes or unavailable sources.
5. **CredentialBinding and ClusterID — accepted.** Revalidation binds the exact credential binding, principal, cluster and credential version. Run creation rejects an Action cluster that does not match its Plan identity; no credential fallback or identity substitution is permitted.
6. **Target Group and Autonomy revisions — accepted.** Web validates current owner-scoped Target Group, snapshot, policy, profile and binding revisions. Desktop validates the exact stored TargetSnapshot and canonical digest, Target Group revision, and current active Autonomy policy/profile/binding revisions.
7. **Run/Step transitions — accepted.** Existing state machines and durable transitions are preserved; domain and shared backend contract tests cover idempotency, cancellation, verification, blocking, unknown outcomes and recovery.
8. **Lease and fencing — accepted.** Claims, renewals, transitions and dispatch use lease revision/fencing checks. PostgreSQL tests cover independent-connection claim serialization, DB-time expiry, stale-worker rejection and lease renewal.
9. **Critical Audit ordering — accepted.** Durable Step intent precedes Critical Audit intent; security facts and allowlist are revalidated after the audit intent and immediately before the fenced dispatch boundary; the fence is checked again before Runner invocation.
10. **`audit.ErrOutcomeUnknown` — accepted.** Ambiguous intent writes are resolved only by reading back and matching the exact stored intent. An unresolved intent is fail-closed and cannot dispatch. An ambiguous outcome remains unknown rather than being reported as success.
11. **No repeated dispatch after ambiguous outcome — accepted.** The durable dispatch marker and unknown/interrupted state prevent automatic redispatch. Engine, repository contract and recovery tests assert that an Action is not invoked a second time.
12. **Empty production Action allowlist — accepted.** `production.Production()` is empty; SecurityGate denies non-allowlisted Actions and the registry Runner independently rejects missing adapters.
13. **No Web/Desktop SecurityGate bypass — accepted.** Both production runtimes use the shared Engine, worker, SecurityGate and production registry composition. The production constructors select the empty registry; denial is tested on both surfaces.
14. **No production registration path for test ActionAdapters — accepted.** Test adapters are confined to test code. `TestNewRegistryIsNotUsedByProductionCode` statically rejects production references to `production.NewRegistry` or `production.Entry`; the registry exposes no mutators.

**Findings:** No blocking security defect was identified in the reviewed scope. The production execution allowlist remains empty. No Kubernetes write Action, dispatch bypass or Autonomous Mode is enabled by Phase 4.

**Remaining limitation at the time of this review:** The Web worker outage suite then lacked dedicated failure-injection coverage for reconciliation-claim acknowledgement loss, recovered-outcome finalization and Run aggregate finalization, plus complete per-scenario durable-state assertions. That historical gap is now closed on tested PR code HEAD `e76eedb66a4c23c2b6c17cb75058b21190b0d9b0`; see the Phase 4 implementation evidence and CI run [48539316715](https://github.com/24DSO-lab/kubron/actions/runs/48539316715). The separate Web Plan-to-Run test-fixture split remains an accepted, non-blocking verification limitation; it is not represented as a single end-to-end test.


## Phase 4 closure evidence — PR #368 (2026-12-10)

Status: **Phase 4 — Implemented.** PR #367 is already merged into `refactor` at base commit `886ad5920166a00c81692c214d09cbb5838eec0c`. PR #368 closes the final missing pre-COMMIT transaction rollback evidence. The PR targets `refactor` and is intentionally left open for the repository owner to merge.

Verified code HEAD: `907f92a8555a0b8ee277511096159ddba589abce` (`phase4/pg-transaction-abort-tests`).

### Claim transaction abort

- `TestRunWorkerClaimTransactionRollback` passed against PostgreSQL **16.16**.
- A test-only trigger blocks the Claim transaction after its durable Run/Step writes and before COMMIT, using a transaction-scoped advisory lock.
- The test observes the backend waiting on that lock through `pg_stat_activity`, cuts the worker TCP connection, and waits for backend exit. No `time.Sleep` and no production failure hook are used.
- An independent connection verifies rollback: Run remains queued at its original version; Step remains pending at its original version; no lease, fencing-token advance, attempt reservation or Claim command receipt remains; Action dispatch count is zero.
- After removing the test trigger and restoring connectivity, the Run completes with exactly one dispatch.

### Recovery transaction abort

- `TestRunWorkerRecoveryTransactionRollback` passed against PostgreSQL **16.16**.
- A test-only trigger blocks the Recovery/Reconcile transaction after its Step write and before COMMIT, again using an advisory-lock barrier observed through `pg_stat_activity`.
- The worker TCP connection is cut and backend exit is observed before checking state from an independent connection.
- Run and Step snapshots remain byte-for-byte equivalent at the domain snapshot level; the original dispatch marker and fencing state remain intact; no reconciliation command receipt is committed; dispatch count remains exactly one.
- After removing the trigger and restoring connectivity, recovery completes without a second Action dispatch.

### CI evidence

- [CI workflow — successful](https://github.com/24DSO-lab/kubron/actions/runs/48553606483), on code HEAD `907f92a8555a0b8ee277511096159ddba589abce`.
- [PostgreSQL 16 job](https://github.com/24DSO-lab/kubron/actions/runs/48553606483/job/149177096927) ran with `KUBRON_REQUIRE_POSTGRES=1`; PostgreSQL server log reports **16.16**. Both new tests passed:
  - `TestRunWorkerClaimTransactionRollback` — PASS (0.30s).
  - `TestRunWorkerRecoveryTransactionRollback` — PASS (2.30s).
  - The no-skip guard passed; neither test was skipped.
- The full CI workflow completed successfully, including Go build/vet/test, race, Windows, golangci-lint, frontend, PostgreSQL integration, restore, vulnerability/dependency checks, and Web/HA/Teams E2E.
- Separate workflows also passed: [Firefox CSP E2E](https://github.com/24DSO-lab/kubron/actions/runs/48553606617), [Keycloak integration](https://github.com/24DSO-lab/kubron/actions/runs/48553606556), and [CodeQL](https://github.com/24DSO-lab/kubron/actions/runs/48553606629). The PR also records successful GitLab mirror validation.

PR #368 changes tests and CI only; it does not change Engine, SecurityGate, ActionAdapter, production allowlist, or runtime behavior. The production Action allowlist remains empty. No Kubernetes write Action, autonomous execution path, scheduler, or daemon is enabled by Phase 4.

This ADR update records the verified evidence and Phase 4 status. It does not merge PR #368; the repository owner performs the merge.
