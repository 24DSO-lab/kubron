# ADR-0077: Local permissions для Autonomous Execution

- Статус: In Progress
- Дата: 2026-12-23, редакция 2026-12-25
- Связано: ADR-0037, ADR-0038, ADR-0045, ADR-0047, ADR-0063, ADR-0071, ADR-0072, ADR-0073, ADR-0079 (Team ownership)

## Контекст

Action Grant даёт ServicePrincipal право на точные Operation/Action/Target. `RequiredLocalPermissions` из Action Catalog — независимое ограничение. Выразить его для ServicePrincipal нечем: `plan.AuthorizeLocalAction` принимает только `user` с сессией, а `pgstore.validatePlanInitiatorAccess` читает `users` и `memberships`.

`ActionClassAllowedInPlan` пропускает из mutating Actions только `kubernetes.deployment.scale@1`, а он требует `operate`. Поэтому сейчас ни один mutating Action не проходит Autonomous facts resolver.

## Действующее поведение (fail-closed)

До принятия этого ADR все точки отклоняют Autonomous Plan, Action которого требует хоть одно local permission. Без источника требований Catalog ответ — «недоступно». Action Grant требование не удовлетворяет.

| Точка | Реализация | Доказательство (PostgreSQL, если не указано иное) |
| --- | --- | --- |
| Resolve | `AutonomousWebFactsResolver` | `TestPostgresAutonomousReceiptRejectsRequiredLocalOperate` |
| Plan commit | `validateAutonomousLocalPermissions` | `TestAutonomousPlanCommitDeniesLocalPermissionDespiteActionGrant`, `TestAutonomousPlanCommitFailsClosedWithoutLocalPermissionSource` |
| Создание Run | `CreateRun` → `ValidateForExecutionTx` | `TestAutonomousRunCreationDeniesLocalPermissionDespiteActionGrant` |
| SecurityGate | `ValidateForExecution` | `TestAutonomousExecutionRevalidationRefusesLaterChanges` |
| Dispatch boundary | `CommitDispatchBoundary` → `ValidateForExecutionTx` | `TestDispatchBoundaryDeniesAutonomousLocalPermissionDespiteActionGrant` |

Повтор Plan commit и повтор создания Run возвращают уже записанный результат без новой проверки. Это не разрешение: исполнение проходит SecurityGate и dispatch boundary заново.

## Решение (предлагается)

### 1. Запись `LocalPermissionGrant`

Новый тип записи в существующем `internal/authorization`: тот же Service, CAS backend, Critical Audit intent/outcome и Organization Revision Fence. Это не поле `Grant`: Action Grant и local permission выдаются, отзываются и проверяются независимо.

| Поле | Правило |
| --- | --- |
| `ID`, `Revision` | CAS; revision растёт на 1 |
| `Principal` | только `ServicePrincipal` уровня Organization (`TeamID` пуст) |
| `PrincipalRevision` | revision identity на момент выдачи |
| `Permission` | один существующий `auth.Permission`; в первой версии только `operate` |
| `ClusterID` | ровно один кластер; wildcard по Organization или Team нет |
| `TeamID` | Team-владелец кластера на момент выдачи; пуст для Organization-owned |
| `State` | `active` → `revoked` (терминально) |
| `ExpiresAt` | обязателен, в будущем, не дальше 90 дней |
| `CreatedBy`, `LastMutationID`, `LastAuditEventID` | как у `Grant` |

Операции только `create` и `revoke`: изменение — это отзыв и новая запись. Активная запись на тройку (principal, permission, cluster) одна; истёкшую перед повторной выдачей отзывают. Хранилище — только PostgreSQL: Autonomous исполняется в Web Runtime (ADR-0072 §8), Desktop/File backend не меняется.

### 2. Кто выдаёт

Только активный пользователь, который сам обладает этим permission на этом кластере как его администратор:

- Organization-owned Cluster — Organization Admin;
- Team-owned Cluster — Team Admin команды-владельца. Organization Admin без членства не выдаёт: интерактивно у него нет `operate` на таком кластере (`auth.Service.accessLocked`), а ADR-0071 так же не даёт ему выдавать Team delegation.

Отозвать может тот, кто вправе выдать, а также Organization Admin: отзыв только сужает доступ. Потеря выдавшим своей роли запись не отзывает (как у `Grant`).

