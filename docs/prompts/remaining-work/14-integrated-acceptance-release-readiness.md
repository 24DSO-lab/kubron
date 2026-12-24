# 14 — Комплексная приёмка, обновление и готовность к выпуску

Выполнять после завершения применимых заданий по реализации.

## Область проверки

Desktop Scheduler; запись конфигурации из Desktop; Team ownership/visibility; принятый контракт Autonomous permissions и Trigger activation; Parent/Child Runs; per-cluster identity; waves/concurrency/blast radius; cancellation/recovery/aggregate outcomes; Goal planner/verification, если ADR-0051 принят.

## Требования

1. Проверить сквозные пользовательские сценарии, а не только изолированные unit tests.
2. Проверить File и PostgreSQL backends там, где они поддерживаются.
3. Проверить PostgreSQL 16 с независимыми соединениями и конкурирующими процессами.
4. Доказать возможность in-place upgrade с предыдущей production schema с сохранением данных. Чистая установка не является доказательством совместимости обновления.
5. Проверить порядок миграций, upgrade behavior и восстановление после прерванного обновления; задокументировать downgrade policy.
6. Проверить Desktop release packaging для Windows/macOS/Linux. OS Vault уже принят; возвращаться к нему только при наличии воспроизводимого дефекта.
7. Проверить Desktop без Web Server, владение процессом и восстановление после рестарта.
8. Проверить Web HA с несколькими репликами.
9. Проверить авторизацию Organization/Team и tenant isolation.
10. Смоделировать DB outage, падение процесса, потерю lease, устаревшую revision, неоднозначный commit, потерю сети и Unknown side effects.
11. Доказать, что Unknown никогда не приводит к слепому повторному dispatch.
12. Запустить полный CI, CodeQL, race, lint, frontend tests, E2E, migration tests и release builds.
13. Не ослаблять security jobs и проверки ради получения зелёного CI.
14. Указать точный протестированный SHA, ссылки на CI runs, платформы, сценарии и ограничения.
15. Явно отделить проверенные результаты от непроверенных.

## Критерии security-приёмки

Production Action allowlist остаётся пустым, пока каждый Action не пройдёт собственный security gate; никакого обхода `operate`; ServicePrincipal никогда не наследует права инициатора; у Parent нет Execution Identity; cross-Team delegation проверяется независимо; Goal не имеет привилегированного пути; отсутствующие/устаревшие/Unknown evidence приводят к отказу или reconciliation.

Результат: приёмочный отчёт, основанный на доказательствах, и точный список оставшихся дефектов. Не заявлять готовность к выпуску для непроверенных платформ и сценариев.
