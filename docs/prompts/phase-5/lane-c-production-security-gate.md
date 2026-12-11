# Phase 5 — Lane C: production SecurityGate и fail-closed Engine eligibility

## Задача

Реализовать production SecurityGate для Phase 5 Restricted Assisted Writes и подготовить shared Run Engine к проверке eligibility mutating Action `kubernetes.deployment.scale@1`.

Lane C отвечает за:
- повторную проверку security facts непосредственно перед каждым потенциальным side effect;
- точную проверку Plan/Approval/Assisted intent/actor/tenant/identity/credential/grant/delegation/target;
- независимую проверку фактического Kubernetes RBAC у Plan-bound execution identity;
- fail-closed production allowlist/registry mechanism;
- сохранение Phase 4 dispatch, audit, lease/fencing, recovery и unknown semantics.

Основа: актуальный `refactor` после Lane A PR #369 (merge commit `bf018c7180eeebc99e2b3856ec67ef6698387708`). Ветка Lane B может появиться параллельно; не включать её незавершённый код и не зависеть от неслитых веток. Работать в отдельной ветке от актуального `refactor`, PR base строго `refactor`, самостоятельно не мержить.

Обязательно изучить ADR-0043, ADR-0044, ADR-0046, ADR-0047, ADR-0052, ADR-0062, ADR-0063, ADR-0064, ADR-0066 и ADR-0067, а также существующую production composition и runtime fact revalidators. ADR-0052 §6 определяет зону Lane C: `internal/run/engine/**`, `internal/run/engine/securitygate/**`, `internal/run/engine/production/**` и их тесты.

## Границы и владение файлами

Lane C владеет:
- `internal/run/engine/**`;
- `internal/run/engine/securitygate/**`;
- `internal/run/engine/production/**`;
- узкими тестами Engine/SecurityGate/production composition.

Lane C НЕ владеет:
- `internal/k8s/**` и новым Kubernetes Scale Adapter (Lane B);
- `internal/actioncatalog/**` (Lane A завершён);
- Web-specific fact providers / authorization wiring / credential services;
- Desktop-specific fact revalidator и Desktop runtime composition;
- Plan/Approval persistence и domain contracts;
- Phase 4 persistence repositories/schema, lease/fencing protocol и Audit implementation;
- UI/frontend.

Не редактировать файлы Lane B. Не переносить Engine/SecurityGate в Kubernetes adapter. Не создавать второй Engine или отдельный SecurityGate для Web/Desktop. Оба runtime должны использовать один shared Engine и одну семантику gate.

Если для реальных Web/Desktop facts не хватает входа, сначала найти существующий доверенный provider/contract и подключить его через узкую точку композиции в своей зоне. Не подменять отсутствие факта значением из UI, HTTP request context, active session или ambient identity. Не изменять чужие runtime providers в рамках Lane C: передать интегратору точный интерфейсный gap для отдельного согласованного изменения.

## Обязательный SecurityGate contract

### 1. Explicit Assisted intent

Каждый Run для mutating Action должен быть результатом явного authenticated user request на один committed immutable Plan.

Gate обязан отклонять:
- Autonomous decision;
- policy-triggered execution;
- schedule, timer, periodic/event-driven trigger;
- AI suggestion без отдельного authenticated user request;
- отсутствие или неоднозначность Trigger/Initiator provenance;
- Run, созданный не для точного Plan ID/digest.

Не считать наличие policy/profile reference разрешением на execution. Effective decision для этой операции — только явный Assisted. Любая попытка Autonomous/Observe или отсутствие decision блокирует dispatch.

### 2. Plan и Action integrity

Перед каждым side effect проверить:
- Plan committed, immutable, не истёк;
- точный Plan ID и canonical digest;
- target snapshot ID и digest;
- tenant/owner scope Run, Step и Plan;
- Operation ID/version, Action ID/version, Catalog Version;
- точное совпадение Action `kubernetes.deployment.scale@1`;
- Action definition прошла полную catalog validation;
- Action exact ID/version явно разрешён production registry;
- input digest соответствует committed Plan и не пересобирается из caller payload;
- target cardinality ровно один;
- точные GVR/Kind/Resource/scope и immutable target identity;
- никакие selector или Target Group не переоцениваются и не расширяются во время execution.

Любое неизвестное поле, unsupported version, digest mismatch, missing fact или stale revision — deny.

### 3. Approval

Проверять durable Approval events/эффективное состояние, а не доверять UI или переданному флагу.

