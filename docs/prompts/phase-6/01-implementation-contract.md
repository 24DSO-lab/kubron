# Phase 6 — Architecture Contract Freeze: Implementation Handoff

- Status: Proposed for architect approval
- Base branch: refactor
- Working branch: phase6/contract-freeze
- Scope: architecture and shared contracts only; no production implementation
- Source ADRs: ADR-0042–0047, ADR-0052, ADR-0056–0057, ADR-0062, ADR-0068, ADR-0071–0073

## 1. Decision summary

Phase 6 extends the existing Plan → Commit → Run → Step → SecurityGate → Critical Audit → dispatch → verification/recovery path. It must not introduce another execution engine, a parallel authorization model, an independent revision coordinator, or a second PostgreSQL pool.

The first release is server-owned Web Runtime only:

- Trusted server events are ingested and durably deduplicated.
- A trusted event is only a request to evaluate current state; it is never an Action, permission, credential, or execution identity.
- A new immutable Plan is resolved from current trusted facts and committed using the existing Plan contract.
- A durable Run is created through a separate autonomous entry point. The existing manual CreateRun path remains manual-only.
- The existing Run Engine executes only if all existing Phase 5 gates and the additional Phase 6 guardrails pass.
- Desktop may manage supported configuration and observe authorized server-owned Runs. Desktop-local triggers and Desktop-local autonomous workers are out of scope.
- The production Action allowlist remains empty. Accepting ADR-0072/0073 or completing infrastructure work does not enable any Action.

No production code, SQL migration, RPC contract, or allowlist entry is authorized by this freeze. ADR-0072 and ADR-0073 remain Proposed until the architect accepts the contracts below.

## 2. Existing architecture: verified reuse points

The audit was performed against the current refactor branch and relevant source packages. The supplied kubron-refactor.zip is older than the current branch and does not contain ADR-0072/0073; the current branch versions of those ADRs were read directly. CONTRIBUTING.md was read before the audit.

### 2.1 Existing domain and execution components

| Concern | Existing owner | Reuse contract |
|---|---|---|
| Immutable Plan, digest, approvals, provenance, revision vector | internal/plan | Extend additively and version canonicalization; do not create an AutonomousPlan aggregate. |
| Typed Operation/Action definitions and exact versions | internal/actioncatalog | Server-side mapping may reference only exact registered Action ID/version pairs. Catalog definitions remain immutable. |
| Policy/Profile/Binding and restrictive evaluation | internal/autonomy | Extend its existing constraints and evaluator; do not introduce a second policy engine. |
| Technical principals and credential bindings | internal/identity | Use existing ServicePrincipal records. Source identity is not an Execution Identity. |
| Grants and Team delegation | internal/authorization | Reuse existing evaluator and exact owner/target checks. No new global permission. |
| Target Group, ownership and immutable target snapshot | internal/target, internal/store, internal/pgstore | Resolve one exact target through trusted owner/catalog resolvers. Never trust target ownership from event payload. |
| Plan consistency and commit | internal/plan, internal/pgstore/plan.go, internal/revisioncoord | Reuse the organization revision fence in PostgreSQL and the one shared File coordinator. |
| Durable Run/Step state, idempotency, leases and fencing | internal/run, internal/run/engine, internal/run/engine/domainrepo, internal/pgstore/run.go | Reuse the existing Run Engine and repositories. No parallel worker or state machine. |
| Final security checks | internal/run/engine/securitygate | Extend the existing gate with Phase 6 facts and enforce them again at the final dispatch boundary. |
| Critical Audit intent/outcome | internal/audit, internal/pgstore/critical.go | Reuse ADR-0038 protocol; no second audit journal. |
| Web HA database ownership | internal/pgstore.Store | Reuse its one pgxpool.Pool; all new PostgreSQL repositories receive the same Store. |
| Desktop File graph | internal/store/phase3file | Reuse its single injected revisioncoord.Coordinator for existing File-backed domains. Do not construct another coordinator. |

### 2.2 Important current behavior that must remain unchanged

1. run.CreateRunService.CreateRun currently accepts only user, manual, and api Plan trigger kinds. Unknown and autonomous trigger kinds are rejected. This is a valuable Phase 5 boundary and must remain so.
2. Run creation atomically stores the Run, complete ordered Step manifest, and tenant-scoped idempotency receipt through run.RunRepository.
3. The Run Engine already revalidates security facts before work and again after durable Critical Audit intent, immediately before the dispatch boundary.
4. domainrepo.Repository.MarkDispatchBoundary is the current fenced CAS that linearizes cancellation against dispatch. It currently does not atomically inspect a Kill Switch row or budget reservation.
5. The engine treats ambiguous dispatch outcomes as Unknown and recovery does not blindly invoke the Action again.
6. pgstore.PlanRepository.CommitPlan uses the organization revision fence and transaction to validate revision sources and commit the immutable Plan.
7. pgstore.PlanRepository.ValidateForExecution revalidates committed Plan facts in a PostgreSQL read-only repeatable-read transaction.
8. PostgreSQL domain repositories use the same pgstore.Store.pool. The File Phase 3 graph constructs one revisioncoord.Coordinator and injects it into target, autonomy, identity, authorization and credential repositories.
9. autonomy.TimeWindow currently contains local start/end minutes and weekdays but no IANA timezone. autonomy.Budget currently contains MaxExecutions, Period and MaxConcurrent; it does not yet express every Phase 6 budget dimension.
10. plan.Provenance currently contains Initiator, TriggerKind, TriggerRef and CreatedAt; it cannot by itself preserve the complete ADR-0072 trigger/source provenance.

