# ADR-0046: Durable Run/Step Execution, leases и fencing

- Статус: принято; Phase 4 — Implemented (PR #368 merged; см. ADR-0052); Phase 5 — architecture frozen
- Дата: 2026-11-28
- Связано: ADR-0007, ADR-0016, ADR-0026, ADR-0038, ADR-0039, ADR-0043…0045; Execution Identity & Durable Operations Design

## Контекст

Operation должна переживать закрытие UI, потерю WebSocket, рестарт Desktop и потерю server replica. В HA нельзя полагаться на память одного worker или на локальную блокировку. При этом Kubernetes API не поддерживает транзакцию с внутренним Run Store, поэтому нельзя обещать exactly-once side effects.

## Решение

1. Разделяются:
   - Operation — версия сценария/определения;
   - Plan — immutable snapshot конкретного исполнения;
   - Run — конкретная попытка исполнения committed Plan;
   - Step — типизированный action invocation внутри Run.
2. Run и Step используют доменные state machines. Состояние меняется только через разрешённые переходы с expected state/version; произвольная установка state вызывающим кодом запрещена.
3. Run state включает как минимум: draft, planned, awaiting_approval, approved, queued, running, verifying, succeeded, partially_succeeded, failed, blocked, cancel_requested, cancelled, interrupted, unknown, expired.
4. Step state включает как минимум: pending, claimed, precondition_check, executing, verification_pending, succeeded, failed, blocked, retry_wait, cancel_requested, interrupted, unknown, compensating, compensated, compensation_failed.
5. Durable backend владеет семантическими методами CreateRun, ClaimStep, TransitionStep, RequestCancel и ReconcileInterrupted. Универсальный CRUD/Save(any) интерфейс не вводится.
6. Claim использует lease с owner, expiry и монотонным fencing token. Любой transition и начало следующего Step проверяет актуальность fencing token. Истёкший или вытесненный worker не может менять durable state или начинать новый Step.
7. В PostgreSQL lease/expiry и occurrence/claim arbitration используют authoritative DB time и conditional updates/transactions. В Desktop single-process File Store использует сериализованный durable state; он не притворяется распределённым lease backend.
8. Idempotency keys и уникальные occurrence/Run constraints предотвращают дублирование внутренних записей и повторную обработку одного логического запроса. Они не гарантируют exactly-once Kubernetes effects.
9. Гарантия внешних side effects формулируется как durable at-least-once attempts с action-specific idempotency, precondition checks, fresh reads и reconciliation. Неопределённый результат переводится в unknown, а не в success или автоматический retry.
10. События/WebSocket — уведомления. После reconnect клиент загружает состояние из durable backend.
11. Web runner принадлежит серверной платформе, а не HTTP request, browser tab или WebSocket. Он работает через HA-safe claims и durable state.
12. Desktop runner работает внутри процесса Kubron Desktop, отделён от UI/window lifecycle и не требует отдельного daemon. Пока процесс жив, сворачивание окна или блокировка ОС сами по себе не останавливают Run. Завершение процесса останавливает локальное исполнение; restart начинает с reconciliation.
13. Run/Step records и claims всегда tenant-scoped; repository queries проверяют scope до выдачи данных.

## Альтернативы

- In-memory queue или mutex как источник истины.
- Exactly-once guarantee для Kubernetes side effects.
- Runner, привязанный к HTTP request/WebSocket.
- Постоянный Desktop daemon/service.
- Универсальный CRUD Store или глобальный transaction manager.

Варианты отклонены из-за потери состояния при рестарте, split-brain в HA и невозможности обеспечить заявленные гарантии.

## Последствия

- Нужны contract tests File/PostgreSQL для transitions, claims, leases, fencing, idempotency и restart recovery.
- Нельзя начать новый side effect после потери lease/fencing.
- Desktop и Web имеют разный runtime ownership, но одинаковую семантику Run/Step states.
- Нельзя заявлять exactly-once; неизвестные результаты требуют reconciliation.

## Phase 4 implementation contract (frozen 2026-12-06)

This section is normative for Phase 4. It refines, and does not remove, the state vocabulary and guarantees above. The Phase 4 production execution allowlist is empty: no production Action adapter is currently executable. Test-only adapters may exercise the shared Engine contract. Any future production allowlist entry must be read-only and side-effect-free until a later phase passes its own reviewed gates. This infrastructure does not authorize Kubernetes writes.

### 1. Domain ownership and immutable inputs

1. A Run is created only from a successfully committed immutable Plan returned by the Plan domain. Drafts, previews, rejected commits, and a Plan ID without a matching digest are not executable inputs.
2. Run creation snapshots the Plan ID and exact canonical Plan digest. Run/Step never copy mutable Operation or Action definitions as authority. A Step stores the immutable Action ID/version and canonical input digest/reference from the committed Plan, plus its ordinal and target/identity binding reference. The Plan remains the source of the immutable payload.
3. Approval is not an execution capability. A Run may be created only if the committed Plan is structurally valid and its approval requirements are currently satisfied; the engine revalidates approval, expiry, revocation and all other security facts immediately before every Step and every potential side effect. A Run record does not freeze authorization.
4. Tenant ownership is the trusted Plan owner (the existing plan.OwnerScope semantics), not a client-supplied tenant assertion. All repository methods receive owner scope and apply it in the lookup/locking predicate. Cross-tenant IDs are indistinguishable from absent IDs.
5. The Plan's initiator and trigger provenance are copied verbatim as immutable references. A Run request may add a request correlation reference, but cannot rewrite the Plan actor, trigger, identity binding or target snapshot. Phase 4 has manual/API initiated runs only; no scheduler or periodic trigger is introduced.
6. No Plan, Run, Step, Evidence or Audit payload may contain credentials, tokens, kubeconfig, secret values or plaintext provider responses. Credential binding is an opaque reference plus version. Run/Step contain bounded digests, typed safe summaries and references only.

### 2. Normative domain records

The following are semantic structures, not a prescribed serialization or public RPC shape. IDs are opaque globally unique identifiers (UUIDv7 is recommended); uniqueness is enforced by the durable backend. All timestamps are UTC instants. Persisted versions are positive monotonic integers.

**Run**
- ID; Owner (plan.OwnerScope);
- PlanID, PlanDigest, PlanSchemaVersion;
- Initiator and Trigger copied from immutable Plan provenance; RequestedBy is the authenticated principal that submitted CreateRun and must be authorized to act on this Plan;
- IdempotencyKey, RequestDigest;
- State, Version, CreatedAt, UpdatedAt, optional StartedAt, FinishedAt, ExpiresAt;
- CancelRequestedAt and safe cancellation reason code, when present;
- ordered StepIDs or a deterministic immutable Step manifest derived from Plan; manifest digest;
- OutcomeSummary with succeeded/failed/blocked/unknown counts and HasUnknownOutcome;
- optional safe LastErrorCode; never raw error text or secret-bearing payload.

**Step**
- ID, Owner, RunID, immutable Ordinal;
- ActionID, ActionVersion, InputDigest, optional bounded canonical input reference;
- TargetBindingRef/digest and IdentityBindingRef/digest referring to Plan-owned immutable values;
- State, Version, Attempt, CreatedAt, UpdatedAt, optional StartedAt, FinishedAt, NextAttemptAt;
- Lease (owner, expiry, monotonic fencing token, lease purpose); no lease is represented by empty owner and zero expiry, never a fabricated timestamp;
- IntentAuditEventID, optional OutcomeAuditEventID, LastAttemptID;
- Verification status/reference and safe result code; UnknownReasonCode when unresolved;
- optional typed compensation linkage only for a separately declared compensation Action. Phase 4 does not execute compensation.

**Attempt**
- ID, StepID, monotonically increasing attempt number, Action version/input digest, worker identity, fencing token;
- durable intent time and dispatch boundary marker; outcome/verification references and safe result code;
- Attempt is append-only. A retry creates a new Attempt; it does not overwrite the old one.

**Version semantics**
- Version increments on every durable state transition and every mutation of the corresponding versioned record (including cancel request and outcome summary changes). Lease renewals update lease metadata but do not change domain state; they increment LeaseRevision separately.
- A state transition carries ExpectedVersion. A mismatch returns ErrVersionConflict and writes nothing. Repeating an already committed transition with the same transition/command ID and same digest returns the original receipt; it does not increment versions again. Same command ID with a different digest returns ErrIdempotencyConflict.
- No Save, Update(any), arbitrary state setter, or exported mutable record API exists. Constructors validate; transition functions own all state changes.

### 3. Run identity and CreateRun idempotency

1. The unique key is (owner_kind, organization_id, team_id, idempotency_key). The key is tenant-scoped, non-empty, bounded (1–128 UTF-8 bytes), and opaque; it is not a Plan ID and is not generated by the server on behalf of an intentional new launch.
2. RequestDigest is SHA-256 over a versioned, domain-separated canonical encoding of owner scope, committed Plan ID, Plan digest, authenticated requester reference, and normalized trigger/request provenance. It excludes transport details, request IDs, timestamps, and non-semantic JSON formatting. Canonicalization version and digest algorithm are persisted.
3. Same owner + key + same digest: return the original Run and original Step IDs with Replayed=true, even if the Run has since progressed or become terminal. Do not enqueue a second execution.
4. Same owner + key + different digest: ErrIdempotencyConflict; never return the existing Run as though it matched, never overwrite the idempotency record.
5. Different key for the same Plan is a new intentional execution and creates a distinct Run. There is no uniqueness constraint on (owner, PlanID) alone.
6. Run row(s), ordered Step manifest, and idempotency record are one logical durable commit. Either all are visible or none are. The unique constraint is the final arbitration point for concurrent CreateRun calls. The loser re-reads the winner and applies the same digest rule.
7. An ambiguous CreateRun storage response is resolved by reading the idempotency key. Do not blindly create with a replacement key. If the record cannot be read, return ErrOutcomeUnknown/ErrUnavailable and require retry with the same key.
8. Idempotency records are retained at least as long as their Run and cannot be removed while a retry could create a duplicate. Run retention preserves the idempotency tombstone (key + digest + Run ID) for the full configured idempotency horizon.

### Run creation and execution permission are separate decisions (2026-12-10)

Phase 4 separates the durable registration of a Run from permission to execute its Steps:

1. CreateRun validates the committed Plan, canonical digest, exact tenant owner, currently satisfied Approval, authenticated requester/actor, provenance and idempotency. It validates every exact Operation/Action pair against the immutable Action Catalog version committed in the Plan. Unknown Actions, unknown Operations, mismatched catalog versions and Actions not belonging to that Operation are rejected.
2. Catalog membership is not execution permission. CreateRun does not require an Action adapter and does not consult the production execution allowlist. A known, committed and approved Plan may therefore produce a durable Run and a complete Step manifest while its Actions remain unavailable for execution.
3. The Phase 4 production execution registry remains empty. No planning-only Action, test adapter or Kubernetes write Action is registered. No dispatch path bypasses the registry or SecurityGate.
4. Worker inspection identifies pending Steps without filtering them through the allowlist. The shared Engine resolves the immutable catalog Action and the SecurityGate checks the production allowlist and current security facts. A known but non-allowlisted Action is durably transitioned to StepBlocked before Step intent, Critical Audit intent, dispatch boundary or adapter invocation; Run aggregation transitions the Run to RunBlocked. The existing pending/claimed/blocked states are sufficient; no new state is introduced.
5. The SecurityGate is revalidated after the durable Critical Audit intent and immediately before the fenced dispatch boundary. The registry Runner independently rejects any missing adapter. Web and Desktop use the same Engine, worker, allowlist and state-transition rules.
6. Same owner/idempotency key/request digest replays the original Run and Step IDs; a different digest conflicts. Idempotent replay is not a new Run creation and never enqueues another execution.

### 4. Run state machine

The vocabulary in the original decision is preserved. draft, planned, awaiting_approval and approved are reserved pre-execution/import states retained for compatibility and diagnostics; Phase 4 CreateRun never creates them and Phase 4 exposes no transition into or out of them. A Run created by this contract starts at queued.

| From | To | Initiator and guard | Durable effect |
|---|---|---|---|
| queued | running | Engine; eligible Step and security validation accepted | increment Run version; set StartedAt |
| queued | blocked | Engine; approval/identity/policy/target condition denies start | safe reason; no Step side effect |
| queued | expired | Engine/recovery; Plan or Run expiry reached before dispatch | terminal timestamp and reason |
| queued | cancel_requested | Authorized caller; CAS on Run version | record cancellation; no new Step claim |
| running | verifying | Engine; no Step executing and all dispatched Steps have durable outcomes | aggregate verification phase |
| running | blocked | Engine; no safe Step can proceed because required condition denied/unavailable | reason; retain completed outcomes |
| running | cancel_requested | Authorized caller; CAS | durable cancellation intent; stop new claims |
| running | interrupted | Recovery; worker loss and no in-flight side-effect uncertainty | preserve Step states; recoverable |
| running | unknown | Recovery; at least one dispatched Step has unresolved external outcome | reconciliation required |
| verifying | succeeded | Engine; every required Step verified succeeded; no unknown/failed/blocked Step | terminal timestamp |
| verifying | partially_succeeded | Engine/reconciler; some required work succeeded and some failed/blocked/cancelled, no unresolved outcome | terminal timestamp and counts |
| verifying | failed | Engine; no required work succeeded and all attempts definitively failed | terminal timestamp |
| verifying | unknown | Engine/recovery; any Step outcome unresolved | nonterminal; reconciliation required |
| verifying | cancel_requested | Authorized caller; CAS | durable cancellation request |
| blocked | queued | Authorized resume after fresh validation; no side-effect uncertainty | increment version; retain history |
| blocked | cancel_requested | Authorized cooperative cancellation; used also for a blocked child of a cancelled Parent | record cancellation; retain all Step and Attempt evidence |
| interrupted | queued | Reconciler; all dispatched Steps proven not sent or safely reconciled | increment version; retain attempts |
| interrupted | unknown | Reconciler; dispatched side effect cannot be proven absent | increment version |
| unknown | queued | Reconciler; unknown Steps resolved and remaining work retry-safe | increment version; retain Attempts |
| unknown | verifying | Reconciler; unknown outcomes resolved and all Steps terminal | increment version |
| cancel_requested | cancelled | Engine/reconciler; no request in flight, no unresolved effect, no required Step succeeded | terminal timestamp |
| cancel_requested | partially_succeeded | Engine/reconciler; cancellation settled, at least one Step succeeded, no unknown remains | terminal timestamp |
| cancel_requested | unknown | Engine/recovery; cancellation accepted while request may have been sent | reconciliation required |
| cancel_requested | verifying | Engine/reconciler; dispatched requests settled; aggregate verification remains | no new Step |
| cancel_requested | failed | Engine/reconciler; no Step succeeded and every dispatched Step definitively failed | terminal timestamp |

Terminal Run states: succeeded, partially_succeeded, failed, cancelled, expired. blocked, interrupted, unknown, queued, running, verifying and cancel_requested are nonterminal. blocked is resumable only through an explicit command plus fresh validation. interrupted and unknown are never silently resumed. There is no unknown-to-failed shortcut.

A transition not listed above is rejected with ErrInvalidTransition. A duplicate command with identical command ID/digest returns the previous receipt. A different command attempting the same state transition must still satisfy expected version and transition guard; state equality alone is not proof of replay.

### 5. Step state machine

| From | To | Initiator and guard | Durable effect / fencing |
|---|---|---|---|
| pending | claimed | ClaimStep; eligible Run, no active lease | atomically increment fencing token, set owner/expiry, reserve attempt |
| retry_wait | claimed | ClaimStep; DB time >= NextAttemptAt and Run dispatchable | same as pending |
| claimed | precondition_check | Worker; expected Step version and current lease | durable transition under owner + token + unexpired lease |
| claimed | pending | Reconciler; lease expired before dispatch began | clear lease; retain attempt history |
| claimed | blocked | Worker; precondition cannot safely be met | safe reason under fence |
| claimed | cancel_requested | Engine; Run cancellation observed before dispatch | no-dispatch cancellation marker |
| precondition_check | executing | Worker; all security/preconditions pass; durable Step intent and Critical Audit intent confirmed | write dispatch boundary/Attempt before adapter call; validate fence |
| precondition_check | blocked | Worker; current approval/identity/credential/policy/target precondition denied | safe reason; no side effect |
| precondition_check | failed | Worker; deterministic validation failure proving no side effect | durable failure code |
| precondition_check | cancel_requested | Engine; cancellation accepted before dispatch boundary | durable no-dispatch marker |
| executing | verification_pending | Worker; response/transport proves request completed sufficiently to begin fresh verification | response classification; fence required |
| executing | failed | Worker; Action contract proves request was not applied and no side effect occurred | definitive failure + audit outcome |
| executing | unknown | Worker/recovery; request may have been sent or result ambiguous | unknown reason; never auto-retry |
| executing | cancel_requested | Engine; cooperative cancellation requested after dispatch | record request; no claim remote cancellation |
| verification_pending | succeeded | Verifier; fresh postcondition verification succeeds | durable verified outcome + Critical Audit outcome |
| verification_pending | failed | Verifier; postcondition definitively not met and Action contract classifies final failure | durable outcome + audit outcome |
| verification_pending | retry_wait | Reconciler; prior attempt definitively did not apply or action idempotency proves safe retry | NextAttemptAt; prior Attempt immutable |
| verification_pending | unknown | Verifier/recovery; observation cannot determine outcome | reconciliation only |
| verification_pending | cancel_requested | Engine; cancellation requested while verifying | finish verification for current Step; no next Step |
| pending | blocked | Engine; dependency/Run condition unavailable | safe reason |
| retry_wait | blocked | Engine; fresh policy/security/precondition denies retry | safe reason; no dispatch |
| blocked | pending | Explicit resume after condition repaired and fresh authorization | increment version; retain block history |
| retry_wait | pending | Reconciler; due time reached and retry safety proven | ClaimStep still required |
| unknown | succeeded | Reconciler; fresh observation proves postcondition | append evidence and audit outcome |
| unknown | failed | Reconciler; action-specific evidence proves no effect/definitive failure | append evidence and audit outcome |
| unknown | retry_wait | Reconciler; prior effect ruled out or Action idempotency proves retry safe | new Attempt only on subsequent claim |
| unknown | blocked | Reconciler; safe continuation currently prohibited | retain unknown history |
| interrupted | unknown | Recovery; dispatch boundary durable and no authoritative outcome | reconciliation required |
| interrupted | pending | Recovery; dispatch boundary never committed | safe to reclaim; preserve Attempt |
| cancel_requested | cancelled | Engine/reconciler; no request may be in flight and no effect requiring verification remains | terminal outcome |
| cancel_requested | succeeded | Verifier; request completed and postcondition verified despite cancellation | truthful outcome |
| cancel_requested | failed | Verifier; current Attempt definitively failed | durable outcome |
| succeeded | compensating | Not available in Phase 4; future typed compensation contract only | reserved |
| compensating | compensated | Not available in Phase 4 | reserved |
| compensating | compensation_failed | Not available in Phase 4 | reserved |

interrupted is a recovery classification, not a worker-controlled failure. claimed and precondition_check can be safely reclaimed only when durable records prove the dispatch boundary was not crossed. Any Step with a committed dispatch boundary is reconciled as unknown unless durable evidence proves a definitive result. A state not listed above is rejected.

### 6. Lease and fencing contract

1. LeaseOwner is a unique worker-process identity, not a user identity or replica hostname alone. Each acquisition has a strictly increasing per-Step FencingToken; zero means never claimed. Token never decreases or resets.
2. Lease acquisition is a single atomic ClaimStep operation. It verifies tenant scope, Run dispatchability/cancellation, eligible Step state, lease expiry and due time, then increments the fencing token and writes owner/expiry. No read-then-write claim protocol is permitted.
3. Every worker-owned durable Step transition, intent write, dispatch-boundary write, lease renewal and start of a subsequent Step checks (StepID, LeaseOwner, FencingToken, ExpectedVersion/LeaseRevision) and verifies lease validity at authoritative persistence time. Stale token or expired lease returns ErrLeaseLost and cannot update state, append a new attempt or start another Step.
4. Worker-owned Run transitions use Run expected version and are performed atomically with Step transition when consistency requires it. No worker may claim a Step after cancel_requested is durable.
5. RenewLease is allowed only for the current owner/token and a still-live lease; it cannot resurrect an expired lease. Expiry is calculated from authoritative store time plus bounded configured duration. Renewal does not change fencing token.
6. PostgreSQL uses DB time (clock_timestamp or an equivalent consistently selected transaction time), row locks/conditional updates and unique constraints. Claim/takeover is one transaction; lease comparison never uses replica clocks. Two Web replicas racing for one Step yield exactly one successful claim.
7. PostgreSQL expired-lease takeover increments fencing token before returning ownership. A stale worker's later conditional write affects zero rows and returns ErrLeaseLost. Transactions lock Run then Step in a documented global order.
8. File persistence is explicitly single-process Desktop only. It serializes claim/renew/transition/reconcile through the existing shared revisioncoord.Coordinator and durable store/filejournal protocol; it does not provide multi-process leases, distributed locking, wall-clock arbitration between processes or HA. A second process opening the same active File store is unsupported and must fail closed where exclusive process ownership cannot be proven.
9. File Store uses an injectable clock for deterministic tests and records expiry for restart recovery, but lease is only a same-process ownership guard. Process restart stops the runner; recovery inspects durable dispatch markers. It must not pretend the old worker is alive or grant a concurrent process ownership.
10. Lease expiry is evidence that ownership may be reassigned, never evidence that an external side effect did not happen. Expired executing or post-dispatch verification_pending Steps become reconciliation work, not normal executable work.

### 7. Persistence ports and errors

Domain-owned interfaces live in internal/run and expose semantic operations only:
- RunRepository.CreateRun(ctx, CreateRunRequest) (CreateRunReceipt, error): atomic Run + Step manifest + idempotency commit.
- RunRepository.GetRun(ctx, owner, runID) and ListRuns(ctx, owner, filter, cursor, limit).
- RunRepository.TransitionRun(ctx, TransitionRunCommand): expected version, command ID/digest, typed target transition and reason code.
- RunRepository.RequestCancel(ctx, CancelRunCommand): atomic cancel request and prohibition on future claims.
- StepRepository.GetStep/ListSteps with tenant scope and deterministic pagination.
- StepRepository.ClaimStep(ctx, ClaimStepCommand): returns claim, fencing token and authoritative expiry.
- StepRepository.RenewLease(ctx, RenewLeaseCommand).
- StepRepository.TransitionStep(ctx, TransitionStepCommand): typed transition only; validates expected version, owner, fencing token and lease.
- RecoveryRepository.ReconcileInterrupted(ctx, ReconcileCommand): explicit reconciliation claim and evidence; never a blind state reset.
- RunReader/StepReader may be composed for query-only use. No generic CRUD, arbitrary patch or Save(any) method is permitted.

Common typed errors: ErrNotFound (including cross-tenant), ErrForbidden (service boundary), ErrInvalid, ErrInvalidTransition, ErrVersionConflict, ErrIdempotencyConflict, ErrLeaseLost, ErrNotClaimable, ErrRunNotDispatchable, ErrOutcomeUnknown, ErrUnavailable, ErrAuditUnavailable, ErrPlanMismatch. A unique violation is translated to replay/conflict only after reading the winner and comparing digest. Serialization/deadlock errors may be retried internally only when no external effect occurred; ambiguous commit is resolved by idempotency key.

The domain service owns validation and transition policy. Repositories own atomicity, uniqueness, tenant-scoped conditional writes, durable recovery and time arbitration. PostgreSQL and File adapters implement the same semantic contract but explicitly different concurrency guarantees.

### 8. Implementation mapping and package ownership

No parallel storage architecture is introduced. Reuse internal/plan immutable Plan read contract and OwnerScope; internal/revisioncoord.Coordinator as File single-process serialization fence; internal/store/filejournal for crash-recoverable multi-file transactions; internal/audit.CriticalRecorder and its File/PostgreSQL implementations; internal/pgstore.Store/pool, migrations and transaction conventions; existing internal/app lifecycle/platform and internal/server replica lifecycle.

Phase 4 package/file ownership:
- internal/run/: domain records, IDs/value types, state machines, commands/receipts, typed errors, service, ports, transition/contract tests. Must not import pgstore, store/filejournal, plan/filestore, HTTP, Wails or Vue.
- internal/run/filestore/: File adapter using existing shared coordinator and filejournal; one process only. It must share the same coordinator instance as File Plan/security stores.
- internal/pgstore/run.go (or run_*.go) and internal/pgstore/migrations/0029_run_step.up.sql + .down.sql: PostgreSQL schema/repository; transactionally tenant-scoped; DB-time leases. No new DB pool or independent migration framework.
- internal/app/run.go and internal/app/run_runtime.go: authenticated application facade and runtime ownership/wiring. No public method exposes repository internals.
- internal/server integration limited to authenticated RPC routing/DTO mapping and lifecycle wiring. It is not a repository or worker owner.
- Desktop runner is constructed/stopped from root App startup/shutdown, not per window/view/session. Web runner is constructed once per server platform process and runs independently of requests/connections.
- internal/actioncatalog remains the immutable source of typed Action definitions. Phase 4 adds no dynamic loading and no generic shell adapter.

### 9. Contract test minimum

Release-blocking tests for both adapters unless marked PostgreSQL-specific:
- CreateRun from committed Plan only; exact digest mismatch and draft/rejected Plan denied; tenant isolation; Plan provenance/identity copied unchanged.
- Concurrent identical CreateRun returns one Run and one ordered Step manifest; same key/different digest conflicts; different keys/same Plan produce distinct Runs; retry after ambiguous commit resolves original Run.
- Every listed Run/Step transition accepted only with valid source, expected version and command idempotency; all unlisted transitions rejected; duplicate replay stable; stale version rejected.
- Claim concurrency: exactly one claimant; token strictly increases; expired lease takeover fences old worker; renewal by stale owner/expired lease rejected; old token cannot transition or dispatch next Step.
- Run cancellation and ClaimStep race: once cancel request linearizes, no later claim succeeds.
- Crash injection at every File journal durability boundary; restart recovers either complete transaction or previous state, never partial Run/Step/idempotency set.
- PostgreSQL multi-connection/two-replica claim races, DB-time expiry, row-lock order, unique idempotency arbitration and transaction rollback.
- Expired lease before dispatch is reclaimable; expired lease after dispatch becomes unknown/reconciliation, never retry.
- Audit intent failure blocks adapter invocation; outcome append failure returns unknown; restart reconciles pending intent; no duplicate external request on replay.
- Cancellation before dispatch prevents request; cancellation after dispatch does not claim remote cancellation and requires verification/reconciliation.
- Verification requires fresh postcondition observation; HTTP success alone never yields Step succeeded.
- Read/list pagination tenant scope, deterministic ordering, bounded payloads, retention protection for active/unknown records.
- Race detector and fuzz tests for transition command validation/canonical request digest; PostgreSQL integration tests require PG16 as documented in CONTRIBUTING.

### 10. Phase 4 exclusions

No Kubernetes write Actions, scheduler, periodic schedules, autonomous execution, cross-cluster orchestration, parent/sub-runs, goal decomposition, general compensation, shell/kubectl/scripts execution, plugin runtime/dynamic Action loading or Desktop daemon. Reserved compensation states are data vocabulary only. A Phase 4 Action Adapter may perform only read-only or side-effect-free calls.


### Contract clarifications: Step cancellation and four-lane ownership

A Step's cancel_requested state is intentionally overloaded as the durable cancellation marker because the Phase 4 Step vocabulary has no separate cancelled state. Its meaning is determined by the durable dispatch marker:
- If dispatch has not begun, cancel_requested is settled and terminal for that Step: it records that the Step was not invoked. pending, retry_wait, blocked, claimed and precondition_check may transition to cancel_requested on Run cancellation, subject to the same fencing/expected-version checks for a claimed Step.
- If dispatch may have begun, cancel_requested is nonterminal: the current Attempt must be verified/reconciled and then transitions to succeeded, failed or unknown. It must not be reported as cancelled while the external outcome is unresolved.
- A Run may become cancelled only when all never-dispatched Steps are durably marked cancel_requested, no in-flight Attempt remains and no required Step succeeded. If any Step succeeded, aggregate to partially_succeeded; if any outcome is unresolved, aggregate to unknown.

An empty Plan action list is not executable and CreateRun rejects it with ErrPlanMismatch. The immutable Step manifest is created in the same logical commit as the Run and idempotency record.

Four parallel implementation lanes have exclusive ownership:
1. **Run/Step Domain:** internal/run/*.go excluding engine and adapter subpackages; domain unit/contract tests. Owns records, typed errors, commands, ports, transition functions and canonical CreateRun request digest. No storage implementation.
2. **File Persistence:** internal/run/filestore/*.go and its tests only. Reuses existing internal/revisioncoord and internal/store/filejournal; may request a narrow shared-store constructor/wiring change through the integration owner but must not edit domain contracts or pgstore.
3. **PostgreSQL Persistence:** internal/pgstore/run*.go, internal/pgstore/migrations/0029_run_step.*.sql and PostgreSQL repository tests. Reuses existing Store pool and migration runner; no separate connection pool or domain package.
4. **Shared Execution Engine:** internal/run/engine/*.go, internal/app/run.go, internal/app/run_runtime.go and focused engine/app/server integration tests. Owns Runner/Action Adapter boundary, security gate orchestration, Critical Audit sequencing, worker loops and platform lifecycle wiring. It consumes frozen domain ports and does not edit persistence adapters or state machine definitions.

Shared integration files outside these exclusive paths require a designated integrator and must not be edited concurrently. The only cross-lane contract change requires review by all four lane owners before implementation continues.


### File process exclusivity requirement

The in-memory revision coordinator serializes goroutines only; filejournal is explicitly a single-process journal and is not a cross-process lock. Before exposing any File Plan/Run/security repository for a data root, Desktop startup must acquire one OS-backed exclusive process lock for that root and hold it until process shutdown. A second process must fail startup closed; it must not open another journal instance against the same root. Lock acquisition/release must be crash-safe and implemented with platform-specific Go files where required. This is a process-ownership guard, not a distributed lease or a promise of multi-host coordination. If the lock cannot be acquired or its state is ambiguous, File persistence is unavailable. The same lock and the same revisioncoord.Coordinator instance are shared by Plan, Run, revision-sensitive security stores and their filejournal transactions.


### Recovery entry into Step interrupted

interrupted is a durable recovery classification and has explicit incoming transitions. Recovery may move claimed, precondition_check, executing or verification_pending to interrupted only after the prior process/lease is known to be gone and while holding the repository's reconciliation claim/fencing token. It must preserve the dispatch-boundary marker and last durable provider/audit observations. Reconciliation then deterministically moves interrupted to pending only when the dispatch marker is absent, or to unknown when dispatch may have begun and no authoritative outcome exists. It may never move interrupted directly to succeeded/failed without recording the corresponding fresh verification/reconciliation evidence and audit outcome. This makes interrupted observable without treating process loss as proof of external failure.

## Phase 4 implementation notes (2026-12-08)

- The Engine port is implemented over the Run domain repositories by `internal/run/engine/domainrepo`; File and PostgreSQL run the same contract tests. The domain stays the owner of every transition rule; the bridge only orders domain commands and maps errors.
- Lease renewal increments the lease revision while the owner and fencing token stay fixed. An attempt reservation is therefore bound to worker and fencing token, and the current revision is checked against the row-locked live lease using the database clock.
- The domain has no durable reconciliation claim for an `unknown` Step. Recovery uses a virtual claim carrying the next fencing token and revision; the single atomic reconcile command that follows carries that fence, so only one concurrent reconciler can win. An abandoned Step that never crossed the dispatch boundary returns to `pending`.
- The Run aggregate is advanced by ordered domain commands (outcome summary, `verifying`, terminal state); pending Steps behind a failed or blocked Step, or in a cancelled Run, are blocked first. With no successful Step and a blocked Step the Run waits `blocked`.


### Phase 4 application service wiring (2026-12-10)

- Production Run creation is exposed through one `run.CreateRunService` for both Web/PostgreSQL and Desktop/File. Runtime-specific `RunAuthorizer` implementations remain at the application boundary and bind the authenticated requester to the exact Plan owner scope. Web resolves the owner only through `PlanRepository.GetPlanByID`, which searches inside the store's configured Organization and rejects ambiguous Plan IDs; the resolved owner is then used for the ordinary tenant-scoped Plan read and Run write.
- Web owner authorization first binds `owner.OrganizationID` to the PostgreSQL runtime organization. Team-owned Runs additionally require membership in that exact Team with `PermOperate`; TeamID is never treated as an OrganizationID. Organization-owned Runs require the organization-admin permission.
- The production Phase 4 Action allowlist remains empty. Run creation is therefore an auditable, tenant-scoped durable record path, not permission to dispatch a Kubernetes Action.

## Phase 5 restricted mutating execution contract (2026-12-10)

This section extends eligibility at the existing Engine/Runner boundary only. It does not replace Phase 4 Run/Step state machines, durable repository semantics, lease ownership, fencing, idempotency, cancellation, recovery or runtime ownership.

### 1. Frozen execution mode and composition

1. Phase 5 is Assisted-only. Run creation is an explicit user-requested application operation against a committed Plan. Autonomous execution, Autonomy Policy-triggered dispatch, schedules, periodic execution, event-triggered execution, cross-cluster orchestration, parent/sub-runs, goal decomposition and Desktop daemon are out of scope and denied.
2. Web and Desktop use the same Action definitions, catalog validation, Run/Step Engine, SecurityGate, production registry, typed Action adapters, precondition semantics, verification and recovery semantics. Runtime-specific authorization and identity resolution remain separate trusted inputs to the shared gate; neither runtime gets weaker checks.
3. The production registry remains an immutable explicit allowlist keyed by exact Action ID and Version. A catalog entry alone does not authorize dispatch. Unknown IDs/versions, missing adapters, test-only adapters and unlisted Actions fail closed.
4. No generic Kubernetes write interface is introduced. An adapter exposes only the narrow typed operation required by its immutable Action definition. No generic patch, update, delete, apply-manifest, shell, kubectl or script entry point exists.

### 2. Per-side-effect security and dispatch boundary

Before every potential side effect, the shared Engine/SecurityGate must revalidate all applicable facts against the Plan-bound owner and identity:

- tenant ownership and exact Run/Step/Plan owner scope;
- authenticated requester authority and current actor permissions;
- exact Plan ID, canonical digest, committed state and expiry;
- exact Operation/Action ID and Version, catalog revision and production allowlist membership;
- Plan-bound Execution Identity, principal status and cluster binding;
- credential-binding reference/version and current availability/revocation state, without fallback;
- technical grant, delegation and their revisions;
- current Approval quorum, exact binding, expiry and revocation;
- policy revision and explicit Assisted decision;
- exact Target Snapshot ID/digest and Kubernetes Group/Version/Kind/Resource/Namespace/Name/UID;
- action-specific fresh preconditions and concurrency token;
- current lease/fencing ownership and cancellation state.

The existing Phase 4 ordering remains normative: durable Step/Attempt intent and Critical Audit intent are confirmed before dispatch; security facts and allowlist are revalidated after Critical Audit intent; the fenced dispatch boundary is crossed only after the final checks. If any fact is missing, stale, unavailable, ambiguous or mismatched, dispatch is denied. No credentials are written to durable records or audit.

### 3. Mutation, verification and outcomes

1. A successful Kubernetes API response is only adapter evidence. It is not a successful Step outcome.
2. Every mutating Action must define its exact postconditions and perform independent fresh-read verification against the exact target identity after the mutation. The verification read must not reuse a pre-mutation cache, the mutation response object or an earlier observation.
3. Verification must confirm target UID and API Resource as well as action-specific postconditions. A replacement object with the same name is not the original target.
4. If the adapter may have sent a request but cannot establish the result, the Step enters the existing unknown/reconciliation path. Unknown is never converted to success or ordinary failure merely because a timeout elapsed, a lease expired or an API request returned an error.
5. No blind retry. Retry is permitted only where the immutable Action retry classification and fresh reconciliation prove that repeating this exact Action against the same target is safe, all security facts and Approval are still valid, and a new durable Attempt and Critical Audit intent are recorded before the next dispatch.
6. Compensation is not rollback. Any compensation is another typed Action with a new immutable Plan/Approval, authorization, risk review, audit, preconditions, verification and recovery contract.
7. Existing Critical Audit intent/outcome and reconciliation semantics remain unchanged. Audit intent must be durable before the adapter call; ambiguous audit intent is fail-closed; an unresolved audit outcome cannot be reported as success or cause a second mutation dispatch.

### 4. Runtime and credential isolation

- The Action adapter receives only typed validated input, immutable target references and a short-lived trusted execution context. It does not select a cluster, principal or credentials.
- Credential resolution happens server-side/in the trusted runtime boundary. Credential bytes are never serialized into Plan/Run/Step/Audit, logs, frontend payloads, errors or evidence.
- Web uses the server-side Plan-bound identity/credential resolver; Desktop uses its existing Plan-bound local identity and credential revalidator. Both pass the same semantic identity binding to the shared Engine.
- The interactive `k8s.Manager` active-connection path is not a Phase 5 Runner and must not be called as a shortcut from an Action adapter.

### 5. Phase 4 preservation

The Phase 4 contracts remain frozen: durable Run/Step transitions, repository CAS/idempotency, PostgreSQL DB-time arbitration, File single-process ownership, lease/fencing, dispatch marker semantics, unknown classification, cancellation race serialization, recovery ownership, Critical Audit idempotency and audit-outcome finalization. Phase 5 may add narrowly scoped mutating Action eligibility and adapters, but must not weaken or bypass these contracts. A change to one of these foundations requires a separately justified architecture review; it is not implied by Phase 5.


## Phase 6 Autonomous Run integration (proposed 2026-12-14)

1. Phase 6 reuses the existing Run/Step state machines, repositories, leases, fencing, worker supervision, Critical Audit ordering, SecurityGate, verification and reconciliation. No parallel Autonomous execution engine is introduced.
2. A Phase 6 Run can be created only from a successfully committed immutable Plan produced by the trusted trigger path in ADR-0072. The Run snapshots exact Plan ID/digest and trigger provenance. A trigger cannot create a Run directly from an event payload.
3. Phase 4/5 manual CreateRun authorization remains unchanged. Autonomous Run creation is a separate explicitly typed server-side command whose caller is the authenticated trigger-processing service; it is not exposed as a client bypass and cannot impersonate an interactive user.
4. Trigger source identity, Run creation service identity and per-cluster Execution Identity are distinct facts. The source principal's grants do not automatically become execution grants. Existing ServicePrincipal grants/delegations, ownership, credential binding and Kubernetes RBAC are independently revalidated.
5. Autonomous Run creation remains tenant-scoped and idempotent. The logical launch key is derived from the durable accepted trigger receipt and exact committed Plan digest; repeated processing returns the original Run. Different digest under the same trigger identity is a conflict.
6. Before every potential side effect, SecurityGate re-evaluates the current Policy/Profile/Binding revisions, authorization, delegation, target UID/preconditions, credential binding, required Approval, budgets, time window, Kill Switch, production Action allowlist, lease and fencing token.
7. Budget reservation and Kill Switch semantics are defined by ADR-0073. Unknown external outcome remains Unknown under ADR-0047; budget is not automatically refunded and no blind retry is permitted.
8. First-version Autonomous Runs are server-owned Web Runtime work. Desktop-local execution is excluded; the existing Desktop process-owned lifecycle and no-daemon rule are unchanged.
