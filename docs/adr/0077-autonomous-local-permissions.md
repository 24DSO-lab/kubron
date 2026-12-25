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