These are implementation facts, not permission to change the Phase 5 contracts.

## 3. Shared semantic contracts

The following contracts are the minimum shared API between implementation lanes. Names are illustrative; lanes must not independently invent competing representations.

### 3.1 Trusted source registry and event envelope

A source record is organization-owned, versioned and explicitly enabled/disabled. It binds:

- SourceID and immutable SourceType;
- exact OrganizationID;
- an existing identity.PrincipalRef whose kind is Service;
- the server-owned authentication profile/key or mTLS identity binding;
- allowed EventType + EventVersion pairs;
- maximum event age and source-specific replay policy;
- exact server-side Action candidate mappings;
- lifecycle state and monotonic revision;
- mutation actor, timestamp, reason and Critical Audit reference.

Source authentication must be performed at the trusted server transport boundary. The event body cannot authenticate itself. The authenticated transport identity must resolve to exactly one active source record. Unknown, disabled, ambiguous, expired or revoked sources fail closed.

The normalized event is a closed typed value:

    type TriggerEnvelope struct {
        TriggerID       string
        SourceID        string
        SourceType      string
        OrganizationID  string
        EventType       string
        EventVersion    string
        ObservedAt      time.Time
        TargetReference TargetReference
        CorrelationID   string
        PayloadDigest   Digest
    }

The envelope contains no Action ID, arbitrary Action input, target selector list, credentials, token, grant, delegation, approval, execution identity, shell text, script or Kubernetes request. The raw payload is not persisted; only the canonical digest and explicitly permitted non-sensitive fields are retained.

TargetReference is an opaque lookup hint only. The server resolves Organization and Cluster ownership through existing trusted catalogs, then performs a fresh Kubernetes read to resolve the exact object identity. For an object the identity is ClusterID + API Group + API Version + Kind + API Resource + Namespace + Name + UID; ResourceVersion is a separate action-specific precondition. No fallback by name is allowed. One trigger produces at most one exact target and one Autonomous Plan in this phase.

### 3.2 Source principal, processor principal and Execution Identity

These are separate security facts:

1. Source principal — existing ServicePrincipal bound to the authenticated source registry entry. It proves which registered integration emitted the event.
2. Trigger processor principal — existing server-owned technical principal authorized to perform trigger processing and Plan/Run creation. It is not inferred from the source record or ambient Organization Admin.
3. Execution Identity — the exact identity/credential binding already selected by the trusted Plan resolver for the target and Actions.

The source principal is never copied into Plan.IdentityBinding merely because it emitted the event. The processor principal is not a fallback execution identity. All three are independently validated, tenant-bound and auditable. If the current plan.ActorRef/Provenance representation cannot express these roles without ambiguity, add a versioned Autonomous provenance value rather than overloading the existing Initiator field.

### 3.3 Trigger inbox and deduplication

The deduplication key is exactly:

OrganizationID + SourceID + TriggerID

The durable record binds the key to one canonical PayloadDigest and one processing receipt. The minimum state machine is:

accepted → processing → completed | rejected

A retry may reclaim processing only after its processing lease expires and must advance a fencing epoch. Terminal outcomes are immutable except for append-only diagnostic/audit references.

Rules:

- Same key + same digest returns the existing receipt and never creates another Plan or Run.
- Same key + different digest is a security conflict; preserve the original record, reject the new payload and emit a safe audit event.
- Event delivery is at-least-once; exactly-once delivery is not promised.
- Stale/malformed timestamps, unsupported event versions and unavailable time sources are rejected.
- Out-of-order events may only trigger fresh-state evaluation; they cannot replay historical commands or restore old state.
- An ambiguous storage result is resolved by reading the same key. Never retry under a newly generated TriggerID.
- Inbox reservation, processing-state transition and receipt update are atomic in the durable backend.
- Store only digest, safe metadata, state, lease/fencing, Plan ID/digest, Run ID and safe reason code; never raw payload or secrets.

