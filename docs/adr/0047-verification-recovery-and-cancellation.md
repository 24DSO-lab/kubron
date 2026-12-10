# ADR-0047: Verification, Recovery и безопасная отмена операций

- Статус: принято; Phase 4 — Implemented (PR #368 merged; см. ADR-0052); Phase 5 — architecture frozen
- Дата: 2026-11-28
- Связано: ADR-0038, ADR-0043…0046; Execution Identity & Durable Operations Design; Executable Platform Architecture Specification

## Контекст

Ответ Kubernetes API не всегда доказывает, что желаемое состояние достигнуто. Запрос может примениться, а ответ потеряться; процесс может завершиться между side effect и сохранением результата. Слепой retry способен повторить опасное изменение. Отмена также не может гарантировать отмену уже отправленного запроса.

## Решение

1. Для каждой mutating Action обязательны action-specific preconditions, expected postconditions, verification method, timeout, retry classification и recovery/compensation policy до включения Action в разрешённый каталог.
2. Execution pipeline для каждого Step:
   1. проверить текущий Run/Plan/Approval и fencing;
   2. повторно проверить identity, credential binding, authorization, delegation, tenant ownership, policy и target preconditions;
   3. записать durable Step intent и Critical Audit intent;
   4. только после подтверждения durable intent отправить Kubernetes request;
   5. получить наблюдение и выполнить свежую verification;
   6. durable сохранить outcome и audit outcome.
3. Ошибка записи Critical Audit intent блокирует side effect. Если side effect мог быть отправлен, но outcome/audit не удалось durable сохранить, результат становится unknown и требует reconciliation.
4. HTTP/API success сам по себе не означает успешный Step. Успех фиксируется только после подтверждения postconditions в соответствии с Action contract.
5. Unknown означает, что side effect мог произойти, но достоверный результат не установлен. Unknown нельзя автоматически переводить в failed или retry. Сначала выполняется свежая проверка фактического состояния и action-specific reconciliation.
6. Retry разрешён только если Action contract доказывает безопасность повторения в данном состоянии, idempotency/preconditions подтверждены и предыдущий attempt reconciled. Никаких blind retries.
7. Compensation — отдельное typed Action с собственными authorization, policy, preconditions, audit и verification. Компенсация не предполагается автоматически и не гарантируется для необратимых действий.
8. Cancellation кооперативна. Она запрещает запуск новых Steps после принятия запроса отмены, но не утверждает, что уже отправленный Kubernetes request отменён.
9. Run становится cancelled только когда все неопределённости разрешены и не осталось незавершённых side effects. Если часть результата уже достигнута или outcome неизвестен, Run остаётся partially_succeeded/unknown/interrupted в соответствии с reconciliation.
10. Для multi-step и multi-cluster операций отсутствие общей distributed transaction означает, что частичный успех должен быть видимым и auditable.

## Альтернативы

- Считать успешный HTTP status доказательством postcondition.
- Повторять запрос при timeout/connection reset.
- Отменять Run как будто отмена гарантирует rollback.
- Выполнять универсальную автоматическую компенсацию.

Варианты отклонены из-за риска повторных или неучтённых изменений Kubernetes.

## Последствия

- Каждая mutating Action требует отдельного verification/recovery contract.
- Failure-injection tests должны покрывать crash до/после отправки запроса, потерю ответа, ошибку audit outcome и рестарт worker.
- UI обязан показывать unknown/partial состояния явно и не маскировать их как failed или succeeded.
- Recovery и compensation требуют актуальных полномочий и не обходят policy.

## Phase 4 verification, audit, recovery and cancellation contract (frozen 2026-12-06)

### 1. Execution boundary and ordering

The shared Engine coordinates, but does not implement, Action semantics. Responsibilities are separated:

1. Domain (internal/run) validates typed commands, state transitions, expected versions, tenant ownership shape and immutable Plan references. It owns no transport or persistence adapter.
2. Durable Repository owns atomic transitions, idempotency, claims, leases, fencing, durable attempt/intent markers and recovery classification. It does not execute Actions.
3. Run Service / Engine orchestrates one Step at a time, checks current Run state and fencing, calls the security gate, records intent, invokes a typed Runner and requests verification. It never writes arbitrary state.
4. Runner is a narrow interface for one immutable Action version: precondition observation, typed invocation, fresh verification and action-specific reconciliation. It receives a typed execution context and cannot transition Run/Step or write repositories.
5. Action Adapter implements the typed Action contract and provider protocol. It cannot claim Steps, renew leases, bypass the Engine, or write Run/Step state. No dynamic adapter loading.
6. Execution Security Gate resolves current trusted authorization/identity/policy facts for the Plan-bound tenant, principal, credential binding, delegation and target. It returns a short-lived decision/reference, not credentials to persist. No new permission is introduced by this ADR.
7. Critical Audit is an independent durable gate using existing audit.CriticalRecorder; Run/Step repositories store event IDs and safe summaries, not a second audit log.
8. Platform Runtime owns worker lifetime: Desktop process root or Web server process root. HTTP request, RPC call, browser tab, WebSocket and UI window do not own a Run.

No adapter call may happen before both the Step intent and its Critical Audit intent have been durably confirmed. The Phase 4 production execution allowlist is empty, so no production adapter is currently executable; test-only adapters exercise the Engine contract. Any future production adapter must be read-only/side-effect-free until a later phase passes its own reviewed gates.

### 2. Security and identity revalidation

Before each Step is claimed for execution, and again immediately before every potential side effect:
- verify stored Plan ID and digest against immutable Plan repository and recompute/validate canonical integrity;
- verify Plan remains committed and is not expired;
- evaluate approval requirements from append-only approval events, including expiry and revocation; approval is not itself a grant;
- verify tenant ownership and that Run/Step owner exactly matches Plan owner;
- resolve exact Plan-bound Execution Identity, credential-binding reference and version; do not substitute currently logged-in initiator or ambient desktop identity;
- revalidate principal/identity status, credential binding/version, grants, delegation, ownership, policy/profile/binding revisions and effective policy decision;
- revalidate Action ID/version against immutable Action Catalog and ensure Action is enabled in Phase 4 read-only/side-effect-free allowlist;
- revalidate target snapshot digest and action-specific preconditions using fresh observations;
- fail closed on missing, stale, ambiguous, expired or unavailable facts.

The actor who clicks Run is provenance and request authorization, not execution identity. The committed Plan binding determines which identity is eligible. No ambient permission inheritance, credential fallback or automatic identity substitution is permitted. If a Plan-bound credential is unavailable, expired or revoked, block the Step; do not silently select another credential.

### Catalog membership and execution allowlist are separate gates (2026-12-10)

- Run creation resolves each exact Operation/Action pair against the immutable catalog version bound into the committed Plan. This proves that the Action is known and belongs to the Plan's Operation; it does not authorize dispatch.
- The production execution allowlist is evaluated by the SecurityGate in the shared Engine, not by the Run creation service or worker discovery loop. A catalog-known Action absent from the Phase 4 production allowlist is durably blocked before any Step intent or adapter call; the aggregate Run becomes blocked. A missing adapter remains a second fail-closed boundary in the registry Runner.
- The SecurityGate revalidates the allowlist and Plan-bound security facts after the durable Critical Audit intent and immediately before the fenced dispatch boundary. A denial at this point closes the already-written intent with a definitive failed CriticalOutcome where possible, then transitions the still-undispatched Step to blocked; it must not cross the dispatch boundary. If the audit outcome write is ambiguous, the Step remains blocked and the Action is never invoked or retried.
- Phase 4 production allowlist remains empty. The empty registry does not prevent durable Run creation, and no test adapter or Kubernetes write Action is registered in production.

### 3. Critical Audit protocol

For every Step attempt, Engine derives stable opaque IDs and a canonical request digest. It uses existing CriticalRecorder semantics:
1. Persist Step intent and Attempt record (Action/version/input digest, target/identity refs, attempt ID and planned audit EventID) through a fenced durable transition.
2. Call AppendIntent with CriticalIntent fields: EventID, MutationID/AttemptID, RequestDigest, actor/principal references, OrgID/TeamID, ClusterID where applicable, Action, resource type/ID, expected revision and occurrence time. Do not include inputs, credentials, raw provider data or secret-bearing errors.
3. Only after both writes return durable success may Engine cross dispatch boundary and invoke Runner/Adapter.
4. After adapter result, verification and durable Step outcome, append paired CriticalOutcome. Outcome result is succeeded/failed with safe reason code and resource revision where applicable. Audit outcome must never claim success before verification.
5. Repeated identical EventID/intent/outcome is idempotent under existing audit contract. Different payload under same EventID is a conflict and is treated as integrity failure.

If Step intent persistence fails, do not call Critical Audit or adapter. If Audit intent persistence fails, leave Step undispatched/blocked and do not call adapter. If audit backend response is ambiguous, read intent/outcome by tenant-scoped EventID where possible; until durable intent is proven, do not dispatch.

If adapter may have been invoked and either Step outcome or Critical Audit outcome cannot be durably confirmed, transition to unknown (or retain a durable pending-outcome marker that recovery must classify as unknown). Return ErrOutcomeUnknown; never report success or ordinary failure. Do not invoke adapter again. Recovery queries GetIntent, GetOutcome, ListPending and action-specific observations to settle original Attempt. Missing audit outcome is not evidence that side effect failed.

### 4. Dispatch boundary and ambiguous outcomes

The durable executing transition is the dispatch boundary. It is committed only after security revalidation, Step intent and Critical Audit intent. It is committed before adapter invocation. This deliberately classifies a crash between that commit and actual network write as potentially unknown: the system cannot prove whether adapter began sending.

- A definitive local validation failure before dispatch can become failed or blocked, with no side effect and no retry ambiguity.
- A provider response is evidence for verification, not by itself proof of success.
- Timeout, connection reset, context cancellation after invocation, process crash, response decode error after request send, or audit/outcome persistence error is potentially unknown.
- Fresh verification must read actual target state and compare Action expected postconditions. A stale cache, previous list result or HTTP status is insufficient.
- Reconciliation records its own actor/worker, time, evidence references, policy/identity revalidation and result. It never rewrites original Attempt.

### 5. Recovery ownership and startup

**Web:** every server replica may run a worker loop. Durable PostgreSQL claims arbitrate work. Startup recovery scans tenant-scoped queued/running/verifying/interrupted/unknown work in bounded batches. Only a successful claim/fencing acquisition may reconcile or execute. A replica losing a lease stops immediately; it cannot rely on its local cancellation token alone.

**Desktop:** one runner is created inside Kubron process from root App startup, independent of any UI window or session view. Closing/minimizing a window or losing frontend does not cancel it. Process shutdown cancels local worker contexts and stops new dispatches; the process does not hand its File lease to a second process. On next startup, File journal recovery runs first, then Run recovery classifies stale claims/dispatch markers. No daemon/service/background process is created.

Recovery classification:
- claimed/precondition_check with no durable dispatch marker: clear stale lease and return to pending (or preserve blocked if reason remains);
- durable executing marker with no confirmed outcome: unknown, regardless of lease expiry;
- verification_pending with durable provider response: fresh verification; if observation is inconclusive, unknown;
- unknown: only action-specific reconciliation may resolve it;
- Run interrupted if process stopped with no in-flight side-effect uncertainty; Run unknown if any Step could have crossed dispatch and remains unresolved;
- corruption, missing audit intent, mismatched digest, invalid tenant links or incomplete journal recovery: repository unavailable/fail closed; do not reconstruct an empty Run or invent a state.

ReconcileInterrupted is a semantic operation with explicit reconciliation owner, expected versions, evidence and fencing. It is not an administrative arbitrary setter.

### 6. Retry and compensation

A retry is permitted only when all are true:
- prior Attempt is definitively known not to have applied, or Action-specific idempotency proves repeating it is safe for observed state;
- fresh preconditions and postconditions establish retry safety;
- Plan integrity, approval, identity, credential binding, authorization, delegation, tenant ownership and policy all revalidate;
- current worker owns a valid fencing token;
- audit intent for the new Attempt is durable before dispatch;
- retry classification and backoff are part of immutable Action contract.

Unknown never transitions directly to retry_wait because of elapsed time or lease expiry. No generic retry policy can override Action classification. Exactly-once external effects are not promised.

Compensation states are reserved. Phase 4 does not run compensation. A future compensation must be a separate typed Action with its own immutable Plan binding, authorization, approval, audit, preconditions, verification and recovery contract; no automatic rollback is inferred.

### 7. Cancellation

Cancellation is a durable cooperative request:
- caller is authenticated and authorized for Run tenant scope;
- repository CAS records cancel_requested and makes ClaimStep reject subsequent claims in the same serialization boundary;
- already executing adapters receive best-effort context cancellation if supported, but no claim is made that remote API request was cancelled;
- if request has not crossed durable dispatch boundary, Step can settle cancelled without invocation;
- if it may have crossed boundary, Step must finish verification/reconciliation and may become succeeded, failed or unknown;
- Run becomes cancelled only when no request is in flight, no unresolved side effect remains and no required Step succeeded; otherwise aggregate to partially_succeeded, failed, verifying or unknown according to actual outcomes;
- cancellation is idempotent; repeated same command returns same receipt. It does not delete history, erase attempts, force terminal state or perform compensation.

The Run Engine rechecks Run cancellation and fencing immediately before every Step dispatch. A cancellation racing with dispatch is serialized by durable dispatch transition: if cancellation linearizes first, dispatch is rejected; if dispatch linearizes first, request may already happen and must be reconciled.

### 8. Runtime and API boundary

Run/Step records are durable source of truth. Events and WebSocket messages carry only change hints and safe identifiers/version; reconnect always reloads Run/Step state via tenant-authorized reads. No client-side state or in-memory queue is authoritative.

The application service exposes create/get/list/cancel operations with explicit tenant and actor resolution. HTTP request context is used only for the request itself; it is not the long-lived worker lifetime. Web worker lifetime is server process context. Desktop worker lifetime is root App process context, not planCtx, session view or window lifecycle. Process shutdown stops local work; restart performs recovery.

Phase 4 exposes no write Action allowlist. Read-only and side-effect-free Action adapters only.


### Audit outcome ordering clarification

Critical Audit and Run/Step persistence are independent durable systems; they cannot be made atomic by sequential calls. Therefore a verified Step outcome is first stored as a provisional result while the Step remains verification_pending, including the intended CriticalOutcome digest and EventID. The Engine then appends the CriticalOutcome using the existing idempotent audit contract. Only after AppendOutcome is confirmed durable may the fenced Step transition to succeeded or failed and the Run aggregate advance.

If AppendOutcome is ambiguous or fails, the Step is classified unknown with reason audit_outcome_pending (or retains an equivalent durable pending-audit marker that recovery must classify as unknown); it is never exposed as succeeded/failed. Recovery reads GetOutcome: if the exact intended outcome exists, it finalizes the Step; if absent, it retries only the idempotent audit append for the already verified result, never the external Action; if conflicting, it fails closed as an integrity incident. If the audit outcome exists but the final Step transition failed, recovery reads the durable provisional result and audit outcome, then completes the same transition with its original command ID/digest.

Audit intent failure occurs before dispatch and therefore leaves the Step undispatched; it is blocked/unavailable, not unknown external outcome. Audit intent lookup/append replay must compare the complete event digest. A CriticalOutcome with CriticalUnknown is used only when action-specific reconciliation establishes that the external result is genuinely unknown; absence of an outcome record is not itself an outcome.

## Phase 4 implementation notes (2026-12-08)

- An `unknown` or `interrupted` Step has no transition into `verification_pending` (ADR-0046 §5). Recovery therefore does not record a provisional result for such a Step: the freshly verified result is carried by the reconciliation command that follows the idempotent Critical Audit append. If the process stops between the append and the finalization, the immutable Critical Audit outcome is the durable verified result and finalizes the Step; a durable provisional result must still equal it exactly. The Action is never invoked again.
- `unknown` to `succeeded`/`failed` binds the reconciliation evidence as the Attempt outcome when no provider response was recorded; a provider result is never invented. File and PostgreSQL behave identically, and the step-level evidence and audit event are attached for every settled outcome.
- A provisional result is stored in the immutable Attempt outcome reference with its result, resource revision, verification time and safe reason code, so recovery can re-append the audit outcome without calling the Action.
- The production Security Gate revalidates Plan integrity, tenant ownership, commit expiry, the Phase 4 allowlist, the approval bound to the exact Plan and the durable facts before every claim and before every potential side effect. It never uses a browser session or the logged-in initiator for Web. The Desktop revalidation limitation identified at the time was subsequently closed by the Phase 4 Desktop security revalidation closure recorded below and in ADR-0052.


### Phase 4 Desktop security revalidation closure (2026-12-10)

- Desktop/File execution revalidation now re-reads the immutable TargetSnapshot named by the committed Plan. It verifies snapshot ID, validity, local-organization ownership, exact Target Group ID/revision and the SHA-256 digest of canonical snapshot content. A missing, corrupt, mismatched or unavailable snapshot fails closed. Checking only the current Target Group head is not sufficient proof of the Plan-bound snapshot.
- The stored Plan is re-read and its digest validated before any facts are trusted. Its complete revision vector is derived from that stored Plan; unknown, duplicate, missing, zero or unexpected revision domains are rejected.
- Local-user execution identity remains exact: the Plan-bound user must still be the current Desktop sign-in, and the session-independent user directory must independently confirm that the account is active and that its current RBAC digest matches the Plan. Logout or signing in as another user blocks execution; no ambient-user or credential fallback is allowed. The directory lookup is deliberately session-independent so account status/RBAC are checked from durable auth state, not inferred from a UI session.
- Each local-user identity is checked for its exact (user, cluster, credential record version); credential metadata must remain user-scoped, owned by that user, unexpired and structurally valid. Target Group, catalog, autonomy policy/profile/binding, local-user and RBAC facts are re-read under the shared File revision coordinator.
- This implementation evidence does not authorize Kubernetes writes or alter the Phase 4 read-only/side-effect-free allowlist.

## Phase 5 mutation verification and recovery contract (2026-12-10)

The Phase 4 verification/recovery protocol remains frozen. The following requirements apply to every Phase 5 mutating Action and are additive.

### 1. Independent postcondition verification

1. A Kubernetes API success response, HTTP status, returned object or accepted request is not proof of a completed Action.
2. After a mutation, the Action adapter performs a new API read through the trusted platform client. It must not use a cache, the precondition observation, the mutation response object or a read issued before the mutation.
3. Verification resolves the exact Plan-bound ClusterID and API Group/Version/Kind/Resource/Namespace/Name/UID. It rejects a missing object, changed UID, changed API Resource, unexpected namespace or ambiguous result.
4. The Action definition lists every postcondition and the exact fields/semantics used to evaluate it. A desired-state mutation does not imply controller convergence, Pod readiness or application health unless those are explicitly part of a separately reviewed Action contract.
5. Verification evidence is bounded and secret-free. The durable Step outcome and Critical Audit outcome are finalized only under the existing Phase 4 audit-outcome ordering contract.

### 2. Unknown outcomes and reconciliation

- A timeout, connection reset, context cancellation after invocation, process crash, response decode failure, lost acknowledgement or persistence/audit ambiguity after possible dispatch is an unknown external outcome unless the adapter can prove no request was sent.
- Unknown is not retried because of elapsed time, lease expiry, process restart or a generic retry policy.
- Recovery acquires the existing valid lease/fencing token, revalidates the full Plan-bound security context and Approval, and invokes only the Action-specific fresh-read reconciliation method.
- Reconciliation may settle the original Attempt only when fresh evidence proves its postcondition or proves that the mutation did not apply and retry is safe. If the target UID changed, observations conflict, the read is unavailable or the state is not classifiable, the result remains unknown and requires operator attention.
- Recovery never creates a new Kubernetes mutation merely to discover what happened. It never substitutes a new target or credential binding.
- A lost/ambiguous Critical Audit intent is resolved using the existing exact EventID/digest readback contract. Until the intent is durably proven, the adapter is not invoked. An ambiguous outcome remains unknown; recovery may complete only the existing audit/outcome protocol and never re-dispatch the original mutation.

### 3. Retry and compensation

1. Retry classification is immutable and Action-specific. A retry requires fresh proof that the previous attempt did not apply, or a formally specified idempotency guarantee for the exact operation and observed target state.
2. Before a retry, all Plan, owner, actor, identity, credential binding, grant, delegation, Approval, policy, target, precondition, lease and fencing checks run again. A new Attempt, Step intent and Critical Audit intent are required.
3. A generic exponential backoff or transport retry cannot override an Action's retry classification. Client-library retries that may repeat a mutation must be disabled or proven safe under the exact Action contract.
4. Compensation is a separate typed Action. It has its own Plan, Approval, risk/blast-radius limit, permissions, target identity, preconditions, audit, verification and recovery. No Phase 5 Action may silently restore an earlier value or claim automatic rollback.

### 4. Failure-injection and recovery evidence

For every allowlisted mutating Action, tests must inject failures before dispatch, after the durable dispatch boundary, during/after request transmission, after server-side mutation with response loss, during fresh verification, during Step outcome persistence, during Critical Audit outcome persistence and during process restart/reconciliation. Assertions must prove that no ambiguous path performs a blind second mutation and that the final state is either independently verified or explicitly unknown. Web and Desktop must produce the same semantic outcome for equivalent facts and failures.

The Desktop revalidation limitation mentioned in the Phase 4 implementation note above was closed by the Phase 4 Desktop security revalidation closure recorded later in this ADR and in ADR-0052. The earlier sentence is historical, not an outstanding Phase 5 prerequisite.
