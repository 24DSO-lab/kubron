# 04 — Контракт локальных разрешений для Autonomous (ADR-0077)

Устранить архитектурную блокировку легального положительного Autonomous execution path. Это задача по security-контракту, а не разрешение включить production Actions.

Текущее ограничение: рассматриваемый mutating Action требует `RequiredLocalPermissions: operate`; Autonomous ServicePrincipal не может удовлетворить этому требованию в текущей модели. Action Grant не является заменой. Production Action allowlist остаётся пустым.

1. Проверить каждую точку enforcement: resolver, Plan commit, Run creation и dispatch boundary.
2. Подготовить окончательное предложение ADR-0077, определяющее выдачу существующего `auth.Permission` конкретному ServicePrincipal на уровне Organization с ограничением по cluster/Team scope.
3. Описать revision, expiry, revocation, Critical Audit, Organization revision fence и включение разрешения в Plan revision vector.
4. Сохранить семантику `operate` для интерактивного пользователя. Никогда не выводить это разрешение из Action Grant, инициатора, Organization Admin, credentials или самого факта существования ServicePrincipal.
5. Реализовывать контракт с использованием существующей authorization model и revision-fenced persistence только после его принятия.
6. Повторно проверять разрешение при resolve, commit, Run creation и непосредственно перед dispatch.
7. Отзыв, истечение срока или изменение scope должны инвалидировать устаревшие plans/runs.
8. Не включать production mutating Actions в рамках этой задачи.

Тесты: разрешение отсутствует/истекло/отозвано; неверные principal/cluster/Team/permission; устаревшая revision; конкурентный revoke во время dispatch; Action Grant без local permission и наоборот; все точки enforcement.

Не принимай ADR-0077 самостоятельно. Не реализуй ослабление security на основании Proposed ADR. Результат — предложение ADR и доказательства; реализация возможна только после принятия контракта.