Permission никогда не выводится из Action Grant, Delegation, инициатора, роли Organization Admin, credentials, Kubernetes RBAC или самого существования ServicePrincipal.

### 3. Условия проверки

Для каждого required permission каждого Action нужна одна запись для **execution principal** (`IdentityBinding` Plan), а не processor principal. Все условия обязательны:

1. principal активен, той же Organization, и его revision равна `PrincipalRevision`;
2. запись `active`, `ExpiresAt` больше времени базы;
3. текущий владелец кластера совпадает с `TeamID` записи и лежит в той же Organization;
4. permission известен, cluster-scoped и входит в разрешённый список версии;
5. Critical Audit outcome `LastAuditEventID` — `succeeded`.

Любое невыполненное условие — отказ, ошибка чтения — «недоступно».

Семантика `operate` для интерактивного пользователя не меняется: `AuthorizeLocalAction` и `validatePlanInitiatorAccess` остаются как есть, пользователь и `TeamPrincipal` субъектом записи быть не могут.

### 4. Привязка к Plan

Каждая использованная запись входит в `RevisionVector`: `{Domain: "local-permission", Ref: ID, Value: Revision}`. Набор таких элементов должен в точности покрывать требуемые пары (permission, cluster): недостающий или лишний элемент — отказ.

Старые бинарные файлы безопасны при rolling upgrade: неизвестный домен vector они отклоняют, а Action с local permission отклоняют и без него. Digest существующих Plans не меняется; старый Plan без такого элемента не получает разрешение задним числом.

### 5. Отзыв, срок и изменение scope

Любая запись в таблицу продвигает Organization Revision Fence (row- и TRUNCATE-триггеры), поэтому выдача и отзыв делают устаревшими все Plans этой Organization — так же, как изменение Grant. Смена владельца кластера, удаление Team и изменение identity уже продвигают тот же fence.

Линейная точка — dispatch boundary, который держит fence `FOR SHARE`. Отзыв, зафиксированный раньше, даёт отказ; отзыв, начатый позже, ждёт commit boundary и уже отправленный side effect не останавливает (та же семантика, что у Kill Switch в ADR-0073 §4).

Истечение срока ничего не пишет и fence не двигает. Поэтому boundary обязан повторно проверить `ExpiresAt` по тому же `clock_timestamp()`, что и Time Window, то есть после всех ожиданий блокировок.

Run и Step новых состояний не получают: отклонённый dispatch остаётся отказом, как при отзыве Grant.

### 6. Изменения в точках enforcement

| Точка | Изменение |
| --- | --- |
| Resolve | вместо безусловного отказа — проверка §3; найденные записи добавляются в vector между двумя чтениями fence |
| Plan commit | проверка §3 и §4 в транзакции commit вместо `validateAutonomousLocalPermissions` |
| Создание Run, SecurityGate, dispatch boundary | та же проверка внутри общих `ValidateForExecution` / `ValidateForExecutionTx` |
| Конец dispatch boundary | новая проверка срока (§5) |

### 7. Миграция

Только добавление таблицы `local_permission_grants`: FK на `technical_identities`, уникальный индекс активной записи, CHECK согласованности документа, fence-триггеры. Существующие данные не переписываются. Down удаляет таблицу; после отката такие Plans не исполняются (§4).

### 8. Аудит

`local-permission.create` и `local-permission.revoke` идут через `Service.protect`: intent до записи, outcome после. Запись без `succeeded` непригодна.

## Что этот контракт не открывает

Принятие ADR не включает production mutating Actions и не меняет пустой allowlist. Для положительного сценария Receipt → Plan → Run его недостаточно:

1. **Одобрение.** `kubernetes.deployment.scale@1` требует одобрения отдельным человеком, а `phase6handoff.Processor` создаёт Run сразу после commit Plan. Без одобрения `CreateAutonomousRun` возвращает `ErrPlanMismatch`, и receipt отклоняется окончательно (`TestAutonomousHandoffCreatesNoRunWithoutApproval`). ADR-0072 §6.5 ожидает, что Run будет ждать approval. Сквозной тест `TestPostgresAutonomousReceiptProcessorCreatesAndReplaysDurablePlanRunHandoff` проходит, потому что фикстура заранее коммитит и одобряет Plan. Нужно отдельное решение, где ждать одобрения.
2. **Выдача Grants.** `authorization.NewService` и реализации `AdminAuthorizer` есть только в тестах: в production нечем выдать Action Grant, processing Grant и Delegation. Реализация этого ADR должна включать административный путь и для них либо опираться на отдельную задачу.
3. **Allowlist.** Production Action allowlist пуст и открывается только отдельным review (ADR-0073 §5).

