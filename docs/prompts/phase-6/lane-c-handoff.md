# Lane C handoff: Kill Switch и rollout (ADR-0073 §4–5)

Статус: реализация Lane C для PR #390. ADR-0073 и ADR-0072 не менялись. Документ фиксирует границу с Lane D и Lane E.

## Что реализовано в Lane C

| Область | Где | Суть |
|---|---|---|
| Домен и порты | `internal/autonomy/killswitch.go`, `rollout.go`, `dispatch_controls.go`, `controls_service.go` | Scope, версионированные записи, порты `KillSwitchStore`, `RolloutStore`, `ControlsReader`; чистая функция решения; сервис мутаций с authz и Critical Audit |
| PostgreSQL | `internal/pgstore/autonomy_controls.go` | Authoritative durable хранилище, advisory-блокировки по scope, CAS, history в той же транзакции, `GuardDispatchTx` |
| Схема | `internal/pgstore/proposals/lane_c_autonomy_controls.proposal.{up,down}.sql` | **Предложение** для Lane E, не в активной последовательности миграций |

Удалено: процессный `autonomy.KillSwitch` (`kill.go`), поле `App.killSwitch`, методы `App.KillSwitch/EnableRollout/DisableRollout`, записи в `deniedMethods`. Ни `App`, ни вид веб-сессии, ни Desktop не владеют control-состоянием.

## Модель консистентности

* Источник истины — только PostgreSQL, общий для всех пользователей, веб-сессий и реплик. Кэша состояния в процессе нет.
* Каждая запись и каждая проверка dispatch сначала берёт `pg_advisory_xact_lock` на канонический ключ scope (domain-separated SHA-256), в том числе для scope без строки. Порядок захвата: deployment → Organization → Cluster → Action → rollout. Писатель берёт один ключ, поэтому взаимных блокировок нет.
* Ожидание блокировки ограничено (`lock_timeout`, по умолчанию 10 с): зависший конкурент приводит к deny, а не к ожиданию.
* `head` и запись `history` пишутся в одной транзакции; ревизия растёт ровно на единицу; повтор по `EventID` идемпотентен. Время фиксирует БД (`clock_timestamp()`).
* Ошибка, таймаут, неподтверждённый commit, неполный снимок, повреждённая строка — `ErrUnavailable` / `ErrControlsUnproven` без текста драйвера. Любой из них — deny.

## Семантика решения (deny-only)

`EvaluateDispatchControls` применяет по порядку:

1. Полнота: ровно одна запись на каждый применимый scope, без лишних и повторяющихся — иначе `ErrControlsUnproven`.
2. Логическое OR: любой активный Kill Switch (global, Organization, Cluster, Action) — `ErrKillSwitchActive`. Rollout на этот шаг не влияет.
3. Свежесть: расхождение с ожидаемыми ревизиями — `ErrKillSwitchStale`, даже если switch уже снова выключен.
4. Rollout только ограничивает (`ErrRolloutDenied`). Нет конфигурации — `observe_only` (запрет). Типа процентного/случайного rollout не существует.

`nil`-результат означает «эти controls не запрещают» и **не** является разрешением: Policy, Grant, Approval, Action allowlist, SecurityGate остаются обязательными. Production Action allowlist не менялся (пуст).

Применимые scope выводятся из доверенного `DispatchFacts` (committed Plan и серверная запись Run/Step). Совпадение только точное: префиксов, wildcard и сопоставления по имени нет; неизвестный или неполный контекст — deny.

## Линеаризация dispatch и race semantics

Единая линейная точка — транзакция dispatch boundary в PostgreSQL. Она вызывает `pgstore.GuardDispatchTx(ctx, tx, facts, expected)` **первым классом блокировок**, затем в той же транзакции выполняет fenced CAS Step marker и commit.

