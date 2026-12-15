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

Единая линейная точка — транзакция dispatch boundary в PostgreSQL. Она вызывает `pgstore.GuardDispatchTx(ctx, tx, facts, expected, trust)` **первым классом блокировок**, затем в той же транзакции выполняет fenced CAS Step marker и commit.

* Активация, получившая блокировку scope раньше dispatch: dispatch видит её и запрещён.
* Dispatch, получивший блокировки раньше: он упорядочен ДО активации; активация ждёт его commit. Запрос, уже ушедший во внешний Kubernetes API, не отзывается.
* Устаревшая ревизия (`expected`) на границе — deny. SecurityGate preflight (`DispatchGuard.Check`) не является линеаризацией: он возвращает `ControlsProof`, не bearer-capability.
* Неизвестный результат проверки или потеря fence — deny; транзакция откатывается вместе с блокировками, Runner не вызывается.

## Интерфейсный контракт для Lane D (НЕ реализован Lane C)

Lane C **не менял** `domainrepo`, `engine`, SecurityGate и Step dispatch. Интеграция остаётся за Lane D:

1. В PostgreSQL-реализации перехода Step в `dispatched` (`MarkDispatchBoundary`) вызвать `pgstore.GuardDispatchTx` в той же транзакции, **до** остальных классов блокировок и до fenced CAS.
2. Собрать `DispatchFacts` из committed Plan и серверной записи Run/Step (DeploymentID из конфигурации сервера; Organization, Cluster, Action ID/Version, владелец Action, полная Target identity: ClusterID, APIGroup, APIVersion, Kind, APIResource, Namespace, Name, UID; Profile ID/revision). Target.ClusterID обязан совпадать с DispatchFacts.Cluster. Не брать значения из trigger payload.
3. Передать `expected` из SecurityGate preflight; записать возвращённый `ControlsProof` в dispatch marker/Critical Audit.
4. Любую ошибку трактовать как deny: rollback, Step не `dispatched`, Runner не вызывается.
5. Выставить собственный `lock_timeout` не больше бюджета dispatch (`GuardDispatchTx` не меняет настройки чужой транзакции).
6. File/Desktop store не получает реализацию control-хранилища: оно не authoritative.
7. До вызова `GuardDispatchTx` Lane D обязан гарантировать, что в той же PostgreSQL consistency domain доступны `critical_intents` и `critical_outcomes`. Для каждого изменённого неактивного Kill Switch boundary проверяет, что последний переход имеет action `autonomy.killswitch.disable`, ожидаемую предыдущую ревизию и `CriticalSucceeded` с совпадающей новой ревизией. Отсутствующий intent/outcome, `failed`, `unknown`, несовпадающие action/revision или ошибка чтения — deny. Эта проверка выполняется внутри транзакции dispatch boundary; отдельный preflight не заменяет её.

   Organization Critical Audit проверяется строго. Для Organization, Cluster и tenant-owned Action scope ожидается Organization самого scope. Для Global и серверного Action (без Organization) ожидается доверенная `DeploymentAuditOrganizationID` — та же серверная конфигурация, под которой `ControlsService` пишет такие мутации. Lane D передаёт её в `GuardDispatchTx` как `pgstore.DispatchAuditTrust{DeploymentOrganizationID: ...}` из конфигурации deployment; значение нельзя брать из facts, trigger payload, запроса клиента или Organization оператора. Пустое значение не означает «любая Organization»: подтвердить disable Global/серверного Action нельзя, dispatch запрещён. Fallback на Organization оператора отсутствует. У `critical_outcomes` собственной Organization нет: она определяется неизменяемым intent по `event_id`, поэтому outcome чужой Organization недостижим через intent доверенной.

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

## StopCriteria и граница enforcement (Lane D/G)

`StopCriteria` в Lane C — только обязательная часть версионированной конфигурации (`MaxFailedSteps`, `MaxUnknownOutcomes`, `WindowSeconds`). Lane C сохраняет и валидирует положительные значения, но **не считает события и не останавливает rollout**. Нельзя считать наличие порогов доказательством работающего auto-stop.

До включения canary/controlled expansion с эксплуатационными гарантиями Lane D/G должен зафиксировать и покрыть тестами:

1. Источник истины для Step outcomes и временной отметки события (durable PostgreSQL; не память worker).
2. Точную область подсчёта: deployment + Organization + Cluster и привязка к конкретной rollout revision.
3. Семантику `failed` и `unknown`, а также единицу подсчёта (Step или Attempt) и дедупликацию повторных чтений.
4. Границы окна `WindowSeconds`, порядок обработки одновременных событий и момент срабатывания порога.
5. Поведение при недоступности/неполноте источника событий: fail closed, без продолжения dispatch на последнем известном счётчике.
6. Атомарный deny на следующей dispatch boundary: срабатывание блокирует дальнейший dispatch, не отменяет уже отправленный внешний запрос и не выполняет компенсацию.

ADR-0073 §5 требует измеримых stop criteria, но не определяет перечисленные детали подсчёта. Lane C не закрепляет их предположениями; это контракт Lane D/G до production rollout.

## Известные ограничения

* Disable, для которого `AppendOutcome` не подтверждён, оставляет Kill Switch выключенным в durable state, но `GuardDispatchTx` отказывает в dispatch. Доверенный recovery path может вызвать `ControlsService.ReconcileKillSwitchDisable`: метод проверяет текущую запись, точный исходный intent (EventID, действие, scope, digest и ревизию) и идемпотентно дописывает/подтверждает `CriticalSucceeded`; он не повторяет саму мутацию. Без подтверждения dispatch остаётся запрещённым.
* Critical Audit привязан к Organization: для deployment-wide scope запись идёт под `DeploymentAuditOrganizationID`.
* Время отмены Kubernetes-запроса, прошедшего boundary, не гарантируется (по ADR-0073).