Plan Commit, Run creation and inbox completion are separate idempotent transactions, not one fictitious distributed transaction. Each stage uses a deterministic tenant-scoped idempotency key derived from the inbox key and stage name. After a crash, the processor reads the existing stage receipt and resumes/reconciles; it never creates a replacement Plan/Run simply because an acknowledgement was lost.

### 3.4 Server-side Action candidate mapping

The mapping key is the exact tuple:

SourceType + EventType + EventVersion

The mapping returns a server-owned, ordered, bounded set of exact actioncatalog.ActionRef candidates and a version/revision. It cannot be supplied or overridden by event data. Every candidate must be present in the immutable built-in catalog and independently pass current Policy, Grants/Delegations, target constraints, Kubernetes RBAC, approval and the production execution allowlist.

The mapping is not an authorization grant. Missing, ambiguous, stale or unsupported mapping means no Plan/Run. A candidate that is not in the production allowlist remains non-executable. No mapping may expand the event's single resolved target.

### 3.5 Autonomous Plan provenance and compatibility

The committed Plan must retain, under its digest:

- source ID/type and source registry revision;
- trigger ID, event type/version, observed time, correlation ID and payload digest;
- source principal and processor principal references;
- tenant owner;
- exact target snapshot and target digest;
- exact Action ID/version and normalized input digests;
- selected Execution Identity and credential-binding reference/version;
- full Policy/Profile/Binding revisions and per-Action autonomy decisions;
- complete existing authorization revision vector;
- budget policy references/revisions and effective limits;
- time-window rule reference/revision and timezone rule version;
- rollout revision and exact canary target identity, if applicable;
- required approvals and existing Plan expiry.

Do not rewrite historical Plan JSON or reinterpret old digests. Introduce an explicit provenance schema/canonicalization version for Autonomous Plans. Legacy Plans remain readable and digest-valid under their original canonicalization version. Unknown or partially populated Autonomous provenance must fail closed.

Plan creation still uses the existing trusted facts resolver and immutable CommitPlan operation. The Autonomous path cannot bypass Draft → Commit, approval binding, revision validation or Plan expiry.

### 3.6 Autonomous Run creation

Keep the existing user-facing/manual CreateRun contract manual-only. Add a separate internal autonomous entry point that requires:

- a completed/valid inbox receipt;
- exact committed Autonomous Plan ID and digest;
- source registry and mapping revisions;
- trusted processor principal;
- tenant-scoped idempotency key;
- fresh Plan and approval validation;
- all existing Action Catalog checks.

It must call the same Run domain factory and the same RunRepository.CreateRun transaction so Run, ordered Steps, manifest digest and idempotency receipt remain identical in semantics. It must not expose an unauthenticated generic RPC that accepts TriggerKind=autonomous.

An Autonomous Run may still be blocked before dispatch. Autonomous mode does not bypass mandatory approvals. The source principal is provenance, not RequestedBy authority and not the execution identity.

### 3.7 Budget policy and durable ledger

Keep declarative policy limits in internal/autonomy; the runtime ledger is an enforcement/persistence contract, not another policy evaluator.

The current autonomy.Budget schema is insufficient for all ADR-0073 dimensions. Extend it with an explicit versioned dimension model. At minimum the semantic dimensions are:

- Runs per window;
- Action dispatch attempts per window;
- concurrent active Runs;
- unique affected targets/objects;
- maximum Action-specific blast radius;
- minimum interval / launch frequency.

Each limit carries its owner scope, exact dimension, value, window semantics, source Policy/Profile reference and revision. Unknown dimensions or unsupported versions block Autonomous; they are never ignored. Effective limits are composed restrictively across Organization, Cluster, Action and other applicable scopes.

A reservation is idempotently keyed by:

OrganizationID + PlanID + PlanDigest + RunID + StepID + AttemptID + BudgetDimension

It also stores the exact Action ID/version, target identity digest, policy revision, amount, window identity, reservation state and safe audit references. A repeated command for the same Attempt returns the original reservation. A different Attempt is accounted according to the dimension's semantics.

Atomicity rules:

- Reserve the Run concurrency slot in the same PostgreSQL transaction that makes the Run executable/queued.
- Reserve per-Action/attempt counters before dispatch and before crossing the dispatch boundary.
- A budget reservation and its corresponding durable Run/Step transition must be coordinated in one transaction or an explicit recoverable reservation protocol with idempotent receipts and fencing. A best-effort sequence of independent writes is not acceptable.
- Do not decrement counters on retries/replays when the dimension counts attempts.
- Release concurrency only after durable terminal settlement allowed by the dimension.
- Unknown external outcomes keep reservations/counters held until ADR-0047 reconciliation proves a releasable outcome.
- Budget storage timeout, conflict, unavailable revision or ambiguous commit blocks dispatch. Resolve ambiguity by reading the same reservation key.

