# Kubron — Phase 6 остаток и Phase 7 implementation readiness

- Дата аудита: 2026-12-24
- Репозиторий: `24DSO-lab/kubron`
- Аудируемая ветка: `refactor`
- Аудируемый HEAD: `c9893cbc00abef04a4f53d7f7bac593933b60ba7`
- Документ подготовлен на отдельной ветке: `docs/phase-7-implementation-readiness`
- Объём изменения: только этот документ; исходный код, миграции, ADR и CI не менялись.

## 1. Executive summary

**Phase 6 закрыта в пределах зафиксированного fail-closed scope.** Её инфраструктура реализована: trusted Trigger ingress, durable Receipt/Inbox, handoff Receipt → Plan → Run, Budget/Time Window, Kill Switch, Rollout, evidence composition, Web-owned worker integration и Desktop remote read/observation. Это не означает, что production Autonomous mutation доступна.

Ключевое ограничение Phase 6 намеренное и проверяемое:

- `production.Production()` возвращает пустой registry; production Action allowlist равен нулю.
- Единственный встроенный mutating candidate `kubernetes.deployment.scale@1` требует локальное `operate`.
- Autonomous Plan с любым `RequiredLocalPermissions` отклоняется. Action Grant, ServicePrincipal, initiating user или Organization Admin не заменяют local permission.
- Поэтому успешный mutating Autonomous Receipt → Plan → Run сейчас недостижим. Это не дефект, который следует обходить; изменение модели полномочий требует отдельного архитектурного решения.
- Trigger ingress и Inbox worker имеют production wiring, но остаются выключенными без явной Organization → Processor ServicePrincipal configuration и полного набора evidence dependencies.

**Phase 7 по ADR-0052 — Cross-cluster orchestration и Goal-based decomposition.** В репозитории уже есть Target Groups, immutable TargetSnapshot, typed Action Catalog, Plan/Approval, Run/Step, per-Step identity checks, SecurityGate, Audit, Budget, Kill Switch и Rollout. Однако parent Run / cluster-scoped sub-runs, execution waves и aggregate cross-cluster outcomes не реализованы. Goal runtime, typed Goal contracts и Goal decomposition также отсутствуют.

Cross-cluster semantics уже приняты в ADR-0048. Goal-based semantics описаны в ADR-0051, но ADR-0051 имеет статус **Proposed** и не является разрешением на реализацию. Его необходимо отдельно принять/уточнить до начала Goal implementation.

**Desktop:** локальный Run Engine уже исполняет durable Runs внутри процесса Desktop без обязательного Web Server; он живёт до завершения процесса и восстанавливает незавершённую работу при следующем запуске. Это не scheduler. Schedule subsystem в коде отсутствует. ADR-0049 уже определяет Desktop-local schedule semantics, но реализация расписаний не входит ни в закрытый scope Phase 6, ни в Phase 7 ADR-0052. Её следует планировать отдельной будущей поставкой, не смешивая с Phase 7.

### Проверенная база и CI

HEAD `c9893cbc00abef04a4f53d7f7bac593933b60ba7` получен напрямую из GitHub branch ref. Сравнение с HEAD, указанным в Phase 6 closure (`9c3ea6b048d4d2c2188f66b96562656f532c7673`), показывает 25 последующих коммитов. Изменения в этом диапазоне затрагивают документацию, demo/deploy и CI/E2E reliability; Phase 6 domain implementation и активные миграции не менялись.