* Активация, получившая блокировку scope раньше dispatch: dispatch видит её и запрещён.
* Dispatch, получивший блокировки раньше: он упорядочен ДО активации; активация ждёт его commit. Запрос, уже ушедший во внешний Kubernetes API, не отзывается.
* Устаревшая ревизия (`expected`) на границе — deny. SecurityGate preflight (`DispatchGuard.Check`) не является линеаризацией: он возвращает `ControlsProof`, не bearer-capability.
* Неизвестный результат проверки или потеря fence — deny; транзакция откатывается вместе с блокировками, Runner не вызывается.

## Интерфейсный контракт для Lane D (НЕ реализован Lane C)

Lane C **не менял** `domainrepo`, `engine`, SecurityGate и Step dispatch. Интеграция остаётся за Lane D:

1. В PostgreSQL-реализации перехода Step в `dispatched` (`MarkDispatchBoundary`) вызвать `pgstore.GuardDispatchTx` в той же транзакции, **до** остальных классов блокировок и до fenced CAS.
2. Собрать `DispatchFacts` из committed Plan и серверной записи Run/Step (DeploymentID из конфигурации сервера; Organization, Cluster, Action ID/Version, владелец Action, Target UID, Profile ID/revision). Не брать значения из trigger payload.
3. Передать `expected` из SecurityGate preflight; записать возвращённый `ControlsProof` в dispatch marker/Critical Audit.
4. Любую ошибку трактовать как deny: rollback, Step не `dispatched`, Runner не вызывается.
5. Выставить собственный `lock_timeout` не больше бюджета dispatch (`GuardDispatchTx` не меняет настройки чужой транзакции).
6. File/Desktop store не получает реализацию control-хранилища: оно не authoritative.

Тест-обвязка `dispatchBoundary` в `autonomy_controls_test.go` показывает ожидаемую форму интеграции на реальной БД (guard → fenced CAS → commit → Runner). Это контрактный тест, не замена тестов Lane D.

## Миграции

| Что | Статус |
|---|---|
| `lane_c_autonomy_controls.proposal.up.sql` / `.down.sql` | Предложение. **Номер не занят**, в `internal/pgstore/migrations` не помещено, в `Migrations()` не попадает |
| Содержимое | `autonomy_kill_switches`, `autonomy_kill_switch_history`, `autonomy_rollouts`, `autonomy_rollout_history`; триггеры: history append-only, запрет DELETE/TRUNCATE, шаг ревизии +1, согласованность history с head |
| Down | Отказывается выполняться, если записана история (решение о retention не принято); откатывает только неиспользованную схему |

Lane E после ревью набора предложений назначает номер и переносит файлы без изменения текста в пару `NNNN_autonomy_controls.{up,down}.sql`.

## Для Lane E/F (не реализовано в Lane C)

* Адаптер `ControlsAccess` и решение D-04 о том, кто вправе менять deployment-wide scope. Сервис отказывает без явного `Access` и без `DeploymentAuditOrganizationID` для global/серверного Action.
* Защищённый серверный API. Web/RPC не открыт: `TestNoRPCOrAppPathToAutonomyControls` и `TestNoLocalAuthorityOrBypassForAutonomyControls` намеренно запрещают ссылки на control-хранилища вне `internal/autonomy` и `internal/pgstore`; Lane E обновляет список осознанно.
* Подключение `Store.AutonomyControls()` и `DispatchGuard` в композиции Web Runtime; Desktop только наблюдает/управляет через этот API и не становится authority.

## Известные ограничения

* **Disable при неизвестном outcome аудита.** Если мутация применена, а `AppendOutcome` не удался, возвращается `audit.ErrOutcomeUnknown`, но состояние уже действует. Для включения это безопасно; для выключения граница dispatch не проверяет статус outcome. Требуется решение рецензента: учитывать ли outcome выключения на границе dispatch.
* Подсчёт и срабатывание `StopCriteria` (failed steps, unknown outcomes) — задача enforcement (Lane B/D/G); здесь они часть версионированной конфигурации.
* Critical Audit привязан к Organization: для deployment-wide scope запись идёт под `DeploymentAuditOrganizationID`.
* Время отмены Kubernetes-запроса, прошедшего boundary, не гарантируется (по ADR-0073).
