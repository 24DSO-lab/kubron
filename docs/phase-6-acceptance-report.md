# Phase 6 — отчёт интегрированной приёмки (Lane G)

## Вердикт: НЕ ПРИНЯТО

Успешный production-сценарий Receipt → Plan → Run по-прежнему недоступен при действующем permission contract. Production Action `kubernetes.deployment.scale@1` требует локальное право `operate`, а autonomous facts resolver намеренно отказывает ServicePrincipal при наличии `RequiredLocalPermissions`. Этот контракт и production Action allowlist не менялись.

Добавлен PostgreSQL fail-closed сценарий `TestPostgresAutonomousReceiptRejectsRequiredLocalOperate` в `internal/webphase6/autonomous_permission_postgres_test.go`. Он использует production catalog, Plan/Run services, facts resolver, processing verifier, PostgreSQL Source/Mapping/Target Binding/Receipt, ServicePrincipal, credential binding, credential broker и реальные Action/processing Grants. Единственная внешняя граница в проверяемом processing пути — Kubernetes Deployment GET — использует fake dynamic client. Fixture authorizer используется только при создании Source; Action Grant, processor Grant, credential/identity checks и проверяемый permission отказ остаются production.

Тест проверяет, что `operate` присутствует в настоящих catalog facts, resolver через production handoff возвращает `plan.ErrForbidden`, ошибка классифицируется как `trigger.PermanentError`, повторная обработка снова отказывает, Receipt fenced-записью переводится в `Rejected`, а Plan, Draft и Run не сохраняются. Handoff processor не имеет Runner/Action adapter capability, что также зафиксировано интерфейсом production processor.

## Ревизия и CI

- PR: [#416](https://github.com/24DSO-lab/kubron/pull/416), base `refactor`, head `phase-6/lane-g-acceptance`.
- Базовый HEAD до текущих незакоммиченных изменений: `81db7cbbd00b855ecf53000cc160b26c7085299c`.
- Ранее опубликованные CI результаты относятся к ревизии `12c544752c51688b8568b26dd2a9bde6e5a78eff`, не к текущему HEAD и не проверяют новый тест: [Go, PostgreSQL, frontend, lint и container jobs](https://github.com/24DSO-lab/kubron/actions/runs/51516095784), [Chromium/Firefox E2E](https://github.com/24DSO-lab/kubron/actions/runs/51516095772), [OIDC/Keycloak](https://github.com/24DSO-lab/kubron/actions/runs/51516095732), [Helm/image install](https://github.com/24DSO-lab/kubron/actions/runs/51516095759).
- Локальный запуск нового PostgreSQL integration test прошёл: `go test ./internal/webphase6 -run TestPostgresAutonomousReceiptRejectsRequiredLocalOperate -count=1` — `ok`, 3.292s.
- CI для текущих изменений не запускался; прежние workflow результаты не проверяют новый тест.
- CodeQL на ранее проверенной ревизии зарегистрировал medium alert **Log injection** в `frontend/src/platform/events.web.ts:109`; независимый security review в PR не подтверждён.

## Остаточные acceptance-блокеры

| Область | Состояние | Действие |
|---|---|---|
| PostgreSQL fail-closed authorization | Новый тест прошёл локально на PostgreSQL | Запустить CI на обновлённом PR head |
| Production Receipt → Plan → Run | Положительный mutating Action запрещён текущим `RequiredLocalPermissions: operate` contract | Требуется отдельное архитектурное решение; в рамках текущей задачи контракт не менялся |
| CodeQL | На ранее проверенной ревизии есть medium Log injection alert | Исправить или отдельно принять alert и проверить CodeQL на актуальном SHA |
| Независимый security review | Не подтверждён | Провести review текущего PR head |

## Техническая граница отказа

`phase6handoff.Processor.ProcessReceipt` вызывает production `plan.AutonomousService.CreateAutonomousPlan`. Тот разрешает свежую цель и вызывает `AutonomousWebFactsResolver.ResolveAutonomousPlanFacts` до записи Draft/Plan и до вызова Run service. Resolver получает реальные Action facts из production catalog и возвращает `plan.ErrForbidden`, если `RequiredLocalPermissions` не пуст; для `kubernetes.deployment.scale@1` это `operate`. ServicePrincipal Action Grant и отдельный processor processing Grant проверяются до этого отказа и не заменяют пользовательское локальное право.

Unit coverage уже подтверждает catalog/local-authorization границу (`TestBuiltinCatalogHasNoCurrentlyAdmissibleAutonomousAction`, `TestAuthorizeLocalActionRequiresMatchingActiveSessionAndRBAC`). Новый PostgreSQL тест добавляет проверку этой конкретной fail-closed границы через реальные production authorization components и проверяет отсутствие durable Plan/Draft/Run и постоянный отказ Receipt.

## Ограничения

- Никакие миграции, ADR, CI workflows, DCO, чужие подписи или frontend файлы в рамках этой проверки не изменялись.
- Предыдущий CI не считается доказательством для нового незапущенного теста.