Для текущего HEAD доступен CI run [51587721659](https://github.com/24DSO-lab/kubron/actions/runs/51587721659): Go build/vet/test, Go race, Windows, golangci-lint, frontend tests/type-check/build, PostgreSQL 16 migrations, restore, HA/Web/Teams/Argo CD/Flux E2E, dependency/license/vulnerability checks и Record verified tree завершились успешно. CodeQL run [51587721765](https://github.com/24DSO-lab/kubron/actions/runs/51587721765) прошёл для Go, JS/TS и Actions. DCO check был skipped по условию workflow для same-repository push; политика DCO не менялась. Локальный повторный запуск тестов на точном HEAD в рамках этого документа не выполнялся.

## 2. Остаток Phase 6

Статусы отражают различие между наличием кода, production wiring, разрешённостью side effect и подтверждённым поведением. Отсутствие отдельного теста само по себе не считается доказанным дефектом.

| Возможность | Статус | Фактическое состояние и доказательства |
|---|---|---|
| Production Action allowlist | **DEFERRED BY DESIGN** | `internal/run/engine/production/registry.go`: `Production()` создаёт пустой registry. `registry_test.go`: `TestProductionRegistryIsEmptyAndFailsClosed`, `TestProductionAllowlistRemainsEmptyAndExcludesScale`. Наличие `ScaleRegistry` — тестируемая/явная сборочная возможность, не production enablement. |
| `RequiredLocalPermissions: operate` | **IMPLEMENTED AND VERIFIED** | `internal/plan/autonomous_web_facts.go` отклоняет Action, если `RequiredLocalPermissions` не пуст. `internal/webphase6/autonomous_permission_postgres_test.go`: `TestPostgresAutonomousReceiptRejectsRequiredLocalOperate`; `internal/plan/autonomous_web_facts_test.go`: `TestBuiltinCatalogHasNoCurrentlyAdmissibleAutonomousAction`. Fail-closed является действующим контрактом. |
| Receipt → Plan → Run | **IMPLEMENTED, NOT FULLY VERIFIED** | `internal/phase6handoff/processor.go` связывает `CreateAutonomousPlan` и `CreateAutonomousRun`; `internal/webphase6/receipt_processor.go` и `autonomous_processing.go` предоставляют PostgreSQL verifier. Тесты: `internal/trigger/worker_test.go` (`TestWorkerCompletesOnlyVerifiedReceiptHandoff`, stale handoff), `internal/webphase6/autonomous_processing_test.go`, `internal/webphase6/receipt_processor_test.go`. Однако позитивный путь до mutating dispatch не доказан и сейчас запрещён `operate` + пустым allowlist. |
| Trigger ingress | **IMPLEMENTED AND VERIFIED; PRODUCTION-GATED** | `internal/server/trigger_ingress.go`, `internal/trigger/registry.go`, `internal/trigger/receipt.go`, `internal/pgstore/trigger.go`. Тесты `internal/trigger/ingress_test.go`: подпись, replay, tenant scoping, digest conflict, concurrent duplicate, fencing, stale/out-of-order events. Ingress не включается без полной production composition. |
| Inbox worker | **IMPLEMENTED AND VERIFIED; PRODUCTION-GATED** | `internal/trigger/worker.go`, `internal/webphase6/jobs.go` (`NewInboxJob`, 5s polling, short claim lock + receipt fencing), `cmd/kubron-server/main.go` composition. Тесты `internal/trigger/worker_test.go` и ingress fencing tests. Worker не dispatch-ит Action напрямую; он вызывает только Plan/Run handoff. |
| Organization → ServicePrincipal configuration | **IMPLEMENTED, NOT FULLY VERIFIED / EXPLICITLY GATED** | `cmd/kubron-server/main.go` передаёт `cfg.Phase6ProcessorPrincipals` в `webphase6.AutonomousCompositionDeps`; `internal/webphase6/processor_authorization.go`: `ResolvePhase6ProcessorPrincipal` принимает только явное сопоставление Organization → ServicePrincipal. Тест: `TestResolvePhase6ProcessorPrincipalIsOrganizationScoped`. Нет fallback на Source, пользователя или администратора. Без конфигурации evidence/processor composition не строится. |
| Evidence composition | **IMPLEMENTED AND VERIFIED** | `internal/webphase6/dispatch.go`: `composeAutonomousEvidence` требует Processor mapping, Catalog, Broker и ExecutionIdentities; связывает Trigger/Receipt verifier, Target resolver, Plan-bound preconditions, facts и rollout provider. `autonomous_evidence_test.go`: `TestAutonomousEvidenceCompositionRequiresEveryTrustedProvider`, `TestSameCurrentAutonomousPlanFactsAcceptsOnlyMatchingCurrentProvenance`. `internal/run/engine/securitygate/autonomous.go` проверяет свежесть и точное соответствие provenance; тесты `internal/run/engine/securitygate/autonomous_test.go`. |
| Processing authorization | **IMPLEMENTED AND VERIFIED** | `internal/webphase6/autonomous_processing.go`, `processor_authorization.go`, `internal/phase6handoff/processing_verifier.go`, `internal/pgstore/autonomous_run_receipt.go`. Проверяются Organization, processor ServicePrincipal, receipt/source state, Critical Audit outcome, Plan/Run binding и текущие identity facts. Тесты `autonomous_processing_test.go`, `processor_authorization_test.go`, PostgreSQL receipt tests. |
| Autonomous mutating Actions | **NOT IMPLEMENTED / DEFERRED BY DESIGN** | Production registry пуст. `internal/plan/autonomous_web_facts.go` отклоняет local permission requirements; `kubernetes.deployment.scale@1` требует `operate`. Phase 6 closure прямо фиксирует недостижимость успешной mutating цепочки. Не включать Scale и не ослаблять permission checks. |
| Budget / Time Window / Kill Switch / Rollout | **IMPLEMENTED AND VERIFIED** | `internal/autonomy/budget.go`, `timewindow.go`, `killswitch.go`, `rollout.go`; `internal/run/engine/budget.go`, `internal/webphase6/dispatch.go`, PostgreSQL repositories. Тесты `internal/autonomy/*_test.go`, `internal/run/engine/budget_test.go`, `internal/webphase6/controls_test.go`, `attempt_budget_test.go`. Используются существующие durable ledger и dispatch boundary. |
| Desktop local Run Engine без Web Server | **IMPLEMENTED AND VERIFIED** | `internal/app/app_run_runtime.go` запускает runtime на локальном File graph при Desktop startup; `internal/app/run_runtime.go` описывает process-owned worker. Тесты `internal/app/run_runtime_desktop_test.go`: `TestDesktopRunRuntimeIsProcessOwnedAndHoldsTheDataRootLockWhileRunning`, `TestDesktopWorkersOutliveTheStartContextAndCompleteARun`, `TestDesktopAppStartupAndShutdownDriveTheRunEngineWorkers`. Runtime не требует Web Server. |
| Desktop minimize / OS screen lock | **IMPLEMENTED, NOT FULLY VERIFIED** | ADR-0049 §5 устанавливает, что сворачивание, неактивность UI и блокировка ОС сами по себе не останавливают execution. Process-owned runtime не связан с window events. Специального OS-level lock/minimize integration test в проверенном наборе не найдено; фактическое поведение на всех desktop OS отдельно **NOT VERIFIED**. |
| Desktop close / logout / reboot / crash / restart | **IMPLEMENTED, NOT FULLY VERIFIED** | ADR-0049 §5: закрытие процесса, logout, reboot и crash прекращают локальное выполнение; следующий запуск восстанавливает durable state и reconciles. `stopRunRuntime` в `internal/app/app_run_runtime.go` останавливает worker при shutdown. `run_runtime_desktop_test.go`: `TestDesktopRestartRecoversAnInterruptedRunWithoutRepeatingTheAction`; `app_fileprocesslock_test.go`: `TestRootAppShutdownReleasesFileProcessOwnership`. Run restart recovery проверен; отдельные OS logout/reboot/crash сценарии не подтверждены как реальные platform E2E. |
| Unknown result внешнего действия | **IMPLEMENTED AND VERIFIED** | Общий Run Engine переводит неоднозначный side effect в Unknown/reconciliation и не делает blind redispatch. Phase 4 contract evidence и тесты `internal/run/engine/engine_test.go`, `engine_atomic_test.go`, `domainrepo/contract_test.go`; Desktop recovery — `TestDesktopRestartRecoversAnInterruptedRunWithoutRepeatingTheAction`. |
| Desktop-local schedules | **NOT IMPLEMENTED; DEFERRED OUTSIDE PHASE 6/7** | В полном source tree нет Schedule domain/runtime package; совпадения по `schedule` — ADR-0049 и CI workflow. Phase 6 closure/ADR-0072 исключают schedules из Phase 6. ADR-0049 уже задаёт ownership, recurrence, timezone/DST, missed occurrences и process lifecycle. Это отдельная будущая поставка, не Phase 7. |
| Разделение Desktop-local и Web-owned schedules | **NOT IMPLEMENTED** | ADR-0049 §§1, 5–7 определяет разные owners/runtimes и отсутствие синхронизации. В коде нет scheduler subsystem, occurrence repository или schedule API. Не реализовывать синхронизацию как неявную часть Phase 7. |
| Desktop configuration read | **IMPLEMENTED AND VERIFIED** | `internal/webphase6/http.go` предоставляет защищённый GET configuration endpoint; `internal/desktopremote/configuration.go` — typed read client; UI показывает Organization-owned Policy/Profile/Binding. Тесты `internal/webphase6/autonomy_configuration_test.go`, `internal/desktopremote/configuration_test.go`, HTTP/observation tests. |
| Desktop configuration write | **NOT IMPLEMENTED** | В `internal/webphase6/http.go` нет configuration mutation routes; read API явно ограничен GET. Записи должны проходить существующий Autonomy Service, CAS revision, Critical Audit intent/outcome и retry-safe idempotency, а не новый client-side repository. В Phase 6 closure это сознательно оставлено вне реализованного Desktop slice. |
| Team-owned Runs/configurations visibility | **NOT IMPLEMENTED / DEFERRED** | `internal/webphase6/http.go` выводит Organization scope из server configuration; доступ ограничен Organization Admin + `users.manage`. Team owner-resolution/membership authorization не реализованы для этих projections. Phase 6 closure подтверждает только Organization visibility. Не считать Org Admin автоматическим Team scope. |
| OS Vault | **IMPLEMENTED AND VERIFIED — ACCEPTED BASELINE** | В рамках данного аудита OS Vault принимается как работающая базовая возможность Windows Credential Manager, macOS Keychain и Linux Secret Service по заданному условию аудита. В backlog Phase 6/7 незавершённых задач OS Vault не включается. |

### Вывод по Phase 6

Оставшаяся работа Phase 6 — не «добавить автономность», а сохранить и корректно эксплуатировать уже закрытую fail-closed реализацию. Не требуется отдельный Phase 6 completion PR. Три намеренно недоступных направления — production mutating Action enablement, удовлетворение local `operate` для ServicePrincipal и включение Trigger/Inbox production wiring — не являются задачами Phase 7 и не могут решаться обходом security model.

Desktop schedule и Team-scoped visibility/configuration write — реальные отсутствующие возможности, но они не принадлежат Phase 7 scope ADR-0052. Их следует оформить как отдельные будущие workstreams после Phase 7, с отдельным scope и зависимостями.

## 3. Обязательный Phase 7 scope

Источники обязательности:

- ADR-0052, пункт 8: **Cross-cluster and Goal-based / Phase 7** — parent/sub-runs, per-cluster identities, waves/blast-radius, partial outcomes и Goal decomposition в typed Actions.
- ADR-0048: принятый контракт Cross-cluster orchestration.
- ADR-0043: принятый Typed Action Catalog и risk model; Goal planner может выбирать только известные версионируемые Operations/Actions.
- ADR-0051: **Proposed**, не принятый контракт Goal-based Operations и AI boundary. Его положения ниже не считаются принятым архитектурным решением.
- ADR-0041, 0044–0047, 0053–0055, 0056–0068 и 0071: существующие Target, Plan, Approval, Run, verification/recovery, policy/provenance и identity constraints, которые нельзя обходить.

| Направление | Точный требуемый результат | Текущее состояние |
|---|---|---|
| Multi-cluster Target Group | Группа может ссылаться на targets из разных clusters/Teams; resolution закреплён за revision; immutable snapshot включает точные identity/UID. | **IMPLEMENTED AND VERIFIED** как Target foundation: `internal/target/group.go`, `internal/target/service.go`, `internal/pgstore/target_group_execution_test.go`, `internal/run/guardrails/target_group_evidence_test.go`. Оркестрация по этим группам отсутствует. |
| Parent Run | Родительский Run хранит orchestration lifecycle, correlation, aggregate status и ссылки на children; сам не обязан иметь Kubernetes identity. | **NOT IMPLEMENTED**. В `internal/run/types.go` есть обычные Run/Step/Attempt и per-Run OutcomeSummary, но нет parent/child relation или orchestration aggregate. |
| Cluster-scoped Sub-runs | Для каждого cluster создаётся отдельный child Run с собственным Plan/Approval и exact cluster scope. | **NOT IMPLEMENTED**. Нет sub-run creation service/parent linkage. Существующий Run Engine остаётся единственным Engine для каждого Run. |
| Per-cluster Execution Identity | Каждый sub-run получает собственный TeamPrincipal/ServicePrincipal и CredentialBinding; identity одного cluster не наследуется соседним. | **PARTIALLY IMPLEMENTED foundation**. Plan identity bindings, credential binding/version, cluster-scoped Step checks уже существуют; независимый sub-run assignment/validation по ADR-0048 отсутствует. |
| Sequential / parallel waves | Immutable Plan задаёт waves/batches, порядок, зависимости и условия запуска следующей wave. | **NOT IMPLEMENTED**. Нет wave model/orchestrator. |
| Concurrency / blast radius | Ограничить одновременно активные sub-runs, targets и Actions; родительские/cluster limits не расширяют ограничения верхнего scope. | **PARTIALLY IMPLEMENTED foundation**. Существуют Budget dimensions и concurrency controls, но нет parent-wave scheduler и cross-cluster blast-radius aggregator. |
| Failure policy | Определить stop/continue/skip правила для ошибок child Run и gate failure; не запускать следующую wave при невыполненных gate conditions. | **NOT IMPLEMENTED** как orchestration policy. |
| Partial success / aggregate outcome | Сохранять per-cluster outcomes; родительский Run агрегирует success/failed/blocked/unknown без сокрытия частичного успеха. | **PARTIALLY IMPLEMENTED foundation**. `run.OutcomeSummary` считает outcome одного Run; parent aggregation отсутствует. |
| Cluster unavailable | Недоступность одного cluster не должна терять результаты других; child outcome становится blocked/unknown по установленной семантике и требует reconciliation. | **NOT IMPLEMENTED** на уровне parent/sub-run. Существующая Unknown/reconciliation семантика доступна для отдельного Run/Action. |
| Declarative Goal contracts | Типизированная декларативная цель с owner/scope, constraints, budgets, target set и проверяемыми postconditions; Goal не является командой или правом. | **NOT IMPLEMENTED**. ADR-0051 Proposed. |
| Typed Goals | Поддерживаемые типы целей и строгая schema validation; unsupported goals завершаются объяснимым отказом/read-only результатом. | **NOT IMPLEMENTED**. |
| Goal decomposition | Декомпозиция только в конечные Operations/Actions из существующего каталога с сохранением Plan/Approval contract. | **NOT IMPLEMENTED**. |
| Dependencies / conflict detection | Построение и валидация DAG, обнаружение несовместимых действий/targets/preconditions и циклов до Commit. | **NOT IMPLEMENTED** как Goal planner capability. |
| Reachability | Проверка, достижима ли цель имеющимся Action Catalog, текущим target scope и разрешениями; unsupported/unreachable — отказ, не генерация произвольного кода. | **NOT IMPLEMENTED**. |
| Authorization per Action | Каждый Action отдельно проходит текущие grants/delegations, local permissions, RBAC, policy, approvals, identity, SecurityGate и allowlist. | **IMPLEMENTED AND VERIFIED foundation** в Plan/Run/SecurityGate. Goal path ещё отсутствует. |
| Verification / postconditions | Проверять Action postconditions свежим read; Goal считается достигнутой только по проверенным goal-level conditions. | **PARTIALLY IMPLEMENTED foundation**: Action-level fresh verification и Unknown/reconciliation есть; goal-level verifier отсутствует. |
| Bounded convergence loop | Если он будет утверждён как часть Goal workflow, ограничить iterations/time/actions/budget, повторно строить Plan и заново авторизовать каждый side effect. | **REQUIRES ARCHITECTURAL DECISION**. ADR-0052 не задаёт loop semantics; ADR-0051 Proposed требует bounded decomposition/budgets и verified completion, но не утверждает конкретный convergence loop. Roadmap не является контрактом. |

### Непереговорные ограничения Phase 7

1. Multi-cluster orchestration — **не distributed transaction**. Не обещать all-or-nothing и не реализовывать автоматический rollback уже успешных clusters при ошибке соседнего.
2. Parent Run — orchestration/correlation entity, а не общая Kubernetes identity. Каждый child independently проходит tenant/ownership, Grant/Delegation, credentials, RBAC, policy, preconditions, audit и verification.
3. Следующая wave запускается только после явного выполнения её immutable gate conditions. Parent cancellation запрещает новые children/steps, но не гарантирует отмену уже отправленного внешнего запроса.
4. Partial success и Unknown — самостоятельные durable outcomes. Не скрывать успешные sub-runs и не объявлять parent success при незавершённом/неизвестном child.
5. AI/Intelligence может помогать анализировать evidence, формировать hypotheses и предлагать typed plan. AI не является Policy Engine, не выдаёт права, не утверждает Approval и не получает прямой Kubernetes access.
6. Все generated Actions идут через текущие Catalog → Plan/Approval → Run → SecurityGate → Critical Audit → adapter → fresh verification/reconciliation.
7. Нижние scopes могут только сужать права/лимиты верхних. Любая неоднозначность, stale evidence, unavailable policy/identity/credential/budget/audit/control — fail closed.
8. Не включать `kubernetes.deployment.scale@1` в production allowlist; не ослаблять `operate`, grants, delegation, RBAC или Approval requirements.

## 4. Матрица повторного использования

| Существующий компонент | Что переиспользовать в Phase 7 | Чего не создавать |
|---|---|---|
| Plan / Run / Step / Attempt | Immutable Plan, digest, approvals, durable state machine, per-step cluster/identity binding, lease/fencing, idempotency, cancellation, Unknown/recovery. | Второй Run Engine, второй Plan lifecycle или отдельную orchestration execution engine. Parent orchestration должен быть над существующим Engine. |
| Target Groups / TargetSnapshot | Multi-cluster target membership, owner/revision, bounded selectors, exact UID snapshot, stale revision rejection. | Новый selector resolver или динамическое раскрытие targets при dispatch. |
| Execution Identity | Existing TeamPrincipal/ServicePrincipal, IdentityBinding, CredentialBinding/version и cluster-specific resolution. | Общую parent identity или наследование credentials между sub-runs. |
| SecurityGate | Повторная проверка каждого Action непосредственно перед dispatch, включая Autonomous provenance и exact target facts. | Goal-specific bypass gate или parent-level authorization, заменяющую child authorization. |
| Action authorization | Typed Action Catalog, exact Operation/Action/Target grants, Delegation, local permissions, Kubernetes RBAC, approval constraints. | Вторую permission model; Grant не заменяет `operate`. |
| Audit | Существующий Critical Audit intent/outcome и reconciliation для каждого side effect и orchestration transition. | Новый Audit journal или отдельную недолговечную запись вместо Critical Audit. |
| Credential subsystem | Existing credential broker, subject-aware resolution, version pinning, per-principal binding. | Credentials в Goal, Parent Run, payload, logs или client-side state. |
| Budget | Существующий durable PostgreSQL Budget ledger, atomic reservation/settlement, Unknown retention и scope restrictions. | Новый budget counter/ledger для parent workflow. Добавить только недостающие dimensions/atomic boundaries в существующий. |
| Kill Switch | Существующий deny-only authoritative state и final dispatch check. | Второй Kill Switch repository или локальный Desktop authority. |
| Rollout | Existing stages, exact target list, stop criteria и policy revisions. | Новый rollout subsystem или automatic Action enablement по завершении Phase 7. |
| Schedule subsystem | Пока не переиспользовать runtime: scheduler отсутствует. Если будет отдельная future delivery, occurrence должен создавать обычный Plan/Run и проходить все текущие gates. | Не добавлять Scheduler в Phase 7 и не создавать Desktop daemon. |

## 5. Архитектурные решения, требующие согласования

### Обязательно до Goal implementation

1. **Принять или отклонить ADR-0051.** В текущем статусе Proposed он не является архитектурным контрактом. Зафиксировать typed Goal schema, supported goal classes, planner boundary, unsupported/unreachable behavior, deterministic decomposition, DAG/conflict rules, postcondition semantics, limits и AI boundary.
2. **Отдельно решить вопрос bounded convergence loop.** Нужно определить, входит ли он в Phase 7 вообще. Если да — max iterations, time/action budget, re-plan semantics, stop conditions, повторная авторизация и handling Unknown. Не выводить его из исторического roadmap.

### До Cross-cluster implementation — уточнить в implementation design, при необходимости ADR

3. Зафиксировать parent/child persistence shape, state transition/aggregate invariants и ownership of parent record. ADR-0048 задаёт поведение, но не физическую SQL/domain schema.
4. Зафиксировать orchestration worker ownership и HA claim/fencing: кто claim-ит Parent Run, как children создаются идемпотентно, как восстанавливаются waves и как parent aggregate пересчитывается после lost acknowledgement.
5. Уточнить допустимые per-operation failure policies (stop/continue/skip) и точные gate conditions для следующей wave. Не допускать универсального continue для зависимых операций.
6. Уточнить, как cross-cluster parent workflow исполняется в Web и Desktop runtime и где находится orchestration authority. Сохранить уже существующие Web/Desktop Run Engine composition; не создавать отдельный runtime.
7. Определить, какие read-only/diagnostic Actions являются первыми тестовыми сценариями. Production mutation остаётся выключенной и требует отдельного action-specific gate.

### Не требует нового архитектурного направления

- Multi-cluster Target Groups, TargetSnapshot, per-action authorization, Audit, Budget, Kill Switch и Rollout уже имеют принятые контракты и реализации.
- Desktop schedule semantics уже определены ADR-0049; это будущая отдельная реализация, а не причина пересматривать ADR.
- Native Desktop transport уже принят ADR-0075; его не следует заменять или расширять remote WebView transport.
- ADR-0077 остаётся Proposed и не является разрешением удовлетворять local `operate` через ServicePrincipal.

## 6. Зависимости и предлагаемая последовательность

Работы следует выполнять последовательно по общим контрактам, а не параллельными lanes, пока shared interfaces не зафиксированы.

### Phase 7-A — Cross-cluster orchestration foundation

| Задача | Зачем и что сделать | Существующие компоненты | Необходимые тесты | Критерий приёмки | Блокирующие зависимости |
|---|---|---|---|---|---|
| A1. Parent/child domain contract | Ввести parent orchestration relation и cluster-scoped child Run references; определить parent states/aggregate invariants и durable idempotency. | `internal/run`, Run/Step repositories, `internal/pgstore`, `internal/run/engine/domainrepo`. | Domain transition/property tests; duplicate child creation; concurrent parent claim; stale fencing; lost acknowledgement before/after commit. | Один логический child на cluster/Plan key; parent/child state восстановим из durable storage; существующие Run state transitions не сломаны. | ADR-0048; design freeze parent schema, identity and aggregate semantics. |
| A2. Independent sub-run Plan and identity | Для каждого cluster разрешить exact target snapshot и отдельные Plan/Approval/Execution Identity/CredentialBinding. | `internal/plan`, `planidentity`, `identity`, `credential`, `target`, `authorization`. | Cross-cluster identity confusion; same principal vs distinct principal; foreign org/team; revoked credential/grant/delegation; mismatched cluster/UID; local `operate` denial. | Ни один sub-run не использует identity/credential соседнего cluster; все facts pinned в его Plan и revalidated перед каждым Action. | A1; Target Group resolution; no permission relaxation. |
| A3. Wave planner and blast-radius gates | Сформировать immutable waves/batches, dependencies, max concurrency/targets/actions и gate conditions. Следующую wave не запускать при failed/unknown required child. | Existing Plan DAG/Steps (если пригодны), autonomy Budget, Rollout, TargetSnapshot, Run worker. | Sequential ordering; parallel cap under concurrent workers; parent/cluster budget; dependency cycle; gate failure; Kill Switch race; restart during wave. | План содержит неизменяемый порядок/limits; одновременно активные children никогда не превышают предел; нижний scope не расширяет верхний. | A1–A2; решение по wave failure semantics; existing Budget atomic boundary. |
| A4. Parent lifecycle and cancellation | Остановить запуск новых children/steps при cancel; сохранить active/unknown children и reconciliate без обещания отменить уже отправленные requests. | Existing Run cancellation, leases/fencing, reconciliation, Critical Audit. | Cancel before wave; cancel vs child dispatch race; crash after external dispatch; unknown child during cancel; restart recovery. | Cancellation не вызывает blind retry и не маркирует unknown side effect как cancelled/succeeded. | A1–A3. |
| A5. Partial outcomes and aggregate | Хранить per-cluster result и детерминированно агрегировать success/failed/blocked/unknown. | `run.OutcomeSummary`, Run repositories, Audit, observation API. | Partial success; multiple failures; unknown child; child later reconciled; lost ack during aggregate finalization. | Parent UI/API показывает каждую cluster outcome; aggregate не теряет unknown/partial success и повторяемо пересчитывается. | A1–A4; API projection/authorization. |
| A6. Cluster unavailable and HA recovery | Устойчиво обрабатывать недоступность одного cluster, не блокируя чтение/settlement уже известных результатов других; child outcome не становится success от timeout. | Run Engine Unknown/reconciliation, identity/credential resolvers, PG leases/fencing, worker supervisor. | Per-cluster network failure injection; PG outage; worker restart; expired lease takeover; lost response after dispatch; no duplicate dispatch. | недоступный cluster даёт durable blocked/unknown по contract; другие независимые children сохраняют outcome; recovery безопасен. | A1–A5. |

### Phase 7-B — Goal-based planning (после архитектурного согласования)

| Задача | Зачем и что сделать | Существующие компоненты | Необходимые тесты | Критерий приёмки | Блокирующие зависимости |
|---|---|---|---|---|---|
| B1. Goal contract and typed schemas | Описать типизированные декларативные Goals, scope, constraints, budgets и goal postconditions; goal не даёт прав. | `internal/actioncatalog`, `internal/plan`, Target Group/TargetSnapshot, autonomy Budget. | Schema/unknown fields/range/canonical digest; scope escape; unsupported goal; untrusted evidence/prompt injection. | Goal contract versioned/canonical; не содержит credentials/grants/identity/approval и не может расширить target scope. | Принятие ADR-0051; A1–A2 contracts. |
| B2. Deterministic decomposition | Преобразовывать Goal только в конечный DAG известных Operations/Actions. Проверять dependencies, cycles, conflicts и reachability до Plan Commit. | Typed Action Catalog, Plan/Step graph, TargetSnapshot, existing validators. | Determinism; cycles; conflicting actions/targets; unreachable goal; unknown Action/version; max depth/steps/targets. | Любой результат decomposition воспроизводим и ограничен каталогом; unsupported/unreachable — отказ/read-only explanation. | B1; ADR-0043; согласованные DAG/conflict semantics. |
| B3. Authorization and approval binding | Прогонять каждый Action через стандартные grants/delegations, local permissions, RBAC, policy, approval, identity and SecurityGate; не наследовать права от Goal author. | Existing Plan Commit, Approval, authorization, SecurityGate, credential resolver, Critical Audit. | Per-Action positive/negative matrix; cross-team delegation; revoked grant; stale policy; missing Approval; no local permission; forged planner output. | Goal path не имеет privileged path; ни один Action не может быть исполнен без обычных gates. | B1–B2; A2; no ADR-0077 bypass. |
| B4. Verification and goal completion | Ввести goal-level postcondition evaluation на fresh trusted reads; completion только после проверенного результата. | Existing Action adapter VerifyFresh, target reader, evidence, Run reconciliation. | Stale cache; wrong UID; eventual consistency; partial target set; unknown child; postcondition mismatch. | Goal не success только по LLM/Action HTTP response; все требуемые postconditions подтверждены. | B1–B3; A5. |
| B5. Bounded re-planning/convergence (только если одобрено) | Если архитектурно принято — ограничить iterations/time/Actions/targets, каждый новый plan version/digest, повторную authorization и stop criteria. | Existing Plan/Run lifecycle, Budget, Rollout, Kill Switch, Audit. | Iteration exhaustion; oscillation; repeated Action; budget exhaustion; unknown side effect; stale facts; kill switch. | Loop детерминированно останавливается и никогда не повторяет неизвестный side effect; без отдельного approval/authorization не расширяет scope. | Отдельное решение по loop; B1–B4; A1–A6. |

### Зависимости высокого уровня

```text
ADR-0048 accepted
       |
A1 Parent/Child contract
       |
A2 per-cluster Plan + Identity
       |
A3 waves + budgets + blast radius
       |
A4 cancellation/recovery
       |
A5 partial aggregate + A6 cluster failure/HA
       |
Cross-cluster acceptance
       |
ADR-0051 decision
       |
B1 Goal contracts
       |
B2 deterministic decomposition
       |
B3 per-Action authorization
       |
B4 goal verification
       |
B5 convergence loop only if separately approved
```

A1–A6 должны пройти integrated acceptance до B1. Небольшие независимые подготовительные тесты возможны, но не параллельная реализация на незамороженных shared contracts.

## 7. Критерии готовности Phase 7

Phase 7 не считается готовой, пока на одном и том же candidate commit не представлены:

1. Принятый и проверяемый контракт Phase 7: ADR-0048 для cross-cluster; ADR-0051 принят/заменён для Goal scope; все спорные failure/loop semantics решены до реализации.
2. Domain/contract tests для parent/sub-run lifecycle, immutable parent-child relation, idempotency, concurrent claims, leases/fencing, cancellation and restart.
3. PostgreSQL 16 integration tests с несколькими соединениями/worker replicas: atomic child creation, parent aggregate, duplicate prevention, crash/lost-ack recovery.
4. Per-cluster identity isolation: отдельные principals/credentials, target snapshots, grants/delegations and RBAC; cross-team and cross-organization negative matrix.
5. Wave tests: sequential order, parallel caps, dependency gates, blast-radius and budget limits, stop/continue policy.
6. Partial outcome tests: success + failure, success + unknown, cluster unavailable, late reconciliation, parent aggregate idempotency.
7. Action authorization matrix: every child Action проходит обычный SecurityGate; no planner/AI bypass; local permission requirements remain enforced.
8. Audit tests for orchestration transitions and every side effect; Audit outage/ambiguous outcome blocks/unknowns safely.
9. Verification tests using fresh reads and exact target UID; goal success only after postconditions.
10. Goal planner tests for determinism, typed schemas, unsupported/unreachable goals, DAG cycles/conflicts, bounds, prompt injection/untrusted evidence.
11. Budget/Kill Switch/Rollout revalidation at the existing final dispatch boundary; unknown outcome does not refund reservation or trigger blind retry.
12. Web/Desktop runtime ownership and authorized observation parity for supported scopes. No new daemon or parallel runtime.
13. Failure injection for cluster API outage, PostgreSQL outage, process crash, lease expiry, lost acknowledgement, cancellation race and stale worker fencing.
14. Full CI: Go build/vet/test/race, Windows, frontend checks, PostgreSQL 16 integration, Web/HA/E2E, security/dependency scans and verified-tree gate on the exact candidate SHA.
15. Independent security review of integrated code and negative cases; exact reviewed SHA and residual limitations recorded.
16. Production Action allowlist remains empty unless a separate Action-specific review explicitly approves an entry. Phase 7 completion itself does not enable any Action.

## 8. Что НЕ нужно делать

- Не создавать новый Run Engine, Plan service, Budget ledger, Audit journal, Kill Switch repository или Rollout subsystem.
- Не переписывать Target Group resolver, TargetSnapshot, Plan/Approval, Action Catalog или SecurityGate ради новой orchestration abstraction.
- Не создавать одну общую Execution Identity для Parent Run и не наследовать credentials между clusters.
- Не моделировать cross-cluster workflow как distributed transaction и не обещать all-or-nothing rollback.
- Не делать automatic rollback/compensation при ошибке одного child; compensation — отдельный typed Action со своим Plan/Approval/security contract.
- Не создавать generic Kubernetes writer, arbitrary shell/kubectl/scripts, dynamic Action plugins или direct AI-to-Kubernetes path.
- Не считать AI Policy Engine, grant issuer, approver или источником доказательства postconditions.
- Не включать `kubernetes.deployment.scale@1` в production allowlist.
- Не обходить `RequiredLocalPermissions: operate`, не подменять ServicePrincipal пользовательской/администраторской identity и не выводить local permission из Action Grant.
- Не включать Scheduler, Desktop daemon, Desktop-local autonomous worker, schedule sync или schedule catch-up в Phase 7.
- Не включать в незавершённые задачи OS Vault.
- Не добавлять Team-owned Run/config visibility или configuration write APIs в Phase 7 без отдельного согласованного scope.
- Не менять DCO, CI workflows, миграции или принятые ADR в рамках этого readiness document.

## 9. Проверка противоречий и замечания по источникам

1. **Phase 6 closure — источник актуального итогового статуса.** `docs/reviews/phase-6/final-closure.md` датирован 2026-12-24 и фиксирует COMPLETED на HEAD `9c3ea6b...`. Он supersedes промежуточные Lane readiness snapshots, включая прежние NOT READY.
2. **ADR-0052 summary metadata отстаёт от closure.** В верхней строке ADR-0052 Phase 6 всё ещё указана как Architecture Proposed, тогда как ADR-0072/0073 имеют Accepted и final-closure фиксирует Phase 6 COMPLETED. Это документационное рассогласование; ADR в рамках аудита не менялся.
3. **ADR-0049 и Phase 6 closure не конфликтуют.** ADR-0049 определяет согласованный контракт расписаний; Phase 6 closure и ADR-0072 исключают расписания из Phase 6. Реализация scheduler остаётся будущей отдельной работой.
4. **ADR-0075 не требует Desktop daemon.** Native transport предназначен для remote configuration/observation; Desktop local Run Engine остаётся process-owned. Закрытие Desktop не останавливает server-owned Runs.
5. **ADR-0051 не принят.** Goal-based положения в нём не следует цитировать как утверждённый контракт; исторический roadmap используется только как контекст и не расширяет Phase 7.
6. **OS Vault** исключён из backlog по условиям данного аудита. Текущий CI HEAD подтверждает Windows Credential Manager integration job; этот документ не переоткрывает macOS/Linux vault как задачу.
7. **Production Actions остаются нулевыми.** Наличие `ScaleRegistry`, adapter или Action Catalog entry не доказывает разрешение production dispatch.

## 10. Итоговое решение и стартовая задача

**Phase 6:** остаток не требует новой реализации Phase 6. Открытые ограничения — пустой production allowlist, local `operate` для ServicePrincipal, выключенный по умолчанию Trigger/Inbox, read-only Organization-scoped Desktop configuration/observation и отсутствие scheduler/Team scope — являются ограничениями или отдельными будущими направлениями, а не основанием менять security contract.

**Phase 7:** включает parent Run + cluster-scoped sub-runs, независимые execution identities, waves/dependencies, concurrency/blast-radius controls, stop/continue policy, partial/unknown outcomes и Goal decomposition в typed Actions с per-Action authorization и verification.

**Реальные блокеры:**
1. Для Goal-based части — принятие/уточнение ADR-0051 и отдельное решение о convergence loop.
2. Для cross-cluster — до реализации нужно заморозить parent/child persistence, aggregate, wave failure и worker/HA semantics в рамках ADR-0048.
3. Для реального production mutation — отсутствие production-approved Actions остаётся отдельным gate; это не повод включать Scale в Phase 7.

**С чего начинать:** первая реализационная задача — **A1: Parent/Child domain contract и durable idempotent parent/sub-run linkage поверх существующего Run Engine**. До кода оформить короткий implementation design: parent aggregate invariants, child key/idempotency, claim/fencing/HA owner, cancellation boundary и per-cluster outcome states. После этого A2 (per-cluster Plan/Identity). Goal implementation начинать только после отдельного решения по ADR-0051.

---

## Evidence index

- `docs/adr/0052-phased-delivery-and-write-action-gates.md` — Phase 7 scope, phase gates.
- `docs/reviews/phase-6/final-closure.md` — final Phase 6 status, CI, limitations.
- `docs/adr/0048-cross-cluster-orchestration.md` — accepted cross-cluster contract.
- `docs/adr/0049-schedule-ownership-and-runtime-semantics.md` — Desktop/Web schedule semantics.
- `docs/adr/0051-goal-based-operations-and-ai-boundary.md` — Proposed Goal contract.
- `docs/adr/0072-trusted-autonomous-triggers.md`, `docs/adr/0073-autonomous-execution-guardrails.md`, `docs/adr/0075-native-desktop-server-transport.md`, `docs/adr/0077-autonomous-local-permissions.md`.
- `internal/trigger/**`, `internal/webphase6/**`, `internal/phase6handoff/**`, `internal/plan/autonomous_web_facts.go`.
- `internal/run/engine/production/registry.go`, `internal/run/engine/securitygate/**`, `internal/run/types.go`, `internal/run/engine/**`.
- `internal/target/**`, `internal/pgstore/target_group_execution_test.go`, `internal/run/guardrails/target_group_evidence_test.go`.
- `internal/app/app_run_runtime.go`, `internal/app/run_runtime_desktop_test.go`, `internal/desktopremote/**`.
- `cmd/kubron-server/main.go`, `internal/server/trigger_ingress.go`, `internal/webphase6/jobs.go`.
- CI: [run 51587721659](https://github.com/24DSO-lab/kubron/actions/runs/51587721659), [CodeQL 51587721765](https://github.com/24DSO-lab/kubron/actions/runs/51587721765).
