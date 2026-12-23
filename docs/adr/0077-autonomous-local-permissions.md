# ADR-0077: Local permissions для Autonomous Execution

- Статус: Proposed
- Дата: 2026-12-23
- Связано: ADR-0037, ADR-0047, ADR-0072 (не изменяется)

## Контекст

Action Grant даёт право ServicePrincipal на точные Operation/Action/Target. `RequiredLocalPermissions` — независимое ограничение. Его проверяют `plan.AuthorizeLocalAction` (только `user` с сессией) и `pgstore.validatePlanInitiatorAccess` (таблица `users` и членство в Team). Выдать или проверить local permission для ServicePrincipal в модели нечем. Для Autonomous Plan проверка при commit и dispatch просто пропускалась: запрет держался только на facts resolver.

## Решение

Fail-closed на всех уровнях: resolver, `CommitAutonomousPlan`, создание Run и dispatch boundary отклоняют Autonomous Plan, Action которого требует хоть одно local permission. Без источника требований Catalog проверка возвращает «недоступно». Action Grant это требование не удовлетворяет. Создание Run дополнительно повторяет execution-time проверку всех привязанных фактов (identity, Grant, credential, policy, target).

## Следствие

`ActionClassAllowedInPlan` допускает из mutating Actions только `kubernetes.deployment.scale@1`, а он требует `operate`. Значит, сейчас **ни один Action** не проходит Autonomous facts resolver, и его успешный путь недостижим. Это остаётся так до отдельного решения.

## Минимальный контракт будущего расширения (не реализован)

- Организационно-ограниченная выдача существующего `auth.Permission` (семантика `operate` не меняется) конкретному ServicePrincipal со scope по cluster/Team, revision, сроком, отзывом и Critical Audit.
- Изменения идут через тот же Organization revision fence; revision фиксируется в revision vector Plan.
- Проверка при resolve, commit, создании Run и dispatch. Никакого вывода из Grants, активности identity, пользователя или сессии.

## Отклонено

Считать Action Grant local permission; наследовать права initiating user или администратора; заводить параллельную authorization-схему в рамках этой задачи.