No budget ledger counter is part of the global Plan revision fence: runtime counters change for every execution and must not invalidate unrelated committed Plans. The immutable Plan binds policy revisions and effective limits; the ledger atomically enforces current usage under its own transactional rows. Policy changes advance the security revision source and are revalidated before dispatch.

### 3.8 Time windows

Extend the existing autonomy.TimeWindow compatibly with:

- IANA timezone identifier;
- explicit rule/schema version;
- allowed local weekdays and local start/end minutes;
- optional policy scope/reference/revision through the effective decision.

All persisted timestamps and execution instants are UTC. The IANA timezone is used only to evaluate local calendar windows. Cross-midnight intervals must be represented unambiguously (prefer two adjacent-day intervals rather than implicit wraparound).

Use a deterministic timezone database for both Web and Desktop builds (embed the Go tzdata used by the pinned Go toolchain or an equivalently pinned source). Persist/record the rule version used by the decision. Missing/invalid zone, unavailable timezone data, invalid rule version or clock uncertainty denies dispatch.

DST rules are normative:
- A nonexistent local time in a DST gap never expands an allowed window.
- A repeated local time in a DST fold is allowed only if both possible instants are inside the permitted interval.
- Test both transitions for representative IANA zones and boundaries around midnight.
- Recheck at trigger intake, Plan Commit/Run creation and immediately before every side effect. A Run started in an allowed window does not inherit permission after the window closes.

### 3.9 Kill Switch and rollout

Kill Switch is deny-only and has versioned, auditable state. Its exact scope union is:

- global;
- Organization;
- Cluster;
- exact Action ID + version.

Any active matching switch denies dispatch. State includes monotonic revision, enabled state, actor, timestamp and safe reason code. It is never a grant and cannot override another gate.

Dispatch linearization: the final Kill Switch decision must be serialized with the existing durable MarkDispatchBoundary. In PostgreSQL, the boundary transaction must lock/read the relevant authoritative Kill Switch rows and validate their revisions/state while it commits the fenced Step transition. A Kill Switch update uses the same rows/serialization order. If activation wins first, dispatch is blocked; if the dispatch boundary commits first, the external request has crossed the documented boundary and cannot be recalled. The second SecurityGate check alone is not sufficient because the switch could change between that check and MarkDispatchBoundary.

A stale/unavailable switch store, revision mismatch, ambiguous result or missing required scope read denies dispatch. Never claim that a Kill Switch cancels an already dispatched Kubernetes request; the existing Unknown/reconciliation rules apply.

Rollout is a versioned, deny-by-default control:
- Observe-only: evaluation/audit only, no Autonomous side effects.
- Canary: explicit exact target identities + exact low-risk Action ID/version list + strict budgets + active Kill Switch.
- Controlled expansion: explicit new Policy/Profile/rollout revisions and target list.
- No percentage/random target selection in v1.
- Rollout never changes the production Action allowlist and never turns an Action on by itself.
- Every stage has measurable stop criteria; rollback changes configuration only, not Kubernetes state.

### 3.10 Final SecurityGate and Run Engine flow

The existing Engine remains the only dispatcher. The Phase 6 final flow is:

1. Worker claims the Step using the existing lease/fencing protocol.
2. Load and validate committed Plan, Run and exact Action contract.
3. Resolve fresh target/preconditions and all existing security facts.
4. Evaluate Autonomous Policy decision, source revocation, mapping revision, budget policy, time window, rollout and Kill Switch.
5. Atomically reserve the required budget dimensions for the deterministic Attempt ID.
6. Persist the existing Step intent and append Critical Audit intent.
7. Revalidate all facts after audit intent, including source active state, policy/authorization revisions, target UID/preconditions, time window, rollout, Kill Switch and allowlist.
8. Cross the durable dispatch boundary in a transaction that also enforces budget reservation state, active Kill Switch state/revision, lease/fencing and cancellation ordering.
9. Dispatch through the existing typed Runner only after the boundary is committed.
10. Verify independently; persist outcome and Critical Audit outcome through existing protocols.
11. On timeout/crash/ambiguous external result, mark Unknown and reconcile; never blindly redispatch or automatically refund budget.

If the final transactional boundary cannot be made atomic with the Kill Switch and budget reservation, the Action is not dispatchable in Phase 6. No “check immediately before” approximation may be presented as race-free.


### 3.11 Shared command, result, tenant and error semantics

All lane-facing commands and receipts must be typed, versioned where persisted, and tenant-scoped. The common shape is:

