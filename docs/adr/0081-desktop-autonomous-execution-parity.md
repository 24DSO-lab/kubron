# ADR-0081: Полноценное Autonomous Execution в Desktop без Kubron Server

- Статус: In Progress
- Принятие: 2026-12-26; владелец продукта подтвердил исходный parity-контракт: функциональность Web и Desktop одинакова, за исключением команд. Desktop-only должен выполнять Autonomous Runs без Kubron Server.
- Дата: 2026-12-26
- Область: Desktop / Web parity, Phase 6 Autonomous Execution
- Связано: ADR-0001, ADR-0002, ADR-0007, ADR-0035, ADR-0037, ADR-0038, ADR-0044, ADR-0045, ADR-0046, ADR-0047, ADR-0052, ADR-0053, ADR-0055, ADR-0056, ADR-0057, ADR-0062, ADR-0063, ADR-0064, ADR-0068, ADR-0071, ADR-0072, ADR-0073, ADR-0075, ADR-0077, ADR-0079, ADR-0080

## Контекст

Исходный продуктовый контракт Kubron — одна и та же функциональность в Desktop и Web, за исключением команд. Desktop является самостоятельным Kubernetes workspace: для работы с локальными кластерами и выполнения поддерживаемых операций ему не нужен Kubron Server.

Текущая Phase 6 реализация нарушила этот контракт:
- ADR-0072 §8 отнёс Autonomous trigger ingestion, Plan creation и execution только к Web Runtime и исключил Desktop-local triggers;
- PR #456 включил production `kubernetes.deployment.scale@1` только в Web Plan-bound runtime;
- ADR-0077 реализовал LocalPermissionGrant только в PostgreSQL, прямо исключив Desktop/File backend;
- Desktop уже имеет собственный process-scoped Run Engine и File persistence graph, но его production registry остаётся пустым, а Phase 6 atomic dispatch/evidence composition отсутствует.

Требуется не второй движок и не Desktop daemon, а завершение существующего Desktop runtime по тем же доменным и security-контрактам, что и Web.

## Решение

### 1. Обязательный продуктовый контракт

1. Любая поддерживаемая функция Kubron, кроме команд, должна иметь одинаковую функциональную семантику в Desktop и Web.
2. Desktop-only standalone режим обязан поддерживать Autonomous Runs для кластеров, которыми владеет и управляет этот Desktop. Kubron Server, Web UI, внешний control plane и постоянный системный сервис не требуются.
3. Desktop Autonomous worker принадлежит процессу приложения. Он работает, пока приложение запущено; блокировка ОС, сворачивание окна и отсутствие активного пользователя не останавливают его.
4. Закрытие процесса останавливает worker. При следующем запуске существующий Run Engine выполняет recovery/reconciliation по ADR-0046/0047. Нельзя объявлять незавершённый side effect отменённым или безопасно повторяемым только из-за закрытия процесса.
5. Web продолжает использовать server-owned worker и PostgreSQL. Web Runs переживают закрытие Desktop и не зависят от Desktop process.
6. Desktop Server mode может дополнительно использовать remote Web APIs, но remote transport не является prerequisite для Desktop-local Autonomous execution.

### 2. Один Execution Engine и единые доменные контракты

1. Использовать существующие `internal/run/engine`, `internal/run/worker`, Plan, SecurityGate, Action Catalog, typed Runner, Critical Audit и recovery contracts.
2. Не создавать второй Engine, второй Run/Step state machine, отдельный Action pipeline, отдельный authorization model или отдельный Budget ledger.
3. Web PostgreSQL и Desktop File — разные persistence adapters одного контракта. Их consistency guarantees должны соответствовать backend-модели: PostgreSQL transaction/fencing для Web; один process lock + shared File Revision Coordinator + atomic file writes для Desktop.
4. Desktop File backend остаётся single-process. Нельзя заявлять HA или multi-process execution. Второй Desktop process для того же data root должен быть отвергнут существующим process lock.
5. Общие security conformance tests должны проверять одинаковые allow/deny semantics на обоих backend; backend-specific tests отдельно доказывают атомарность, crash recovery и concurrency guarantees.

### 3. Локальные trusted triggers и receipt

