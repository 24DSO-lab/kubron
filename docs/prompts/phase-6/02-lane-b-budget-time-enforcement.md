# Phase 6 — Prompt 3: Lane B — Durable Budget & Time Enforcement

## Цель

Реализовать durable enforcement бюджетов и временных окон Autonomous execution. Основа: ADR-0073.

## Часть 1. Budget Ledger

Поддержать измерения:
- Runs per window;
- Action dispatches/attempts per window;
- concurrent Runs;
- unique targets/objects;
- maximum blast radius;
- minimum interval/frequency.

Каждый budget имеет owner scope, metric, limit, window/period, timezone для календарных окон, revision и provenance.

Организационные и кластерные ограничения объединяются наиболее строгим образом. Нижний scope не может расширять родительский бюджет.

## Часть 2. Atomic Reservation

Реализовать durable reservation, привязанный к Organization/OwnerScope, Plan ID+digest, Run ID, Step ID, Attempt ID и точной Action ID/version.

Обеспечить:
- защиту от повторного списания при replay;
- атомарную обработку concurrent limits;
- durable settlement;
- сохранение reservation при Unknown;
- reconciliation после неоднозначного результата.

Timeout, ошибка или неоднозначный результат Budget Storage означают отказ до dispatch. Не возвращать бюджет автоматически при неизвестном результате внешнего действия.

## Часть 3. Time Windows

Реализовать:
- IANA timezone;
- хранение timestamps как UTC;
- локальные разрешённые интервалы и дни;
- детерминированную обработку DST gap/fold;
- проверку при Trigger processing;
- проверку при Plan Commit/Run creation;
- обязательную проверку непосредственно перед каждым side effect.

Если timezone, timezone database, часы или вычисление окна недоступны/неоднозначны — dispatch запрещён.

## Тесты

Параллельное резервирование, превышение каждого лимита, конкурентные Web workers, restart/recovery, duplicate command, replay, Unknown outcome, ambiguous storage commit, settlement, родительские/дочерние budgets, timezone validation, DST gap/fold и изменение окна между Plan creation и dispatch.

Проверить race conditions и отсутствие double spending.

## Ограничения и результат

Не использовать in-memory counters как источник истины; не возвращать budget при Unknown; не обходить родительские лимиты; не создавать отдельный Run Engine; не менять Action allowlist и Phase 5.

Менять только файлы Lane B из Prompt 1. Не редактировать shared contracts без согласования с интегратором.

Результат — Budget Ledger и deterministic Time Window enforcement с File и PostgreSQL contract tests согласно их concurrency guarantees. Создать PR в `refactor`.

Каждый commit message обязательно заканчивать:

`Signed-off-by: Vadim <vmilyash@mts.ru>`
