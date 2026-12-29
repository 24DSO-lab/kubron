# ADR-0072: Trusted triggers, Autonomous guardrails и Desktop/Web parity

- Статус: Implemented for the current Desktop Scale canary; manual operational acceptance pending
- Принятие: 2026-12-26 — владелец продукта подтвердил, что вся поддерживаемая функциональность, кроме команд, должна работать в Desktop и Web.
- Дата актуализации: 2026-12-29
- Объединяет: ADR-0052, 0058, 0072…0074, 0076, 0077, 0079, 0080, 0081

## Продуктовый контракт

Desktop-only standalone обязан поддерживать те же поддерживаемые Autonomous сценарии, что и Web, без Kubron Server и без системного daemon. Desktop-local worker и trigger processing работают внутри открытого процесса приложения; OS lock/minimize не останавливают работу, завершение процесса останавливает её и требует durable recovery при следующем запуске. Web server-owned worker работает независимо от Desktop/browser.

Desktop-local trusted event ingress не является произвольным API или shell hook. Используются только типизированные, явно зарегистрированные и аутентифицируемые source/event mappings. Trigger — provenance и сигнал обработки, не permission. Он не выбирает Action, credentials, Execution Identity, tenant или target scope. Payload не может передавать grants, approvals, secrets, arbitrary selectors или команды.

## Единые gates для Autonomous dispatch

Dispatch допустим только если одновременно подтверждены:
1. Аутентифицированный trusted source/receipt и защита от replay/digest substitution.
2. Новый committed immutable Plan с полным revision vector и exact Target Snapshot.
3. Per-Action Autonomous decision по точным Action ID/version; отсутствие policy означает Observe/deny.
4. Текущие owner, principal, identity, credential binding/version, grants, delegation и независимый Kubernetes RBAC.
5. Action входит в reviewed production allowlist и сохраняет risk classification; текущий Scale canary — единственное явное Medium-risk исключение.
6. Все обязательные approvals, budget reservation/attempt consumption, time window, Kill Switch и rollout StopCriteria подтверждены.
7. Fresh SecurityGate проверяет все security facts, target UID, fencing/lease/cancel и актуальные revisions непосредственно перед side effect.
8. Critical Audit intent durable до внешнего Kubernetes вызова.
9. Atomic dispatch boundary линеаризует security revision validation, budget lifecycle, Run/Step CAS, lease/fencing/cancel и durable receipt.
10. Unknown external outcome приводит к reconciliation, никогда к blind retry.

Неизвестный/неполный факт, unavailable backend, audit failure, stale revision, budget error или отсутствие atomicity означает deny.

## Backend parity — current implementation

Web/PostgreSQL and standalone Desktop/File both compose the supported Plan-bound Scale path. Desktop uses one process-scoped Run Engine and the existing File-backed Phase 3 graph; it does not require Kubron Server or a system daemon. The graph includes Trigger source/receipt persistence, Identity, Authorization, Credential, Target, Plan, Run, Budget, controls, Critical Audit and the shared Revision Coordinator.

Desktop Trigger Worker is deliberately limited to signed receipt processing and the durable receipt → Plan → Run handoff. It has no Runner or Kubernetes mutation capability. The existing Run Engine executes the committed Run through the production Scale registry and atomic dispatch boundary. The dispatch path revalidates the committed Plan, exact Target UID, source and processor provenance, Action Grant, processing Grant, local `operate` permission, credential binding/version, policy and rollout revisions, Budget, Kill Switch, typed preflight and independent Kubernetes Authorization API. Only `kubernetes.deployment.scale@1` is enabled.

Processor configuration is explicit and fail-closed. The native Desktop **Technical identities** screen provisions the reserved active, audited Organization-owned ServicePrincipal in local Organization `local`, its exact single-cluster Trigger processing Grant with mandatory expiry, and the saved Processor selection. The panel reports configured/active identity, worker state and diagnostic reason, grant revision/state/expiry and full-restart requirement. `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` remains only an optional deployment override; normal provisioning does not require environment editing.

The Source execution principal is a separate identity. Its Action Grant, credential binding and short-lived local `operate` LocalPermissionGrant are managed in the Source section and generic identity APIs explicitly reject crossing Processor/Source authority in either direction. The local `operate` permission is not Kubernetes RBAC. Processor provisioning and Source credential/local-grant mutation controls are native Desktop UI only; their dedicated Wails methods remain denied by Web RPC. Web Autonomous Overview may expose a read-only LocalPermissionGrant metadata projection for the selected current Organization/Team cluster-owner scope. The server authorizes the scope before querying, limits the PostgreSQL read model to that scope, re-resolves current cluster ownership and authorizes every returned grant; this projection does not expose credentials or grant mutation and is not a live execution decision.

The crash/reopen test injects failure after durable Plan and Run creation but before receipt completion, reopens the File-backed graph, and verifies the exact Plan/Run/Step handoff is reused. It does not kill the OS process or model a crash after an external Kubernetes request. Unknown external outcomes are handled by reconciliation and cannot be blindly retried.

## Remaining acceptance and implementation boundaries

