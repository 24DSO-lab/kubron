# ADR-0077: Local permissions для Autonomous Execution

- Статус: Implemented
- Статус решения: Accepted
- Принятие: 2026-12-26; архитектор подтвердил архитектурное решение. Реализация и PostgreSQL integration coverage merged в PR #437; полный CI PR прошёл. Этот ADR не включает production mutating Actions и не меняет пустой Action allowlist.
- Дата: 2026-12-23, редакция 2026-12-26
- Связано: ADR-0037, ADR-0038, ADR-0045, ADR-0047, ADR-0063, ADR-0071, ADR-0072, ADR-0073, ADR-0080 (Team ownership)

## Контекст

Action Grant даёт ServicePrincipal право на точные Operation/Action/Target. `RequiredLocalPermissions` из Action Catalog — независимое ограничение. До реализации этого ADR выразить его для ServicePrincipal было нечем: `plan.AuthorizeLocalAction` принимал только `user` с сессией, а `pgstore.validatePlanInitiatorAccess` читал `users` и `memberships`.

`ActionClassAllowedInPlan` пропускает из mutating Actions только `kubernetes.deployment.scale@1`, а он требует `operate`. Теперь Autonomous facts resolver принимает этот Action только при наличии подходящего проверенного `LocalPermissionGrant`; пустой production Action allowlist по-прежнему не разрешает Kubernetes side effect.

## Реализованное поведение и оставшиеся gates

`LocalPermissionGrant` реализован как отдельное ограниченное разрешение. Production Facts Resolver находит и проверяет его, добавляет revision в Plan, а PostgreSQL Plan commit, Run creation и Dispatch boundary повторно валидируют привязку. Action Grant сам по себе local permission не заменяет. Production Action allowlist остаётся пустым, поэтому эти интеграционные доказательства не разрешают запуск Kubernetes side effect.

| Точка | Реализация | Доказательство (PostgreSQL, если не указано иное) |
| --- | --- | --- |
| Resolve | `AutonomousWebFactsResolver` | `TestPostgresAutonomousLocalPermissionDispatchEndToEnd`, `TestPostgresAutonomousReceiptRejectsRequiredLocalOperate` |
| Plan commit | `CommitAutonomousPlan` → transaction-bound revision vector validation | `TestPostgresAutonomousLocalPermissionDispatchEndToEnd` |
| Создание Run | `AutonomousRunService` через `phase6handoff.Processor` | `TestPostgresAutonomousLocalPermissionDispatchEndToEnd` |
| SecurityGate | `ValidateForExecution` | `TestAutonomousExecutionRevalidationRefusesLaterChanges` |
| Dispatch boundary | `CommitDispatchBoundary` → revision validation и post-lock time revalidation | `TestPostgresAutonomousLocalPermissionDispatchEndToEnd`, `TestPostgresAutonomousLocalPermissionExpiryWhileDispatchWaitsForRunLock` |

Повтор Plan commit и повтор создания Run возвращают уже записанный результат без новой проверки. Это не разрешение: исполнение проходит SecurityGate и dispatch boundary заново.

## Решение

### 1. Запись `LocalPermissionGrant`

Тип записи в существующем `internal/authorization` реализован через тот же Service, CAS backend, Critical Audit intent/outcome и Organization Revision Fence. Это не поле `Grant`: Action Grant и local permission выдаются, отзываются и проверяются независимо.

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
| После получения всех decision-relevant locks | `clock_timestamp()` и повторная проверка срока Grant, Delegation, LocalPermissionGrant и Credential в `RevalidateTimeBoundAuthorizationTx` |

### 7. Миграция

Только добавление таблицы `local_permission_grants`: FK на `technical_identities`, уникальный индекс активной записи, CHECK согласованности документа, fence-триггеры. Существующие данные не переписываются. Down удаляет таблицу; после отката такие Plans не исполняются (§4).

### 8. Аудит

`local-permission.create` и `local-permission.revoke` идут через `Service.protect`: intent до записи, outcome после. Запись без `succeeded` непригодна.

## Что этот контракт не открывает

Формальное принятие ADR не включает production mutating Actions и не меняет пустой allowlist. Для положительного сценария Receipt → Plan → Run:

1. **Одобрение.** `kubernetes.deployment.scale@1` требует одобрения отдельным человеком. `CreateAutonomousRun` возвращает `ErrApprovalPending`, пока одобрение не добавлено через существующий Plan approval service. Сквозной тест `TestPostgresAutonomousLocalPermissionDispatchEndToEnd` использует этот production approval path и повторяет handoff; отдельная очередь ожидания approval в эту работу не входит.
2. **Выдача Action Grants и Delegations.** Их production administrative path не входит в этот ADR и остаётся отдельной prerequisite-задачей. LocalPermissionGrant не заменяет Action Grant, processing Grant или Delegation; до появления соответствующего production пути их отсутствие продолжает закрывать автономное исполнение.
3. **Allowlist.** Production Action allowlist пуст и открывается только отдельным review (ADR-0073 §5).