Approval должен быть привязан к:
- точному Plan ID и digest;
- Target Snapshot ID/digest и полному target identity;
- tenant/owner;
- Operation/Action ID/version и catalog revision;
- actor/initiator provenance;
- Plan-bound Execution Identity и credential binding reference/version;
- principal/grant/delegation/ownership revision facts;
- policy revision и explicit Assisted decision;
- risk, blast radius, budget и approval scope;
- quorum, approver identity и expiry.

Для данного Action:
- Approval обязателен;
- quorum не менее 1;
- proposer и approver различны;
- reject/revoke/expire/insufficient quorum блокируют dispatch;
- изменение любого bound fact после Approval требует нового Plan/Approval либо приводит к deny;
- Approval не заменяет actor permission, technical grant, delegation, Kubernetes RBAC или credentials.

Проверка должна повторяться непосредственно перед каждым side effect. Не кэшировать положительное решение дольше допустимого текущим Engine boundary.

### 4. Actor permission, technical grant и delegation

Проверить независимо:
- текущий actor authenticated и active;
- actor имеет существующее Kubron permission `operate` на точный owner/target scope;
- технический principal имеет exact Action/Operation grant;
- необходимая delegation действительна и покрывает этот cluster/target/action;
- principal active, не revoked и не expired;
- все revision/version references совпадают с Plan и актуальными durable facts.

Не вводить новые permission names, capabilities или grant semantics. Не считать `operate` Kubernetes RBAC. Не использовать права пользователя вместо прав технической Execution Identity.

### 5. Execution Identity и credential binding

Использовать только identity и credential binding, зафиксированные в committed Plan.

Проверять:
- exact PrincipalRef/identity binding и ClusterID;
- principal status;
- credential binding opaque reference и exact version;
- ownership, scope, expiry, revocation и availability;
- no fallback при missing, expired, revoked, unavailable или mismatched binding.

Web использует server-side Plan-bound resolver. Desktop использует существующий Plan-bound local identity/credential revalidator. Gate получает доверенные факты от runtime boundary, но не делает выводы из browser session, frontend payload или ambient current user.

Никакие credential bytes, kubeconfig, tokens или secrets не попадают в Plan/Run/Step/Audit/logs/errors.

### 6. Exact target and concurrency facts

Проверить immutable Target Snapshot и exact tuple:

`ClusterID + API Group + API Version + Kind + API Resource + Namespace + Name + UID`.

Для scale Action:
- Group `apps`;
- Version `v1`;
- Kind `Deployment`;
- Resource `deployments`;
- namespace-scoped, ровно один target;
- UID обязателен и должен совпасть;
- ResourceVersion — отдельное action-specific concurrency precondition;
- target ownership/cluster ownership актуальны;
- object не deleting;
- no name-only, selector-at-execution, pluralization inference или target expansion.

Gate не должен подменять action-specific свежие preconditions одной проверкой Plan snapshot. Если текущий Engine уже имеет action-specific preflight seam, использовать его. Если seam отсутствует, добавить минимальный read-only ActionPreflight contract в зоне Lane C: он должен быть типизирован, ограничен точным Action ID/version, не иметь side effects и вызываться в существующем порядке до dispatch. Не создавать generic Kubernetes writer. Для Deployment Scale preflight должен проверять свежие Deployment UID/replicas и отсутствие HPA, используя Plan-bound client. Adapter Lane B обязан повторно проверить критические mutation preconditions непосредственно перед записью; gate preflight не является lock и не устраняет гонку между проверкой и mutation.

Если Lane B реализует существующий интерфейс, использовать общий опубликованный Engine contract, не создавать второй несовместимый интерфейс. Не редактировать файлы Lane B.

### 7. Kubernetes RBAC — обязательная независимая проверка

`operate` — только Kubron local-user permission. Это не Kubernetes RBAC.

Gate должен проверить effective Kubernetes permissions именно той Plan-bound Execution Identity/credential, которая будет использована adapter. Проверка не должна выполняться credentials инициатора, текущей интерактивной сессии, Web service account «по умолчанию» или другой identity.

Требуемые разрешения для candidate Action:

| API Group | Resource | Verb | Namespace |
|---|---|---|---|
| `apps` | `deployments` | `get` | exact target namespace |
| `apps` | `deployments/scale` | `get` | exact target namespace |
| `apps` | `deployments/scale` | `update` | exact target namespace |
| `autoscaling` | `horizontalpodautoscalers` | `get` | exact target namespace |
| `autoscaling` | `horizontalpodautoscalers` | `list` | exact target namespace |

