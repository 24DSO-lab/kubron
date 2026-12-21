# Phase 6 — Lane D: Atomic Autonomous Plan/Run/SecurityGate Integration

## Цель и роль

Lane D интегрирует принятые контракты A/B/C в существующий Plan → Run → Step → SecurityGate → Critical Audit → dispatch → verification/reconciliation path.

Это центральная implementation lane Phase 6. Lane D не создаёт новый execution engine, policy evaluator, Run state machine, revision coordinator, budget ledger или audit journal.

**Обязательное условие старта:** Lane D начинает dispatch implementation только после merge Lane D0 в `refactor`. В preflight указать exact merge/head SHA D0 и exact API signatures A/B/C. Старые копии интерфейсов из отдельных PR не являются основанием для реализации.

Основа: Accepted ADR-0072/0073, `01-implementation-contract.md` §§3, 5, 9–16 и Lane D0 contract.

## Владение

Lane D владеет только:
- `internal/plan/**`: versioned Autonomous provenance, trusted Plan facts и legacy digest compatibility;
- `internal/run/**`: отдельный Autonomous Run creation service/command при сохранении manual-only CreateRun;
- `internal/run/engine/securitygate/**`: Phase 6 trusted facts и SecurityGate;
- `internal/run/engine/engine.go`, `types.go`, `domainrepo/**`: atomic dispatch boundary и интеграция Budget/Controls;
- соответствующие PostgreSQL Run/Plan repository paths и тесты в согласованных ownership boundaries.

Lane D не реализует source registry/inbox (A), Budget persistence/time evaluator (B), Kill Switch/Rollout persistence (C), Web composition/API/workers/migration integration (E) или Desktop UI (F). Если API D0 недостаточно, остановить конкретный integration point и оформить typed interface request владельцу; не копировать реализацию и не обходить проверку.

## 0. Preflight

До кода:
1. Проверить, что D0 merged и A/B/C ports frozen.
2. Зафиксировать таблицу: concern → exact interface/signature → owning package → transaction ownership → merge SHA → tests.
3. Сохранить активные D0 migrations `0032_revision_fence_truncate`, `0033_immutable_evidence_truncate` и `0034_immutable_rollout_binding`. Не активировать и не перенумеровывать proposals A/B/C самостоятельно; `0035_trigger_ingress` и оставшиеся proposals остаются в зоне интеграции Lane E. Lane E отвечает за итоговую последовательность и allocation новых migration numbers после анализа полного набора.
4. Повторно проверить что Production Action allowlist пуст и `kubernetes.deployment.scale@1` не включён.
5. Если D0 handoff, implementation или tests расходятся, исправить зависимость через D0 owner; не принимать предположения.

## Основной flow

Trusted Source Event → Authentication → Durable Deduplication/Receipt → Immutable Source/Mapping Snapshot → Trusted Target Resolution → Fresh Draft Plan → Policy Evaluation → Immutable Plan Commit → Durable Autonomous Run → Existing Run/Step Engine → SecurityGate → Critical Audit Intent → Final Security Revalidation → Atomic PostgreSQL Dispatch Boundary → External Action → Independent Verification → Critical Audit Outcome → Dimension-specific Budget Settlement/Reconciliation.

Trigger — только повод повторно оценить актуальные trusted facts. Он не является permission, capability, approval, credential, Action input или Execution Identity.

## 1. Autonomous Plan provenance

Реализовать versioned Autonomous provenance, сохраняемую под Plan digest:
- Source ID/type, Organization, SourceRevision и MappingDigest (mappings входят в `trigger.Source`, поэтому SourceRevision покрывает их изменения; отдельный MappingRevision не вводить, пока mappings не станут самостоятельной сущностью);
- Trigger ID, event type/version, ObservedAt, CorrelationID, PayloadDigest;
- source principal и processor principal как отдельные typed references;
- receipt ID, receipt digest/state и fencing provenance;
- exact tenant owner и trusted deployment/cluster binding;
- exact TargetIdentity (8 полей) и target snapshot/digest;
- exact Action ID/version и normalized input digest;
- per-Action Execution Identity и credential binding reference/version;
- Policy/Profile/Binding revisions и explicit per-Action Autonomous decision;
- полный authorization/security revision vector;
- Budget policy references/revisions/effective limits;
- Time Window rule reference/revision, IANA timezone и embedded tzdata provenance;
- Rollout revision/stage и exact Canary target identity, если применимо;
- required approvals и существующий Plan expiry.

Не перегружать Initiator, RequestedBy или legacy Provenance поля несовместимой семантикой. Source Principal, Trigger Processor Principal и Execution Identity независимы.

