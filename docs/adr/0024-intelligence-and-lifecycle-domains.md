# ADR-0024: Kubron Intelligence и Lifecycle domains

- Статус: Implemented
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0024, 0025, 0027, 0031…0034

## Intelligence

Intelligence помогает понять состояние Kubernetes и расследовать инциденты. Он использует существующие cluster connections, tenant scope, platform Reader, RBAC, credentials, audit, event delivery и Store.

- Диагностический сбор ограничен типизированным allowlist ресурсов, bounded query budgets, timeout и лимитами объёма. Нельзя читать весь кластер или Secret ради удобства диагностики.
- Dependency graph строится по проверяемым Kubernetes owner/reference relationships и точным resource identities. Неполные или неоднозначные связи отражаются как warnings/truncated evidence, а не достраиваются догадками.
- Метрики — необязательный источник evidence. Отсутствие Prometheus/метрик не означает нулевое значение или успешную проверку.
- Incident reports хранят snapshot evidence, версии rules и происхождение наблюдений. Correlation строится по живым данным и сохраняемым evidence, не требует постоянного глобального наблюдателя.
- Hypotheses и recommendations детерминированы и объяснимы. Пользователь подтверждает результат расследования; обратная связь может улучшать локальное ранжирование правил, но не отправляется автоматически наружу.
- AI может суммировать и предлагать гипотезы, но не является источником истины, не выдаёт полномочия и не исполняет команды/Actions напрямую.

## Lifecycle

Lifecycle оценивает готовность и конфигурационные изменения:
- Upgrade Readiness и deprecated/removed API checks — отчётные функции, а не автоматическое обновление control plane.
- Drift сравнивает нормализованное наблюдаемое состояние с явно созданной версией baseline. Baseline immutable/versioned, содержит source, author, timestamp и normalization version.
- По умолчанию сравнение read-only. Kubron не исправляет drift и не применяет baseline к пользовательскому кластеру без отдельного typed Action и его полного authorization/approval/execution contract.
- Секреты и чувствительные поля исключаются или редактируются перед сохранением evidence.

## Общие ограничения

Все Intelligence/Lifecycle operations используют общий platform access path и одинаковую семантику в Desktop и Web. Persistence adapters различаются (File/PostgreSQL), но tenant isolation, read scope, audit и data minimization одинаковы. Ни диагностика, ни correlation, ни AI suggestion не могут быть неявным триггером mutating execution.