Требования:
- использовать Kubernetes authorization API (предпочтительно SelfSubjectAccessReview через client, созданный для реальной execution credential) или эквивалентный механизм, который доказывает effective permissions именно этой identity;
- проверить точные group/resource/subresource/verb/namespace; не подменять `deployments` и `deployments/scale`;
- все required checks должны быть allowed;
- denied, unknown, forbidden, timeout, unavailable, malformed или ambiguous result => fail closed;
- не делать вывод по Role/RoleBinding YAML, cluster-admin флагу, локальному Kubron permission или успешному чтению Deployment;
- не использовать shell/`kubectl auth can-i`;
- не сохранять credentials и не логировать чувствительные данные;
- не выполнять mutation в рамках RBAC check.

Если действующая архитектура не позволяет получить authorization review от Plan-bound credential, не подставлять другую identity. Зафиксировать точный missing trusted seam и предложить минимальный интерфейс в отчёте; production allowlist оставить пустым.

### 8. HPA и action-specific preflight

Проверить свежий HPA state в точном namespace для target Deployment:
- HPA, чей scaleTargetRef равен `apps/v1` / `Deployment` / exact target name, блокирует действие;
- HPA другого namespace/name/kind/apiVersion не должен блокировать target;
- unavailable/ambiguous HPA listing — deny.

Проверка HPA — precondition на момент dispatch, не lock. Не заявлять, что HPA не может появиться после проверки или что replicas будут удерживаться. Семантика должна совпадать с ADR-0043. Не менять/отключать HPA.

## Dispatch ordering — Phase 4 invariants неизменны

Сохранить существующий порядок Engine:
1. Durable Step/Attempt intent.
2. Critical Audit intent с точным EventID/digest.
3. Подтверждение durable Audit intent/readback.
4. Финальная SecurityGate revalidation и fencing/lease/cancellation checks на существующей dispatch boundary.
5. Только затем вызов typed adapter.

Если Audit intent не подтверждён durable — adapter calls = 0. Если Audit intent ambiguous — adapter calls = 0 до разрешения ambiguity по существующему протоколу. Если SecurityGate deny после Audit intent — mutation не вызывается; сохранить существующий корректный Audit outcome/state behavior.

Не переносить gate раньше Audit intent как единственную проверку: финальная revalidation после Audit intent обязательна. Не добавлять mutation dispatch до финальной fenced boundary.

Не менять:
- Run/Step state machine;
- persistence schema/repository CAS/idempotency;
- lease/fencing token semantics и DB-time arbitration;
- cancellation serialization;
- Critical Audit intent/outcome idempotency и recovery;
- unknown/reconciliation semantics;
- process lifecycle Web/Desktop.

### 9. Production allowlist

Production registry остаётся explicit, immutable, keyed by exact Action ID + Version.

- Unknown Action/version, missing adapter, test adapter, dynamic registration, catalog-only Action — deny.
- Никакого fallback на interactive Manager или generic writer.
- Не включать `kubernetes.deployment.scale@1` в production allowlist на этом этапе.
- Не создавать production composition, в которой mutating Action становится executable до завершения Lane B, Web/Desktop integration и independent review.
- Оставить production mutation allowlist пустым; добавить тест, который это доказывает.
- Разрешить тестовую регистрацию через test-only constructor/fixture, недоступную production composition.
- Не включать другие mutating Actions.

Lane C может подготовить точный allowlist mechanism и action eligibility path, но не должен активировать write path.

## Тесты (обязательны)

Добавить unit, contract и integration tests, включая negative/failure-injection cases.

### Assisted/Plan/Approval
- explicit authenticated user request разрешён;
- Autonomous, Observe, policy-triggered, schedule/timer/event/AI-only trigger запрещены;
- Plan ID/digest mismatch;
- target snapshot ID/digest mismatch;
- catalog/action ID/version mismatch;
- uncommitted/expired/changed Plan;
- Approval отсутствует, revoked, rejected, expired, wrong scope/digest, quorum insufficient;
- proposer == approver;
- actor permission отсутствует/revoked;
- technical grant/delegation отсутствует, истекла, отозвана или scope mismatch;
- tenant/owner mismatch и cross-tenant access.

### Identity/credentials
- exact Plan-bound principal/cluster accepted;
- principal inactive/revoked;
- credential binding missing/expired/revoked/version mismatch;
- попытка fallback на initiator/browser/ambient identity;
- credentials никогда не попадают в durable records/logs.

