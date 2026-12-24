# Phase 6 — отчёт интегрированной приёмки (Lane G)

## Вердикт: НЕ ПРИНЯТО

Phase 6 не принята: полной integrated acceptance и независимого security review нет. ADR-0052 остаётся без изменений
(Phase 6 — Architecture Proposed), production Action allowlist остаётся пустым. Этот отчёт фиксирует проверяемое состояние
кода и ограничения доказательств; он не является независимым security sign-off.

## Кандидат

- Текущий кодовый HEAD: `8665844ca738e3e15f1f4e5f4cd8f206b49f1d6d` (`phase-6/lane-g-acceptance`), tree `d97774e0ee1c98146770b4a491668178bec84eaf`.
- Исторический baseline до Lane G реализации: `2c6129056b7d9202aed2395388184ced4180bf30` (`refactor`, merge PR #415), tree `0df2cdd3275f03c288328f6c4406d6c200f7f0b9`.
- PR: #404 (D, `00564f218e77`), #405 (E, `8d087599bb7b`), #406 (F, `ef97cef19036`), #412 (`cad8ee503665`),
  #413 (`444a33ced56c`), #415 (`2c6129056b7d`); D0-исправления A/B/C — #393 (`de9d9419901c`).
  Отдельные merge SHA лейнов A/B/C и handoff с сигнатурами API (входное условие D0) не сверялись.

## Блокеры

| # | Блокер | Доказательство | Владелец |
|---|---|---|---|
| B1 | ReceiptProcessor и evidence composition условны по `Phase6ProcessorPrincipals`. Целевой Go test set прошёл, но запуск сервера с этой конфигурацией и полный receipt→Plan→Run сценарий на PostgreSQL не подтверждены | `cmd/kubron-server/main.go`, `internal/webphase6/dispatch.go`, `internal/webphase6/autonomous_evidence.go` | D / E |
| B2 | Production Action allowlist остаётся пустым, поэтому Runner не может выполнить Action; e2e dispatch и внешняя мутация не разрешены | `internal/run/engine/production/registry.go`, `internal/run/engine/securitygate/gate.go` | D |
| B3 | ADR-0077 (local permissions) — Proposed; Action, требующий `operate`, недоступен | `docs/adr/0077-autonomous-local-permissions.md` | архитектура |
| B4 | E2E Firefox/CSP на кандидате пропущен (`skipped`) | runs 51355278013 (PR), 51357693118 (push) | CI |

Следствие B1/B2: не доказаны цепочка §1 и provenance §Addendum 1 на живой конфигурации. Unit/package tests не заменяют
end-to-end проверки отказов по identity/target и интеграционный receipt→Plan→Run путь.

## CI

- Для кодового HEAD `8665844ca738e3e15f1f4e5f4cd8f206b49f1d6d` GitHub Actions runs не найдены: проверены события `push` и `pull_request`. Полный CI и Firefox/CSP на этом SHA не подтверждены.
- Push-run CI 51357692915 на кандидате зелёный, но build/test/race/lint/migrations/frontend/E2E в нём `skipped`
  (повторное использование проверенного дерева). Сам по себе он ничего не доказывает.
- Полный CI: run 51355278008 (PR #415, head `e33bafbc869c`). Артефакт `ci-verified-0df2cdd…` из этого run
  совпадает с tree кандидата. Success: Go build/vet/test, race, golangci-lint, Windows, Windows Credential Manager,
  SQL migrations (PostgreSQL 16), restore, licenses, govulncheck, deps audit, frontend, build web,
  E2E web / PostgreSQL teams / HA. DCO — skipped (не fork).
- CodeQL: 51357692619 (кандидат) — success. Credential integration (Keycloak): 51355278046 (PR head) — success.
- Логи jobs из среды приёмки недоступны: число пропущенных внутри jobs тестов не проверено.
- Fuzz: `FuzzReceiptDigestProperties` зарегистрирован в `.github/workflows/fuzz.yml` и прошёл пользовательский 30s прогон: 1,920,256 executions, ошибок нет. Первоначальный тестовый сбой на длинном lease owner исправлен; найденный input сохранён в corpus. Nightly CI execution на candidate SHA не подтверждён.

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
| 2 порядок advisory locks, отсутствующие строки | проверены обе race-очередности для каждого из четырёх applicable scopes, отсутствующие scope rows и reverse-input locking всех scopes на независимых connections | `autonomy_controls.go`, `TestEnableRacesDispatchBoundaryInBothOrders`, `TestObserveControlsUsesCanonicalCombinedScopeLockOrder` |
| 3 DispatchFacts только из server records | частично; для Autonomous положительный путь не работает (B2) | `webphase6/dispatch.go`, `dispatch_trust.go` |
| 4 audit trust из server config | подтверждён (код, тест) | `main.go`, `TestGlobalKillSwitchDisableIsBoundToTrustedAuditOrganization` |
| 5 disable без подтверждённого audit блокирует | по тестам | `TestDispatchBoundaryRequiresConfirmedDisableAudit` |
| 6 stale/timeout → rollback | Plan commit and dispatch race matrices passed for every known trigger writer; inventory check covers expected DB fence triggers | `TestOrganizationRevisionFenceSerializesPlanCommitWithEveryTriggerWriter`, `TestDispatchBoundarySerializesWithEveryRevisionFenceWriter`, `TestOrganizationRevisionFenceSecurityWriterInventory` |
| 7 Runner после commit, вне tx | подтверждён (код) | `run/engine/engine.go` |
| 8 Unknown без blind retry | по тестам | `TestE2ECrashBetweenDispatchCommitAndRunner…` |
| 9 гонки Kill Switch на независимых соединениях | по тестам для всех четырёх applicable scopes в table-driven race test; deployment-wide visibility отдельно | `TestEnableRacesDispatchBoundaryInBothOrders`, `TestKillSwitchIsSharedBetweenWebRuntimeInstances` |
| 10 preflight не bearer | подтверждён (код) | boundary повторно вызывает `GuardDispatchTx` |

**Gate §2 в целом не закрыт**: пункт 3 не закрыт из-за production Action allowlist и отсутствующего работающего Autonomous positive path.

Revision-fence coverage matrix (database facts only):

| Revision/fact domain | Writer tables | Fence mechanism | Evidence |
|---|---|---|---|
| Organization/team/principal and cluster authorization context | `organizations`, `teams`, `users`, `memberships`, `group_mappings`, `clusters` | row triggers advance the owning Organization fence; security service writers also take `FOR UPDATE` | `TestOrganizationRevisionFenceSecurityWriterInventory`, `TestOrganizationRevisionFenceCoversSecurityWriters` |
| Cluster and technical credentials | `cluster_credentials`, `argo_tokens`, `principal_credentials` | cluster-owner trigger resolves Organization and advances its fence | `TestOrganizationRevisionFenceSecurityWriterInventory`, `TestOrganizationRevisionFenceCoversSecurityWriters` |
| Autonomy policy/profile/binding | `autonomy_heads` | row trigger advances Organization fence; repository mutation takes `FOR UPDATE` | inventory test; `TestDispatchBoundaryWaitsForRevisionWriterThenDeniesStaleFact` |
| Target group | `target_groups` | row trigger advances Organization fence | inventory test |
| Identity and authorization grants/delegations | `technical_identities`, `identity_credential_bindings`, `authorization_grants`, `authorization_delegations` | row triggers advance Organization fence | inventory test |
| Trigger source | `trigger_sources` | row trigger advances Organization fence | inventory test |

`TestOrganizationRevisionFenceSerializesPlanCommitWithEveryTriggerWriter` runs the listed writer matrix against
Plan commit. `TestDispatchBoundarySerializesWithEveryRevisionFenceWriter` applies the same writer matrix to dispatch
and verifies wait-then-deny; both matrices passed in the user's PostgreSQL package run. All listed database writers use row triggers that update
the same Organization fence row held `FOR SHARE` by the boundary. The inventory test checks trigger/function mapping.
Independent review of every source-to-Plan revision mapping remains open; the table is not full acceptance proof.

## StopCriteria, concurrency, recovery

- Durable-подсчёт по последней версии outcome на Step, окно `(now-W, now]`, порог `>=` — прочитано в
  `pgstore/autonomy_controls.go`. Тесты `TestRolloutStopCriteria*`,
  `TestDispatchBoundarySerializesWithRolloutOutcomeWriter` прошли. Также проверено, что `StopState`
  отклоняет stale rollout revision (`TestRolloutStopCriteriaCountsOneTerminalStepAndDeniesNextDispatch`).
- Финальная проверка StopCriteria вынесена из раннего control guard на шаг после блокировок Run/Step/Attempt
  и чтения DB clock; тот же rollout advisory lock удерживается до commit. `GuardDispatchTx` сохраняет проверку
  для прямых вызовов. Пользовательский PostgreSQL test run прошёл.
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

1. Выполнить integration/security сценарии на текущем candidate с явной конфигурацией processor principals и PostgreSQL; проверить принятие receipt, стабильный Plan/Run handoff и все отказные пути.
2. Принять или отклонить ADR-0077 отдельным архитектурным решением.
3. Запустить Firefox/CSP и полный CI на новом чистом candidate SHA (`workflow_dispatch`).
4. Выполнить Phase 6 fuzz/property-цели на CI и проверить полную матрицу writers revision vector.
5. Обновить `vendor.tar.gz` под текущий `go.mod`.
6. Провести независимый security review и повторить непроверенные пункты.


## Реализация после первичного отчёта

Добавлены `AutonomousReceiptProcessor` (`internal/webphase6/receipt_processor.go`) и app-композиция Plan/Run services (`internal/app/web_run_identity.go`). При явно заданном `Phase6ProcessorPrincipals` main строит plan-bound target reader/resolver и PostgreSQL processing verifier. Handoff принимает только внутренний `trigger.ProcessingContext`, сверяет tenant/source/mapping/receipt digest/fencing epoch и processor principal, затем вызывает существующие Autonomous Plan и Run services со стабильным tenant-bound idempotency key. Он не получает Runner или Action adapter и не строит facts из trigger payload.

Добавлен positive orchestration test `TestAutonomousReceiptProcessorHandsVerifiedReceiptToPlanAndRun`: валидирует digest-covered Autonomous Plan fixture и проверяет передачи verified receipt, processor identity, Plan digest и tenant-scoped idempotency key между Processor/Plan/Run boundaries. Это тест orchestration с service doubles, не PostgreSQL integration test; B1 остаётся открытым до реального receipt→Plan→Run прогона на PostgreSQL.

Добавлены unit tests для обязательности dependencies, отказа на пустом контексте и tenant-scoped idempotency key в `internal/webphase6/receipt_processor_test.go`. Первые прогоны выявили Windows `TempDir` cleanup из-за незакрытых File Critical Audit journal/process-lock handles. Добавлены закрытие cached File recorder в App shutdown и cleanup runtime fixtures. Итоговый пользовательский прогон `internal/app` прошёл.

Добавлены `PostgresAutonomousEvidenceSource`, повторная сверка receipt/Plan/Source/target/policy/identity/budget/time-window provenance и точный read-only scale preflight. `RolloutRepository.StopState` читает revision-bound durable StopCriteria latch под rollout advisory lock. При явно настроенных `Phase6ProcessorPrincipals` `NewRunRuntimeComposition` собирает эти providers; ошибка/неполная зависимость блокирует запуск, пустая конфигурация оставляет source nil и ingress/worker выключенными. Production Action allowlist не менялась и остаётся пустой, поэтому SecurityGate не может разрешить dispatch к Runner.

Пользователь подтвердил на рабочем дереве, основанном на кодовом HEAD `8665844c`: `go test ./internal/webphase6 ./internal/pgstore/... ./internal/app ./cmd/kubron-server` — все пакеты `ok` (в том запуске `pgstore` был cached). После добавления проверки отклонения устаревшей StopCriteria revision пользователь отдельно выполнил `go test ./internal/pgstore/...`; пакет прошёл (`14.221s`). Также ранее прошёл `go test ./internal/webphase6 ./internal/run ./internal/trigger ./internal/app ./cmd/kubron-server`. Эти локальные package runs не заменяют полный CI, race, отдельную concurrency-матрицу или независимый security review. На момент этой записи остаются незакоммиченные правки отчёта, acceptance tests и пользовательские frontend файлы.

После этого пользователь выполнил `go test ./internal/pgstore/...` на дереве с revision-writer dispatch matrix и combined-scope lock-order test — пакет прошёл (`3.434s`). `go test ./internal/trigger` прошёл, затем `go test ./internal/trigger -fuzz FuzzReceiptDigestProperties -fuzztime=30s` прошёл с 1,920,256 executions. Эти прогоны подтверждают локальные пакеты/цель fuzz на рабочем дереве, не создают integrated candidate SHA и не закрывают CI, внешнюю Action acceptance или независимый security sign-off.

После предыдущей записи receipt processor получил более строгую проверку: committed Plan сверяется с текущим ProcessingContext и verifier facts по Source, Mapping, Trigger, receipt digest/state/fencing и processor identity; replay сохраняет исходный immutable Plan при увеличении fencing epoch receipt. Постоянные authorization/integrity отказы отделены от retryable dependency/fencing ошибок. Worker и processor constructors также отклоняют typed-nil dependencies. Добавлены unit tests для этих ветвей. Добавлен PostgreSQL integration test, который одновременно запускает два экземпляра handoff orchestration с реальными Plan/Run repositories и Trigger receipt/source, Identity и Critical Audit readers, проверяет один durable Plan/Run и fenced completion. Тестовые target/facts/authorization adapters остаются; поэтому production-composition часть B1 всё ещё не полностью закрыта. Нужны прогон этого теста, полный CI на чистом candidate SHA и независимый review.

Пользователь подтвердил на локальной PostgreSQL: `TestNewWebAutonomousServicesComposesPostgresProductionBoundaries` прошёл (`9.330s`), он собирает production Plan/Run services, PostgreSQL processing verifier, identity/credential services, plan-bound target reader, dispatch boundary и evidence composition; Action allowlist остаётся пустым. Также после добавления сравнения Organization fence в dispatch boundary пользователь подтвердил `go test ./internal/pgstore/...` (`3.757s`), включая concurrency matrix для всех перечисленных security writers. Эти проверки подтверждают wiring и fence behavior, но не закрывают полный положительный receipt→Plan→Run путь: встроенный mutating Action требует локальное `operate`, а ADR-0077 остаётся Proposed; тестовые handoff adapters не являются доказательством production Action eligibility. Нужны решение по ADR-0077/подходящему Action, полный CI на чистом candidate SHA и независимый security review.
