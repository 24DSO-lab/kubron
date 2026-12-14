# Phase 6 — Prompt 7: Lane F — Desktop Configuration & Observation

## Цель

Обеспечить Desktop/Web совместимость в части управления конфигурацией Phase 6 и наблюдения за server-owned Autonomous Runs.

Desktop не является Autonomous execution runtime первой версии.

Основа: ADR-0072, ADR-0073 и существующие Desktop authorization/lifecycle contracts.

## Реализовать

1. Desktop UI/API для поддерживаемого управления и отображения:
   - Autonomous Policy/Profile;
   - Trigger Source configurations;
   - Budget settings;
   - Time Window settings;
   - Kill Switch state;
   - Rollout state.

2. Все операции управления идут через защищённые серверные API и существующую authorization model.

3. Наблюдение за server-owned Runs:
   - список и подробности Runs/Steps;
   - Trigger provenance;
   - Action/Target;
   - Policy decision;
   - Budget status;
   - Time Window result;
   - Kill Switch state;
   - безопасные причины отказа;
   - Unknown/reconciliation state.

4. UI корректно отражает Observe-only, Canary, Controlled Expansion, blocked/denied, unknown, completed/failed.

5. Tenant isolation и обычная авторизация на всех read/write операциях.

## Запрещено

- Desktop-local Autonomous triggers или worker.
- Desktop daemon.
- Выполнение server-owned Autonomous Runs через локальный Kubernetes connection.
- Использование активной интерактивной Desktop identity как Execution Identity Autonomous Run.
- Локальное хранение секретов Trigger Source или credentials в UI state.
- Обход Web Runtime и SecurityGate.

Desktop может закрываться без остановки server-owned Runs.

## Тесты

Authorization на изменение конфигурации, tenant isolation, чтение чужих Runs, наблюдение после закрытия/повторного открытия UI, server restart/reconnect, корректное отображение Unknown, отсутствие Desktop-local execution и daemon/lifecycle regressions, совместимость с существующим Desktop Plan/Run lifecycle.

## Владение и результат

Менять только файлы Lane F из Prompt 1. Не менять Web Runtime, Engine и persistence contracts.

Результат — Desktop configuration/observation parity с Web без локального Autonomous execution, полные тесты и PR в `refactor`.

Каждый commit message обязательно заканчивать:

`Signed-off-by: Vadim <vmilyash@mts.ru>`
