# Phase 6 — отчёт интегрированной приёмки (Lane G)

## Вердикт: НЕ ПРИНЯТО

Проверки CI на текущем HEAD прошли, но Lane G остаётся открытой. Сквозной положительный PostgreSQL-сценарий Receipt → Plan → Run с production facts resolver нельзя реализовать в рамках действующего контракта Actions: production catalog содержит только planning Action `incident.open` и mutating Action `kubernetes.deployment.scale@1`; последний требует пользовательское локальное право `operate`. Production autonomous facts resolver fail-closed отклоняет Actions с любыми `RequiredLocalPermissions`, а Source Action Grant не заменяет `operate`. Изменение этого контракта или добавление тестового mutating Action нарушило бы условия задачи. Production Action allowlist остаётся пустым.

## Кандидат и CI

- PR: [#416](https://github.com/24DSO-lab/kubron/pull/416), base `refactor`, head `phase-6/lane-g-acceptance`.
- Проверенная ревизия: `12c544752c51688b8568b26dd2a9bde6e5a78eff`.
- Git tree: `5e6593e91969bf3db3e6a409384a843a00c4eb9b`.
- Основные CI jobs на этом SHA завершились успешно: [Go, PostgreSQL, frontend, lint и container jobs](https://github.com/24DSO-lab/kubron/actions/runs/51516095784), [Chromium/Firefox E2E](https://github.com/24DSO-lab/kubron/actions/runs/51516095772), [OIDC/Keycloak](https://github.com/24DSO-lab/kubron/actions/runs/51516095732), [Helm/image install](https://github.com/24DSO-lab/kubron/actions/runs/51516095759).
- Полный список статусов, включая Windows Go, race, PostgreSQL 16 migrations, restore, frontend test/type-check/build, golangci-lint, dependencies и licenses, доступен в [CI run](https://github.com/24DSO-lab/kubron/actions/runs/51516095784).
- Отчёт CodeQL: [run на текущем SHA](https://github.com/24DSO-lab/kubron/runs/159208950828).
- CodeQL job завершился `success`, но зарегистрировал новый medium alert **Log injection** в `frontend/src/platform/events.web.ts:109` («Log entry depends on a user-provided value»). Успешный job не закрывает alert; его нужно исправить или отдельно принять.
- В PR #416 нет опубликованных review-записей; независимый security review не подтверждён.

## Оставшиеся acceptance-блокеры

| Область | Актуальное состояние | Что требуется для закрытия |
|---|---|---|
| PostgreSQL Receipt → Plan → Run | Существующий `TestPostgresAutonomousReceiptProcessorCreatesAndReplaysDurablePlanRunHandoff` подтверждает persistence, конкурентный replay и fencing, но использует заранее подготовленный Plan и разрешающие тестовые adapters. `TestNewWebAutonomousServicesComposesPostgresProductionBoundaries` проверяет wiring production services, но не полный handoff. Полный успешный production-сценарий блокирует существующая проверка локальных разрешений: `internal/plan/autonomous_web_facts.go` требует mutating Action без `RequiredLocalPermissions`; единственный такой встроенный mutating Action требует `operate`. | Сначала требуется отдельное архитектурное решение по локальному permission contract для ServicePrincipal и допустимым Actions. До него production verifier должен оставаться fail-closed; добавление обхода, тестового Action или ослабление `RequiredLocalPermissions` не допускается. После решения добавить end-to-end PostgreSQL тест через реальные production Plan/Run/Target/authorization services. |
| Production Action и dispatch | `production.Production()` пуст; production Kubernetes mutation не включена. | Сохранить пустой allowlist до отдельного одобренного решения по ADR-0077 и permission contract. |
| CodeQL | Новый medium Log injection alert на `events.web.ts:109`; статус job — success. | Исправить user-controlled logging или документированно принять alert и проверить результат CodeQL. |
| Независимый security review | Review на проверенном SHA не подтверждён. | Провести и зафиксировать независимую проверку trust boundaries, revision fences, receipt handoff и fail-closed поведения. |

## Доказательства и ограничения

- На ветке остаются тесты состава PostgreSQL production boundaries и durable handoff. Вместе они не доказывают полный production Receipt → Plan → Run, поэтому положительный end-to-end сценарий не заявляется.
- Точный production path: `phase6handoff.Processor.ProcessReceipt` вызывает `plan.AutonomousService.CreateAutonomousPlan`; тот вызывает target resolver и затем `AutonomousWebFactsResolver.ResolveAutonomousPlanFacts` до processing Grant и commit. В `internal/plan/autonomous_web_facts.go` resolver читает `Catalog.ActionFacts`, требует `ExecutionMutating`, затем отклоняет ненулевой `RequiredLocalPermissions` с `ErrForbidden`. До этого этапа проверяются Source principal и его exact Action Grant в `resolveSourceExecutionIdentity`; они не подменяют локальное право.
- `internal/actioncatalog/builtin.go` задаёт `incident.open` как `ExecutionPlanning` с `read`, а `kubernetes.deployment.scale@1` как `ExecutionMutating` с `operate`. `plan.AuthorizeLocalAction` в `internal/plan/local_authorization.go` принимает только actor типа `user` и human `UserInfo`, поэтому к Source ServicePrincipal его применить нельзя. `authorization.EvaluatePhase6ProcessingGrant` отдельно проверяет processor право `phase6.autonomous/receipt.process`; оно не является Action permission.
- `TestBuiltinCatalogHasNoCurrentlyAdmissibleAutonomousAction`, `TestAuthorizeLocalActionRequiresMatchingActiveSessionAndRBAC` и `TestAutonomousExecutionIdentityUsesSourcePrincipalGrantAndCredential` проверяют каталог, human-local authorization и Source technical identity/Grant на unit уровне. PostgreSQL integration test, который проводит действительный Receipt через production facts resolver и подтверждает отказ именно по `RequiredLocalPermissions`, не добавлен. Следовательно, PostgreSQL fail-closed поведение на этой конкретной границе пока документировано по коду, но не подтверждено интеграционным тестом.
- Локальный PostgreSQL результат composition test ранее предоставлен пользователем: `TestNewWebAutonomousServicesComposesPostgresProductionBoundaries` — `ok`, 9.330s. CI на проверенной ревизии подтверждает автоматические Go и PostgreSQL migrations jobs, но CI-зелёный статус не заменяет отсутствующее end-to-end доказательство.
- Отказ происходит во время разрешения Plan facts, до durable Plan commit и до вызова Run service. Существующий PostgreSQL handoff test не доказывает этот отказ, потому что использует заранее подготовленный Plan и разрешающие authorization adapters. Состояние Receipt в PostgreSQL и поведение повторного вызова на этой конкретной границе пока не проверены.
- В этой итерации не добавлены миграции и не изменены ADR, authorization contract, CI workflows или production Action allowlist.

## Следующий шаг

Для завершения Lane G требуется отдельное архитектурное решение владельцев по ServicePrincipal local `operate`, затем PostgreSQL fail-closed integration test для текущего запрета и успешный production Receipt → Plan → Run test после принятого решения. До этого сохраняются fail-closed поведение и текущий вердикт «НЕ ПРИНЯТО».
