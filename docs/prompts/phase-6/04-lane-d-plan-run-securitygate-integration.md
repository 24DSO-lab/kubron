# Phase 6 — Prompt 5: Lane D — Autonomous Plan/Run/SecurityGate Integration

## Цель и границы

Интегрировать замороженные контракты Lane A (Trusted Trigger), Lane B (Budget/Time), Lane C (Kill Switch/Rollout) в существующие Plan/Run/SecurityGate и Run Engine.

Это центральная интеграционная задача Phase 6. Lane D владеет только областями, закреплёнными за ним в Implementation Contract §5:

- `internal/plan/**`: versioned Autonomous provenance, trusted Plan facts и совместимость digest;
- `internal/run/**`: отдельный Autonomous Run creation service/command при сохранении manual-only CreateRun;
- `internal/run/engine/securitygate/**`: Phase 6 security facts;
- `internal/run/engine/engine.go`, `types.go`, `domainrepo/**`: budget handoff и атомарная dispatch boundary;
- общие engine contract/integration tests.

Lane D НЕ реализует source registry/inbox (A), Budget persistence/time evaluator (B), Kill Switch/Rollout persistence/services (C), Web composition/workers/API composition (E) или Desktop UI (F). Не редактировать чужие lane-owned файлы без согласования integration owner. Использовать фактические интерфейсы A/B/C на актуальном `refactor`; не создавать параллельные типы или реализации.

Основа: ADR-0042, 0044, 0045, 0046, 0047, 0056, 0057, 0062, 0068, 0071, 0072, 0073 и принятый `01-implementation-contract.md`.

## Зависимости и preflight перед началом

До кода:

1. Проверить, что PR/изменения Lane A, B и C интегрированы в актуальный `refactor`, а их порты и модели заморожены.
2. Прочитать актуальные A/B/C handoff, особенно:
   - Trigger receipt, source revocation и mapping revisions;
   - BudgetRepository, ReservationCommand/Receipt/Settlement, `HeldUnknown`, exact TargetIdentity и TargetGroupEvidence;
   - `GuardDispatchTx`, `DispatchFacts`, `ControlsProof`, `DispatchAuditTrust`, Global audit Organization binding и rollout contract.
3. Повторно сверить `01-implementation-contract.md` §3, §5, §9–§15. При расхождении implementation contract/ADR имеет приоритет; не разрешать архитектурные противоречия догадкой.
4. Зафиксировать в PR краткую таблицу фактических интерфейсов/владельцев и commit SHAs A/B/C.

Если dependency ещё не merged/frozen — не начинать dispatch integration на старых копиях интерфейсов. Подготовить независимые Plan/provenance изменения, если они не зависят от этих портов, и явно обозначить блокирующую зависимость.

## Основной flow

Trusted Source Event → Authentication → Durable Deduplication/Receipt → Trusted Target Resolution → Fresh Draft Plan → Policy Evaluation → Immutable Plan Commit → Durable Autonomous Run → Existing Run/Step Engine → SecurityGate → Critical Audit Intent → Final Security Revalidation → Atomic Dispatch Boundary → External Action → Independent Verification → Critical Audit Outcome → Budget Settlement/Reconciliation.

Прямого Trigger → Action/Kubernetes dispatch быть не должно. Trigger является только поводом заново оценить актуальные trusted facts, но не разрешением.

## 1. Autonomous Plan provenance и compatibility

Реализовать versioned Autonomous provenance строго по Implementation Contract §3.5:

- source ID/type и registry revision;
- trigger ID, event type/version, observed time, correlation ID, payload digest;
- отдельные source principal и processor principal references;
- tenant owner;
- exact target snapshot/digest;
- exact Action ID/version и normalized input digests;
- Execution Identity и credential binding reference/version;
- Policy/Profile/Binding revisions и per-Action autonomy decisions;
- authorization revision vector;
- budget references/revisions/effective limits;
- time-window rule reference/revision, IANA timezone и pinned tzdata provenance;
- rollout revision и exact Canary target identity, если применимо;
- required approvals и существующий Plan expiry.

Не перегружать `Initiator`, `RequestedBy` или интерактивного пользователя ролью source/processor/execution identity. Эти три identity независимы и типизированы.

