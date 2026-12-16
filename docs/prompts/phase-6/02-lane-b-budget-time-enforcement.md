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

## D0 implementation handoff (2026-12-16)

The cross-lane correction is implemented on `phase6/lane-d0-cross-lane-corrections`:

- PostgreSQL `ReservationKey` v2 binds budget owner and Run owner separately, plus tenant, Plan ID+digest, Run/Step/Attempt IDs, Budget ID+revision+dimension, Action ID+version and full target identity digest. The PostgreSQL loader verifies every stored key column and the rule snapshot against the supplied key.
- Action-attempt reservation now requires a pre-existing durable Attempt joined to its `durable_attempt_reservations` row in `recorded` state. The same Run/Step/Attempt, Run owner and Plan digest must match. The check is non-locking to preserve Budget → Run → Step → Attempt lock order.
- Caller-owned `ReserveInTransaction`, `SettleInTransaction` and `ConsumeAttemptInTransaction` remain savepoint-atomic and never open/commit a nested transaction. `SettlementReceipt.Replayed` is true only when every requested reservation was already in the requested state.
- `SettlementUnknown` consumes Action-attempt budget after the committed dispatch boundary. Concurrent Run capacity remains HeldUnknown until terminal settlement. Reconciliation never refunds the consumed Action attempt.
- `ReserveInTransactionAtDatabaseTime` ignores caller wall-clock time, resolves windows from PostgreSQL `clock_timestamp()`, and rechecks after budget locks; crossing a fixed/calendar window boundary rolls back the savepoint. `ReadDatabaseTimeTx` is the final clock source after all Run/Step/Attempt locks.
- File ledger key canonicalization remains backward-compatible; PostgreSQL v2 must not be copied into legacy File ledger records.

Lane D must create/record the durable Attempt before reserving Action-attempt budget, use the DB-clock API, and keep budget rows ahead of Run/Step/Attempt row locks in the same transaction.
