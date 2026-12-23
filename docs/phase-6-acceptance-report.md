# Phase 6 — отчёт интегрированной приёмки (Lane G)

## Вердикт: НЕ ПРИНЯТО

Сквозной Autonomous flow в production composition не собран. ADR-0052 остаётся без изменений
(Phase 6 — Architecture Proposed), временные prompts не удалены, код, миграции и allowlist не менялись.
Это отчёт разработчика-агента, а не независимый security review: sign-off не выдаётся.

## Кандидат

- SHA: `2c6129056b7d9202aed2395388184ced4180bf30` (`refactor`, merge PR #415), tree `0df2cdd3275f03c288328f6c4406d6c200f7f0b9`.
- PR: #404 (D, `00564f218e77`), #405 (E, `8d087599bb7b`), #406 (F, `ef97cef19036`), #412 (`cad8ee503665`),
  #413 (`444a33ced56c`), #415 (`2c6129056b7d`); D0-исправления A/B/C — #393 (`de9d9419901c`).
  Отдельные merge SHA лейнов A/B/C и handoff с сигнатурами API (входное условие D0) не сверялись.

## Блокеры

| # | Блокер | Доказательство | Владелец |
|---|---|---|---|
| B1 | ReceiptProcessor, PostgreSQL AutonomousEvidenceSource и Plan/Run composition строятся при явном `Phase6ProcessorPrincipals`; ingress и inbox worker включаются только при успешной сборке всех providers. Новая composition пока не прошла пользовательский test run | `cmd/kubron-server/main.go`, `internal/webphase6/dispatch.go`, `internal/webphase6/autonomous_evidence.go` | D / E |
| B2 | Production Action allowlist остаётся пустым, поэтому Runner не может выполнить Action; e2e dispatch и внешняя мутация не разрешены | `internal/run/engine/production/registry.go`, `internal/run/engine/securitygate/gate.go` | D |
| B3 | ADR-0077 (local permissions) — Proposed; Action, требующий `operate`, недоступен | `docs/adr/0077-autonomous-local-permissions.md` | архитектура |
| B4 | E2E Firefox/CSP на кандидате пропущен (`skipped`) | runs 51355278013 (PR), 51357693118 (push) | CI |

Следствие B1/B2: не доказаны цепочка §1, provenance §Addendum 1, отказ по identity/target на реальном пути
и запрет на построение evidence из payload на работающем источнике (источника нет).

## CI

- Push-run CI 51357692915 на кандидате зелёный, но build/test/race/lint/migrations/frontend/E2E в нём `skipped`
  (повторное использование проверенного дерева). Сам по себе он ничего не доказывает.
- Полный CI: run 51355278008 (PR #415, head `e33bafbc869c`). Артефакт `ci-verified-0df2cdd…` из этого run
  совпадает с tree кандидата. Success: Go build/vet/test, race, golangci-lint, Windows, Windows Credential Manager,
  SQL migrations (PostgreSQL 16), restore, licenses, govulncheck, deps audit, frontend, build web,
  E2E web / PostgreSQL teams / HA. DCO — skipped (не fork).
- CodeQL: 51357692619 (кандидат) — success. Credential integration (Keycloak): 51355278046 (PR head) — success.
- Логи jobs из среды приёмки недоступны: число пропущенных внутри jobs тестов не проверено.
- Fuzz: nightly-цели есть только для `diagnose` и `baseline`; fuzz/property-целей Phase 6 не найдено.

## Локальные прогоны (вспомогательные, не evidence для SHA)

Go 1.27.5 и vendor взяты из истории `.test` (commit `1ba78e65`). Vendor старее `go.mod`: в копии репозитория
в `vendor/modules.txt` подменены версии 16+ модулей, то есть код зависимостей отличается от кандидата.
PostgreSQL 16 установлен из репозитория Ubuntu.

| Проверка | Результат |
|---|---|
| `go vet -tags webkit2_41 ./...` | pass |
| `go test ./internal/pgstore/...` на PostgreSQL 16 | pass |
| `go test` остальных пакетов корневого модуля | pass (81 `ok`) |
| `go test -race` `internal/run/...`, `internal/trigger` | 10 пакетов pass; прогон прерван по времени |
| `go test -race` autonomy, webphase6, plan, authorization, desktopremote | не завершён; опора только на CI |

## Atomic dispatch boundary (§2)

«Код» — прочитана реализация; «тест» — тест с таким назначением есть и прошёл в прогоне pgstore
(тела тестов построчно не аудировались).

| Пункт | Статус | Основание |
|---|---|---|
| 1 GuardDispatchTx в одной tx со Step marker | подтверждён (код, тест) | `pgstore/run_dispatch_boundary.go` `commitOnce`; `TestDispatchBoundaryDeniesAndRollsBackEverything` |
| 2 порядок advisory locks, отсутствующие строки | частично (комментарий контракта, тесты) | `TestEnableRacesDispatchBoundaryInBothOrders` |
| 3 DispatchFacts только из server records | частично; для Autonomous положительный путь не работает (B2) | `webphase6/dispatch.go`, `dispatch_trust.go` |
| 4 audit trust из server config | подтверждён (код, тест) | `main.go`, `TestGlobalKillSwitchDisableIsBoundToTrustedAuditOrganization` |
| 5 disable без подтверждённого audit блокирует | по тестам | `TestDispatchBoundaryRequiresConfirmedDisableAudit` |
| 6 stale/timeout → rollback | по тестам; полная матрица writers revision vector не построена | `…LockTimeoutFailsClosed…`, `…WaitsForRevisionWriter…` |
| 7 Runner после commit, вне tx | подтверждён (код) | `run/engine/engine.go` |
| 8 Unknown без blind retry | по тестам | `TestE2ECrashBetweenDispatchCommitAndRunner…` |
| 9 гонки Kill Switch на независимых соединениях | по тестам; не все scope проверены по отдельности | `TestKillSwitchIsSharedBetweenWebRuntimeInstances` |
| 10 preflight не bearer | подтверждён (код) | boundary повторно вызывает `GuardDispatchTx` |

**Gate §2 в целом не закрыт**: пункты 2, 3, 6, 9 доказаны не полностью.

## StopCriteria, concurrency, recovery

- Durable-подсчёт по последней версии outcome на Step, окно `(now-W, now]`, порог `>=` — прочитано в
  `pgstore/autonomy_controls.go`. Тесты `TestRolloutStopCriteria*`,
  `TestDispatchBoundarySerializesWithRolloutOutcomeWriter` прошли.
- Наблюдение для security review: StopCriteria оцениваются внутри `GuardDispatchTx` (шаг 2), а Addendum §6
  ставит финальную оценку после locks Run/Step/Attempt. Rollout advisory lock при этом удерживается.
  Нужно явное решение: допустимо это или является отклонением.
- Budget last-unit, replay, cancel/lease: тесты есть и прошли в pgstore; concurrent same receipt → один Plan/Run
  не доказуем (B1).

## Web / Desktop (§6), безопасность (§3)

Не приняты. Server-owned Autonomous Runs не создаются (B1). Desktop UI, отображение Unknown/HeldUnknown,
видимость global controls, Team scope и отрицательные сценарии §3 построчно не проверялись.
macOS/Linux OS vault не проверены; CI-доказательство есть только для Windows Credential Manager.

## Allowlist, миграции, sign-off

- `production.Production()` возвращает пустой registry; тесты `TestProductionAllowlistStaysEmpty`,
  `TestProductionAllowlistRemainsEmptyAndExcludesScale` прошли. `ScaleRegistry` существует как конструктор.
- Миграции `0001`–`0037` непрерывны; upgrade/rollback — job SQL migrations в run 51355278008.
  Факт просмотра A–D proposals интегратором не подтверждался.
- DCO: в доступной shallow-истории после `889dc763` 28 из 186 не-merge коммитов без `Signed-off-by`.
  Авторы и происхождение диапазона не разбирались; чужая история не менялась.

## Что нужно для повторной приёмки

1. Повторно проверить новые evidence providers и условную composition на текущем candidate; доказать интеграционный receipt-to-Run flow.
2. Принять или отклонить ADR-0077.
3. Запустить Firefox/CSP и полный CI на новом candidate SHA (`workflow_dispatch`).
4. Добавить fuzz/property-цели Phase 6 и матрицу writers revision vector.
5. Обновить `vendor.tar.gz` под текущий `go.mod`.
6. Провести независимый security review и повторить непроверенные пункты.


## Реализация после первичного отчёта

Добавлены `AutonomousReceiptProcessor` (`internal/webphase6/receipt_processor.go`) и app-композиция Plan/Run services (`internal/app/web_run_identity.go`). При явно заданном `Phase6ProcessorPrincipals` main строит plan-bound target reader/resolver и PostgreSQL processing verifier. Handoff принимает только внутренний `trigger.ProcessingContext`, сверяет tenant/source/mapping/receipt digest/fencing epoch и processor principal, затем вызывает существующие Autonomous Plan и Run services со стабильным tenant-bound idempotency key. Он не получает Runner или Action adapter и не строит facts из trigger payload.

Добавлены unit tests для обязательности dependencies, отказа на пустом контексте и tenant-scoped idempotency key в `internal/webphase6/receipt_processor_test.go`. Пользовательские прогоны: `internal/webphase6` и `cmd/kubron-server` прошли. Первый прогон `internal/app` выявил Windows `TempDir` cleanup из-за незакрытых File Critical Audit journal/process-lock handles. Добавлены закрытие cached File recorder в App shutdown, закрытие runtime fixtures и cleanup в `openProductionPlanApp` и двух отказных service tests. Повторный прогон сузил ошибки до трёх оставшихся fixtures; их shutdown cleanup добавлен, ожидается следующий прогон.

Добавлены `PostgresAutonomousEvidenceSource`, повторная сверка receipt/Plan/Source/target/policy/identity/budget/time-window provenance и точный read-only scale preflight. `RolloutRepository.StopState` читает revision-bound durable StopCriteria latch под rollout advisory lock. При явно настроенных `Phase6ProcessorPrincipals` `NewRunRuntimeComposition` собирает эти providers; ошибка/неполная зависимость блокирует запуск, пустая конфигурация оставляет source nil и ingress/worker выключенными. Production Action allowlist не менялась и остаётся пустой, поэтому SecurityGate не может разрешить dispatch к Runner.

Пользовательские прогоны новых изменений ещё не получены. Даже после их успешного результата обязательные integrated CI, PostgreSQL concurrency, security review и external Action acceptance останутся отдельными gates.

Пользовательский прогон на текущем рабочем дереве после изменений завершился успешно: `go test ./internal/webphase6 ./internal/run ./internal/trigger ./internal/app ./cmd/kubron-server` — все пять пакетов `ok`. Это локальная проверка этих пакетов, а не новый integrated candidate SHA и не замена CI, race, PostgreSQL concurrency или security review. Ветка содержит незакоммиченные правки, поэтому проверка относится к рабочему дереву на момент прогона.

После добавления сравнений полного receipt snapshot и тестов completed handoff пользователь повторно выполнил `go test ./internal/trigger ./internal/webphase6`; оба пакета прошли. Текущий `HEAD` на момент обновления отчёта — `eeafb132`; эти прогоны подтверждают только указанные Go-пакеты и не закрывают evidence composition или остальные acceptance gates.
