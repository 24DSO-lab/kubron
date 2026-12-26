# ADR-0065: Начальный встроенный каталог диагностических Actions для Phase 3

- Статус: Implemented (2026-12-26)  
**Дата:** 2026-12-04

## Контекст

Phase 3 Plan не может принимать Action definitions от клиента. Operation/Action, ограничения Target, RBAC permissions, capabilities, risk, approvals и execution class должны поступать из неизменяемого доверенного каталога, поставляемого вместе с приложением (ADR-0043, ADR-0052).

До этого изменения в `internal/actioncatalog` были реализованы типы, валидация, canonical digest и Registry, но production bootstrap встроенных определений отсутствовал. Поэтому Desktop не имел ни одного поддерживаемого Action, который можно было бы нормализовать для нового Plan.

## Решение

Начальный production catalog содержит только один ограниченный диагностический контракт:

- Operation `incident.investigate@1`;
- Action `incident.open@1`;
- входы: kind, namespace, name и disableLogs;
- разрешённые виды: Pod, Deployment, ReplicaSet;
- точный object target с обязательным UID;
- локальное требование Kubron RBAC: `read`;
- `disableLogs` по умолчанию true;
- Execution class: `planning-only`;
- низкий риск и ограниченный бюджет одного target.

Это соответствует существующему `App.IncidentOpen` и `IncidentOpenRequest`; каталог не объявляет новые Kubernetes API операции.

## Границы безопасности

1. Каталог описывает допустимый диагностический контракт, но не предоставляет Execution Adapter.
2. `Catalog.ExecutionAdapter` остаётся fail-closed; Phase 3 Plan не вызывает `IncidentOpen` автоматически.
3. Никакие Kubernetes write actions, shell/exec, чтение Secret, произвольные ресурсы или технические capabilities не включены.
4. Локальное `read` — только RBAC requirement для local user. Оно не заменяет Grants/Delegations и не разрешает technical principals.
5. Неподдерживаемые Action/Operation references отклоняются каталогом.
6. Добавление нового Action требует определения его реального backend contract, точных Target constraints, permissions/capabilities, risk, audit, budget и тестов. Нельзя расширять список по аналогии без проверки фактической реализации.

## Последствия

- Desktop имеет первый production source для нормализации диагностического Plan payload.
- Каталог version digest включает все определения и их ограничения.
- До реализации и подключения полного `TrustedPlanFactsResolver` создание Plan остаётся недоступным; этот ADR сам по себе не объявляет Phase 3 завершённой.
- Новые actions добавляются только отдельными reviewed changes.


## Статус реализации (2026-12-26)

Production bootstrap встроенного каталога реализован через `actioncatalog.NewBuiltinCatalog()`; определения валидируются, канонизируются и покрыты `builtin_test.go`. Диагностический `incident.open@1` остаётся planning-only и не получает execution adapter. Позднее каталог дополнен кандидатом `kubernetes.deployment.scale@1` для Phase 5, но его отсутствие production adapter и пустой production allowlist сохранены; это не меняет первоначальную Phase 3 границу данного ADR. Встроенный каталог используется production composition; интегрированные Go/PostgreSQL/frontend проверки Phase 5 PR #385 прошли.