## Временная проверка Authorization в dispatch boundary

`CommitDispatchBoundary` сначала проверяет Plan revision vector, затем получает Budget, Run, Step и Attempt locks. После всех decision-relevant locks он читает PostgreSQL `clock_timestamp()` и вызывает `PlanRepository.RevalidateTimeBoundAuthorizationTx`. Одна DB time проверяет expiry Authorization Grant, Delegation, LocalPermissionGrant и Credential; затем на том же timestamp проверяется Time Window. Истечение во время ожидания больше не проходит boundary.

`TestPostgresAutonomousLocalPermissionExpiryWhileDispatchWaitsForRunLock` держит реальный durable Run row lock до времени истечения Grant, проверяет блокировку через `pg_blocking_pids`, затем подтверждает отказ и отсутствие частичного commit.

## Отклонено

- Считать Action Grant local permission или добавить поле permission в `Grant`: два независимых ограничения слились бы в одно.
- Наследовать права инициатора, выдавшего или Organization Admin.
- Scope «все кластеры Organization/Team»: новые кластеры получали бы право без отдельного решения.
- Членство ServicePrincipal в Team с ролью `operator`: роль даёт больше одного permission, без срока и привязки к кластеру.
- Отдельный сервис, ledger или система авторизации.

## Принятие решения

Архитектурное решение принято 2026-12-26. В первой версии зафиксированы следующие ограничения:

1. **Выдающий:** для Organization-owned Cluster — Organization Admin; для Team-owned Cluster — Team Admin именно команды-владельца. Это сохраняет совпадение полномочий выдающего с действующим `auth.Service.CheckCluster(PermOperate, clusterID)` и не превращает Organization Admin в обладателя доступа к данным Team.
2. **Scope:** одна запись покрывает ровно один кластер, один ServicePrincipal и одно permission. Team-wide и Organization-wide wildcard запрещены, чтобы новый кластер или смена владельца не получали право неявно.
3. **Срок:** `ExpiresAt` обязателен и ограничен 90 днями от выдачи. Продление выполняется отзывом и новой выдачей с новым ID/revision/audit evidence; автоматического продления нет.
4. **Изменение полномочий выдающего:** последующая потеря роли или членства не отзывает уже выданную запись. Выдача — отдельное аудируемое решение с собственным сроком; автоматическая зависимость от состояния выдающего создала бы дополнительный revocation-контракт. Явный отзыв остаётся доступен уполномоченному администратору.
5. **Атомарность отзыва:** Organization Revision Fence — линейная точка относительно dispatch. Если revoke commit получает fence первым, dispatch отказывает; если dispatch boundary получил `FOR SHARE` первым, revoke ждёт завершения этого boundary. Уже начатый внешний Kubernetes side effect отменить этим механизмом нельзя.
6. **Состав разрешений:** первая версия разрешает только существующий `auth.PermOperate`. Расширение списка требует отдельного пересмотра scope и тестовой матрицы; новые permission не допускаются автоматически.

## Требуемое тестовое покрытие

Permission отсутствует, истёк, отозван; чужие principal, Organization, cluster, Team и permission; смена владельца кластера; устаревшая revision identity и записи; отсутствует Critical Audit outcome; Action Grant без local permission и local permission без Action Grant; лишний и недостающий элемент vector; конкурентный отзыв во время dispatch в обоих порядках; истечение во время ожидания блокировки; каждая из точек §6 на PostgreSQL; новая таблица в `organizationRevisionFenceWriters`; недопустимый выдающий для каждого типа владельца; интерактивный `operate` не изменился. Тесты действующего fail-closed поведения заменяются положительными только вместе с реализацией.


## Desktop File backend parity decision — 2026-12-26

ADR-0081 extends this LocalPermissionGrant contract to the standalone Desktop File backend. The PostgreSQL implementation and its existing integration evidence remain unchanged. Desktop must provide a File adapter using the same domain service semantics, exact principal/permission/cluster/owner scope, mandatory expiry, CAS revision, Critical Audit intent/outcome, revoke behavior and revision-fence invalidation. The File adapter is single-process under the existing process lock and shared Revision Coordinator; it is not an independent permission model or a PostgreSQL/HA substitute. Until that adapter and its security tests are implemented, Desktop Autonomous Actions requiring LocalPermissionGrant remain fail-closed.