1. Desktop получает право обрабатывать только явно зарегистрированные и включённые локальные trusted event sources, принадлежащие локальному runtime и его явно выбранным кластерам.
2. Источник аутентифицируется внутри Desktop process через существующую доверенную cluster connection/source binding. Событие не доверяется только потому, что пришло из UI, RPC, локального HTTP endpoint или от текущего пользователя.
3. В первой реализации используются только уже поддерживаемые типизированные event source/event type/version mappings. Нельзя добавлять произвольные shell hooks, команды, scripts, generic Kubernetes API payloads или произвольный target selector.
4. Trigger остаётся только provenance и сигналом обработки. Он не выбирает Action, Execution Identity, credentials, tenant, policy, approvals или target scope.
5. Trigger payload не может содержать Action ID/version, credentials, Grant/Delegation, Approval, Execution Identity, команды или scope override. Action candidates выводятся из доверенной конфигурации mapping и затем ограничиваются Policy/Profile и Action Catalog.
6. Desktop хранит trigger receipt, canonical payload digest, deduplication key и processing state в своём durable File graph. Deduplication key включает локальный owner, source ID и Trigger ID. Одинаковый key+digest возвращает прежний результат; key с другим digest — security conflict.
7. Receipt, Plan/Run handoff и recovery должны быть durable. Неопределённый результат записи разрешается чтением по тому же ключу; нельзя повторять обработку с новым Trigger ID.
8. Локальный trigger ingestion не требует Kubron Server и не должен проксироваться через него. Server-side trigger ingestion в Web сохраняет текущий контракт ADR-0072.

### 4. Локальная Execution Identity и authorization

1. Desktop Autonomous execution использует отдельный Plan-bound technical Execution Identity. Нельзя наследовать полномочия текущего пользователя, локальную интерактивную сессию, активный kubeconfig context или ambient cluster connection.
2. Использовать существующие Identity, Grant, Delegation, credential binding и Plan identity abstractions с File backend из Desktop persistence graph. Если конкретная операция не имеет полноценного File backend, её нужно реализовать как adapter существующего доменного контракта, а не заменить проверку локальным флагом.
3. LocalPermissionGrant из ADR-0077 должен иметь File persistence adapter с теми же правилами: один ServicePrincipal, один permission, один cluster, явный owner Team, ограниченный срок не более 90 дней, CAS revision, Critical Audit intent/outcome, revoke и revision-fence invalidation. Нельзя считать Action Grant, Team role, пользовательский `operate`, credential или Kubernetes RBAC эквивалентом LocalPermissionGrant.
4. Organization/Team ownership, grants, delegation, identity status, credential binding/version и local permission проверяются при Plan resolution/commit, Run creation, SecurityGate и непосредственно перед dispatch.
5. Desktop-local standalone owner scope не подменяется фиктивной PostgreSQL Organization. Используется фактический локальный owner scope, который уже определён File Plan/Target graph. Неизвестный или неоднозначный owner означает deny.

### 5. Autonomous controls, budget и atomic dispatch

1. Desktop использует те же Policy/Profile/Binding, Budget dimensions, Time Window, Kill Switch, Rollout/StopCriteria и Action-specific limits, что и Web.
2. Существующий File Budget adapter может быть использован только после доказательства, что он реализует полный production contract; комментарий или API, называющий его reference adapter, не является доказательством production readiness.
3. Desktop controls и rollout evidence должны быть durable в существующем File autonomy graph и участвовать в общем Revision Coordinator. Не создавать второй controls repository или второй ledger.
4. Нужен File-backed implementation существующего `AtomicDispatchBoundaryRepository` contract. Одна линейная критическая секция под File Revision Coordinator должна согласованно проверить revision vector, current owner/identity/grants/delegation/local permission/credentials, controls и time window; атомарно consume/hold attempt budget; проверить fencing/lease/cancel и Run/Step CAS; записать boundary receipt. Любой неполный набор зависимостей блокирует dispatch.
5. Внешний Kubernetes вызов выполняется только после успешного commit boundary и durable Critical Audit intent. Вызов не выполняется внутри file lock/transaction.
6. После отправки вызова потеря ответа, закрытие процесса или ошибка сохранения outcome дают Unknown/Recovery, а не автоматический retry. Recovery использует свежую Kubernetes observation и Action-specific reconciliation.
7. Kill Switch/revoke, который линеаризовался раньше dispatch boundary, блокирует dispatch. Если boundary линеаризовался раньше, уже отправленный side effect не объявляется отменённым.

### 6. Production Action allowlist