Сохранить byte-for-byte совместимость legacy Plan digest/canonicalization. Для Autonomous provenance использовать явную версию схемы/каноникализации. Не переписывать исторические Plan payloads и не переинтерпретировать старые digest. Неполная/неизвестная Autonomous provenance — deny.

Plan строится только через существующий trusted facts resolver и обычный Draft → Commit flow. Commit обязан проверить полный revision vector, ownership, target snapshot и текущие Policy/authorization facts через существующий fence. Не вводить отдельный AutonomousPlan aggregate или второй revision coordinator.

Один trigger в Phase 6 создаёт не более одного Plan на один exact target. Multi-target/cross-cluster orchestration не добавлять.

## 2. Отдельное Autonomous Run creation

Создать отдельную типизированную server-side application command/service, принимающую только:

- валидный durable Trigger receipt из Lane A;
- точный committed immutable Autonomous Plan ID + digest;
- доверенные source/mapping revisions и tenant ownership;
- processor principal из server composition;
- детерминированный tenant-scoped idempotency key.

Требования:

1. Не открывать общий RPC/API, где клиент может передать `TriggerKind=autonomous`.
2. Не менять существующий Phase 4/5 manual CreateRun authorization. Manual CreateRun остаётся manual-only и продолжает отклонять Autonomous trigger kind.
3. Использовать тот же Run domain factory и тот же RunRepository transaction: Run + полный ordered Step manifest + manifest digest + idempotency receipt.
4. Проверять Plan committed, digest exact, tenant exact, expiry и актуальные approvals.
5. Повтор с тем же receipt/Plan digest возвращает существующий Run. Тот же ключ с другим digest — security conflict.
6. Потеря ответа/ambiguous commit разрешается readback по тому же ключу; не генерировать новый ключ и не создавать второй Run.
7. Не impersonate interactive user. Source principal — provenance, processor principal — инициатор обработки, Execution Identity — отдельная identity для выполнения конкретного Action.

## 3. SecurityGate и trusted facts

Расширить существующий SecurityGate аддитивно. Не создавать второй policy/security engine.

Перед каждым side effect подтвердить, как минимум:

- tenant ownership и server-resolved deployment;
- committed immutable Plan ID + digest и Run/Step binding;
- exact Action ID + version из built-in Action Catalog;
- explicit Autonomous decision и restrictive Policy/Profile/Binding revisions;
- Grant/Delegation и их текущую валидность;
- Source registry status/revision и processor principal authorization;
- per-Action Execution Identity, credential binding и Kubernetes RBAC;
- обязательные Approval и approval binding;
- exact TargetIdentity из Plan и свежий UID-bound target/preconditions;
- Budget rules/revisions и durable reservation;
- Time Window по детерминированным UTC/timezone правилам;
- Rollout revision, stage и exact Canary/expansion target;
- production Action allowlist;
- lease/fencing и cancellation state;
- durable Critical Audit intent;
- актуальные revisions всех security-relevant facts.

Отсутствие Policy означает Observe/deny. Autonomous не отменяет mandatory Approval. Trigger payload не выбирает Action, Action input вне закрытого mapping, tenant, credentials, grant, approval, Execution Identity или расширенный target scope. Не использовать fallback на Assisted.

Все unknown, stale, unavailable, ambiguous, partially populated или mismatched facts означают deny. Нельзя использовать ранее сохранённое положительное решение как capability.

## 4. Budget и Time Window — точная интеграция Lane B

Использовать существующие Lane B типы и репозитории. Не создавать вторую модель TargetIdentity, budget counters или evaluator.