Сохранить byte-for-byte legacy Plan digest/canonicalization. Для Autonomous provenance — явная schema/canonicalization version. Не мигрировать и не переинтерпретировать исторические Plans. Неизвестная/частичная provenance, digest mismatch или missing revision — deny.

Plan строится только через существующий trusted facts resolver и обычный Draft → Commit flow. Commit сохраняет существующие approval binding, target ownership, revision vector, expiry и idempotency guarantees. Один trigger создаёт не более одного Plan на один exact target. Multi-target/cross-cluster orchestration не добавлять.

## 2. Отдельное Autonomous Run creation

Добавить отдельную typed server-side application command/service, принимающую:
- durable Trigger receipt из A;
- D0 immutable processing snapshot с SourceRevision/mapping digest/principal/fencing;
- committed Autonomous Plan ID + exact digest;
- trusted processor principal из server composition;
- tenant-scoped deterministic idempotency key.

Требования:
1. Существующий manual CreateRun остаётся manual-only и продолжает отклонять Autonomous trigger kind.
2. Не создавать общий RPC/API, где клиент может передать `TriggerKind=autonomous`.
3. Повторно проверить receipt, Source/mapping revision, Plan digest, tenant, expiry, approvals и Action Catalog.
4. Использовать тот же Run domain factory и RunRepository transaction: Run + полный ordered Step manifest + manifest digest + idempotency receipt.
5. Тот же ключ и тот же digest возвращает существующий Run; тот же ключ с другим digest — security conflict.
6. Ambiguous Run creation разрешается readback по тому же ключу; новый ключ не генерировать.
7. Source principal — provenance, processor principal — processing actor, Execution Identity — отдельная execution identity. Никакого impersonation interactive user.

## 3. SecurityGate и trusted facts

Аддитивно расширить существующий SecurityGate. Перед каждым side effect подтвердить:
- committed immutable Plan ID+digest и Run/Step/Attempt binding;
- tenant ownership, deployment/cluster ownership и server-resolved target;
- exact built-in Action ID/version и production allowlist membership;
- explicit Autonomous Policy/Profile/Binding decision и актуальные revisions;
- Grant/Delegation и membership/team authorization;
- Source state/SourceRevision, MappingDigest, receipt fencing и processor principal authorization;
- per-Action Execution Identity, credential binding и Kubernetes RBAC;
- обязательные Approval и approval binding;
- exact eight-field TargetIdentity, UID и свежие action-specific preconditions;
- Budget rules/revisions и reservation для точного Attempt;
- Time Window rules/revision и deterministic timezone semantics;
- Rollout revision/stage/target и StopCriteria status;
- lease/fencing, cancellation и durable Critical Audit intent;
- актуальные revisions всех security-relevant facts.

Отсутствие Policy означает Observe/deny. Autonomous не отменяет mandatory Approval. Не использовать Assisted fallback. Не брать security facts из trigger payload или mutable UI state. Любые unknown, stale, unavailable, ambiguous, partial или mismatched facts — deny.

External Kubernetes RBAC/credential provider не входит в PostgreSQL fence. Использовать D0 freshness contract: fresh authoritative check непосредственно перед dispatch, bounded age, exact principal/cluster/action binding. Если provider недоступен или freshness не доказана — deny. Не утверждать, что PostgreSQL transaction атомарна с Kubernetes RBAC.

## 4. Единственная atomic PostgreSQL dispatch boundary

### 4.1 Port boundary

Добавить специализированный порт в Run repository/domain boundary, например:

```go
type AtomicDispatchBoundaryRepository interface {
    CommitDispatchBoundary(context.Context, DispatchBoundaryCommand) (DispatchBoundaryResult, error)
}
```

Имена можно адаптировать к существующим conventions, но контракт обязателен:
- Engine/domain не получает `pgx.Tx`;
- PostgreSQL repository владеет ровно одной транзакцией;
- command содержит stable idempotency/receipt key и trusted identifiers, но не stale Step/Attempt snapshots как authoritative input;
- result различает newly committed boundary и replay/readback;
- only a newly committed boundary result may authorize the current Engine invocation.

### 4.2 Authoritative reads under locks

Текущий pre-read Step/Attempt в domainrepo не может быть источником transition values для atomic path. Внутри одной transaction после нужных locks перечитать authoritative Run, Step и Attempt и заново проверить:
- Run/Step ownership и binding;
- current Step state/version;
- Attempt identity/state;
- lease owner, lease expiry и fencing token;
- cancellation state;
- Plan ID/digest, Action ID/version и exact target binding.