### Target and Kubernetes RBAC
- каждый элемент exact target tuple mismatch;
- wrong Resource при правильном Kind;
- UID mismatch/delete-recreate;
- stale ResourceVersion;
- неправильный namespace/cluster;
- каждый из требуемых RBAC verbs/resources denied по отдельности;
- SSAR/authorization API timeout, unavailable, malformed, unknown;
- positive RBAC только от Plan-bound credential;
- RBAC от actor credential не должен удовлетворять technical identity check;
- HPA exact target блокирует; чужой HPA не блокирует; HPA list error блокирует.

### Dispatch and audit
- Audit intent failure/ambiguous readback => adapter calls = 0;
- final SecurityGate denial after confirmed Audit intent => adapter calls = 0;
- stale/revoked Approval/credential/grant between initial check and final gate => deny;
- cancellation/lease/fencing loss before dispatch => adapter calls = 0;
- no duplicate dispatch on retry/recovery;
- no bypass through test adapter or unknown Action.

### Production
- production mutation allowlist is empty;
- test registration cannot leak into production constructor;
- unknown Action/version fails closed;
- Web/Desktop use same gate semantics with trusted runtime facts;
- Phase 4 read-only behavior remains unchanged.

## Команды проверки

Запустить:
- `go test ./internal/run/engine/...`;
- `go test ./internal/app/...` только для проверок совместимости, не менять runtime-specific files;
- `go test -race` для затронутых Engine/SecurityGate пакетов;
- `go vet` для затронутых пакетов;
- имеющиеся PostgreSQL 16 / File integration tests, относящиеся к Engine/Audit/fencing.

Не выдавать unit tests за доказательство PostgreSQL/File concurrency. Если integration prerequisites отсутствуют, явно указать непроверенные gates.

## Строгие запреты

- Не реализовывать Kubernetes mutation adapter (Lane B).
- Не менять `internal/k8s/**`.
- Не активировать production allowlist и не запускать write Action.
- Не менять Action Catalog schema/ID/version/digest.
- Не менять Plan/Approval contracts и persistence.
- Не ослаблять Phase 4 Engine, audit, leases, fencing, recovery, cancellation, idempotency или unknown semantics.
- Не создавать отдельные Web/Desktop Engines или gates.
- Не использовать UI/HTTP/browser session как источник trusted security facts.
- Не использовать actor permissions вместо technical identity/RBAC.
- Не добавлять новые Kubron permissions/grants.
- Не добавлять Autonomous Mode, schedules, cross-cluster, daemon, generic writer, shell/kubectl, scripts, dynamic plugins, automatic rollback.
- Не редактировать ADR без доказанной необходимости и отдельного согласования.

## Git / PR

1. Создать отдельную ветку от актуального `refactor`; записать base SHA.
2. PR base строго `refactor`.
3. Не включать файлы Lane B, Lane A или runtime-specific Lane D/E.
4. Не мержить самостоятельно.
5. Если Lane B выявит несовместимость adapter boundary, согласовать интерфейс с интегратором; не вносить односторонние изменения в его ветку.
6. Все тесты и review evidence должны относиться к конкретному head SHA PR.

## Критерии приёмки

- Один production SecurityGate обеспечивает все проверки Phase 5.
- Explicit Assisted intent и точный Plan/Approval обязательны.
- Actor permission, technical grant/delegation, execution identity, credential binding и Kubernetes RBAC проверяются независимо.
- Kubernetes RBAC доказан для фактической Plan-bound credential по точным verbs/resources/subresources/namespace.
- Target identity и action-specific live preconditions проверяются fail-closed.
- Audit-before-dispatch и финальная revalidation после Audit intent сохранены.
- Production mutation allowlist остаётся пустым.
- Phase 4 semantics и Web/Desktop parity не ослаблены.
- Все применимые тесты проходят; отсутствующие integration evidence явно перечислены.

## Отчёт разработчика

В PR description указать:
1. Base SHA и итоговый commit SHA.
2. Изменённые файлы и подтверждение соблюдения ownership.
3. Схему SecurityGate: какие facts откуда берутся и как проверяются.
4. Как доказываются effective Kubernetes RBAC именно для Plan-bound identity.
5. Как проверяются HPA и Deployment preconditions.
6. Где именно в Engine dispatch sequence выполняется финальная revalidation.
7. Подтверждение, что Audit intent failure/ambiguity и gate denial дают ноль adapter calls.
8. Подтверждение, что production mutating allowlist остаётся пустым.
9. Тесты/команды и фактические результаты.
10. Оставшиеся Web/Desktop integration seams и handoff notes для Lane D/E/F.
11. Все ограничения, которые не удалось закрыть, без permissive fallback.
