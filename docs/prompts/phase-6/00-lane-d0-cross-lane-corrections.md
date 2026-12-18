# Phase 6 — Lane D0: Cross-lane correction and contract alignment (A/B/C)

## Назначение

D0 — обязательный corrective/integration lane перед началом Lane D. Он закрывает выявленные разрывы между уже реализованными Lane A, B и C и атомарной PostgreSQL dispatch boundary, не переписывая их домены и не создавая параллельные подсистемы.

D0 не является новым execution engine и не реализует Autonomous dispatch. Его результат — исправленные A/B/C ports, persistence/evidence contracts, transaction-aware APIs, тесты и handoff, после которых Lane D может реализовать одну согласованную dispatch transaction.

Основа: Accepted ADR-0072/0073, `01-implementation-contract.md`, фактический код A/B/C на актуальном `refactor`, а также этот D0 contract.

## 1. Входные условия и аудит

До изменений зафиксировать:
- base SHA `refactor`;
- точные merge/head SHAs Lane A (#389), Lane B (#391), Lane C (#390);
- фактические public interfaces и transaction boundaries;
- активные/proposal migrations, не меняя их расположение и не назначая финальные номера;
- текущие тесты и uncovered invariants.

Сверить реализации, а не только PR descriptions:
- A: `internal/trigger/**`, `internal/pgstore/trigger.go`, ingress composition;
- B: `internal/autonomy/**`, `internal/pgstore/budget.go`, target-group evidence и time-window code;
- C: `internal/autonomy/controls_service.go`, `dispatch_controls.go`, `internal/pgstore/autonomy_controls.go`;
- shared: `internal/target.TargetIdentity`, `internal/pgstore.Store`, Critical Audit и organization revision fence.

Если реальный код не соответствует описанию, handoff должен называть точный path/symbol/behavior и тест, а не повторять старое утверждение.

## 2. Lane A — durable source/mapping provenance

### 2.1 Revision semantics

В текущей модели Action mappings являются частью `trigger.Source`; `MutationDigest` сериализует полный Source, включая mappings, а Source имеет monotonic `Revision`. Поэтому D0 НЕ должен вводить отдельный MappingRevision только ради наличия отдельного поля.

Нормативное правило:
- любое изменение Source, AllowedEvents, Principal, authentication binding, lifecycle state или Action mapping увеличивает Source.Revision;
- mapping остаётся в том же revision domain, пока не станет независимо хранимой/изменяемой сущностью;
- если в ходе D0 аудит докажет, что mapping меняется независимо от Source, тогда ввести отдельный monotonic MappingRevision с собственным CAS и audit; иначе отдельную ревизию не создавать.

### 2.2 Processing snapshot и receipt

Сейчас authenticated Trigger несёт SourceRevision, но durable Receipt/processing context должен сохранять и связывать с dedup key:
- SourceID + OrganizationID + TriggerID + PayloadDigest;
- SourceRevision, на которой событие было аутентифицировано;
- canonical digest текущего Action mapping (либо MappingRevision, только если mapping стал отдельной сущностью);
- source principal reference и безопасные provenance references;
- receipt fencing epoch/lease.

Расширить durable receipt или добавить типизированный processing snapshot так, чтобы после рестарта процессор мог восстановить эти данные без доверия к повторно присланному payload.

Перед Plan creation процессор обязан перечитать Source из authoritative registry и проверить:
- source всё ещё enabled и не revoked;
- Organization, SourceID и principal совпадают;
- SourceRevision совпадает с revision, на которой событие было принято;
- mapping digest/revision совпадает;
- Critical Audit outcome source mutation подтверждён как `CriticalSucceeded`.

Любое изменение/отзыв после приёма события означает reject/deny для этого processing attempt; нельзя автоматически применять новое mapping к старому событию. Повторный приём события с тем же dedup key не должен обновлять исходную provenance.

### 2.3 API/handoff

Предоставить Lane E/D типизированный processing context, содержащий authenticated Trigger, durable Receipt, source/mapping revision evidence, principal reference и receipt fencing epoch. Не отдавать наружу mutable Source pointer/map и не позволять клиенту подменить эти значения.

Не добавлять произвольный trigger payload в receipt, logs или Plan. Сохранять только разрешённые поля и digest.

### 2.4 Tests

Обязательны:
- source mutation между Accept и Claim/processing;
- mapping change между Accept и Plan creation;
- revoke/disable между Accept и Plan creation;
- одинаковый dedup key после source mutation;
- receipt recovery после restart;
- concurrent Claim с fencing takeover;
- tenant-crossing KeyID и source principal;
- ambiguous receipt write/readback.

## 3. Lane B — Budget lifecycle and transaction-aware operations

### 3.1 Dimension-specific accounting

Не смешивать состояния разных budget dimensions.

- **Action dispatch/attempt counter:** потребляется ровно один раз в той же транзакции, которая фиксирует успешный dispatch boundary для конкретного Attempt. Это учёт попытки; после committed boundary он не возвращается автоматически при Unknown.
- **Concurrent Run capacity:** резервируется атомарно при создании/постановке Run в исполняемое состояние и освобождается только после подтверждённого terminal settlement.
- **Unique target / blast-radius / frequency dimensions:** учитываются по собственным idempotency и window semantics; повтор того же Plan/Run/Step/Attempt не должен удваивать учёт.
- **Unknown external outcome:** Attempt counter остаётся consumed, поскольку boundary уже committed. Concurrent-capacity и иные удерживаемые reservations переходят в HeldUnknown, если их dimension semantics требуют удержания. HeldUnknown не является универсальной заменой Consumed.

Не переводить уже consumed Attempt counter в HeldUnknown и не освобождать capacity только потому, что worker получил timeout.

### 3.2 Transaction-aware API

Lane B должен предоставить методы, которые принимают caller-owned PostgreSQL transaction и никогда не открывают nested transaction:
- lock/read authoritative reservation rows;
- validate reservation key, owner scope, Plan ID+digest, Run/Step/Attempt, Budget ID/revision/dimension, Action ID/version, full TargetIdentity digest;
- perform idempotent consume/hold transition;
- return a typed result that distinguishes fresh transition from replay;
- expose a deterministic settlement/readback path for reconciliation.

Существующие автономные методы могут оставаться для других use cases, но должны делегировать общей tx-local реализации. Не передавать `pgx.Tx` в Engine/domain ports; транзакцию владеет PostgreSQL repository.

### 3.3 Reservation timing

Attempt reservation создаётся только после появления durable Run/Step/Attempt identity и до dispatch boundary. Reservation key неизменно привязывает конкретный Attempt. Если Attempt ID ещё не создан, нельзя резервировать «на будущее» по Step ID и затем незаметно переиспользовать запись для другого Attempt.

Если существующий lifecycle не позволяет безопасно создать reservation до boundary, D0 должен предложить explicit recoverable reservation protocol с fencing/idempotency и зафиксировать transaction split. Best-effort последовательность независимых writes запрещена.

### 3.4 Tests

Проверить:
- concurrent last-unit reservations;
- duplicate reservation/consume;
- different Attempt on same Step;
- Attempt counter + Step boundary rollback;
- Unknown after committed boundary;
- terminal settlement and concurrent capacity release;
- ambiguous DB commit/readback;
- cross-tenant/owner/Action/Target digest substitution;
- retries do not double count;
- no nested transaction/deadlock.

## 4. Lane C — transaction lock contract and StopCriteria coordination

### 4.1 Existing dispatch guard

Сохранить `GuardDispatchTx(ctx, tx, facts, expected, trust)` как единственную финальную Kill Switch/Rollout guard. Она:
- принимает caller-owned tx;
- не открывает/не commit-ит транзакцию;
- захватывает все applicable control scopes, включая отсутствующие строки;
- использует установленный lock order Deployment/Global → Organization → Cluster → Action → Rollout;
- проверяет полный snapshot, expected ControlsProof, Critical Audit disable evidence и server-owned DispatchAuditTrust;
- fail-closed при timeout, mismatch, missing evidence или storage error.

D0 не ослабляет `DispatchAuditTrust` и не выводит DeploymentAuditOrganizationID из запроса, trigger или actor.

### 4.2 Outcome writer lock API

Для фактического StopCriteria нужен отдельный lock-only API, например `LockRolloutOutcomeTx(ctx, tx, scope)`, который:
- захватывает тот же canonical rollout advisory lock, который использует dispatch guard;
- не выполняет Kill Switch evaluation и не запрещает запись результата из-за активного Kill Switch;
- не открывает собственную транзакцию;
- вызывается outcome writer ДО Run/Step row locks и до изменения durable outcome;
- не использует полный `GuardDispatchTx` при записи результата.

Это необходимо, чтобы активный Kill Switch блокировал следующие side effects, но никогда не мешал сохранить уже полученный результат/Unknown.

Все outcome writers, включая normal terminal completion, Failed, Unknown и reconciliation, должны сериализоваться с dispatch по rollout scope. Не использовать in-memory counters.

### 4.3 StopCriteria semantics

В Phase 6 единица подсчёта — terminal Step, а не Attempt:
- один Step учитывается не более одного раза;
- повторные Attempts одного Step не увеличивают Failed/Unknown counters повторно;
- terminal Failed Step учитывается в `MaxFailedSteps`;
- terminal Unknown Step учитывается в `MaxUnknownOutcomes`;
- промежуточные retry/lease states не считаются terminal outcome;
- окно `WindowSeconds` рассчитывается по UTC timestamp из PostgreSQL и полуоткрытому интервалу `(now - window, now]`;
- outcome запись и dispatch admission сериализуются на том же rollout advisory lock.

При достижении threshold следующая dispatch boundary для соответствующего Deployment/Organization/Cluster/rollout revision должна быть запрещена. Если outcome facts неполны, недоступны, не имеют подтверждённой revision binding или не могут быть прочитаны под нужным lock — deny.

Не активировать/деактивировать Kill Switch автоматически и не выполнять rollback. Durable rollout stop state должен быть однозначным, monotonic и проверяться на следующей boundary.

## 5. Общая transaction и revision-fence совместимость

D0 не реализует саму Lane D transaction, но обязан обеспечить её реальные предпосылки.

1. `GuardDispatchTx` — первый класс lock acquisition внутри dispatch tx. Ни Budget, Run, Step, Plan или security-row locks до него.
2. После control advisory locks dispatch tx берёт Organization revision fence `FOR SHARE`.
3. Под этим fence повторно валидируются точные revisions committed Plan: Policy/Profile/Binding, membership/team/authorization, ownership/catalog/target group, credential/identity/grant/delegation и иные security facts, которые действительно входят в Plan vector.
4. Любой writer этих facts должен брать тот же Organization fence `FOR UPDATE` до изменения. Если конкретный writer не использует этот fence, D0 должен либо подключить его к fence, либо определить отдельную tx-local row/version lock; нельзя заявлять, что общий fence защищает неохваченный источник.
5. Затем Budget reservation locks, затем Run → Step → Attempt locks. Существующий Run/Step lock order, lease/fencing, cancellation и CAS semantics сохраняются.
6. DB `clock_timestamp()` считывается после получения всех блокировок, влияющих на решение. Time Window проверяется непосредственно перед Step CAS/commit.
7. Вся dispatch boundary использует один `pgx.Tx`. Ни один участник не открывает nested transaction.
8. Не держать DB tx открытой во время внешнего Kubernetes/API вызова.

External Kubernetes RBAC/credential provider state не может быть заблокирован PostgreSQL fence. Его freshness contract должен быть явно указан (fresh read/preflight immediately before boundary, bounded age, exact principal/cluster/action binding); если источник недоступен или freshness не доказана — deny. Не заявлять, что DB transaction атомарна с внешним Kubernetes RBAC.

## 6. Lock order and deadlock review

Единый обязательный порядок:
1. Lane C advisory scopes: Deployment/Global → Organization → Cluster → Action → Rollout.
2. Organization revision fence.
3. Budget reservation/counter rows.
4. Run row.
5. Step row.
6. Attempt/dispatch receipt rows.
7. DB clock read and final time/StopCriteria evaluation; then CAS/evidence writes.

Outcome writers берут rollout advisory lock ДО Run/Step/Attempt locks и не пытаются позднее получить более ранний lock class. Settlement/reconciliation writers должны соблюдать совместимый порядок; если им нужен новый lock class, сначала пересмотреть общий порядок и доказать отсутствие циклов.

## 7. Запрещено

- Новая автономная policy evaluator, Run engine, revision coordinator, budget ledger или audit journal.
- Вызов Runner/Kubernetes до подтверждённого dispatch transaction commit.
- Повторный Runner.Invoke при replay или ambiguous commit readback.
- Использование stale pre-read Step/Attempt как authoritative transition input.
- Nested transaction или разнесение Kill Switch guard, Budget consume и Step CAS по разным транзакциям.
- Вызов полного GuardDispatchTx из outcome writer.
- In-memory StopCriteria counters.
- Изменение Production Action allowlist; она остаётся пустой.
- Перенос SQL proposals в active migrations или назначение migration numbers; это Lane E после общего migration inventory. Исключение, санкционированное владельцем репозитория: активные миграции `0032_revision_fence_truncate` (G-1), `0033_immutable_evidence_truncate` (G-2) и `0034_immutable_rollout_binding` (D0 P1); Trigger Ingress остаётся proposal `0035`.
- Ослабление manual Phase 5 CreateRun, approval, grants/delegations, RBAC, Critical Audit, leases/fencing или cancellation.

## 8. Deliverables and acceptance

D0 deliverables:
1. исправленные A/B/C APIs/implementation и тесты в их ownership boundaries;
2. D0 handoff с фактическими interface signatures, lock order, transaction ownership, reservation lifecycle, source/mapping revision semantics и StopCriteria semantics;
3. обновлённые A/B/C prompts/handoffs;
4. миграционные proposals без включения в active sequence;
5. dependency matrix с exact SHAs и evidence.

Acceptance:
- A processing context сохраняет SourceRevision + mapping digest/revision и не применяет изменённое mapping к ранее принятому событию;
- B имеет caller-tx consume/settlement и dimension-specific Consumed/HeldUnknown semantics;
- C имеет lock-only rollout outcome API, а dispatch/outcome writers сериализуются без deadlock;
- all source writers and revision facts used by dispatch имеют доказанный fence/row-lock contract;
- PostgreSQL tests используют независимые connections для конкурентных сценариев;
- no production Autonomous dispatch and no allowlist change;
- Lane D can consume these contracts without inventing types or crossing ownership boundaries.

Результат — отдельный PR в `refactor`, Draft до независимого review. Не начинать Lane D implementation до merge D0 и заморозки A/B/C ports.

## 9. Sign-off

Сохранять реальное авторство. Для каждого нового коммита Vadim добавляет после пустой строки:

`Signed-off-by: Vadim <vmilyash@mts.ru>`

Для коммитов других разработчиков сохранять их собственные sign-off; не переписывать чужую историю.