## Найдено при анализе: срок Grant в dispatch boundary

Сроки Grant и Delegation проверяются при валидации revision vector, в начале транзакции boundary. После ожидания блокировок Budget, Run, Step и Attempt они не перепроверяются: в `internal/pgstore/run_dispatch_boundary.go` валидация Plan выполняется до `lockAndVerifyTx`, а финальное чтение `clock_timestamp()` и Time Window check идут после этих блокировок. Следовательно, истечение Grant во время ожидания может остаться незамеченным на этом boundary. Это статический вывод из текущего порядка вызовов; отдельный воспроизводимый regression test в репозитории не найден. При пустом production allowlist положительный путь остаётся закрыт. Общую проверку сроков Grant/Delegation следует ужесточить отдельно; §5 требует такой же финальной временной проверки для local permission.

## Отклонено

- Считать Action Grant local permission или добавить поле permission в `Grant`: два независимых ограничения слились бы в одно.
- Наследовать права инициатора, выдавшего или Organization Admin.
- Scope «все кластеры Organization/Team»: новые кластеры получали бы право без отдельного решения.
- Членство ServicePrincipal в Team с ролью `operator`: роль даёт больше одного permission, без срока и привязки к кластеру.
- Отдельный сервис, ledger или система авторизации.

## Рекомендуемые решения для принятия ADR

Это итоговые рекомендации контракта; статус документа остаётся **Proposed**, и этот документ не меняет поведение продукта до отдельного принятия ADR.

1. **Выдающий:** для Organization-owned Cluster — Organization Admin; для Team-owned Cluster — Team Admin именно команды-владельца. Это сохраняет совпадение полномочий выдающего с действующим `auth.Service.CheckCluster(PermOperate, clusterID)` и не превращает Organization Admin в обладателя доступа к данным Team.
2. **Scope:** одна запись покрывает ровно один кластер, один ServicePrincipal и одно permission. Team-wide и Organization-wide wildcard запрещены, чтобы новый кластер или смена владельца не получали право неявно.
3. **Срок:** `ExpiresAt` обязателен и ограничен 90 днями от выдачи. Продление выполняется отзывом и новой выдачей с новым ID/revision/audit evidence; автоматического продления нет.
4. **Изменение полномочий выдающего:** последующая потеря роли или членства не отзывает уже выданную запись. Выдача — отдельное аудируемое решение с собственным сроком; автоматическая зависимость от состояния выдающего создала бы дополнительный revocation-контракт. Явный отзыв остаётся доступен уполномоченному администратору.
5. **Атомарность отзыва:** Organization Revision Fence — линейная точка относительно dispatch. Если revoke commit получает fence первым, dispatch отказывает; если dispatch boundary получил `FOR SHARE` первым, revoke ждёт завершения этого boundary. Уже начатый внешний Kubernetes side effect отменить этим механизмом нельзя.
6. **Состав разрешений:** первая версия разрешает только существующий `auth.PermOperate`. Расширение списка требует отдельного пересмотра scope и тестовой матрицы; новые permission не допускаются автоматически.

## Тесты, обязательные при реализации

Permission отсутствует, истёк, отозван; чужие principal, Organization, cluster, Team и permission; смена владельца кластера; устаревшая revision identity и записи; отсутствует Critical Audit outcome; Action Grant без local permission и local permission без Action Grant; лишний и недостающий элемент vector; конкурентный отзыв во время dispatch в обоих порядках; истечение во время ожидания блокировки; каждая из точек §6 на PostgreSQL; новая таблица в `organizationRevisionFenceWriters`; недопустимый выдающий для каждого типа владельца; интерактивный `operate` не изменился. Тесты действующего fail-closed поведения заменяются положительными только вместе с реализацией.