Переход строить на этих locked records. Нельзя передавать в transaction заранее собранный Step transition, основанный на устаревшем pre-read. Сохранить существующий доменный Step transition/CAS semantics через общий tx-local helper; существующий `TransitionStep` должен делегировать этому helper внутри своей обычной транзакции.

### 4.3 Required transaction order

В одной PostgreSQL transaction, использующей тот же `pgstore.Store`/pool и consistency domain:

1. Начать tx и настроить bounded lock/statement timeouts.
2. Вызвать Lane C `GuardDispatchTx(ctx, tx, facts, expectedControlsProof, dispatchAuditTrust)` первым lock class. Он захватывает все применимые control advisory locks в порядке Deployment/Global → Organization → Cluster → Action → Rollout, включая отсутствующие строки.
3. Захватить Organization revision fence `FOR SHARE`.
4. Выполнить tx-bound `ValidateForExecutionTx` / эквивалентную повторную проверку Plan revision vector, ownership и committed digest. Не вызывать метод, который открывает отдельный REPEATABLE READ transaction.
5. Заблокировать и проверить Budget reservation/counter rows; выполнить transaction-aware consume/hold через Lane B API.
6. Заблокировать Run → Step → Attempt/dispatch receipt в существующем порядке; перечитать их и проверить lease/fencing/cancellation/CAS.
7. Взять `SELECT clock_timestamp()` после всех decision-relevant locks.
8. Проверить Time Window и StopCriteria на этом DB instant. Любая stale/unavailable/incomplete result — rollback/deny.
9. Сохранить dimension-specific Budget transition, fenced Step CAS, durable dispatch receipt и evidence в этой же transaction.
10. Commit.

Все перечисленные операции должны использовать один tx. Ни один participant не открывает nested transaction. При ошибке любой стадии — rollback, Runner не вызывается.

### 4.4 Revision fence coverage

Organization `FOR SHARE` fence полезен только если каждый relevant writer берёт тот же fence `FOR UPDATE` до mutation. Lane D должен проверить фактическое покрытие всех источников Plan revision vector:
- membership/team/authorization, grants/delegations;
- cluster ownership/catalog/target and TargetGroup;
- Policy/Profile/Binding;
- technical identity, credential binding/credential;
- Action Catalog and other security-relevant records.

Для каждого источника указать writer path, lock/fence и tx-local validation. Если writer не защищён Organization fence, использовать явный row/version lock в той же transaction либо fail closed. Нельзя объявлять полный fence на основании одного aggregate revision counter.

### 4.5 Budget semantics

Использовать только D0 Lane B interfaces:
- Attempt reservation key включает Organization/OwnerScope, Plan ID+digest, Run, Step, Attempt, Budget ID/revision/dimension, exact Action ID/version и digest полного TargetIdentity.
- Action attempt counter становится Consumed в transaction dispatch boundary. После committed boundary он не превращается в HeldUnknown.
- Concurrent Run capacity и другие удерживаемые dimensions освобождаются только после подтверждённого terminal settlement.
- Unknown external outcome сохраняет attempt consumption и переводит только подходящие held dimensions в HeldUnknown.
- Consume/settlement idempotent per reservation/Attempt. Replay не удваивает consume/release.
- Неизвестный storage/commit outcome не даёт разрешения на dispatch; readback только по тому же key.

### 4.6 StopCriteria

Использовать D0 semantics:
- unit = terminal Step, not Attempt;
- Step учитывается один раз независимо от количества Attempts;
- Failed/Unknown terminal outcomes сохраняются durable;
- outcome writer захватывает Lane C lock-only rollout advisory lock ДО Run/Step/Attempt locks;
- dispatch guard держит тот же rollout lock при проверке counters и admission;
- outcome writer не вызывает полный GuardDispatchTx, поэтому active Kill Switch не блокирует запись результата;
- window = `(now - WindowSeconds, now]` по PostgreSQL UTC timestamp после lock acquisition;
- threshold reached или неполные/unavailable outcome facts запрещают следующую boundary.

Не выполнять автоматический rollback и не пытаться отменить уже отправленный внешний запрос.

### 4.7 Dispatch evidence

Сохранить в существующем Attempt/Step/receipt model (или согласованном durable extension):
- command/receipt key и exact Attempt ID;
- Plan ID+digest, Run ID, Step ID;
- Action ID/version и full TargetIdentity/digest;
- verified source/mapping revisions and receipt fencing;
- ControlsProof and exact control revisions;
- security revision vector/digest and organization fence revision;
- Budget reservation IDs/dimension transitions;
- DB boundary timestamp and timezone/tzdata rule version;
- lease owner/fencing token and Step CAS version;
- Critical Audit intent reference.

