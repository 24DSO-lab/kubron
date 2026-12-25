# 12 — Goal Planner и декомпозиция на типизированные Actions

Начинать только после формального принятия ADR-0051 и отдельного решения о запуске реализации.

## Scope

Реализовать только Goal domain, Goal Plan Proposal и интеграцию с существующим Plan service:

1. Реализовать Goal domain поверх существующих Operation и Action Catalog.
2. Декомпозировать Goal только на зарегистрированные, версионируемые Operation/Action ID и типизированные inputs.
3. Проверять точную версию Catalog/Operation/Action, canonical input и строгую typed schema validation.
4. Проверять достижимость цели доступными Actions, target resolution, ownership, dependencies, conflicts и preconditions до создания Plan.
5. Создавать обычный Draft/committed Plan исключительно через существующий Plan service; сохранять все существующие Plan Commit, authorization, policy, Approval и security gates.
6. Сохранять provenance: исходный Goal, версию planner, evidence references, выбранные Actions и объяснение выбора.
7. Применять validated Capacity Profile и fail-closed правила ADR-0051. Не вводить локальные hardcoded ceilings и не считать candidate values §2 подтверждённой ёмкостью.
8. Считать результат Planner недоверенным вводом; внутреннее происхождение не является авторизацией.

## Жёсткие запреты

- Не генерировать и не исполнять произвольные shell, scripts, kubectl commands, API calls, code, templates, generic manifests/patches или динамически загружаемые Actions/plugins.
- Не создавать и не менять Action definitions, Catalog versions, adapters, production allowlist, grants, delegations, ownership, policy, Approval или execution identity.
- Не создавать Run, Parent Run, Child Run, Step, Runner, coordinator, scheduler, trigger или новый execution/state machine.
- Не вызывать Run/Parent Coordinator, Action adapter, Kubernetes API mutation или любой dispatch path.
- Не добавлять persistence/RPC/UI для Run orchestration и не обходить существующий Plan service.
- Не включать Autonomous execution и не менять пустой production write allowlist.
- Не реализовывать verifier/reconciliation/dispatch runtime из Task 13 в рамках этой задачи.

Goal Proposal не является committed Plan и не исполняется. Обычный committed Plan остаётся только планом: создание Plan в рамках этой задачи не запускает Run и не создаёт право на side effect.

## Тесты

Покрыть supported/unsupported goals, отсутствующие или несовместимые Catalog entries, точные версии, invalid typed inputs, выход за scope, unvalidated/missing Capacity Profile, превышение каждого применимого лимита, prompt injection в evidence, недостижимые targets, ownership/delegation failures, dependencies/conflicts, stale evidence и отсутствие побочных эффектов на всех отказных путях.

Тесты должны подтверждать, что Task 12 не создаёт Run/Parent Run/Step, не вызывает adapters/Runner/Kubernetes mutations/dispatch и не меняет production allowlist.

## Результат

Ограниченный typed planner, provenance, проверяемый Goal Plan Proposal и создание обычного Plan через существующий Plan service — без запуска исполнения. Task 13 и отдельное решение о дальнейшем запуске execution/verifier work остаются вне scope.
