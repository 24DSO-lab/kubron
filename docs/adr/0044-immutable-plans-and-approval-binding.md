# ADR-0044: Immutable Plans и привязка Approval

- Статус: принято (ретроспективная фиксация согласованной модели)
- Дата: 2026-11-28
- Связано: ADR-0035…0038, ADR-0040…0043; Execution Identity & Durable Operations Design; Executable Platform Architecture Specification

## Контекст

Approval имеет смысл только для конкретного набора действий, целей, полномочий и ограничений. Если после подтверждения меняется target set, policy, identity или Action definition, старое подтверждение не должно переноситься на новую операцию.

## Решение

1. Plan — неизменяемый snapshot конкретного исполнения Operation. Plan содержит:
   - Operation ID/Version и упорядоченный набор Action IDs/Versions;
   - canonical input digest;
   - immutable Target Snapshot и target preconditions;
   - отдельную Execution Identity binding для каждого cluster-scoped sub-run;
   - Actor/Initiator и Trigger как provenance;
   - authorization context и наблюдавшиеся revisions principal, identity, grants, delegation и ownership;
   - Action Catalog Version;
   - Autonomy Policy/Profile revisions и effective decision;
   - approvals required, expiry, risk/budget constraints;
   - ожидаемые postconditions, verification и recovery metadata.
2. Plan не содержит secrets, plaintext credentials, kubeconfig или refresh tokens. Credential binding хранится как opaque reference и version.
3. Plan имеет canonical serialization и версионированный digest algorithm. Digest вычисляется по всем security-relevant полям; порядок элементов нормализуется только там, где семантика Operation явно объявляет порядок незначимым.
4. Plan после commit не редактируется. Любое существенное изменение входов, targets, action version, identity binding, policy, authorization facts или preconditions требует нового Plan.
5. Approval привязывается к точному Plan digest, Target Snapshot, Execution Identity binding, policy revision, risk context и expiry. Approval нельзя перенести на другой Plan или новый набор целей.
6. Approval хранит approver, время, решение, scope и provenance. Для high-risk actions политика может требовать разделения proposer/approver, quorum или дополнительный approval; UI не может ослабить это требование.
7. Approval истекает по времени и может быть отозван. Перед исполнением backend проверяет, что Plan не изменён, approval действителен, actor полномочен, а текущие authorization/policy/target preconditions не запрещают действие.
8. Изменение Plan после approval аннулирует связанные approvals. Новый Plan проходит полный approval workflow заново.
9. Plan Commit и Approval — разные операции: успешный commit фиксирует immutable Plan, но не означает автоматического разрешения на side effect.

## Альтернативы

- Approval только на Operation ID или имя.
- Подтверждение набора целей без фиксации target snapshot.
- Разрешить редактировать Plan после approval.
- Считать Approval бессрочным capability token.

Отклонены из-за риска исполнения неподтверждённого действия или изменения scope после подтверждения.

## Последствия

- Plan digest и schema version должны быть стабильными и тестируемыми.
- Approval storage обязан обеспечивать CAS/atomic state transitions и tenant-scoped reads.
- Перед каждым side effect выполняется повторная проверка approval, identity, authorization, policy и preconditions.
- Plan/Approval audit сохраняет references и revisions, но не секреты.


## Уточнение жизненного цикла Plan и Approval для Phase 3

1. До Commit существует изменяемый Plan Draft/Preview. Он не является durable authorization artifact, не может быть одобрен и не может быть исполнен. Только успешный Commit создаёт durable immutable Plan.
2. Committed Plan неизменяем. Его security-relevant payload включает canonical inputs/digest, target snapshot, Operation/Action versions, Catalog Version, Execution Identity references, инициатора/trigger provenance, полный revision vector, policy decision, risk, approval requirements и expiry constraints. Состояние согласования не переписывает payload Plan.
3. Approval хранится отдельно от Plan и ссылается на точный Plan ID + Plan digest. Approval также фиксирует approver identity, decision time, decision, scope, policy requirements и expiry. Нельзя одобрить только имя операции, Target Group или изменяемую ссылку на selector.
4. Решения approver'ов append-only: approve/reject/revoke/expire — отдельные записи/события, а не перезапись истории. Текущее эффективное состояние выводится из событий и требований quorum/separation-of-duties. Отзыв и истечение не удаляют исходное решение.
5. Любое несовпадение digest, target snapshot, identity binding, policy revision или approval scope делает Approval неприменимым. Для изменённого содержания создаётся новый Plan и требуется новое решение.
6. Approval не является grant, credential, capability token или самостоятельным разрешением на side effect. Он не отменяет повторную authorization/policy/identity/target-precondition проверку перед каждым будущим side effect.
7. Phase 3 может фиксировать и согласовывать Plan, но не запускает его. Run/Step state machine, leases, scheduler, retries и Kubernetes mutations принадлежат последующим фазам ADR-0046/0047 и ADR-0052.
8. Approval requirements определяются backend policy decision и Action risk definition. Клиент не может уменьшить quorum, снять separation-of-duties или подменить approver. Для Action, не требующего approval, отсутствие Approval не считается ошибкой; для Action с обязательным approval — отсутствие полного действующего набора означает запрет будущего исполнения.