- Reservation должна быть привязана к Organization/OwnerScope, Plan ID+digest, Run, Step, Attempt, Budget ID/revision/dimension, exact Action ID/version и full eight-component TargetIdentity digest.
- Target identity: ClusterID + APIGroup + APIVersion + Kind + APIResource + Namespace + Name + UID. Не сокращать tuple и не использовать name fallback.
- Для ScopeTargetGroup передавать в ReservationCommand только доверенные `PlanTargetGroup` и `TargetGroupEvidence`, полученные от trusted Plan evaluator. Evidence должна быть связана с Organization, group/revision, exact target, Plan ID/digest. Никогда не строить её из trigger payload, RPC input или пользовательского selector.
- Проверить все применимые restrictive budget rules; reservation должна быть durable и завершиться до внешнего side effect.
- Run creation/concurrency reservation и dispatch attempt reservation должны соответствовать D-13 и реальным transaction boundaries из Implementation Contract. Если одна атомарная транзакция невозможна из-за существующей архитектуры, не имитировать её: документировать transaction split, deterministic idempotency и recovery protocol, получить решение integration owner до реализации.
- В dispatch transaction выполнить нужный consume/hold transition согласованно с Step marker и Kill Switch guard; точный порядок определяется Lane B/C handoff и D-13.
- Неизвестный результат dispatch переводит reservation в `HeldUnknown`; не освобождать её до durable action-specific proof of no dispatch.
- Settlement идемпотентен для конкретной reservation/attempt. Не допускать повторного consume/release при replay или recovery.
- Time Window проверять при trigger processing, Plan Commit/Run creation и непосредственно на финальной dispatch boundary. Финальная проверка использует доверенное время БД после получения необходимых блокировок; неизвестная timezone/tzdata или ошибка времени — deny.

## 5. Kill Switch/Rollout: обязательная атомарная dispatch boundary

Это главный интеграционный контракт Lane C → Lane D.

### 5.1 Preflight не является разрешением

SecurityGate может использовать Lane C `DispatchGuard.Check` как preflight и сохранить `ControlsProof` с наблюдавшимися revisions. Но ControlsProof — не bearer capability. Он не разрешает dispatch и не заменяет проверку под транзакционными блокировками.

### 5.2 Финальная транзакционная проверка

В PostgreSQL реализации Step dispatch boundary (существующий `MarkDispatchBoundary` / соответствующий domainrepo путь) Lane D обязан вызвать:

`pgstore.GuardDispatchTx(ctx, tx, facts, expected, trust)`

внутри ТОЙ ЖЕ транзакции и на ТОЙ ЖЕ consistency domain, где фиксируется fenced Step dispatch marker.

Требования:

1. Взять transaction-scoped advisory locks всех применимых scopes в установленном Lane C порядке, включая отсутствующие строки.
2. Передать полные `DispatchFacts`, построенные только из committed Plan и серверных Run/Step records. DeploymentID и доверенная audit Organization берутся из server composition, не из запроса/trigger.
3. Передать `expected ControlsProof` из SecurityGate preflight, если он предусмотрен контрактом; mismatch/stale revision — deny.
4. Передать `DispatchAuditTrust` из доверенной server configuration. Для Global и server-owned Action без Organization должна быть задана ожидаемая `DeploymentAuditOrganizationID`; для tenant-owned scopes проверяется Organization scope. Не выводить trust из actor/request/trigger.
5. `GuardDispatchTx` должен проверить Global, Organization, Cluster и exact Action ID+version Kill Switch scopes, полноту snapshot, Rollout и подтверждённый Critical Audit outcome для каждого применимого disable transition.
6. Отсутствующий intent/outcome, pending/unknown/failed outcome, неверные Action/EventID/digest/revision/Organization, неполный snapshot, ошибка чтения/lock timeout/ambiguous commit — deny.
7. В той же транзакции выполнить существующий fenced CAS Step marker. Не создавать вторую dispatch state machine и не менять semantics существующего lease/fencing/cancellation.
8. Commit транзакции является единой линейной точкой dispatch boundary. Только после успешного commit разрешается вызвать внешний Runner/Action.
9. При любой ошибке guard/fence/CAS откатить транзакцию; Step не должен стать dispatched; Runner не вызывается.
10. В dispatch marker и связанный Critical Audit context сохранить проверенные revisions/ControlsProof и точную привязку к Plan/Run/Step/Attempt.
11. Внешний Kubernetes/API вызов не выполняется внутри открытой DB-транзакции. Если ответ после commit потерян или результат вызова неоднозначен — Unknown + reconciliation, без blind retry.
12. Нельзя заменить эту интеграцию вызовом `EvaluateDispatchControls`, `DispatchGuard.Check`, `VerifyAtBoundary` вне транзакции или обычным SELECT перед MarkDispatchBoundary.