Evidence immutable после commit; не включать secrets/raw trigger payload.

## 5. Replay, crash recovery and ambiguous outcomes

Это отдельный security contract.

1. Только результат **fresh successful commit**, возвращённый текущим вызовом repository, может разрешить Runner.Invoke.
2. Existing command receipt/replayed boundary возвращает replay result и никогда не вызывает Runner повторно.
3. Потерянный ответ после DB commit разрешается чтением по тому же command key на authoritative primary. Readback не является новым dispatch authorization.
4. Если невозможно однозначно установить, что boundary transaction не commit-илась, не повторять внешний вызов. Сохранить/перевести execution в Unknown и использовать существующую reconciliation.
5. Crash после commit boundary, но до Runner.Invoke, также не является разрешением на blind re-invoke. Recovery должен определить outcome по существующим durable marker/evidence и безопасно оставить Unknown, если факт отсутствия side effect не доказан.
6. Timeout/connection loss во время внешнего вызова — Unknown. Не генерировать новый Attempt/command key и не повторять Runner автоматически.
7. Reconciliation может разрешить повтор только при существующем action-specific proof, что внешний side effect точно не был отправлен/не произошёл, и через существующий ADR-0047 путь.

Не обещать exactly-once внешнее выполнение. Гарантия — at-least-once trigger delivery + durable idempotency + fail-closed dispatch recovery.

## 6. Critical Audit and external side effect

Сохранить существующий ADR-0038 protocol:
- Critical Audit intent должен быть durable и однозначно подтверждён до dispatch boundary;
- Audit trust/Organization binding для Global/server-owned controls поступает из server composition;
- audit outcome/settlement записываются после внешнего результата;
- active Kill Switch не препятствует фиксации outcome/reconciliation;
- неизвестный audit outcome не трактуется как success;
- Kubernetes/API вызов выполняется только после DB commit и вне открытой транзакции.

## 7. Тесты — обязательные

### Transaction and lock behavior
- GuardDispatchTx, Organization fence, Budget consume, Run/Step/Attempt CAS и dispatch receipt — один tx/один commit.
- Ошибка на каждом шаге вызывает rollback всех изменений и Runner не вызывается.
- Независимые PostgreSQL connections: Kill Switch activation vs dispatch; Rollout outcome vs next dispatch; policy/revision writer vs dispatch; budget last-unit race.
- Lock timeout и deadlock regression tests.
- Все authoritative Step/Attempt values перечитываются под locks.

### Replay and recovery
- fresh commit вызывает Runner один раз;
- duplicate/replay receipt не вызывает Runner;
- lost commit response/readback не вызывает Runner;
- crash after boundary before invoke не вызывает blind retry;
- ambiguous external outcome остаётся Unknown;
- recovery не создаёт новый Attempt/command key и не вызывает duplicate side effect без proof.

### Security
- stale/missing source/mapping revision;
- revoked/disabled Source после Accept;
- stale Policy/Profile/Binding/authorization/credential/ownership/TargetGroup;
- wrong Plan digest/Action version/Target UID;
- missing Approval/Grant/Delegation/RBAC;
- active Kill Switch, stale ControlsProof, wrong DispatchAuditTrust;
- Observe-only, rollout denial, StopCriteria threshold;
- Budget exhaustion, duplicate consume, dimension-specific HeldUnknown;
- closed Time Window while waiting for locks;
- stale lease/fencing and cancellation race.

### Compatibility
- legacy Plan digests remain byte-for-byte valid;
- manual Phase 5 CreateRun behavior unchanged;
- existing Run/Step lifecycle, verification, reconciliation and Critical Audit tests pass;
- production Action allowlist remains empty.

## 8. Deliverables and ownership

Deliver:
1. code and tests in Lane D ownership only;
2. exact public interface changes and compatibility notes;
3. transaction/lock sequence diagram and evidence map;
4. revision-fence coverage matrix for every Plan revision source;
5. replay/ambiguous commit state machine;
6. CI evidence for exact candidate SHA.

Do not edit A/B/C internals to bypass ownership. Any required API change returns to D0 owner. Do not edit Lane E/F code or assign migration numbers.

## 9. Sign-off

Сохранять авторство: каждый автор использует собственный sign-off. Для коммитов, созданных Vadim, после пустой строки добавлять:

`Signed-off-by: Vadim <vmilyash@mts.ru>`

Для коммитов других разработчиков сохранять их собственные подписи; не добавлять подпись Vadim от их имени и не переписывать чужую историю.