1. `kubernetes.deployment.scale@1` — единственная Action, одобренная PR #456 в текущем production canary scope. После завершения Desktop parity этот же typed adapter может быть зарегистрирован в Desktop runtime, но только после сборки локального Plan-bound Kubernetes client provider и immutable Target Snapshot resolver.
2. Desktop registry создаётся только из доверенных Desktop dependencies. Нельзя передавать активный пользовательский cluster client или произвольный Registry.
3. Все существующие ограничения Scale остаются неизменными: точный Deployment UID и namespace, bounded replica inputs, approval с разделением proposer/approver, независимый Kubernetes RBAC, typed preflight, fresh verification, Critical Audit, Budget, Time Window, Kill Switch, rollout StopCriteria и no blind retry.
4. Desktop не получает дополнительных Actions автоматически. Для каждой новой Action требуется отдельный action-specific review и allowlist decision.

### 7. Запуск и остановка Desktop runtime

1. Autonomous receipt processor и Run worker запускаются из application process root после успешной сборки всех обязательных production dependencies.
2. Ошибка сборки любого Phase 6 компонента не должна приводить к запуску частичного или permissive runtime. Runtime либо полностью готов, либо Autonomous dispatch остаётся fail-closed.
3. Worker не зависит от окна, текущей UI-сессии или наличия пользователя за компьютером после того, как Plan/Run были безопасно созданы.
4. При shutdown приложение прекращает принимать новые локальные triggers, останавливает processor/worker в установленном порядке, сохраняет durable state и освобождает process lock только после остановки runtime.
5. Нет автозапуска ОС, Windows Service, launch daemon, systemd service или фонового процесса после закрытия приложения.

### 8. Запрещённые упрощения

- Переносить Desktop execution на Kubron Server или требовать Web UI.
- Добавлять Desktop daemon/system service.
- Использовать текущего пользователя как Execution Identity.
- Подменять Grant, Delegation, LocalPermissionGrant, Kubernetes RBAC или Action preflight локальным permission bit.
- Оставлять Budget, Controls, receipts или audit только в памяти.
- Считать File backend эквивалентом PostgreSQL HA; его гарантия — один процесс и локальная durable consistency.
- Обходить общий Run Engine, dispatch boundary, Critical Audit, fencing, verification или recovery.
- Разрешать новый Action только потому, что его разрешили в другом runtime.

## Реализация и критерии завершения

ADR остаётся In Progress до выполнения всех пунктов:

1. Desktop-local trusted source registry, ingress, durable receipt, deduplication и receipt-to-Plan/Run handoff.
2. File-backed LocalPermissionGrant с тем же contract и security matrix, что PostgreSQL.
3. File-backed controls/rollout evidence и production-ready Budget adapter.
4. File-backed atomic dispatch boundary, включающий SecurityGate evidence, budget consume/hold, fencing, lease/cancel, Run/Step CAS и durable receipt.
5. Desktop Plan-bound Scale client provider и immutable Target Snapshot resolver; ровно один Action в allowlist.
6. Desktop composition подключает тот же Phase 6 evidence/dispatch contracts, не меняя общий Engine.
7. Общие conformance tests Web/PostgreSQL и Desktop/File для положительных и отрицательных сценариев.
8. Failure-injection/restart tests: до boundary, после boundary до Kubernetes call, во время call, потеря ответа, после side effect до outcome, закрытие/повторный запуск приложения, revoke/kill-switch race, expired credentials/grants/local permissions, stale revision, budget exhaustion и changed target UID.
9. Full CI зелёный. Ручная проверка пользователя — только финальная acceptance; она не заменяет CI и backend integration tests.

## Последствия

- ADR-0072 §1 и §8 более не могут трактоваться как запрет Desktop-local trusted triggers; его серверная provenance модель сохраняется для Web.
- ADR-0077 остаётся источником семантики LocalPermissionGrant; этот ADR добавляет обязательный File adapter для Desktop, не меняя ограничения permission/cluster/expiry.
- ADR-0073 guardrails применяются одинаково к обоим runtime; PostgreSQL и File отличаются только consistency adapter.
- ADR-0075 остаётся дополнительным Desktop-to-Server transport для server-owned resources, но не является условием Desktop-only execution.
- Phase 6 считается завершённой только после Desktop и Web parity. Web-only Scale enablement по PR #456 не является завершением продуктового контракта.