## Phase 5 Approval and Assisted execution binding (2026-12-10)

The following requirements refine the existing immutable Plan/Approval contract for restricted mutating Actions without changing the Phase 4 persistence model.

1. Phase 5 permits Assisted execution only. Each Run must result from an explicit authenticated user request against one committed Plan. A policy evaluation, schedule, timer, periodic worker, event or AI recommendation cannot create or authorize a Run. The authenticated requester must be authorized for the exact Plan owner scope.
2. The Approval decision is bound to the exact Plan ID and canonical Plan digest; Target Snapshot ID and digest; complete target identity set; Operation ID/version and ordered Action IDs/versions; tenant/owner scope; initiator and trigger provenance; Plan-bound Execution Identity; credential-binding opaque reference and version; principal/grant/delegation/ownership revision vector; policy revision and effective Assisted decision; risk class, impact, blast-radius and budget context; approval scope, quorum, approver identity and expiry.
3. Kubernetes object identity is the exact tuple `ClusterID + API Group + API Version + Kind + API Resource + Namespace + Name + UID`. For cluster-scoped resources Namespace is explicitly empty. API Resource is never inferred from Kind. UID is mandatory. ResourceVersion is a separate action-specific concurrency precondition and is not substituted for UID.
4. A target name, Kind, selector, label query or mutable Target Group is not an execution identity. Selectors may be resolved before Plan Commit into an immutable snapshot, but execution must not re-resolve or expand them. A target UID change, API Resource change, namespace change, cluster change or ownership change invalidates the Plan's applicability.
5. Approval is not a Kubron permission, technical grant, Kubernetes RBAC grant, credential or capability token. All are independently required. The existing `operate` permission may satisfy the local actor-permission dimension for an Action whose definition requires it; it does not grant technical execution or Kubernetes RBAC.
6. Any change to Plan content requires a new Plan ID/digest and new Approval. Any change to a security-relevant fact (actor authorization, tenant ownership, execution identity, credential binding/version, grant, delegation, policy revision/decision, target identity, target precondition, Action catalog/version, risk or approval state) requires current revalidation and denial when the approved context no longer matches. It must not be silently rebound to the new fact.
7. Approval expiry and append-only revocation are evaluated at Run creation and again before every potential side effect, including the final revalidation after Critical Audit intent. Revocation or expiry before dispatch blocks dispatch. A previously approved Plan cannot be made executable by a new ambient session or a different credential.
8. Kubernetes credentials, kubeconfig, tokens, secret values and plaintext provider credentials never enter Plan, Run, Step, Evidence or Audit. Only opaque binding references and versions may be persisted. Credentials are resolved inside the trusted backend execution context and are never exposed to Web/Desktop clients or Action inputs/results.
9. Autonomy Policy/Profile fields already present in the Plan/revision model remain provenance and security facts. They do not authorize autonomous execution in Phase 5; an effective decision other than explicit Assisted execution is denied.


## Phase 6 Autonomous Plan creation (proposed 2026-12-14)

1. Phase 5 rule remains unchanged: every Phase 5 Assisted Run requires an explicit authenticated user request. This section adds a separate Phase 6 launch path; it does not weaken or reinterpret Phase 5.
2. A Phase 6 Autonomous Plan may be drafted only from an authenticated, registered server-side trigger accepted under ADR-0072. Trigger provenance is immutable input, not authorization or approval.
3. Backend creates a fresh Draft Plan from trusted current facts. Event payload cannot supply executable Action inputs, credentials, Execution Identity, grants, delegation, approval or expanded target scope.
4. The committed Plan pins the trigger source/event identity and digest, exact target snapshot, Action ID/version, execution identity and credential binding versions, full authorization/policy revision vector, per-Action autonomy decision, risk, budgets, time constraints and approval requirements.
5. A new trigger cannot mutate, rebind or reuse a committed Plan with different facts. Plan Commit and digest semantics remain unchanged. A new material decision requires a new Plan and new digest.
6. A trigger does not create an Approval. If the effective Policy or Action contract requires approval, the Autonomous Run remains blocked until the existing exact-Plan Approval requirements are satisfied.
7. Trigger ingestion, Plan creation and Run creation use tenant-scoped durable idempotency. An ambiguous response is resolved using the same key; it must never be retried with a replacement key to create a second logical launch.
