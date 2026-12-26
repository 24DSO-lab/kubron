# ADR-0052: Поэтапная реализация и gates для Kubernetes write actions

- Статус: принято; Phase 4 — **Implemented**; Phase 5 — **Implemented** (Restricted Assisted Write infrastructure); Phase 6 — **Implemented** (Lanes A–G complete; first Web production Scale Action enabled under the ADR-0073 canary exception); независимый Security Review Phase 4 — **Accepted**.
- Дата: 2026-11-28
- Связано: ADR-0035…0051, ADR-0071…0073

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

## Phase 4 status and exit gates (updated 2026-12-10)

- Phase 4 architecture contract is frozen by the Phase 4 implementation sections in ADR-0046/0047 and retention clarification in ADR-0050.
- PR #367 and PR #368 are merged into `refactor`. PR #368 merge commit / Phase 4 base commit: `aaec659fb01b97784fb4d77be93916bd6c550250`. All Phase 4 exit criteria are implemented and evidenced on `refactor`; Phase 4 is **Implemented**. The historical PR-branch evidence and tested HEADs below remain unchanged.
- Parallel implementation is permitted only with package/file ownership in ADR-0046 §8 and shared contracts fixed before lane work. Shared domain contracts cannot be independently redefined by a lane.
- Phase 4 production execution allowlist remains empty: no production Action adapter is executable. Test-only adapters exercise the shared read-only/side-effect-free Engine contract. No Kubernetes write allowlist, autonomous execution, scheduler, periodic schedule, cross-cluster orchestration, parent/sub-runs, goal decomposition, general compensation, shell/kubectl/scripts, plugin runtime/dynamic Action loading or Desktop daemon.
- Exit requires: (1) Run/Step domain transition and idempotency contract tests; (2) File crash-recovery, single-process serialization and fail-closed tests; (3) PostgreSQL 16 multi-connection claim/fencing/DB-time/unique-key tests; (4) shared Engine audit-before-dispatch, verification, cancellation and failure-injection tests; (5) race detector, unit/contract/integration/E2E CI; (6) Desktop/Web runtime ownership and reconnect/restart tests, including dedicated failure-injection coverage for PostgreSQL connection loss while Web workers are active; (7) security review proving tenant isolation, Plan integrity and per-Step identity/authorization revalidation.
- Green CI alone is insufficient. No phase gate permits Kubernetes writes; those remain Phase 5 and require their own Action-specific security and verification gates.

## Phase 4 implementation evidence (updated 2026-12-08)

