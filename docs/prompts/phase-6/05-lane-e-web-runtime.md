# Phase 6 — Prompt 6: Lane E — Web Runtime Integration

## Цель

Подключить Phase 6 к серверному Web Runtime и обеспечить безопасную работу в условиях нескольких экземпляров сервера и рестартов. Основа: ADR-0072, ADR-0073, ADR-0046, ADR-0047.

## Реализовать

1. Server-side Trigger processing lifecycle.
2. Durable inbox consumption.
3. Безопасное получение и обработку Trigger receipts.
4. Вызов Autonomous Plan/Run application service из Lane D.
5. Worker supervision.
6. Web HA coordination через существующие durable repositories, leases и fencing.
7. Recovery после падения worker, рестарта сервера, потери соединения с PostgreSQL, неоднозначного результата транзакции и потери ответа после принятого Trigger.
8. Наблюдаемость: безопасные audit references, trigger/run correlation, метрики, причины отказа; отсутствие секретов и сырых payloads в логах.

## Требования

- Web Runtime является владельцем Autonomous Runs.
- HTTP request lifecycle не управляет временем жизни Run.
- Один Trigger не порождает несколько Runs при обработке несколькими workers.
- Worker не доверяет ранее сохранённому положительному security decision: перед side effect выполняется актуальная проверка SecurityGate.
- После рестарта используется существующая lease/fencing/reconciliation модель.
- Unknown не превращается в успех или обычный failure.
- Не создавать отдельную очередь или execution framework, если существующая инфраструктура обеспечивает требуемый контракт.

## Desktop boundary

Web Runtime не зависит от открытого Desktop, локального kubeconfig или Desktop process. Server-owned Run продолжает работу при закрытом Desktop и потере UI-соединения.

## Тесты

Несколько Web workers, конкурентная доставка, restart, lost response, ambiguous commit, lease takeover, stale fencing, duplicate processing, revoked Source, Kill Switch during execution, Budget settlement после recovery и отсутствие прямого dispatch.

## Ограничения и результат

Не реализовывать Desktop-local Autonomous execution. Не вводить daemon. Не менять Phase 5.

Результат — production Web Runtime integration с HA/recovery tests и PR в `refactor`.

Каждый commit message обязательно заканчивать:

`Signed-off-by: Vadim <vmilyash@mts.ru>`