- Command: authenticated caller context (never client-supplied actor authority), exact OwnerScope, stable CommandID/IdempotencyKey, canonical RequestDigest, expected domain revisions/fencing values and a typed payload.
- Receipt: stable resource ID(s), resulting revision/state, canonical request digest, durable receipt reference and an explicit Replayed flag.
- Idempotency: same owner + key + digest returns the original receipt; same owner + key + different digest is a conflict. Never silently reinterpret or overwrite.
- Ownership: OwnerScope is resolved at the application boundary and checked again by the repository. Tenant identifiers in an event or RPC payload are hints only until resolved against the authenticated source and trusted owner catalog.
- Revisions: every mutable security fact has a domain-owned monotonic revision. The organization fence protects Plan Commit consistency; run/step leases and fencing protect worker ownership; ledger reservation revisions protect budget settlement. Do not substitute timestamps for revisions.
- Atomicity: each interface documents its linearization point and its ambiguity/readback rule. Multi-stage workflows use deterministic idempotency keys and durable receipts rather than pretending to have a distributed transaction.
- Errors: callers branch only on typed sentinel/domain codes (invalid, forbidden, not found, conflict/stale revision, unavailable, integrity/recovery required, unknown outcome). Error strings and raw SQL/transport details are not control flow and must not leak secrets.
- Recovery: every ambiguous write is read back by its original stable key. If the outcome cannot be proven, return unavailable/unknown and block side effects. Do not generate a new key to escape an ambiguous result.

For the cross-lane dispatch boundary, the shared request/result shape must additionally carry:

- Autonomous Run creation request: trusted TriggerReceipt reference, exact OwnerScope, committed Plan ID+digest, processor principal, stable idempotency key and the set of concurrency budget reservations to acquire. The PostgreSQL repository must commit Run + ordered Steps + idempotency receipt + concurrency reservation together.
- Final dispatch request: existing Run/Step/Attempt IDs, lease owner/fencing/revision and expected Step version, plus an AutonomousGuardProof containing exact budget reservation IDs, observed Kill Switch scope revisions, and the time-window/rollout decision references.
- The guard proof is not a bearer capability. The PostgreSQL dispatch-boundary transaction must re-read and lock authoritative ledger/switch rows, verify the reservation is active and belongs to this exact Plan/Run/Step/Attempt/Action/Target, verify no matching switch is active and revisions are current, then commit the existing fenced Step dispatch marker. It must return a typed receipt or a typed blocked/stale/unavailable error.
- The repository transaction is the linearization point. If it cannot prove all conditions atomically, it must not commit the dispatch marker and the Runner must not be called.

These semantics apply to Source Registry, Trigger Inbox, Plan creation, Autonomous Run creation, Budget reservations, Kill Switch mutations, Rollout transitions and the final dispatch boundary.

## 4. Storage consistency boundaries

### 4.1 Web / PostgreSQL (the only Autonomous execution backend in v1)

- Reuse the existing pgstore.Store and its single pgxpool.Pool.
- New PostgreSQL repositories are constructed from that Store; do not call pgstore.Open again.
- Add append-only migrations only after semantic contracts are approved.
- Source registry, event mapping, Policy/Profile/Binding, rollout and Kill Switch mutable security facts must participate in the same Organization revision/fencing model as Plan Commit. Their head mutation and fence advance happen in one transaction.
- Inbox key uniqueness, digest conflict, claim lease/fencing and receipt transitions are enforced by database constraints/transactions.
- Budget ledger rows use transactional counters/reservations with stable unique keys and row locks. Do not use in-memory counters or per-replica caches as authority.
- Run/Step creation, concurrency reservation, Step dispatch boundary and Kill Switch decision need explicit transaction boundaries. A transaction that only reads a cached or stale snapshot is insufficient.
- Critical Audit remains the existing durable pgstore.Store.CriticalRecorder() protocol. Do not put secret/event payload content into audit rows.
- Every unknown commit outcome is resolved by readback using the same stable key. A failed readback returns unavailable and blocks progress.

### 4.2 File / Desktop

ADR-0072/0073 explicitly exclude Desktop-local Autonomous triggers and workers in v1. Therefore:

- Do not add a File-backed Autonomous inbox, budget authority, Kill Switch authority or Autonomous worker in this phase.
- Desktop does not locally execute server-owned Autonomous Runs and cannot claim to be authoritative for server budget/rollout/Kill Switch state.
- Desktop configuration/observation goes through authenticated server APIs and normal tenant authorization.
- Existing File-backed Policy/Identity/Authorization/Plan contracts remain intact. Any future File implementation must inject the exact existing phase3file coordinator into all participating domain repositories and use durable atomic replacement/journal semantics; no repository may construct an independent coordinator.
- Lane B must still provide a File implementation and File/PostgreSQL contract tests for the budget repository's documented storage semantics. File guarantees are single-process only and must use the existing shared phase3file revision coordinator and atomic file persistence. The ledger must serialize reservation/settlement through that existing coordinator and durable atomic replacement; it must not advance the global Plan revision fence for every usage counter update. This File backend is not an Autonomous execution authority in v1 and must not be wired to a Desktop worker.
- Lane C should provide File contract coverage for versioned control-state persistence where the existing autonomy File repository composition supports it; it must not make File authoritative for server-owned Autonomous dispatch.
- Trigger Inbox remains PostgreSQL/Web-only in v1 because Desktop-local triggers are excluded.

