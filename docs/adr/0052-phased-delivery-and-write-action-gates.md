# ADR-0052: Поэтапная реализация и gates для Kubernetes write actions

- Статус: принято (ретроспективная фиксация согласованной последовательности); Phase 4 — реализация в процессе, не Implemented (см. «Phase 4 implementation evidence»)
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
- Phase 4 implementation is not declared complete by this ADR update. Status remains in progress until all four lanes integrate and the evidence below is reviewed.
- Parallel implementation is permitted only with package/file ownership in ADR-0046 §8 and shared contracts fixed before lane work. Shared domain contracts cannot be independently redefined by a lane.
- Phase 4 scope remains read-only and side-effect-free Actions. No Kubernetes write allowlist, autonomous execution, scheduler, periodic schedule, cross-cluster orchestration, parent/sub-runs, goal decomposition, general compensation, shell/kubectl/scripts, plugin runtime/dynamic Action loading or Desktop daemon.
- Exit requires: (1) Run/Step domain transition and idempotency contract tests; (2) File crash-recovery, single-process serialization and fail-closed tests; (3) PostgreSQL 16 multi-connection claim/fencing/DB-time/unique-key tests; (4) shared Engine audit-before-dispatch, verification, cancellation and failure-injection tests; (5) race detector, unit/contract/integration/E2E CI; (6) Desktop/Web runtime ownership and reconnect/restart tests; (7) security review proving tenant isolation, Plan integrity and per-Step identity/authorization revalidation.
- Green CI alone is insufficient. No phase gate permits Kubernetes writes; those remain Phase 5 and require their own Action-specific security and verification gates.

## Phase 4 implementation evidence (updated 2026-12-08)

Status: **in progress; not Implemented.** Exit criterion (7) is not met and criterion (5) is confirmed only by the CI of the integration pull request. Nothing below widens the Phase 4 scope.

Integrated components: `internal/run/engine/domainrepo` (Engine port over the Run domain repositories, File and PostgreSQL), `internal/run/engine/production` (immutable execution allowlist, empty in Phase 4, fail-closed catalog and Runner), `internal/run/engine/securitygate` (production security gate), `internal/run/worker` (worker supervisor), the `run.WorkSource` discovery port, `app.NewWebRunRuntime` wired into `cmd/kubron-server`, and `app.NewDesktopRunRuntime` wired into `App.startup`/`App.shutdown`. A test adapter exists only in `_test.go` files; an architecture test fails the build if production code calls `production.NewRegistry`.

Exit criteria and evidence:

1. Domain transition and idempotency contracts: met. `internal/run` domain tests and the shared File/PostgreSQL contract tests in `internal/run/engine/domainrepo` (identical scenarios on both backends).
2. File crash recovery, single-process serialization and fail-closed behavior: met. `filestore` tests; `fileprocesslock` tests (exclusive across processes, released when a process exits without Close); Desktop lifecycle tests in `internal/app` (the data-root lock is held while workers run and until the process releases the graph).
3. PostgreSQL 16 multi-connection claim, fencing, DB time and unique keys: met. `internal/pgstore` run tests, including independent-connection claim serialization, renewed-lease revision, read-only revalidation of a committed Plan and the dispatch/outcome transitions. Each PostgreSQL integration test uses a private database because test packages run in parallel against one server.
4. Shared Engine audit-before-dispatch, verification, cancellation and failure injection: met. Contract tests: audit-intent failure blocks dispatch; audit-outcome failure never becomes success and recovery finalizes without a second dispatch; ambiguous dispatch becomes unknown and is never repeated; security denial blocks before any intent; cancellation before dispatch and a cancel/dispatch race are linear; a crash after dispatch recovers without repeating the Action; a live lease cannot be taken over; a stale worker is fenced for intent, fence validation and renewal; lease renewal during an Action keeps fencing valid.
5. Race detector and unit/contract/integration/E2E CI: the Run Engine packages and the Web/Desktop runtime tests run under `-race`; the result is that of the CI run on the pull request, not asserted here.
6. Desktop/Web runtime ownership and restart: met for ownership and restart. Web: two replicas on one PostgreSQL execute a Run exactly once; an interrupted Run is recovered by a later process without repeating the Action; startup and shutdown are deterministic and a failed start leaves nothing running. Desktop: workers belong to the process, outlive the start context, stop with the process, recover at the next launch, and the data-root lock is held for the whole process lifetime. Loss of the PostgreSQL connection while workers run is not covered.
7. Security review of tenant isolation, Plan integrity and per-Step identity/authorization revalidation: **not met.** Tenant ownership, Plan integrity, approval bound to the exact Plan and the Phase 4 allowlist are enforced and tested in the gate. Per-fact revalidation exists only for Web (`PlanRepository.ValidateForExecution`: catalog, target, policy/profile/binding, identity, credential binding, grants, delegations). Desktop has no equivalent (open item 1). A human security review has not been performed.

Open items:

1. Desktop execution-time revalidation. The only File revalidator is the shared fence validator, which compares the global fence and the local user taken from the current sign-in. Any later change to the File graph makes a committed Plan stale (it fails closed), and background execution after the local user signs out is denied. Executing any Desktop Action requires a File equivalent of `ValidateForExecution` that checks the individual facts, and a session-independent local-user directory in `auth`. Until then Desktop execution is blocked by design; this is the integration blocker, not a stub.
2. Run creation is not exposed by any production surface: `run.RunAuthorizer` has no production implementation. Phase 4 workers only drive existing Runs, and with the empty allowlist no Run is executable.
3. The Web full-chain tests use test doubles for the Plan and facts sources, because committing a real Plan needs the full Team/Target/grant fixture. The real sources are covered separately by `pgstore` and `securitygate` tests.
4. The security review in criterion (7).


## Security closure follow-up (2026-12-10)

The implementation follow-up closes two concrete gaps found while reviewing the Phase 4 production graph:

1. Desktop execution-time revalidation now checks the exact stored TargetSnapshot and its canonical digest, in addition to the current Target Group revision and the other Plan-bound fact domains. Missing/corrupt snapshot data is a denial.
2. Web Run creation now resolves the Plan owner from a committed Plan row constrained to the PostgreSQL runtime organization, rejects ambiguous IDs, then performs exact owner authorization. Organization-owned Plans require organization administration; Team-owned Plans require `PermOperate` in that Team. The Team identifier is no longer compared to the Organization identifier.

Both surfaces continue to use the common `run.CreateRunService`; their authorizers remain runtime-specific. Desktop additionally validates its local Plan-bound user through both the current session binding and the session-independent local-user directory/RBAC digest. Logout and a different signed-in user remain fail-closed, as required by the current Desktop policy.

The production execution allowlist remains empty. No Kubernetes write Action, autonomous execution path, scheduler, or daemon was added.

**Exit status remains in progress.** These code changes and focused regression tests are not a substitute for the independent security review and complete CI evidence required by this ADR. The uploaded `.test/vendor.tar.gz` is out of sync with `go.mod` (AWS SDK and Kubernetes modules differ), so the canonical `-mod=vendor` test run cannot start in this environment. No claim of full CI completion is made.
