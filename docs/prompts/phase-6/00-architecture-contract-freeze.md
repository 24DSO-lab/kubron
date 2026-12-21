# Phase 6 — Prompt 1: Architecture & Contract Freeze

## Цель

Подготовить Phase 6 к параллельной реализации. Провести аудит актуального `refactor`, сверить архитектуру с ADR-0072, ADR-0073, ADR-0052 и связанными ADR.

Это подготовительный этап. Production-функциональность пока не реализовывать.

## Обязательные действия

1. Изучить существующие реализации:
   - `internal/plan`
   - `internal/run`
   - `internal/actioncatalog`
   - `internal/autonomy`
   - `internal/identity`
   - `internal/authorization`
   - `internal/pgstore`
   - `internal/store`
   - `internal/revisioncoord`
   - `internal/audit`
   - Web Runtime и Desktop lifecycle.
2. Определить переиспользуемые компоненты для Trusted Source Registry, Trigger Inbox/deduplication, Budget Ledger, Time Window, Kill Switch, Rollout, Autonomous Plan creation и SecurityGate.
3. Подготовить типизированные shared contracts: команды, результаты, idempotency, tenant ownership, revisions/fencing, storage atomicity, ошибки и recovery.
4. Зафиксировать consistency boundaries для File и PostgreSQL. Не создавать независимые revision coordinators, pools или параллельные storage frameworks.
5. Определить точное владение файлами для Lane A-G. У каждого общего файла должен быть один назначенный владелец/интегратор.
6. Подготовить таблицу зависимостей lanes и порядок интеграции.
7. Сверить контракты с ADR-0042, 0044, 0045, 0046, 0047, 0056, 0057, 0062, 0068 и 0071.

## Ограничения

- Не менять production code и не создавать миграции.
- Не вводить новые глобальные permissions.
- Не менять Phase 5 semantics.
- Не создавать новый Run Engine.
- Не расширять production Action allowlist.

## Результат

Implementation contract для Lane A-G: package/file ownership, публичные интерфейсы, storage contracts, transaction boundaries, error handling, recovery и test requirements.

Если найден реальный конфликт с ADR, описать точное противоречие и предложить минимальное решение. Не блокировать работу предположениями.

Работать в отдельной ветке `phase6/contract-freeze`, создать PR в `refactor`, самостоятельно не выполнять merge. Передать shared contracts архитектору для утверждения.

Каждый commit message обязательно заканчивать:

`Signed-off-by: Vadim <vmilyash@mts.ru>`
