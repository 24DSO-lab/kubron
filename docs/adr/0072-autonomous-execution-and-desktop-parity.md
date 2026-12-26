# ADR-0072: Trusted triggers, Autonomous guardrails и Desktop/Web parity

- Статус: In Progress
- Принятие: 2026-12-26 — владелец продукта подтвердил, что вся поддерживаемая функциональность, кроме команд, должна работать в Desktop и Web.
- Дата актуализации: 2026-12-26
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

## Backend parity

Web/PostgreSQL уже имеет production trigger receipt/handoff, canonical receipt digest, LocalPermissionGrant, durable Budget и PostgreSQL atomic dispatch boundary. PR #456 включил только kubernetes.deployment.scale@1 в Web Plan-bound production registry.

Desktop уже имеет process-scoped Run Engine, File graph, Target/Autonomy/Identity/Authorization/Credential/Plan/Run/Budget repositories и shared Revision Coordinator. Но текущая Desktop production composition всё ещё создаёт пустой production registry; desktopRunParts не передаёт Boundary, Trust, Budget или AutonomousEvidence. Desktop File LocalPermissionGrant и полный local trigger receipt/handoff/dispatch boundary не реализованы. Поэтому Desktop Autonomous mutation сейчас недоступна — это implementation gap, а не целевое ограничение.

## Обязательная реализация для закрытия ADR

1. File-backed LocalPermissionGrant с теми же principal/permission/cluster/owner/expiry/CAS/audit/revoke semantics, что PostgreSQL.
2. Desktop-local trusted trigger sources, authenticated ingress, durable receipt, canonical digest, deduplication, source revision checks и receipt-to-Plan/Run handoff.
3. File-backed controls/rollout evidence и production-ready Budget lifecycle, объединённые с существующим Revision Coordinator.
4. File-backed AtomicDispatchBoundaryRepository с одной линейной consistency section: security revision validation, budget consume/hold, Run/Step CAS, lease/fencing/cancel и durable boundary receipt.
5. Desktop Plan-bound Scale client provider и immutable Target Snapshot resolver. Регистрировать только kubernetes.deployment.scale@1, только после всех gates; не использовать ambient interactive client.
6. Общие Web/PostgreSQL и Desktop/File conformance tests для allow/deny semantics; backend-specific concurrency/crash tests.
7. Failure injection для revoke/kill-switch race, expired credentials/grants, stale revision, changed UID, budget exhaustion, audit failure, crash до/после boundary, потеря ответа после Kubernetes side effect и restart reconciliation.
8. После зелёного полного CI обновить статус ADR и отдельно подтвердить ручную acceptance на Desktop.

## Запрещено

- Требовать Kubron Server или Web UI для Desktop-only Autonomous.
- Создавать Desktop daemon, второй Run Engine, отдельный Budget ledger или отдельный Kill Switch repository.
- Включать Desktop Scale allowlist до готовности File evidence и atomic dispatch.
- Подменять LocalPermissionGrant локальным operate, пользовательскими credentials или Kubernetes RBAC.
- Переносить Desktop-local events на сервер как обязательный путь.
- Считать успешный Web CI доказательством Desktop parity.

## Текущая allowlist

kubernetes.deployment.scale@1 — единственная включённая mutating production Action, и пока только в Web Plan-bound runtime. Medium risk не снижается. Остальные mutating Actions не разрешены автоматически.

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

Web/PostgreSQL boundary проверяет revision fence, committed Plan, authoritative trigger/source/processor receipt, controls, budget, Run → Step → Attempt state, lease/fencing/cancel и DB time после получения всех decision-relevant locks; затем атомарно фиксирует budget consume/hold, Step/Attempt CAS, evidence и receipt. Runner/Kubernetes call выполняется только после commit. File/Desktop должен реализовать эквивалентную линейную consistency section поверх общего Revision Coordinator и durable File graph; пока её нет, Desktop dispatch запрещён.

Canonical Trigger Receipt digest связывает immutable accepted provenance: tenant/source/trigger identity, payload digest, source type и key ID, source revision, mapping digest, source principal, source mutation и Critical Audit provenance, event type/version, ObservedAt в UTC, target reference и correlation ID. Mutable state, CreatedAt/UpdatedAt, lease owner/expiry, fencing epoch, rejection reason и Plan/Run handoff в digest не входят. Facts resolver и Run verifier перечитывают authoritative receipt и пересчитывают digest на своих transaction boundaries.
