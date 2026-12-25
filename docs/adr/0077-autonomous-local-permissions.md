# ADR-0077: Local permissions для Autonomous Execution

- Статус: Proposed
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