Не менять Lane C repository internals и миграции: использовать его публичный transaction guard contract. Если фактическая сигнатура на актуальном refactor отличается от handoff, согласовать интерфейс с Lane C owner, не обходить проверку.

### 5.3 Rollout и stop criteria

Rollout только restrict-only. Нет конфигурации — Observe-only/deny. Canary и Controlled Expansion используют точные TargetIdentity и Action ID/version; никаких процентов, случайного выбора или name selector. Уже committed Plan не переписывается при расширении: новый scope требует новой Policy/Profile/rollout revision и нового Plan.

Lane C хранит/валидирует `StopCriteria`, но не считает Failed/Unknown outcomes. Lane D обязан реализовать enforcement на durable Run/Step outcomes:

- определить и документировать единицу подсчёта (Step или Attempt) и дедупликацию;
- использовать durable PostgreSQL Run/Step facts, а не память worker;
- привязать счётчики к Deployment + Organization + Cluster + конкретной rollout revision;
- соблюдать `WindowSeconds`, границы окна и порядок конкурентных outcome;
- при достижении `MaxFailedSteps` или `MaxUnknownOutcomes` блокировать admission следующих dispatch через тот же authoritative control/dispatch boundary;
- при недоступном/неполном/неоднозначном источнике outcomes fail closed;
- не пытаться отменить уже отправленный внешний запрос и не выполнять автоматическую компенсацию.

Не придумывать автоматическую активацию Kill Switch без отдельного утверждённого operational contract. В Lane D/G зафиксировать, какое durable состояние означает остановленный rollout и как оно проверяется на следующей boundary. Не добавлять отдельный event store, если существующие durable Run/Step records достаточны.

## 6. Identity separation

Три независимых identity:

1. Source Principal — существующий ServicePrincipal, аутентифицированный Lane A.
2. Trigger Processor Principal — server-owned technical principal, которому явно разрешено processing/Plan/Run creation.
3. Execution Identity — отдельная identity/credential binding для конкретного Action/cluster.

Никакого наследования прав между ними. Не копировать Source Principal или processor в Execution Identity. Execution Identity должна иметь действующие Grant/Delegation, credential binding и Kubernetes RBAC. При отзыве/смене любого binding текущая SecurityGate revalidation запрещает dispatch.

## 7. Verification, Unknown и recovery

Переиспользовать существующие Run Engine, Step state machine, independent verification, Critical Audit и reconciliation.

- Critical Audit Intent должен быть durable до внешнего side effect.
- После intent выполнить финальную security revalidation и атомарную dispatch boundary.
- Внешний outcome подтверждается независимой verification, а не только HTTP response.
- Ambiguous DB commit, lost response, timeout или неопределённый внешний outcome не превращать в success/failure по догадке.
- Не делать blind retry и не запускать новый Run/Attempt для обхода Unknown.
- Budget остаётся HeldUnknown до доказанного результата.
- Recovery начинает с durable readback по стабильным ключам и текущей SecurityGate; старый worker с потерянным fencing не может продолжить.
- Повторная обработка receipt не создаёт второй Plan/Run/dispatch.

## 8. Запрещено

- Менять Phase 5 manual CreateRun authorization или Run/Step semantics без отдельного архитектурного решения.
- Создавать второй Run Engine, Policy evaluator, Budget ledger, TargetIdentity или Kill Switch store.
- Обходить `GuardDispatchTx` или выносить его из transaction boundary.
- Доверять trigger/client payload как источнику security facts.
- Использовать File/Desktop store как authority для Autonomous execution, Budget, Kill Switch или Rollout.
- Включать production Actions или изменять allowlist. Production allowlist остаётся пустым; `kubernetes.deployment.scale@1` не включать.
- Реализовывать Web worker supervision, Web API composition или Desktop UI — это E/F.
- Делать автоматический rollback/compensation или fallback на Assisted.
- Назначать PostgreSQL migration versions: Lane E integrator делает это после обзора полного migration set.

## 9. Тесты и доказательства

Обязательные unit, contract и PostgreSQL integration tests:

**Plan/Run**
- legacy Plan digest fixtures byte-for-byte unchanged;
- Autonomous provenance versioning/canonicalization;
- same receipt + same Plan digest → same Run;
- same key + different digest → conflict;
- tenant/source/processor/execution identity substitution;
- manual CreateRun по-прежнему отвергает Autonomous;
- concurrent Run creation → один Run и один ordered Step manifest.

**SecurityGate**
- отсутствующая Policy, Approval, Grant/Delegation, revoked Source/credential;
- stale Policy/Profile/Binding/authorization/ownership/target revisions;
- exact Action ID/version и production allowlist deny;
- target UID change и полный eight-field TargetIdentity mismatch;
- TargetGroupEvidence valid, missing, stale, wrong group/revision/target/Plan/digest;
- unknown/unavailable fact всегда deny.

**Budget/Time**
- все budget dimensions и restrictive owner scopes;
- concurrent reservation последней единицы;
- exact reservation idempotency/settlement;
- HeldUnknown не освобождается без proof;
- Time Window на границе dispatch с database clock после lock;
- timezone/tzdata/DST gap/fold и unavailable clock;
- budget/Time failure не вызывает Runner.

**Kill Switch/Rollout dispatch**
- active Global/Organization/Cluster/Action scope блокирует dispatch;
- scope отсутствует/дублируется/неполон — deny;
- activation vs dispatch race, включая first-time row и разные Store instances;
- stale ControlsProof / changed revision — deny;
- Global/server Action Critical Audit проверяется по trusted DeploymentAuditOrganizationID;
- missing/pending/unknown/failed/wrong-org/wrong-action/wrong-revision outcome — deny;
- audit read failure/lock timeout/ambiguous transaction — rollback, Runner не вызывается;
- fenced Step marker и GuardDispatchTx находятся в одной транзакции;
- Kill Switch activation после boundary упорядочивается после неё; внешний запрос не отменяется;
- rollout observe-only, exact Canary target, controlled expansion revision и stop criteria;
- достигнутый Failed/Unknown threshold блокирует следующую dispatch boundary;
- недоступность durable outcomes блокирует дальнейший dispatch.

**Recovery**
- crash/lost response до и после boundary;
- lease takeover/stale fencing;
- ambiguous DB commit и ambiguous external result;
- no blind redispatch;
- reservation settlement после recovery.

Тестировать настоящие PostgreSQL транзакции/независимые соединения там, где требуется доказать lock ordering и atomicity. Mock-only tests не доказывают dispatch linearization.

## 10. CI и качество

Выполнить релевантные package tests, PostgreSQL integration, concurrency/race tests, `go test ./...`, `go vet ./...`, CodeQL, CI, E2E Firefox/CSP и Credential integration. Указывать точный HEAD SHA и реальные результаты. Пропущенный/не завершившийся job не считать успешным.

## 11. Commit sign-off

Сохранять авторство и подписи всех разработчиков. Для каждого нового коммита, автором которого является Vadim, добавлять после пустой строки точный trailer:

`Signed-off-by: Vadim <vmilyash@mts.ru>`

Для коммитов других реальных авторов сохранять их собственные sign-off; не переписывать чужую историю и не подменять авторство.

## 12. Условия завершения

- PR в `refactor`, отдельный от A/B/C.
- Не менять чужие lane-owned файлы без согласования.
- Не переводить PR в Ready и не выполнять merge до независимого архитектурного/security review.
- Итоговый отчёт: HEAD SHA; фактические SHAs A/B/C; реализованные интерфейсы; transaction/linearization diagram; доказательство, что GuardDispatchTx + fenced Step marker находятся в одной транзакции; trusted source для DispatchAuditTrust; StopCriteria semantics/tests; budget settlement/recovery; тесты/CI; sign-off; ограничения и оставшиеся обязательства E/F/G.

Критерий готовности: Autonomous Run может быть создан только из валидного trusted receipt и committed immutable Plan; каждый side effect проходит все текущие gates; PostgreSQL GuardDispatchTx и fenced Step marker образуют одну атомарную dispatch boundary; unknown остаётся fail-closed; production Action allowlist остаётся пустым.