This is the only interpretation consistent with the first-version Web-only execution boundary and Lane B's explicit File/PostgreSQL contract-test requirement. If the architect expects File-backed Autonomous execution in Phase 6, ADR-0072/0073 and ADR-0052 must be amended before implementation; it must not be inferred by a lane.

## 5. Lane ownership and integration order

A lane owns the listed files exclusively. Shared interfaces below are frozen by this document; changes require the named integration owner and architect approval. No two lanes edit the same file concurrently.

### Lane A — Trusted source registry, ingress contract and trigger inbox

Owns:
- New internal/trigger/** domain package (types, validation, canonical digest, registry/inbox ports and services).
- New internal/pgstore/trigger.go and trigger-related migration files/tests.
- internal/server ingress adapter files dedicated to the authenticated trigger endpoint (new files only; shared server routing integration is Lane E).
- Trigger-specific contract/property tests.

Must not:
- Dispatch Actions, create Kubernetes clients, resolve credentials or change the Run Engine.
- Add source principals or hidden global permissions.
- Accept arbitrary Action or target scope from event payload.

Depends on: frozen envelope, source authentication binding, inbox receipt, source-to-ServicePrincipal and mapping contracts.

### Lane B — Budget ledger and deterministic time-window enforcement

Owns:
- Additive budget/time-window schema and evaluator changes in internal/autonomy/**.
- New runtime enforcement package internal/run/guardrails/** (pure evaluators and storage ports only; no worker/dispatcher).
- File budget repository integrated with the existing File domain graph and its single shared revisioncoord.Coordinator; preserve single-process-only guarantees. Lane B owns the phase3file composition handoff for this addition.
- New PostgreSQL budget repository/migration files in internal/pgstore/budget.go and tests, reusing the existing Store pool.
- Shared File/PostgreSQL contract tests plus property and DST tests.

Must not:
- Create another policy evaluator or Run Engine.
- Store authoritative counters in process memory.
- Change the existing Run/Step state machine without Lane D integration.

Depends on: exact policy composition semantics, budget dimensions and windows approved in §3.7–3.8.

### Lane C — Kill Switch and staged rollout controls

Owns:
- New Kill Switch and rollout domain types/services/repository ports in internal/autonomy/** (separate files; shared type changes coordinated with Lane B).
- File control-state repository/contract coverage only where supported by the existing autonomy File graph; it must use the shared revision coordinator.
- New PostgreSQL repositories/migration files internal/pgstore/autonomy_controls.go and tests.
- State-transition, owner-scope, monotonic-revision and audit contract tests.

Must not:
- Add allow semantics or change the Action production allowlist.
- Implement a second authorization or audit system.
- Modify the dispatch boundary implementation (Lane D owns it).

Depends on: exact scope model, versioning, mutation authorization and Critical Audit contract.

### Lane D — Plan/Run/SecurityGate shared integration

Owns:
- internal/plan/** changes for versioned Autonomous provenance and trusted Plan facts.
- internal/run/** changes for a separate autonomous Run creation service/command while preserving manual CreateRun.
- internal/run/engine/securitygate/** Phase 6 fact checks.
- internal/run/engine/engine.go, internal/run/engine/types.go and internal/run/engine/domainrepo/** for budget reservation handoff and atomic final dispatch boundary.
- Cross-domain contract/integration tests for the shared engine.

Must not:
- Implement source registry, budget persistence or Kill Switch persistence (A/B/C own those).
- Relax Phase 5 approval, authorization, target, fencing, Critical Audit, Unknown or recovery guarantees.
- Enable production Actions.

Depends on: A/B/C frozen ports. D is the only owner of shared Run Engine dispatch files.

### Lane E — Web Runtime composition and HA

Owns:
- cmd/kubron-server/main.go and dedicated new server composition files.
- internal/app Web runtime composition files for source registry, inbox processor, budget/control repositories and existing RunRuntime.
- Web-only scheduled inbox processing integration using the existing internal/jobs leader-lock pattern or an explicitly approved equivalent.
- Web API composition/authorization integration files not owned by Lane A's dedicated ingress handler.
- PostgreSQL HA/restart/reconnect integration tests.

Must not:
- Open a second PostgreSQL pool.
- Create a second worker supervisor for Run execution.
- Add a Desktop daemon or local Autonomous worker.
- Move server-owned state into browser sessions.

Depends on: A–D frozen interfaces. Use the existing pgstore Store, jobs.Locker/PostgreSQL leader-lock pattern where appropriate, and existing RunRuntime.

### Lane F — Desktop configuration and observation parity

Owns:
- Dedicated Desktop app RPC/view integration files for server-backed management of Policy/Profile, Trigger Source, Budget, Time Window, Kill Switch and Rollout configuration, plus read-only Run/Step observation.
- New Vue components under frontend/src/components/autonomy/** (if required by the accepted UX).
- Related frontend types and i18n locale keys for all supported languages.
- Desktop authorization and UI tests.

Must not:
- Start an autonomous worker or process local triggers.
- Persist authoritative budgets, Kill Switch state or rollout decisions in the Desktop File store.
- Reuse ambient local cluster credentials for server-owned Runs.

Depends on: D/E read-only and configuration APIs. Any visible UI text follows CONTRIBUTING.md localization rules.

### Lane G — Integrated acceptance, failure injection and security review

Owns:
- Cross-lane integration/security tests under dedicated internal/app and PostgreSQL test files.
- Failure-injection matrix and acceptance evidence.
- Review coordination and exact commit/CI evidence.
- No production implementation files except test-only additions explicitly assigned by the integration owner.

Must not:
- Weaken contracts to make tests pass.
- Change ADRs to match accidental implementation behavior.
- Enable Actions or approve itself as the independent security reviewer.

Depends on: A–F integrated candidate. G is the final integration gate.

### 5.1 Dependency graph

    A ─┐
    B ─┼──> D ───> E ──┐
    C ─┘       └──> F ─┼──> G
                       ┘

A, B and C may proceed in parallel only after §3 shared contracts and ownership are accepted. D begins only after A/B/C ports are frozen. E and F may proceed in parallel after D freezes the shared API. G begins against one integrated candidate and cannot accept partial lane branches as proof.

### 5.2 Shared-file integration ownership

| Shared file/contract | Single owner |
|---|---|
| internal/plan/types.go, canonicalization and Plan service | Lane D |
| internal/run/commands.go, service.go, Run domain API | Lane D |
| internal/run/engine/engine.go, types.go, domainrepo/** | Lane D |
| internal/run/engine/securitygate/** | Lane D |
| internal/autonomy shared Policy/constraint types | Lane B (Lane C contributes through reviewed handoff; B integrates shared type changes) |
| internal/pgstore/store.go, migrations.go | Lane E integration owner; A/B/C add isolated repository/migration files and submit migration registration as a single ordered handoff |
| internal/store/phase3file/store.go | Lane B integrates the File budget repository using the existing shared coordinator; other lanes submit changes through B |
| cmd/kubron-server/main.go, internal/app/run_runtime.go | Lane E |
| Dedicated trigger HTTP handler | Lane A; router registration by Lane E |
| Frontend shared navigation/i18n locale indexes | Lane F integration owner |

A/B/C may create their own isolated migration SQL files, but only Lane E owns migration ordering/registration and resolves collisions. The pgstore.Store struct and pool lifecycle are never independently modified by multiple lanes.

## 6. Required contract tests before implementation lanes start

### Source and inbox
- Valid authenticated source; unknown, disabled, revoked and ambiguous source.
- Transport identity spoofing, envelope tampering and unsupported event version.
- Tenant mismatch and source principal owner mismatch.
- Same key/same digest replay; same key/different digest conflict.
- Concurrent duplicate delivery; stale inbox lease; fencing takeover.
- Crash after inbox reservation, Plan draft, Plan commit, Run create and before inbox completion.
- Ambiguous storage commit/readback; prove no new TriggerID or duplicate Plan/Run.
- Out-of-order and stale events; no historical command replay.
- Payload cannot select Action, identity, credential, tenant, approvals or expanded target scope.

### Plan and Run
- Full immutable provenance and digest stability.
- Legacy Plan canonicalization/digest compatibility.
- Source registry/mapping revision changes between resolution and Commit.
- Autonomous Plan uses existing target, authorization, identity, Policy and revision checks.
- Existing manual CreateRun rejects autonomous provenance.
- Autonomous Run requires valid inbox receipt and committed Plan; idempotent replay returns same Run/Step manifest.
- Required approval still blocks autonomous Run/dispatch.
- Source principal, processor principal and Execution Identity are independently bound.

### Budgets and time
- Concurrent Run reservations across independent PostgreSQL connections/replicas.
- Same Attempt idempotency; distinct Attempt accounting.
- Run/action/target/blast-radius/frequency dimensions and restrictive parent/child composition.
- Unknown budget dimension/version, stale policy revision and unavailable ledger fail closed.
- Restart, retry, duplicate processing and Unknown/reconciliation do not double-charge or prematurely refund.
- UTC persistence; IANA zone validation; DST gap/fold; midnight boundary; invalid/missing tzdata.
- Time window rechecked before every side effect, not only Plan/Run creation.

### Kill Switch and rollout
- Global, Organization, Cluster and exact Action ID/version scopes; OR composition.
- Enable/disable CAS, audit intent/outcome, monotonic revision and stale writer.
- Kill Switch update racing final dispatch boundary in both serial orders.
- Switch unavailable/stale/ambiguous blocks dispatch.
- Prove switch activation after committed dispatch boundary does not misreport an already-dispatched request as cancelled.
- Observe-only has zero dispatches; canary exact target matching; controlled expansion requires new revision.
- Rollout never changes production Action allowlist.

### Engine, recovery and HA
- Budget + Run/Step + Kill Switch dispatch boundary atomicity.
- Critical Audit intent unavailable/ambiguous means zero Runner calls.
- Final SecurityGate denial after audit intent means zero Runner calls.
- Worker crash before/after dispatch boundary, lost response, lease expiry/takeover and Unknown recovery.
- No blind redispatch, no automatic compensation, no automatic rollback.
- Web multi-replica duplicate inbox processing and Run creation.
- Restart/reconnect recovers from durable receipts and current security facts.
- Desktop has no local autonomous worker and cannot mutate server-owned state outside authorized APIs.
- Production allowlist remains empty throughout the phase until a separate exact Action review. In particular, kubernetes.deployment.scale@1 is not enabled automatically by Phase 6 acceptance.

## 7. Conflict and risk register

| Finding | Impact | Required resolution |
|---|---|---|
| ADR-0072/0073 are Proposed, while ADR-0052 Phase 6 entry criteria require them Accepted before implementation. | Starting production implementation now would violate the phase gate. | This PR is contract handoff only. Architect must accept/revise ADR-0072/0073 before A–G implementation. |
| Current Plan provenance cannot preserve full trigger/source/processor facts. | Reusing TriggerRef alone loses security provenance and revision binding. | Add a versioned Autonomous provenance payload; preserve legacy digest validation. |
| Current CreateRun rejects autonomous trigger kinds. | Simply relaxing the switch would silently weaken Phase 5 manual-only semantics. | Keep manual service unchanged; add a separate receipt-gated internal autonomous service. |
| Existing TimeWindow has no IANA timezone; existing Budget covers only execution count and concurrency. | ADR-0073 cannot be implemented faithfully with current fields. | Approve a versioned additive schema before migrations; unknown dimensions fail closed. |
| Current SecurityGate check and MarkDispatchBoundary are separate operations. | Kill Switch can be enabled in the race between the final check and boundary. | Make Kill Switch state/revision part of the same serialized final dispatch transaction. |
| Budget reservation currently has no shared Run/Step transaction contract. | Separate best-effort writes permit overrun, double-charge or early refund. | Define idempotent reservations and transaction/recovery semantics before engine integration. |
| File backend is used by Desktop, but Phase 6 v1 is Web-only. | Implementing a local File ledger/worker would contradict ADR-0072/0073. | Explicitly leave Autonomous persistence/worker unsupported on File; Desktop only manages/observes server state. |
| pgstore.Store and migration registry are shared integration surfaces. | Parallel edits can create pool duplication or migration-order conflicts. | One Lane E integrator owns Store lifecycle and migration registration; lanes add isolated files. |
| Existing global organization fence is appropriate for security configuration but not high-volume usage counters. | Advancing it for every inbox/budget/Run event would cause avoidable contention and invalidate unrelated Plans. | Advance the fence for mutable security facts; use domain row locks/idempotency for inbox and usage ledger counters. |

## 8. Required architect decisions

The following are real contract decisions and must be approved before A/B/C begin:

1. Approve the source-authentication mechanism(s) and how a transport identity maps to exactly one registry entry.
2. Approve the distinction and concrete representation of source principal, trigger processor principal and Execution Identity.
3. Approve the Autonomous provenance schema version and its inclusion in Plan digest/canonicalization.
4. Approve the exact budget dimensions, window semantics, unique-target counting and blast-radius unit for each Action.
5. Approve timezone database pinning/version recording and the DST fold/gap rules above.
6. Approve the transactional design for Run concurrency reservation, Attempt budget reservation and Kill Switch final dispatch serialization.
7. Confirm File/Desktop is intentionally unsupported for Autonomous execution in v1.
8. Approve the proposed A–G file ownership and dependency order.
9. Confirm no production Action is to be enabled as part of this phase.

No lane should silently choose a different answer. If the architect rejects a proposal, revise this contract and the relevant Proposed ADR before implementation.

## 9. Exit condition for this freeze

This architecture freeze is ready for approval when:

- The architect accepts the semantic contracts in §3.
- The architect resolves the decisions in §8.
- ADR-0072 and ADR-0073 are updated to Accepted (or explicitly superseded) without weakening ADR-0042–0047, ADR-0052, ADR-0056–0057, ADR-0062, ADR-0068 or ADR-0071.
- The A–G ownership table is accepted.
- The resulting contracts are suitable for independent lane contract tests.

This PR does not mark Phase 6 implemented, does not alter production behavior, does not add migrations and does not change the production Action allowlist.