Status: **Implemented on `refactor`** (2026-12-10; PR #368 merged at `aaec659fb01b97784fb4d77be93916bd6c550250`). Criteria (1)–(7) are met: criteria (5)–(6) passed on the integrated PR #367 code and final PostgreSQL 16 transaction-abort coverage passed on PR #368; criterion (7) is covered by the independent Security Review (**Accepted**, 2026-12-10). The historical tested PR HEADs and CI evidence below are retained. Nothing below widens the Phase 4 scope.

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

- PR #367 and PR #368 are merged into `refactor`. PR #368 added the final deterministic Claim/Recovery transaction-abort tests and this evidence update. Phase 4 is **Implemented** on `refactor`; the tested PR-branch HEAD and historical CI records are retained as evidence.

Accepted residual test limitation:

- Full Web Plan-to-Run integration remains split across tests: the Web Run creation test uses the production `webRunAuthorizer`, immutable catalog validator and PostgreSQL RunRepository with a test Plan reader; separate integration tests exercise the full Web Plan/TrustedFacts graph, while the Web runtime worker test uses real PostgreSQL Run/Step persistence with test Plan/facts sources. The review assessed this as a test-fixture limitation, not a demonstrated security bypass; it is accepted as non-blocking and is not a separate Phase 4 exit criterion.





## Run creation / dispatch separation follow-up (2026-12-10)

Status: **Implemented on `refactor`** (included in the Phase 4 evidence integrated by merged PR #368). This follow-up does not widen Phase 4 and does not change the empty production Action allowlist.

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

Status: **Phase 4 — Implemented.** PR #367 is merged into `refactor` at base commit `886ad5920166a00c81692c214d09cbb5838eec0c`. PR #368 closed the final missing pre-COMMIT transaction rollback evidence and was subsequently merged into `refactor` at `aaec659fb01b97784fb4d77be93916bd6c550250`. The statement that the PR was intentionally left open describes its historical state before that merge.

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

This ADR records the verified evidence and current Phase 4 status. PR #368 is merged into `refactor` at `aaec659fb01b97784fb4d77be93916bd6c550250`; the earlier instruction that the repository owner should perform the merge is historical and no longer pending.

## Phase 5 architecture freeze and exit gates (2026-12-10)

**Phase 5 status: Implemented (2026-12-14); the architecture freeze below remains the phase contract.** Lane D0 (ADR-0071) is Implemented. The freeze does not register or enable any write Action; the production execution allowlist remains empty. See «Phase 5 closure» at the end of this section for evidence.

### 1. Verified infrastructure baseline

- `internal/actioncatalog` supplies immutable versioned Operation/Action definitions, typed input schemas and risk/target/authorization/approval/retry/verification/recovery metadata. The current built-in definitions are planning/read-oriented; catalog membership is not execution permission.
- `internal/target` supplies immutable Target Snapshots with exact ClusterID, Group, Version, Kind, Resource, Namespace, Name and UID identity; ResourceVersion is a separate precondition. Owner-chain data is available for scope analysis.
- `internal/opsplatform.Reader` is read-only (`Get`, `List`, logs and discovery). The `opsplatform` allowlist is a read allowlist, not a write adapter.
- Existing `internal/k8s.Manager` write methods operate through the interactive active-connection/session path. They do not implement Plan-bound Execution Identity, immutable target UID, Critical Audit ordering, shared Engine invocation or independent verification and are not Phase 5 production adapters.
- Phase 4 provides immutable committed Plans, append-only Approval events, Run/Step persistence and state machines, leases/fencing, SecurityGate, Critical Audit, unknown/reconciliation, shared Web/Desktop Engine and an immutable fail-closed production registry. Its production Action allowlist is empty.
- Existing local permissions distinguish `operate` (including scale/restart/rollback) from `write` (higher-risk resource mutation). These local permissions do not replace exact technical grants/delegation or Kubernetes RBAC.
- No existing production write interface currently satisfies the complete Phase 5 contract. Consequently no existing write Action qualifies for the first production allowlist without a dedicated typed adapter and action-specific security work.

### 2. First allowlist decision

The Phase 5 architecture freeze approves **zero production write Actions**. The only candidate for a later, focused implementation/review is `kubernetes.deployment.scale@1`, as specified in ADR-0043. It remains excluded until all of the following are proven: exact UID/resource and concurrency-safe mutation; Plan-bound credential and identity resolution; HPA exclusion or a reviewed interaction policy; actor permission plus exact grant/delegation and Kubernetes RBAC; mandatory exact Plan Approval; Critical Audit-before-dispatch; independent fresh-read verification; unknown/reconciliation behavior; action-specific retry safety; Web/Desktop parity; and independent security review.

Deployment restart, rollback, Pod eviction, generic apply, generic patch/update/delete and arbitrary scripts are excluded for the reasons recorded in ADR-0043. No Phase 5 gate may infer permission to enable them from the candidate scale review.

### 3. Frozen security and execution scope

1. Assisted execution only; Autonomous execution is prohibited.
2. Every Run is created by an explicit authenticated user request for one committed immutable Plan. No schedules, periodic/event-driven triggers or policy-created Runs.
3. Approval binds exact Plan ID/digest, target snapshot/digest, tenant owner, actor/provenance, execution identity and credential-binding reference/version, grant/delegation/ownership facts, policy revision and explicit Assisted decision, Action ID/version, risk/blast-radius context, approval scope and expiry.
4. Any Plan change requires a new Plan and Approval. Any changed security-relevant fact is revalidated; mismatch, revocation, expiry, missing evidence or unavailable source denies dispatch.
5. Target identity is exact: ClusterID + API Group + API Version + Kind + API Resource + Namespace + Name + UID. ResourceVersion is a separate concurrency precondition. No name-only, Kind-only, selector-at-execution or mutable target expansion.
6. Before every side effect recheck tenant ownership, actor permissions, identity, credential binding/version, technical grant, delegation, Approval/revocation, policy and Assisted decision, exact Action allowlist/version, target identity/preconditions, cancellation and lease/fencing.
7. Kubernetes credentials are resolved only inside the trusted backend/runtime boundary. They never enter client payloads, Plan, Run, Step, Evidence, Audit or logs.
8. Critical Audit intent must be durably confirmed before the Kubernetes adapter is invoked. The existing Phase 4 final SecurityGate/fencing checks after intent remain mandatory.
9. Every mutation requires independent fresh-read verification. Kubernetes/API/HTTP success alone is not success.
10. Ambiguous outcomes enter the existing unknown/reconciliation model. Blind retry is forbidden. Retry requires action-specific proof and a new audited Attempt.
11. Compensation is a separate typed Action with its own Plan/Approval/security contract; no automatic rollback.
12. Web and Desktop use the same Action definitions, Engine, SecurityGate, registry, adapter semantics, verification and recovery. Runtime-specific authorization remains.
13. Production registry and SecurityGate accept only exact explicitly allowlisted Action IDs and versions; everything else fails closed.

### 4. Explicit Phase 5 non-goals

Phase 5 does not include Autonomous Mode, Autonomy Policy-triggered execution, schedules/periodic execution, cross-cluster orchestration, parent/sub-runs, goal decomposition, arbitrary shell/kubectl/scripts, arbitrary Kubernetes patch/update/delete, generic manifest apply, dynamically loaded executable plugins, automatic rollback or Desktop daemon. These are not implied by Phase 5 completion and require separate future architecture decisions.

### 5. Phase 5 exit criteria

Phase 5 is complete only when every Action proposed for production allowlisting has all applicable evidence below. A criterion is not met by documentation alone; tests and review evidence must be linked to the exact tested commit.

1. **Action contract/schema tests:** stable Action ID/version, exact GVR and Kind/scope, typed schema, unknown-field rejection, type/range/overflow/cross-field validation, canonical input digest and immutable risk/budget metadata.
2. **Authorization and tenant isolation:** actor permission, technical grant, delegation, tenant owner and cross-tenant denial tests for every runtime.
3. **Approval binding/revocation:** exact Plan ID/digest, target snapshot, identity, credential binding, policy revision, risk context, approver separation/quorum, expiry and append-only revocation; changes between approval and dispatch must deny.
4. **Exact target and UID/resource preconditions:** wrong cluster, Group, Version, Kind, Resource, namespace, name, UID, owner, ResourceVersion, delete/recreate and stale-target tests.
5. **Audit-before-dispatch:** failure injection for Step intent, Critical Audit intent, ambiguous intent readback and final SecurityGate denial after intent; assert zero adapter calls when intent is not durably proven.
6. **Mutation failure injection:** definitive pre-dispatch failure, request not sent, request sent with lost response, API error, timeout, connection reset, process crash and credential revocation around dispatch.
7. **Independent postcondition verification:** fresh read after mutation; stale cache and mutation-response-only verification rejected; wrong UID and mismatched postconditions cannot succeed.
8. **Unknown outcome and recovery:** crash/restart, lease expiry/takeover, lost acknowledgement, unavailable/conflicting read, ambiguous Audit outcome and reconciliation; prove no blind redispatch.
9. **Retry safety:** positive and negative action-specific retry tests, including proof of non-application, changed preconditions, same/different UID, and no transport-layer mutation retries outside the contract.
10. **Compensation isolation:** prove no automatic rollback; any compensation is separately typed, approved, authorized, audited and verified.
11. **Web/Desktop parity:** same Plan/action/fact/failure fixtures produce the same security decision and Step outcome; runtime-specific identity sources are independently validated.
12. **Production allowlist enforcement:** exact ID/version registration, no unknown/missing/test adapter, no dynamic registration, no production reference to test constructors; empty registry remains fail-closed.
13. **Independent security review:** review the actual code, tests, production composition and negative cases; acceptance must identify the exact reviewed commit and any residual limitations.
14. **Full CI:** all repository-required Go build/vet/test/race, frontend checks, Windows/Web builds, PostgreSQL 16 integration, E2E, dependency/security scans and verified-tree gates pass on the same candidate commit.

No Phase 5 production allowlist entry is enabled until every relevant criterion passes for that Action and the independent review explicitly accepts it. A later Action must repeat its own action-specific gates.

### 6. Independent implementation lanes and file ownership

These lanes are an implementation handoff only; they do not authorize concurrent edits to shared contracts before the contracts are fixed.

- **Lane A — Action catalog contract (foundation):** `internal/actioncatalog/**` and its tests; catalog-related changes in ADR-0043. Owns Action ID/version, typed schema, risk, target, permission/grant, approval, retry, verification and recovery metadata. No adapters or registry enablement.
- **Lane B — Kubernetes typed adapter:** `internal/k8s/**` plus a narrowly scoped new writer/adapter package and its contract tests. Depends on Lane A's frozen Action schema and target contract. Must not reuse the interactive active-connection Manager as execution identity or introduce a generic writer.
- **Lane C — Shared Engine/SecurityGate/registry:** `internal/run/engine/**`, `internal/run/engine/securitygate/**`, `internal/run/engine/production/**` and tests. Depends on the Action and adapter contracts. Owns dispatch eligibility and fail-closed allowlist; must preserve Phase 4 repository/state/fencing/audit semantics.
- **Lane D — Web authorization/credential facts:** `internal/app/web_plan.go`, relevant `internal/authorization/**`, `internal/identity/**`, `internal/credential/**`, and narrowly scoped persistence integration/tests. Owns Web actor/tenant/grant/delegation/credential revalidation; does not implement another Engine.
- **Lane E — Desktop parity:** `internal/app/desktop_fact_revalidator.go`, `internal/app/run_runtime.go`, `internal/app/app_run_runtime.go` and Desktop integration tests. Owns local Plan-bound identity and credential revalidation; no daemon and no weaker SecurityGate.
- **Lane F — Integration/security validation:** focused tests under `internal/app/**`, `internal/run/engine/**`, `internal/audit/**` and PostgreSQL integration tests; coordinates the exit evidence and independent security review. ADR-0044/0046/0047/0052 changes are limited to decisions proven necessary by implementation review.

Dependencies: A freezes the Action contract before B/C begin. B implements only the frozen adapter boundary. C integrates B with the shared Engine. D and E provide trusted runtime facts to the same shared gate and may proceed in parallel only after its input contract is fixed. F validates the integrated candidate and cannot weaken contracts to make tests pass. Each shared file has one integration owner; no lane may redefine a shared security contract independently.

### 7. Phase 5 implementation boundary

The Phase 5 implementation may add only ADR-approved typed Action definitions/adapters, their authorization and verification integration, tests and the minimal shared Engine eligibility required to run them. It must not change the Phase 4 durable state machine, persistence schema, lease/fencing protocol, Critical Audit semantics or recovery ownership unless a concrete defect is demonstrated and separately reviewed. This architecture freeze itself changes no production code, Action definition or allowlist.

### 8. Phase 5 closure (2026-12-14)

Status: **Phase 5 — Implemented.** The independent verification of the final code HEAD was reported accepted by the repository owner. The full matrix, test names and residual limitations are in `docs/reviews/phase-5-lane-f-integrated-acceptance.md`; nothing in the exit criteria or the frozen scope above was changed to reach this status.

- Reviewed code HEAD of PR #385: `b7b70d8b257e719cd94d380825c65561593f889f`, base `refactor` at `29eb523a2c4dc6b0563556b90f420e0e0803da67`.
- CI on that exact SHA: CI [49233769487](https://github.com/24DSO-lab/kubron/actions/runs/49233769487), E2E Firefox/CSP [49233769525](https://github.com/24DSO-lab/kubron/actions/runs/49233769525), Credential integration [49233769460](https://github.com/24DSO-lab/kubron/actions/runs/49233769460), CodeQL [49233769726](https://github.com/24DSO-lab/kubron/actions/runs/49233769726) — all `success`.
- Exit criteria: 1–5, 7, 11–14 Verified; 6 and 9 Implemented with the residual limitations recorded in the report; 8 Verified for the shared Phase 4 contract; 10 Not Applicable (no compensating Action exists in Phase 5).
- Web Plan-bound Assisted Write is proven end to end by `TestWebF1PlanBoundAssistedScaleRunsThroughSharedEngine` and the negative matrix in `internal/app/web_run_scale_f1_integration_test.go`; Web and Desktop share the Action, input, Snapshot, Policy, Approval, identity, RBAC, SecurityGate and verification contracts but keep separate runtime composition.
- Authorization model unchanged: local `operate`, technical Grant, Team Delegation or Organization Grant, and five Kubernetes RBAC checks are independent layers. No new Kubron permission was introduced; `write` and `clusters.manage` do not authorize Scale.
- **Production allowlist: empty (`production.Production().Len() == 0`).** Phase 5 completes the infrastructure; per section 2 it approves zero production write Actions, and enabling `kubernetes.deployment.scale@1` in production remains a separate, explicitly reviewed decision. Legacy direct Scale entry points stay blocked.
- Autonomous execution, policy-triggered execution and the other non-goals of section 4 are Phase 6 or later and are not started.


## Phase 6 — Policy-based Autonomy architecture (proposed 2026-12-14)

### Scope and intent

Phase 6 adds bounded autonomous execution on the existing Policy, immutable Plan and Durable Run foundations. It does not rebuild those foundations and does not make Autonomous a global mode. Observe remains the default. Production Action allowlist remains empty until each exact Action ID/version passes its own risk, authorization, precondition, audit, verification and recovery gate.

### Trigger model

1. First-version Autonomous Runs are initiated only by authenticated, registered trusted server-side events under ADR-0072.
2. Schedules, periodic tasks, Desktop-local triggers, AI recommendations and direct event-to-Kubernetes dispatch are out of scope.
3. Trigger is provenance and a reason to evaluate, never a permission/capability. The backend resolves tenant and exact target, selects eligible Action candidates from server-side mapping, creates a fresh Draft Plan, evaluates all constraints, commits an immutable Plan and creates a durable Run.
4. Trigger payload cannot choose arbitrary Action, credentials, Execution Identity, Grant/Delegation, Approval, tenant or expanded target scope.
5. Source identity, trigger processor identity and Execution Identity are distinct. Existing ServicePrincipal grants/delegations, target ownership and Kubernetes RBAC remain independently required.
6. First-version Autonomous execution is server-owned Web Runtime. Desktop may manage supported configuration and observe Runs but does not execute Autonomous Runs against Desktop-local clusters. No Desktop daemon is introduced.

### Enforcement

1. Every Action/Target requires explicit effective Autonomous policy decision and complete provenance. Missing Policy, ambiguity, stale/unavailable revisions, unknown facts or incomplete discovery result in Observe/deny.
2. All existing Plan digest, approval binding, authorization, identity, credential, target UID, precondition, lease/fencing, Critical Audit, verification and recovery guarantees remain mandatory.
3. Durable budgets, IANA timezone windows, deny-only Kill Switch and staged rollout are defined by ADR-0073. They are additional restrictions and cannot grant permission.
4. Budget reservation must be atomic and durable in Web HA. Unknown outcomes do not release reservations until reconciliation.
5. Kill Switch is checked at the final pre-dispatch security boundary. Its storage or revision uncertainty blocks dispatch. It cannot undo an already dispatched external request.
6. Autonomous mode does not cancel mandatory per-Action Approval. No automatic retry, compensation or rollback is added.

### Rollout

- Stage 0 — Observe-only, no Autonomous side effects.
- Stage 1 — Canary on explicitly enumerated exact Targets and reviewed low-risk Action versions, with strict budgets and active Kill Switch.
- Stage 2 — Controlled expansion through explicit Policy/Profile revisions and reviewed target scope.
- Percentage/random target rollout is not part of the first version.

### Explicit exclusions

Phase 6 does not include schedules, periodic execution, Desktop-local triggers, cross-cluster orchestration, parent/sub-runs, Goal decomposition, arbitrary shell/kubectl/scripts, dynamic Action plugins, general-purpose automation, automatic rollback or unrestricted Autonomous mode. These remain outside scope or belong to Phase 7 and later decisions.

### Entry criteria

Before implementation begins:

1. ADR-0072 and ADR-0073 are accepted after architecture review.
2. Existing Policy/Plan/Run contracts are reconciled with Phase 6; no unresolved conflict remains with ADR-0042/0044/0045/0046/0047/0056/0057/0062/0068/0071.
3. Trigger source trust, ServicePrincipal mapping, tenant-scoped deduplication and exact Target resolution contracts are testable.
4. Budget atomicity, unknown-outcome accounting, timezone/DST semantics, Kill Switch authority and dispatch race semantics are specified.
5. Shared interfaces and persistence consistency boundaries are frozen before parallel implementation lanes.
6. No production Action is enabled merely by accepting the architecture ADRs.

### Exit criteria

Phase 6 is complete only when all applicable evidence is present:

1. Contract/property tests for trigger authentication, source revocation, tenant isolation, payload digest conflict, replay, stale and out-of-order events, deduplication races and ambiguous storage outcomes.
2. Tests proving event payload cannot select arbitrary Action, credential, identity, tenant or expanded target scope.
3. End-to-end tests proving trigger → fresh Plan → immutable Commit → durable Run; no direct dispatch path exists.
4. Tests proving per-Action Autonomous evaluation, restrictive policy inheritance, revision revalidation, missing-policy Observe and required-Approval enforcement.
5. Durable budget tests across concurrent Web workers, restart, duplicate processing, retry, Unknown and reconciliation; no double reservation or premature refund.
6. Deterministic time-window tests including timezone validation and DST gap/fold.
7. Kill Switch tests for every scope, stale/unavailable storage, revision races and the defined dispatch linearization boundary.
8. Action-specific allowlist, risk, precondition, Critical Audit-before-dispatch, independent verification, failure injection and Unknown recovery evidence for every enabled Action.
9. Web HA restart/reconnect and Desktop/Web configuration/observation authorization tests; no Desktop daemon and no Desktop-local Autonomous execution in this phase.
10. Security review, tenant isolation review, complete CI and explicit evidence that kill/disable controls work.
11. Staged rollout evidence: Observe-only first, explicit Canary target list, measurable stop criteria and controlled expansion.
12. ADR status is changed to Implemented only after review, verified integration and CI. Phase completion does not automatically enable any additional Action.

### Implementation lanes (to be finalized after Architecture Freeze)

- Lane A — Trusted trigger ingress, source registry, durable inbox and deduplication.
- Lane B — Budget ledger and deterministic time-window enforcement.
- Lane C — Kill Switch and staged rollout controls.
- Lane D — Plan/Run/SecurityGate integration and shared enforcement contracts.
- Lane E — Web Runtime integration and HA behavior.
- Lane F — Desktop configuration/observation parity; no local Autonomous worker.
- Lane G — Integrated acceptance, failure injection and security review.

A/B/C may proceed in parallel only after shared semantic and persistence contracts are accepted. D depends on A/B/C. E/F depend on D's frozen interfaces. G integrates all lanes. Exact package/file ownership must be recorded before parallel implementation.

## Phase 6 implementation status — 2026-12-26

**Phase 6 infrastructure: Implemented.** Lanes A–G are complete in the current `refactor` tree: trusted Trigger/Receipt provenance, durable Budget and Time Window, Kill Switch/Rollout, atomic dispatch contracts, Web composition, Desktop remote observation/configuration parity, Team ownership/visibility, and integrated PostgreSQL/concurrency/recovery tests.

**Production Autonomous mutating Actions: none enabled.** This is intentional and does not change the Phase 5 or Phase 6 security gates. `production.Production()` remains empty. The `kubernetes.deployment.scale@1` candidate is medium-risk and remains a future Restricted Assisted candidate, not an automatically eligible Phase 6 low-risk Autonomous Action.

Before any live Action activation, the project still needs an exact action-specific decision, product-facing ServicePrincipal/CredentialBinding/Grant/Delegation administration, exact Plan-bound Kubernetes RBAC review and typed preflight, Critical Audit/dispatch/verification/reconciliation evidence, a positive Engine → Runner → Kubernetes API integration test, and independent action-specific security review. No allowlist-only change can satisfy these requirements.

This status supersedes the earlier `Phase 6 — Architecture Proposed` summary at the top of this ADR. The accepted semantic contracts in ADR-0072/0073 remain unchanged.


## Phase 6 production activation — 2026-12-26

The project owner authorizes and enables `kubernetes.deployment.scale@1` as the first Web production mutating Action and Autonomous canary. The immutable allowlist is built only inside the Web Plan-bound runtime from the trusted execution identity, credential-bound Kubernetes client provider and committed Target Snapshot resolver. It does not expose a generic registry constructor or a Desktop mutating path.

This activation is the explicit one-Action Medium-risk canary exception recorded in ADR-0073 and ADR-0043. The Action remains Medium risk. Production Autonomous dispatch still requires every Phase 6 gate: trigger/source provenance, immutable committed Plan, per-Action Autonomous policy, exact Grants/Delegations, technical identity, independent Kubernetes RBAC, approval, durable budget, time window, Kill Switch, rollout StopCriteria, fresh SecurityGate evidence, atomic dispatch boundary and Critical Audit. Missing or stale evidence blocks dispatch. CI must pass before this activation is merged.


## Desktop/Web product parity clarification — 2026-12-26

The Phase 6 activation in PR #456 enabled the first production Scale Action only in the Web Plan-bound runtime. That was an incomplete runtime rollout, not a product decision to make Autonomous Web-only. ADR-0081 restores the original product contract: all supported features except commands must work in both Desktop and Web. Desktop must receive its own Plan-bound Scale composition only after its File-backed Phase 6 evidence and atomic dispatch boundary satisfy the same enforcement contract. The Web activation is not evidence that Desktop is ready, and Desktop must not be enabled by bypassing any gate.