1. The native Desktop Technical identities screen now exposes Processor creation/revocation, exact processing Grant creation/revocation, saved selection, worker diagnostics and restart state. Source execution identity, credential binding, Action Grant and local `operate` remain visibly separate.
2. Application integration tests cover Processor creation/listing/configuration, exact grant scope, mandatory expiry, revision-CAS revocation, Source/Processor cross-authority denial, direct Wails calls without permission and explicit Web RPC denial. Automated UI interaction is still subject to manual packaged-Desktop acceptance.
3. Automated runtime tests cover the simulated durable handoff crash boundary, stale fencing, receipt replay, the negative mutation matrix and independent Kubernetes Authorization API denial/unavailability/incomplete responses.
4. Operators must still provision real identities, credentials and Kubernetes RBAC in their environment; CI cannot prove a real cluster is configured.
5. Manual acceptance remains required for the packaged Windows Desktop lifecycle, real local administrator workflow, user-session policy and real-cluster Authorization API behavior.

## Запрещено

- Требовать Kubron Server или Web UI для Desktop-only Autonomous.
- Создавать Desktop daemon, второй Run Engine, отдельный Budget ledger или отдельный Kill Switch repository.
- Включать дополнительные Desktop Actions без их отдельного reviewed allowlist, полного evidence chain и atomic dispatch.
- Подменять LocalPermissionGrant локальным operate, пользовательскими credentials или Kubernetes RBAC.
- Переносить Desktop-local events на сервер как обязательный путь.
- Считать успешный Web CI доказательством Desktop parity.

## Текущая allowlist

kubernetes.deployment.scale@1 — единственная включённая mutating production Action в Web/PostgreSQL и Desktop/File Plan-bound runtime. Medium risk не снижается. Остальные mutating Actions не разрешены автоматически.

## Нормативные contracts Budget, Time Window, Kill Switch и Rollout

### Budget

Durable Budget поддерживает отдельные измерения: Runs per window, Action dispatch/attempts per window, concurrent Runs, unique targets/objects, Action/scope blast-radius limit, launch frequency и minimum interval. Каждый лимит имеет owner scope, revision, provenance, окно/период и timezone для календарных окон. Неизвестный тип лимита блокирует dispatch.

Reservation связывается с owner scope, Plan ID+digest, Run ID, Step ID, Attempt ID и точной Action version. Reservation/consume выполняется атомарно до side effect. Replay того же Attempt не списывает повторно; новые Attempts учитываются согласно dimension. Unknown outcome не возвращает бюджет до reconciliation. Storage error/timeout — deny. Родительские и дочерние ограничения объединяются наиболее строгим образом.

### Time Window

Разрешённые окна задаются декларативно с IANA timezone. Timestamps сохраняются как UTC instants. Проверка обязательна при trigger processing, Plan/Run creation и непосредственно перед каждым side effect. DST gap не расширяет разрешённое окно; при DST fold окно считается разрешённым только если обе интерпретации попадают в разрешённый интервал. Неизвестные часы, timezone или вычисление окна блокируют dispatch.

### Kill Switch

Kill Switch — deny-only control со scope global, Organization, Cluster и exact Action ID+version. Несколько scopes объединяются OR: любой активный switch запрещает dispatch. Изменение versioned, auditable и имеет monotonic revision. Authoritative state перечитывается непосредственно перед каждым side effect. Недоступность или stale revision означает deny. Switch не отменяет уже отправленный Kubernetes request.

### Rollout и StopCriteria

- Observe-only не dispatch-ит Actions.
- Canary использует явный список exact Target identities, а не случайный процент. Единственное текущее Medium-risk исключение — kubernetes.deployment.scale@1; risk classification не снижается.
- Expansion требует отдельной Policy/Profile/target/budget revision и проверяемых критериев продолжения/остановки.
- Rollout outcomes append-only и связаны с Run/Step. Failed и Unknown участвуют в StopCriteria; resolved может supersede конкретный outcome для текущего расчёта, но не снимает уже сработавший stop latch.
- Rollout stop, Kill Switch и budget decisions участвуют в той же финальной dispatch consistency boundary.

### Atomic dispatch boundary

Web/PostgreSQL boundary проверяет revision fence, committed Plan, authoritative trigger/source/processor receipt, controls, budget, Run → Step → Attempt state, lease/fencing/cancel и DB time после получения всех decision-relevant locks; затем атомарно фиксирует budget consume/hold, Step/Attempt CAS, evidence и receipt. Desktop/File использует существующий Revision Coordinator и durable File graph для соответствующей fenced dispatch consistency section. Runner/Kubernetes call выполняется только после успешной durable boundary commit; отсутствие или недоступность любой части evidence означает deny.

Canonical Trigger Receipt digest связывает immutable accepted provenance: tenant/source/trigger identity, payload digest, source type и key ID, source revision, mapping digest, source principal, source mutation и Critical Audit provenance, event type/version, ObservedAt в UTC, target reference и correlation ID. Mutable state, CreatedAt/UpdatedAt, lease owner/expiry, fencing epoch, rejection reason и Plan/Run handoff в digest не входят. Facts resolver и Run verifier перечитывают authoritative receipt и пересчитывают digest на своих transaction boundaries.
