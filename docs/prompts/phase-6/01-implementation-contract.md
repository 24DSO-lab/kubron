# Phase 6 — Architecture Contract Freeze: Implementation Handoff

- Status: Accepted — semantic contracts approved 2026-12-14; D0 transaction-boundary corrections are mandatory integration amendments
- Base branch: refactor
- Working branch: phase6/contract-freeze
- Scope: architecture and shared contracts only; no production implementation
- Source ADRs: ADR-0042–0047, ADR-0052, ADR-0056–0057, ADR-0062, ADR-0068, ADR-0071–0075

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

This contract authorizes implementation lanes to implement the accepted semantic contracts below, subject to ownership, migration and security gates. ADR-0072 and ADR-0073 are Accepted. This freeze does not authorize enabling any Production Action or moving migration proposals into the active migration sequence without Lane E integration.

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

The architect approved the following v1 role separation on 2026-12-23:

1. Source principal — the Organization-owned ServicePrincipal bound to the authenticated Source registry entry. It authenticates the Source, is used for fresh Target reads, and is also the execution identity for the single Action fixed by that Source's server-owned Action Mapping.
2. Trigger processor principal — a separate server-configured Organization-owned ServicePrincipal authorized only for receipt processing and Plan/Run handoff. It is not inferred from the Source record or ambient Organization Admin and is never an Action credential fallback.
3. Execution Identity — for v1, this is the Source ServicePrincipal above, pinned by the Plan's exact technical IdentityBinding, CredentialBinding revision and credential version. No separate execution-principal selector is added to Action Mapping.

Source ownership or event authentication does not grant Action authority. The Source ServicePrincipal must independently be active in the same Organization and pass the ordinary exact Operation/Action/Target Grant plus every existing authorization, Policy, SecurityGate, Target ownership, Kubernetes Authorization API, typed ActionPreflight, provenance and dispatch check. Missing or ambiguous Grant, identity, credential binding or audit evidence fails closed. Initiating user and processor principal are never execution/credential fallbacks. Later Source changes cannot rebind a committed Plan; live revocation checks remain mandatory at dispatch.

The processor and Source execution principal are distinct typed provenance roles. The Plan's digest-covered Autonomous provenance cross-checks the Source principal against its technical IdentityBinding. Do not introduce a second identity lifecycle or authorization model.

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
4. Evaluate Autonomous Policy decision, source trust/revocation, source-to-ServicePrincipal mapping, mapping revision, budget policy, time window, rollout and Action allowlist.
5. Atomically reserve the required budget dimensions for the deterministic Attempt ID.
6. Persist the existing Step intent and append Critical Audit intent.
7. Revalidate all facts after audit intent. This is a preflight only; it is not the final authorization decision.
8. The final PostgreSQL dispatch transaction acquires the authoritative Kill Switch scope locks, locks every required security revision head, compares the complete Plan-bound revision vector with current revisions, verifies exact current facts and samples trusted database time for the Time Window decision in the same SQL statement that commits the existing fenced Step dispatch marker.
9. Dispatch through the existing typed Runner only after the transaction commits and the existing ValidateFence succeeds.
10. Verify independently; persist outcome and Critical Audit outcome through existing protocols.
11. On timeout/crash/ambiguous external result, mark Unknown and reconcile; never blindly redispatch or automatically refund budget.

The final transaction is not allowed to trust a positive SecurityGate result, a cached revision, or a time-window proof produced before the transaction. It must either prove every required fact at the boundary or deny dispatch. If any fact domain cannot participate in the revision-head protocol described in §10.10, the corresponding Action is not dispatchable in Phase 6 until that gap is closed. No “check immediately before” approximation may be presented as race-free.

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

## 3.12 Native Desktop-to-Server transport (Q1 — Accepted)

ADR-0075 is Accepted. Option A — a native Desktop HTTP(S) client with a dedicated protected server API authentication contract — is the only approved Phase 6 Desktop-to-Server transport.

- Desktop authenticates through OIDC Authorization Code + PKCE S256 using the system browser and a public client without client secret. The existing ADR-0059 loopback callback may be reused, but its local Desktop identity/session is not itself server API authorization.
- The API access token must have the exact Kubron Server API audience. ID tokens, browser cookies/CSRF state, Wails bindings, local Desktop identity and kubeconfig are not API credentials.
- Server validates the configured issuer, audience, signature/JWKS or configured introspection profile, expiry, scopes/claims and applicable revocation/session facts. Unknown or unverifiable tokens deny access. Server authorization remains authoritative on every request.
- Server principal is resolved using the established identity model (issuer + subject); email/name claims are not automatic account-linking authority. Roles, tenant membership, deployment scope and operator status come from server-side records and authorization.
- Desktop uses a native typed HTTP client and explicit Bearer auth. HTTPS system trust and hostname verification are mandatory; redirects for authenticated requests are disabled; credentials never cross origins or server connections.
- Access tokens remain in memory. Refresh credentials may be persisted only in a supported OS credential vault; no plaintext/config/browser-storage fallback. If no vault is available, use memory-only auth and require reauthentication after app exit.
- Reads may retry within bounded policy. Mutations use stable API idempotency keys where supported; timeout after possible send is Unknown and requires same-key readback/reconciliation. Never retry under a new key.
- Lane E owns server authentication/token validation, principal mapping, revocation/expiry semantics, protected API auth middleware and server contract tests. Lane F owns native transport, system-browser PKCE integration, endpoint trust UX, OS vault, refresh/re-auth lifecycle and client transport tests.
- No WebView remote origin, browser-cookie RPC, Wails binding transport, mTLS requirement, certificate pinning or device authorization flow is introduced by this decision. Any such change requires a separate ADR.
- Existing Phase 5 Desktop local Run Engine remains separate. No Desktop Autonomous worker/daemon; closing Desktop does not stop server-owned Runs. Production Action allowlist remains empty.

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

ADR-0072/0073 exclude Desktop-local Autonomous triggers and workers in v1. The File store is therefore not an authority for accepting triggers, creating Autonomous Runs, enforcing server budgets, evaluating Kill Switch state, or dispatching Actions.

- Desktop configuration and observation go through authenticated server APIs and normal tenant authorization.
- Desktop remote access uses the ADR-0075 native Bearer transport; browser cookies/CSRF and Wails in-process bindings are not server transport.
- Desktop credentials are isolated per canonical server origin/issuer and persisted only through an OS credential vault; no plaintext fallback.
- Existing File-backed Policy/Identity/Authorization/Plan contracts remain intact. Any additive File repository must use the exact existing phase3file coordinator and process lock; no repository may construct an independent coordinator.
- Prompt 3 explicitly requires File/PostgreSQL budget contract tests. Satisfy this with a File contract/reference adapter only if it can be safely composed into the existing File graph. It provides single-process persistence semantics and is not wired to a Desktop worker or treated as Web HA authority.
- The File budget adapter must serialize its own durable reservation/settlement through the existing shared coordinator and atomic replacement. Usage-counter changes must not advance the global Plan security revision fence for every counter update.
- If the current File composition cannot host the adapter safely, provide a contract-compatible test adapter and document the limitation; do not introduce a second coordinator or claim unsupported File guarantees.
- Lane C may provide File contract coverage for configuration/control-state persistence only where supported by the existing autonomy File graph. File never becomes authoritative for server-side Kill Switch or rollout decisions.
- Trigger Inbox, Autonomous Run creation/execution, authoritative budget accounting, Kill Switch and rollout decisions remain PostgreSQL/Web-only in v1.

File contract tests prove only the documented single-process behavior. They do not prove cross-process locking or Web HA. If the architect expects File-backed Autonomous execution in Phase 6, ADR-0072/0073 and ADR-0052 must be amended before implementation; it must not be inferred by a lane.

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
| internal/pgstore/store.go | Lane E is the sole owner of Store lifecycle/composition; no lane opens another pool. |
| internal/store/phase3file/store.go | Lane B integrates the File budget repository using the existing shared coordinator; other lanes submit changes through B |
| cmd/kubron-server/main.go, internal/app/run_runtime.go | Lane E |
| Dedicated trigger HTTP handler | Lane A; router registration by Lane E |
| Frontend shared navigation/i18n locale indexes | Lane F integration owner |

`pgstore.Migrations()` embeds `migrations/*.sql` and `migrate.Load` sorts and requires a contiguous sequence starting at 0001, with matching up/down files for every version. There is no separate per-migration registration list. Therefore one migration integrator (designated before implementation; Lane E may coordinate but does not own every SQL change) assigns the next contiguous versions and reviews the complete ordered set. Parallel lanes must not independently choose migration numbers or create gaps/duplicate versions. Every migration is immutable after merge and requires both up/down files. The pgstore.Store struct and pool lifecycle are never independently modified by multiple lanes.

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

## 8. Required approvals and phase preconditions

The following items must be resolved before A/B/C begin. Items 1–8 are architectural decisions requiring approval; item 9 is an immutable Phase 6 scope invariant to enforce, not a decision to reopen:

1. Approve the source-authentication mechanism(s) and how a transport identity maps to exactly one registry entry.
2. **Approved 2026-12-23:** Source ServicePrincipal is the execution identity for its one mapped Action; the separate processor principal is processing-only. No separate Action Mapping execution-principal field.
3. Approve the Autonomous provenance schema version and its inclusion in Plan digest/canonicalization.
4. Approve the budget dimensions and window semantics, the unique-target accounting key, and the normative ImpactContract format and principles (required fields, measurable impact model, boundedness and fail-closed behavior). The architect approves the contract shape and rules—not a universal blast-radius unit for all Actions and not each Action's concrete ImpactContract. Each exact Action version's impact units, observations, limits and indirect effects are reviewed separately by its Action owner and security reviewer before that Action is admitted to the production allowlist.
5. Approve timezone database pinning/version recording and the DST fold/gap rules above.
6. Approve the transactional design for Run concurrency reservation, Attempt budget reservation and Kill Switch final dispatch serialization.
7. Confirm File/Desktop is intentionally unsupported for Autonomous execution in v1.
8. Approve the proposed A–G file ownership and dependency order as the explicit architectural delivery gate G-01 in §16.1.
9. Apply the phase invariant in §16.2: no production Action may be enabled as part of Phase 6. This is a fixed scope constraint, not a decision to be re-approved per Action; each Action's separate allowlist admission remains outside this phase and requires its own review.

No lane should silently choose a different answer. If the architect rejects a proposal, revise this contract and the relevant Proposed ADR before implementation.

## 9. Exit condition for this freeze

This architecture freeze is ready for approval when:

- The architect accepts the semantic contracts in §3.
- The architect resolves the decisions in §8.
- ADR-0072 and ADR-0073 are updated to Accepted (or explicitly superseded) without weakening ADR-0042–0047, ADR-0052, ADR-0056–0057, ADR-0062, ADR-0068 or ADR-0071.
- The A–G ownership table and dependency order are accepted under gate G-01 (§16.1).
- The Phase 6 production-allowlist prohibition in §16.2 is preserved as a non-negotiable scope invariant.
- The resulting contracts are suitable for independent lane contract tests.

This PR does not mark Phase 6 implemented, does not alter production behavior, does not add migrations and does not change the production Action allowlist.


## 10. Executable shared contracts (normative)

This section turns the semantic rules above into implementable boundaries. Names below are proposed contract names, not claims that these types already exist. Lanes may choose idiomatic Go names, but may not change the invariants or split one atomic operation across unrelated repositories.

### 10.1 Trust boundary and command flow

The only accepted ingress path is:

~~~text
Transport authentication
  -> strict envelope parsing and authentication
  -> Source Registry resolution
  -> durable Inbox.Accept (idempotent)
  -> Inbox.Claim (lease + fencing epoch)
  -> source/mapping revision revalidation
  -> trusted target resolution
  -> fresh Draft Plan resolution
  -> immutable Plan Commit
  -> CreateAutonomousRun (receipt-gated, atomic)
  -> existing Run Worker / Engine
  -> SecurityGate
  -> Critical Audit intent
  -> atomic DispatchGuard + MarkDispatchBoundary
  -> Runner.Invoke
  -> independent Verify
  -> audit outcome + budget settlement/reconciliation
  -> Inbox terminal receipt
~~~

The HTTP handler ends after durable acceptance (or an idempotent receipt response). It must not synchronously own Plan creation, Run execution, or worker lifetime. A timeout after acceptance is resolved by retrying the same tenant-scoped key and reading the same receipt.

### 10.2 Minimal port shapes

The following illustrates the required separation. Do not expose implementation repositories directly to HTTP handlers.

~~~go
type SourceAuthenticator interface {
    Authenticate(ctx context.Context, request IngressRequest) (AuthenticatedSource, error)
}

type TriggerInbox interface {
    Accept(ctx context.Context, cmd AcceptTrigger) (TriggerReceipt, error)
    Claim(ctx context.Context, cmd ClaimTrigger) (TriggerClaim, error)
    Complete(ctx context.Context, cmd CompleteTrigger) (TriggerReceipt, error)
    Reject(ctx context.Context, cmd RejectTrigger) (TriggerReceipt, error)
    Resolve(ctx context.Context, owner OwnerScope, key TriggerKey) (TriggerReceipt, error)
}

type AutonomousProcessor interface {
    Process(ctx context.Context, claim TriggerClaim) (ProcessReceipt, error)
}

type AutonomousRunCreator interface {
    CreateAutonomousRun(ctx context.Context, cmd CreateAutonomousRunCommand) (CreateAutonomousRunReceipt, error)
}

type DispatchGuard interface {
    // Runs inside the transaction that commits the existing fenced Step dispatch marker.
    // A preflight-only check is insufficient.
    AuthorizeAndCommit(ctx context.Context, cmd DispatchGuardCommand) (DispatchGuardReceipt, error)
}
~~~

The actual Run Engine must continue to depend on narrow ports. It must not import pgstore, trigger HTTP packages, or concrete budget/Kill Switch repositories. PostgreSQL composes those ports behind the existing domainrepo.Repository / pgstore.Store transaction boundary. File implementations may satisfy domain contracts for tests/configuration but cannot be selected by the Web Autonomous worker.

### 10.3 Stable idempotency keys

Use domain-separated, deterministic keys. Never concatenate unescaped user strings with a delimiter.

- Inbox: (OrganizationID, SourceID, TriggerID); uniqueness is enforced by PostgreSQL.
- Plan processing: (InboxReceiptID, MappingRevision, PlanResolutionGeneration); retry of the same accepted event and same mapping generation resolves the same committed Plan or same in-progress receipt.
- Autonomous Run: (InboxReceiptID, PlanID, PlanDigest); uniqueness is enforced in the same transaction as Run, Step manifest, and concurrency reservations.
- Budget reservation: (BudgetID, OwnerScope, RunID, StepID, AttemptID, Metric); unique per semantic reservation, not per worker.
- Dispatch: existing (RunID, StepID, AttemptID, fencing token) remains authoritative; guard evaluation must not generate a new AttemptID on retry of an ambiguous transaction.
- Settlement: (ReservationID, SettlementKind); append-only/idempotent.

A caller must read back using the exact same key after timeout or ambiguous commit. It must never mint a replacement TriggerID, Run ID, AttemptID, or reservation key to escape an unknown result.

### 10.4 Source and trigger provenance snapshot

The durable receipt must preserve enough facts to explain and revalidate the event without trusting the current mutable registry as historical evidence:

- tenant-scoped TriggerKey and canonical PayloadDigest;
- SourceID, SourceType, SourceRevision and exact OrganizationID;
- authenticated Source PrincipalRef and its owner/revision at authentication time;
- authentication method and immutable credential/key identifier (mTLS certificate fingerprint or signing KeyID);
- authenticated-at UTC instant, received-at UTC instant and normalized ObservedAt UTC instant;
- EventType/EventVersion and canonicalization/authentication profile version;
- correlation identifier and safe target reference/digest;
- processing lease/fencing epoch and append-only receipt transitions;
- safe rejection code and Critical Audit reference where applicable.

Do not persist raw credentials, private keys, bearer tokens, kubeconfig, or unredacted event bodies. If an event field is required for processing, persist only an allowlisted typed projection with a strict size bound and a documented retention class.

Historical authentication evidence is immutable. Current trust is not: before Plan Commit and again at each dispatch, verify that the source has not been disabled/revoked where the ADR/policy requires continued trust, and that source-to-principal binding and mapping revisions are current. Revocation must not erase the old receipt or rewrite the identity that authenticated it.

### 10.5 Inbox state machine and fencing

The inbox state machine is:

~~~text
accepted -> processing(epoch N, lease)
processing -> completed
processing -> rejected
processing(epoch N, expired) -> processing(epoch N+1, new lease)
~~~

Rules:

1. accepted is created only after authentication and durable uniqueness reservation.
2. A claim increments a monotonic fencing epoch and records worker/lease expiry in UTC.
3. Only the current epoch may append processing progress or a terminal receipt.
4. An expired worker may continue computing, but every write using its old epoch is rejected.
5. completed and rejected are terminal and immutable; diagnostics may be appended separately.
6. A crash between Plan Commit and Run creation resumes by resolving the same Plan idempotency key and then the same Run key.
7. A crash after Run creation but before inbox completion resolves the existing Run and completes the same receipt; it does not create another Run.
8. A digest conflict never changes the original receipt, lease, Plan, or Run.
9. An accepted event whose source is revoked before Plan Commit is not promoted into a new Run. A Run already committed remains attributable to its original source and is subject to current SecurityGate policy; revocation behavior must be explicit in the decision register.

### 10.6 Autonomous Run creation contract

CreateRunService.CreateRun remains unchanged and continues to reject all trigger kinds other than its existing manual/user/api set.

The autonomous path is a separate internal application service with all of these properties:

- not registered as a public RPC/HTTP method;
- not callable with a client-supplied ActorRef or a caller-selected trigger kind;
- accepts a verified Inbox receipt reference, committed Plan ID+digest, trusted owner scope, server-generated idempotency key, and typed processor attribution;
- reads receipt and Plan from trusted repositories; it does not trust copies supplied in the command;
- proves receipt state is eligible, tenant/source/mapping revisions are current, Plan provenance matches the receipt, and Plan is committed and unexpired;
- proves Action Catalog versions, exact target snapshot, policy decision, approval state and identity bindings remain structurally valid;
- atomically writes Run, complete ordered Step manifest, idempotency receipt, and required concurrent-Run reservation;
- returns the original Run on replay of the same key and rejects key/digest mismatch;
- does not synthesize user approval, interactive user identity, Grant, Delegation or Execution Identity.

Identity attribution rule: do not put a technical processor principal into Run.RequestedBy merely by setting ActorRef{Kind: "system"}. RequestedBy is an existing Plan/Run attribution field and may be interpreted by existing authorization/audit code as an actor. Preserve it for its current semantics. Add a separately typed, versioned Autonomous attribution field for SourcePrincipalRef, ProcessorPrincipalRef, and TriggerReceiptRef (or an equivalent immutable reference set); Execution Identity remains the per-Action identity already bound by the Plan. The processor principal is not an execution credential and receives no implicit authority from this attribution.

If the current Run aggregate or persistence codecs cannot add this attribution compatibly, treat that as a schema/versioned contract change. Do not silently overload existing fields or reinterpret historical Runs.

### 10.7 Budget metric semantics

Every budget is an immutable, versioned rule with BudgetID, OwnerScope, Metric, Limit, WindowKind, WindowSpec, optional IANA TimeZone, Revision, lifecycle, and audit provenance.

Metric meanings for v1:

| Metric | Counted event | Reservation/settlement rule |
|---|---|---|
| Runs per window | Successful durable Autonomous Run creation | Reserve atomically with Run creation; count remains consumed after Run terminal state. |
| Concurrent Runs | Run enters queued/active lifecycle | Reserve atomically with Run creation; release only after a durable terminal state that proves no further Step can dispatch. |
| Action attempts per window | Successful commit of the final dispatch boundary for one Attempt | Consume at boundary; a retry with a new Attempt consumes another unit. Do not decrement after boundary, including Unknown. |
| Unique targets per window | Distinct exact target identity first admitted in the window | Count distinct (ClusterID, API Group, API Resource, Namespace, Name, UID); name-only identity is forbidden. The durable uniqueness key is (OwnerScope, BudgetID, BudgetRevision, WindowStartUTC, TargetIdentity). |
| Blast radius | Action-defined maximum impact admitted by one Run/Plan | Measured using the exact Action version's immutable ImpactContract; it is not inferred from the number of Plan target references. See the Action-specific admission rule below. |
| Minimum interval/frequency | Accepted Run creation for a configured source/owner/action key | Enforce by durable last-admitted instant and reservation in the same transaction as Run creation. |

A limit may be applied at deployment, Organization, Cluster, Action, or narrower owner scope only where the domain model defines that scope. Effective availability is the minimum remaining allowance across every applicable parent/child rule. A child rule can only reduce the parent allowance.

For a fixed-duration window, define the bucket by UTC epoch arithmetic and an explicit duration. For a calendar window, define the calendar and reset boundary in the configured IANA zone; persist computed UTC interval start/end and timezone identifier. Never reset by comparing formatted local strings. A timezone or calendar rule change creates a new budget revision and does not rewrite historical ledger rows.

**Unique-target accounting.** TargetIdentity is the canonical tuple (ClusterID, API Group, API Resource, Namespace, Name, UID), with empty Namespace represented explicitly for cluster-scoped resources. The uniqueness key includes OwnerScope, BudgetID and BudgetRevision, and the persisted UTC start of the evaluated budget window. Repeated Attempts, Runs or triggers against the same target in the same budget revision/window resolve the same target admission and do not increment the unique-target count again. A new BudgetRevision or WindowStartUTC creates a new accounting partition. The insert/first-admission decision and counter update are one PostgreSQL transaction protected by a unique constraint on the complete key.

**Action-specific Blast Radius admission.** One exact Kubernetes target in a Plan bounds the object selector; it does not prove that the Action's effects are limited to one runtime object. Each Action version proposed for the production allowlist must publish an immutable, machine-readable ImpactContract that defines:
- the impact unit(s) it can affect (for example Kubernetes objects, replicas/Pods, namespaces, clusters, traffic percentage, or another domain-specific unit);
- the trusted pre-execution observation used to estimate the maximum affected quantity;
- a hard maximum and the policy/budget dimension against which it is checked;
- whether indirect/controller-created effects are included and how they are bounded;
- post-action verification evidence and the behavior when impact cannot be measured or bounded.

The Plan binds the exact Action ID/version, ImpactContract revision/digest, target UID and impact estimate. Admission checks the estimate against the Action-specific hard maximum and every applicable budget before Run creation; the final dispatch transaction confirms the bound contract/revision and any required freshness token. If the Action has no bounded, testable ImpactContract, or the estimate is unknown/stale/exceeds the limit, Autonomous dispatch is denied. For example, scaling a Deployment has one direct target object but may change the number of Pods; its blast radius must include the bounded replica/Pod impact, not be recorded as “one object”.

The six metrics are not interchangeable. A concurrency reservation is releasable, while an attempt counter is monotonic after the dispatch boundary. Unique-target counting is idempotent by the full accounting key. Blast radius is evaluated before Run creation and revalidated against the immutable Action impact contract at dispatch; it is not a counter refunded on failure. The empty production Action allowlist means these Action-specific impact contracts are a mandatory prerequisite for any future allowlist admission, not a blocker to this architecture freeze.

### 10.8 Reservation lifecycle and crash matrix

The minimum reservation states are:

~~~text
reserved -> consumed
reserved -> released              (only before dispatch boundary)
reserved -> held_unknown          (boundary committed; external outcome unresolved)
held_unknown -> consumed          (reconciliation proves dispatched/attempted)
held_unknown -> released          (only action-specific evidence proves not dispatched)
~~~

The ledger is append-only for state transitions. A mutable projection may be maintained transactionally, but immutable reservation ID and transition history remain the source for audit/reconciliation.

| Failure point | Required outcome |
|---|---|
| Before Run creation transaction | No Run and no concurrency reservation. |
| Run creation transaction commits, response lost | Read back by same inbox/Plan key; return same Run and reservation. |
| Before dispatch guard transaction | Reservation remains reserved; a proven pre-dispatch block may release it idempotently. |
| Guard transaction commits, response lost | Read Step + reservation by same Attempt; do not invoke Runner until durable state proves whether boundary committed. |
| Boundary committed, worker crashes before Invoke | Treat as potentially dispatched/Unknown; hold reservation until action-specific reconciliation. |
| Runner returns definitive not-dispatched | Release only if Runner contract proves no external request was sent and transition is durable/idempotent. Attempt-count policy may still consume at boundary as specified above. |
| Runner outcome ambiguous | Keep reservation held; no blind retry and no automatic refund. |
| Verification succeeds/fails definitively | Settle reservation according to metric; concurrency may release only when Run is durably terminal and no Step can dispatch. |

### 10.9 Time-window semantics

- Store event, receipt, Plan, Run, Attempt and audit timestamps as UTC instants; do not store naive local timestamps.
- A window definition contains an IANA zone such as Europe/Amsterdam, local weekdays, local start/end and an explicit cross-midnight policy. The existing StartMinute < EndMinute type is insufficient for cross-midnight windows; the new version must define this rather than infer it.
- Validate the zone against the runtime timezone database at configuration write and evaluation. Record the timezone database version/build identifier used for a decision where the platform exposes it; if it cannot be identified, record the runtime build and fail closed only when deterministic evaluation cannot be established.
- DST gap: nonexistent local instants never extend an allowed interval.
- DST fold: an instant is allowed only if its interpretation is allowed under both valid offsets; this is conservative and matches ADR-0073.
- Evaluate at trigger acceptance, Plan Commit, Run creation, and immediately before every dispatch boundary. A positive earlier result is not a reusable capability.
- Use an injected clock in domain services/tests. Reject zero, out-of-range, or materially future timestamps according to source-specific maximum age/skew contract.
- Time-window evaluation returns a typed result including evaluated UTC instant, zone, window revision, timezone database identity, and stable reason code; it does not return a long-lived authorization token.

### 10.10 Kill Switch scope, security revision serialization and dispatch linearization

Scope definitions:

- deployment: one explicitly identified Kubron server deployment/control plane; this is the ADR Global scope.
- organization: exact OrganizationID.
- cluster: exact OrganizationID + ClusterID.
- action: exact Action ID + Version, intersected with Organization scope where the Action is tenant-owned.

An active switch at any applicable scope denies dispatch. Missing/unknown scope, stale revision, unavailable storage, or ambiguous state denies dispatch.

The existing pgstore.Store is organization-bound (orgID/teamID), so a deployment-wide switch must not be modeled as a row silently scoped to whichever Organization Store instance happens to perform the check. It requires a deployment-scoped record in the same PostgreSQL database/pool and a trusted deployment identifier, with explicit authorization for who may mutate it. The Global switch is not a cross-tenant read permission for ordinary Organization users.

#### 10.10.1 Locking a Kill Switch scope before its row exists

SELECT FOR UPDATE (or FOR SHARE) cannot serialize a row that does not exist. Therefore row locks alone are not a valid first-creation race control.

Use a transaction-scoped PostgreSQL advisory lock as the scope mutex:

- Define one canonical, versioned encoding for each scope key: deployment ID; OrganizationID; OrganizationID + ClusterID; and the exact Action ID + Version plus its owner scope.
- Derive a stable signed 64-bit advisory-lock key from a domain-separated hash of that canonical encoding. Hash collisions may cause unnecessary serialization but must never permit bypass; the canonical scope key is still checked against the row after the lock is acquired.
- Every Kill Switch writer, including first-time creation, enable, disable and deletion/tombstone operations, must acquire pg_advisory_xact_lock for that exact scope key before reading or mutating the switch row. It then performs the revision CAS/upsert and audit linkage in the same transaction.
- Every dispatch guard acquires the same advisory locks for every applicable scope, including scopes for which no Kill Switch row currently exists. Acquire locks in deterministic order: deployment, Organization, Cluster, Action (then canonical scope key as a tie-breaker). Only after all locks are held may it read the switch rows; existing rows are additionally locked and their revisions/state checked.
- No code path may read “missing means inactive” outside this lock protocol and then use that result to authorize dispatch. A missing row after acquiring the mutex means inactive at that serialized point. A writer that wins the mutex first commits its active row before dispatch can inspect; a dispatch that wins first linearizes before the first activation.
- Advisory locks are transaction-scoped and held through commit/rollback. Do not use session-level advisory locks. All adapters must use the same helper and key derivation; direct SQL writes bypassing it are forbidden.

This gives a total order even when the row is absent: if activation obtains the scope mutex first, dispatch waits and then observes the active switch; if dispatch obtains it first, the dispatch boundary is ordered before that activation. A permanent scope-head row per deployment/Organization/Cluster/Action may be used instead, but only if it is provisioned before the scope can be referenced and every writer/dispatcher locks the same head row. The advisory-lock protocol above is the normative default.

#### 10.10.2 Final security facts and revision-head protocol

The Organization revision fence used by Plan Commit is necessary but is not, by itself, sufficient evidence that every Phase 6 security fact is current at dispatch. The final guard must bind to a complete, explicit revision vector and serialize against every mutation that can change one of its facts.

The committed Autonomous Plan carries expected revisions and immutable references/digests for at least:

- deployment identity/configuration and deployment-wide Action allowlist revision;
- Organization security revision and owner/tenant binding;
- Source registry record revision, enabled/revoked state and Source → ServicePrincipal binding revision;
- exact source/event-version → Action candidate Mapping revision;
- exact Action Catalog ID/version and its immutable definition digest, plus mutable production allowlist admission revision;
- Policy, Profile and every applicable Binding revision and lifecycle;
- target owner/Target Group/Cluster ownership revisions, exact target UID and action-specific precondition/impact snapshot;
- ServicePrincipal and Execution Identity/credential-binding revisions and lifecycle;
- authorization Grant/Delegation revisions and the effective authorization/ownership revision heads used by the Plan;
- rollout profile/stage/canary-set revision;
- budget rule/revision and reservation IDs;
- Time Window rule/revision and IANA zone identifier.

Introduce durable security_revision_heads (or an equivalent existing revision-source table with the same guarantees). A head is a permanent, monotonic row keyed by (DeploymentID, OwnerScope, Domain, EntityKey). Heads for the deployment, Organization and all referenced security entities must exist before those entities can be used by a committed Plan. Missing required head is an integrity/unavailable denial, never revision zero or “unchanged”.

**Writer protocol:** every mutation of a security fact listed above must, in the same PostgreSQL transaction as the underlying row change, lock the corresponding head FOR UPDATE, apply the domain CAS, increment the head exactly once, and commit both together. This includes Source revoke/disable and principal remapping; Mapping edits; Policy/Profile/Binding changes; identity and credential-binding changes; Grant/Delegation and owner/target ownership changes; rollout/canary changes; and production Action allowlist changes. Immutable Action Catalog versions retain their digest; any change in executable admission still increments the mutable allowlist head. A mutation path that changes one of these facts without advancing its head violates the contract.

**Dispatch protocol:** after acquiring Kill Switch scope mutexes, the final guard locks all required revision-head rows FOR SHARE in one deterministic order (Deployment, Organization, Cluster, then Domain and EntityKey lexicographically). It compares every current revision with the exact Plan-bound expected revision vector and verifies the referenced current rows are active and tenant/owner-consistent. The share locks remain held until the Step dispatch-marker transaction commits. Because every writer must take FOR UPDATE on the same head before changing its fact, a concurrent mutation is ordered either before the dispatch (dispatch sees the new revision and denies stale Plan) or after the dispatch boundary commits. There is no gap between the last check and MarkDispatchBoundary.

Do not rely only on a single Organization-wide counter. Domain/entity heads make the checked facts explicit and prevent an unrelated counter update from being mistaken for validation of a source, credential, policy or allowlist. The Organization revision fence remains an aggregate Plan-commit consistency mechanism; it is not a substitute for the dispatch revision vector. All head locks and the existing Step CAS must use the same PostgreSQL transaction and existing pgstore.Store.pool.

#### 10.10.3 Time Window at the linearization point

A preflight Time Window result or a timestamp sampled before waiting for locks is not sufficient. The final dispatch transaction must evaluate the rule using trusted database time after all required scope mutexes, security revision heads and budget rows have been locked, as part of the same SQL statement that attempts the fenced Step dispatch-marker update.

- The SQL statement obtains one clock_timestamp() value (not now()/transaction_timestamp(), which are fixed at transaction start) and uses that exact UTC instant for every applicable window evaluation in the statement.
- The authoritative evaluator uses the PostgreSQL timezone database on the same database primary that commits the Step marker. The database deployment must pin and expose its tzdata package/build identity; the decision records the Time Window revision, IANA zone, UTC instant and tzdata identity. If the DB tzdata identity is unavailable or inconsistent across failover candidates, dispatch fails closed until the deployment is made consistent.
- The evaluator applies the ADR-0073 DST rules to that instant: nonexistent local times cannot admit an instant; a repeated local interval is allowed only when the policy is satisfied under both valid offsets. The UTC instant is unambiguous; conversion and fold handling are deterministic under the pinned database tzdata.
- The successful dispatch-marker transaction's logical linearization instant is the clock_timestamp() sampled by that final guard statement. The marker becomes durable/visible only if the transaction commits; if it rolls back, no dispatch boundary exists. This defines the authorization instant precisely without claiming that an external Kubernetes request is atomic with PostgreSQL.
- The statement must fail to update the Step if any applicable window is closed, any rule revision differs from the Plan-bound revision, or time/tzdata evaluation is unavailable. A cached positive result is never reusable.

#### 10.10.4 Ordered dispatch transaction

The final transaction executes in this order:

1. Acquire Kill Switch advisory scope mutexes in deployment → Organization → Cluster → Action order, including absent rows.
2. Lock required security revision heads FOR SHARE in canonical deterministic order and compare the complete Plan-bound revision vector.
3. Lock and validate budget reservations/rule revisions in deterministic key order; validate all required reservations are active and settle/consume the attempt reservation in this transaction.
4. Lock/validate the existing Run lease/fencing and cancellation state, exact Step expected version and Attempt identity.
5. In the final Step-marker SQL statement, sample clock_timestamp(), evaluate every Time Window using the pinned PostgreSQL tzdata and perform the existing fenced Step CAS.
6. Commit. The successful transaction commit makes the dispatch boundary durable; its logical authorization instant is the timestamp sampled in step 5.
7. Only after commit, call the existing ValidateFence and then the typed Runner. If the fence is lost after the committed boundary, treat the result as Unknown/reconciliation; do not turn it into a clean pre-dispatch denial.

All transactions that mutate Kill Switch, security revision heads, budget reservations or the Step marker must follow a documented compatible lock order. A writer that needs multiple lock classes must acquire them in the same order above; it must not acquire a Step/budget lock and then attempt to acquire a Kill Switch or security-head lock. Deadlocks/serialization failures are retried only by re-reading and revalidating the same stable IDs and idempotency keys, never by creating a new Attempt.

If any gate fails, roll back the transaction: no dispatch marker and no Runner invocation. A Kill Switch activation or security mutation that commits first denies dispatch; a dispatch boundary that commits first is ordered before the later mutation. A switch activation does not cancel an already-dispatched request or rewrite its Step outcome; it blocks subsequent Steps/Attempts at their own boundaries.

This contract intentionally does not promise atomicity with the external Kubernetes API. No database transaction can atomically commit with an arbitrary remote API request. The system guarantees a durable decision boundary and conservative Unknown handling, not distributed exactly-once side effects.

### 10.11 PostgreSQL transaction boundaries

The following operations require one transaction per operation, using the existing pgstore.Store.pool and tenant/deployment scope checks:

| Operation | Must be atomic together |
|---|---|
| Security fact mutation | Underlying fact update + domain CAS + corresponding permanent security revision-head row FOR UPDATE + exactly one head increment + existing organization fence update where applicable + Critical Audit intent/outcome protocol. All affected heads are locked in canonical order in the same transaction. |
| Source/mapping mutation | Source row or Source → ServicePrincipal mapping update + source/mapping revision + corresponding security revision-head increments + organization fence update where applicable + Critical Audit intent/outcome protocol. |
| Inbox accept | Unique TriggerKey insert + digest conflict detection + immutable authentication snapshot + initial receipt. |
| Inbox claim | Lease claim + fencing epoch increment + expected-state CAS. |
| Plan/Run recovery | Resolve existing Plan/Run by stable idempotency key; never create a second aggregate after ambiguous commit. |
| Autonomous Run create | Receipt eligibility + committed Plan/digest check + Run + ordered Step manifest + Run idempotency record + concurrent-Run reservations. |
| Budget reserve/settle | Reservation state + relevant counters/unique-target set + idempotency record. |
| Kill Switch mutation | Transaction-scoped advisory scope mutex acquired before any row lookup (including first insert) + scope row CAS/upsert + monotonic revision + audit intent/outcome reference. |
| Dispatch boundary | Kill Switch advisory mutexes for all applicable scopes (including absent rows) + security revision-head FOR SHARE locks and full Plan revision-vector comparison + current fact/owner checks + budget reservation consume/hold + database clock_timestamp() Time Window evaluation in the final marker statement + lease/fence + cancellation + existing Step dispatch marker, all in one transaction. |

Do not put the entire event-processing lifecycle in one long transaction. Kubernetes reads, policy evaluation, network authentication and Critical Audit calls may happen outside a transaction; their results are bound by immutable revisions/digests and revalidated at the next transaction boundary. Keep database transactions short and never hold row locks across network calls.

All SQL writes must be tenant-scoped in predicates, not merely checked in Go before the query. Use database constraints for uniqueness and ownership relationships where practical. Unknown commit results are resolved by stable-key readback on a fresh context/connection. If readback cannot establish the durable outcome, return unavailable and stop.

### 10.12 File and PostgreSQL guarantees

| Capability | PostgreSQL/Web | File/Desktop |
|---|---|---|
| Trigger Inbox authority | Yes, durable multi-replica | No in v1 |
| Autonomous Run creation/execution | Yes | No in v1 |
| Budget repository contract | Yes, authoritative | Contract/reference adapter only; single-process |
| Kill Switch authority | Yes, including deployment scope | No |
| Rollout authority | Yes | No |
| Configuration/observation UI | Server APIs | Client only; authorized server APIs |
| Revision/fencing | DB transaction, row locks, constraints, organization/deployment fences | Existing phase3file process lock + one shared revisioncoord + atomic replacement |
| Multi-process / HA guarantee | Yes, within PostgreSQL transaction model | No; never claim it |

File contract tests must not be used as evidence of Web HA safety. PostgreSQL concurrency tests must use independent connections (and, where feasible, independent Store instances) against the supported PostgreSQL version. Both adapters must pass common semantic tests only for guarantees they actually claim.

### 10.13 Migration sequencing and ownership

The current repository has active migrations 0001 through 0034. Three of them are D0 corrections sanctioned by the repository owner: 0032_revision_fence_truncate (closes gap G-1: statement-level TRUNCATE fence on every row-fenced table), 0033_immutable_evidence_truncate (closes gap G-2: TRUNCATE guards on 14 immutable/durable evidence tables, append-only guards and cascade-only DELETE for `durable_*`), and 0034_immutable_rollout_binding (freezes Run/Step rollout provenance at the PostgreSQL boundary). Lane A's Trigger Ingress is the proposal 0035_trigger_ingress; it is not loaded (`internal/pgstore/migration-proposals/`) and owns its own TRUNCATE triggers. pgstore.Migrations() embeds migrations/*.sql and migrate.Load requires versions to be contiguous from 0001, with one matching .up.sql and .down.sql pair per version. There is no explicit registration table in Go. 0033 was assigned to G-2 because the active chain cannot skip a number; that is why the Trigger Ingress proposal moved from 0034 to 0035. Rollback order is proposal 0035 → active 0034 → 0033 → 0032. Details and tests: ADR-0074, section "Миграции 0032, 0033, 0034".

Consequences:

1. Active migrations 0032, 0033 and 0034 are allocated to the D0 revision-fence, immutable-evidence and immutable-rollout protections. The next available active version is 0035, currently reserved by the Trigger Ingress proposal; future versions remain centrally allocated by the migration integrator.
2. A single migration integrator maintains the ordered version ledger and assigns numbers after reviewing all lane schema proposals.
3. Each lane may author isolated SQL proposals, but only one integrator merges/renames them into the final contiguous sequence.
4. Every migration must have an up and down file, a stable lowercase filename, tenant/deployment ownership constraints, indexes for idempotency/lease expiry, and explicit rollback analysis.
5. Applied migrations are immutable; corrections require a new migration.
6. Avoid one giant cross-lane migration if separate additive migrations preserve dependency order. Conversely, do not split a constraint from the table/index it protects merely to parallelize work.
7. Migration tests must prove fresh install, upgrade from current schema, checksum stability, down migration where supported, and rolling-version compatibility.

The durable security revision-head schema and the canonical advisory-lock key helper are shared infrastructure. The migration integrator assigns the schema migration after reviewing its dependencies; Lane E owns pgstore transaction composition, while each domain lane owns advancing the heads for mutations in its domain. No lane may add a private revision counter or bypass the shared lock protocol.

A proposed topic allocation (not a promise of exact version numbers) is:
- Trigger registry/inbox tables — Lane A.
- Budget definitions/ledger/reservations — Lane B.
- Kill Switch/rollout control state — Lane C.
- Run attribution/idempotency and dispatch integration — Lane D.
- Composition only — Lane E; it does not invent schema owned by A-D.

The integrator assigns exact versions only after the table dependency graph is known. No lane may leave a version gap or add a down migration that destroys durable audit/recovery evidence without an explicit retention/rollback decision.

## 11. Authentication and canonical envelope contract

ADR-0072 deliberately leaves the concrete transport mechanism to implementation design after auditing existing infrastructure. Therefore this freeze does not mandate Ed25519 over mTLS (or vice versa). Lane A must compare the existing server authentication/proxy boundary, mTLS feasibility, and signed-envelope support, then record the selected mechanism and threat model before implementation.

Whichever mechanism is selected must provide:

- authenticated peer/source identity independent of event body;
- integrity over every security-relevant envelope field;
- replay resistance using TriggerID, authenticated timestamp, maximum age and durable inbox uniqueness;
- key/certificate rotation and revocation semantics;
- explicit algorithm and protocol version; no algorithm negotiation from untrusted payload;
- bounded request size, strict content type and rate limiting per source;
- no fallback to unauthenticated ingestion when verification infrastructure is unavailable.

### 11.1 Signed-envelope profile (only if selected)

If Lane A selects Ed25519 or another asymmetric signed envelope:

1. Define a versioned canonical byte representation; do not sign arbitrary json.Marshal output whose behavior is an accidental protocol.
2. Reject duplicate JSON object keys before typed decoding. Go encoding/json Decoder.DisallowUnknownFields does not by itself reject duplicate keys.
3. Reject unknown fields, trailing JSON values, invalid UTF-8, non-canonical numbers, NaN/Infinity, and unsupported schema versions.
4. Normalize timestamps to UTC RFC3339Nano and define whether fractional precision is preserved or normalized; do not accept multiple byte representations for one signed semantic value.
5. Exclude the signature field from signed bytes by protocol definition; bind alg, kid, protocol version, source identity and all event fields using domain separation.
6. If RFC 8785/JCS is selected, test its exact number/string/Unicode behavior and use a maintained implementation; otherwise define a smaller closed schema with deterministic field ordering and scalar formats.
7. KeyID must resolve to one active key bound to one SourceID and OrganizationID. A valid signature from a key belonging to another source is rejected.
8. Rotation allows a bounded overlap of active keys. Revocation immediately blocks new authentication. A receipt accepted before revocation retains its historical KeyID/fingerprint and authenticated-at evidence; current source state is rechecked before Plan Commit and dispatch.
9. Never log signatures, private keys, authorization headers or full signed payloads.

For mTLS, persist the peer certificate fingerprint and authenticated trust-chain/profile version; validate SAN/identity binding, expiry, revocation policy and trusted proxy boundaries. Do not treat a forwarded certificate header as authentic unless the proxy chain is explicitly trusted and cryptographically protected.

### 11.2 Source authentication decision record

Before Lane A implementation, add a short decision record to the contract/ADR with:
- selected transport mechanism and why alternatives were rejected;
- identity binding from transport credential to SourceID/OrganizationID/ServicePrincipal;
- canonicalization/profile version (if signed);
- key/certificate rotation, revocation and overlap;
- clock skew and maximum event age;
- request size/rate limits;
- failure behavior when key material, revocation data or time source is unavailable.

This is a blocking implementation decision, not a reason to block the rest of the architecture freeze.

## 12. Error contract and failure classification

Domain services return typed errors; transport adapters map them to stable machine codes. Never branch on English error text. Do not leak whether another tenant's Source, Run, Plan or target exists.

| Code (proposed stable identifier) | Meaning | Retry policy |
|---|---|---|
| trigger_unauthenticated | No valid transport identity/signature | No retry without credential/config correction |
| trigger_source_unknown | Authenticated identity maps to no active source | No automatic retry |
| trigger_source_revoked | Source disabled/revoked at current trust check | No automatic retry |
| trigger_invalid_envelope | Strict schema/canonicalization failure | No retry without corrected event |
| trigger_replay_conflict | Same TriggerKey with different digest | Security incident; never retry with altered body under same key |
| trigger_stale | Event exceeds maximum age or clock-skew policy | No retry |
| trigger_inbox_unavailable | Durable accept/claim/receipt cannot be proven | Retry same key only |
| trigger_target_unresolved | Target owner/object identity unavailable or ambiguous | Retry only after source state changes; no name fallback |
| trigger_mapping_unavailable | No exact server-side mapping for source/event version | Operator correction; no default Action |
| autonomy_policy_observe | No explicit effective Autonomous decision | No dispatch; may be observed |
| autonomy_approval_required | Required approval missing/invalid | Wait for existing approval workflow |
| autonomy_budget_exhausted | Applicable durable budget would be exceeded | Retry only in a later valid window or after authorized revision |
| autonomy_budget_unavailable | Reservation/settlement state cannot be proven | Fail closed; same reservation key readback |
| autonomy_time_window_closed | Current instant outside allowed window | Retry only when a later evaluation is allowed |
| autonomy_kill_switch_active | Applicable deny-only switch is active | No retry until authorized disable and fresh revalidation |
| autonomy_control_unavailable | Control state/revision unavailable or ambiguous | Fail closed |
| autonomy_dispatch_conflict | Step/lease/fence/guard CAS did not commit | Re-read durable Step/Attempt; never blind invoke |
| autonomy_unknown_outcome | Dispatch may have reached external API | Reconciliation only; no blind retry |
| autonomy_identity_mismatch | Source/processor/execution identity facts do not match | Security denial |
| autonomy_rollout_blocked | Current rollout stage/target/action does not admit execution | No retry absent a new authorized revision |

Error identifiers must be registered in the existing backend error catalog and translated by frontend locale files if surfaced to users. Internal logs may carry safe correlation IDs and reason codes, never raw event payloads, credentials or cross-tenant existence details.

## 13. Audit, observability and retention

### 13.1 Critical Audit events

Use the existing Critical Audit protocol and event identity. Proposed semantic event classes (final names follow existing audit naming convention):

- trigger source created/updated/enabled/disabled/revoked;
- trigger authenticated/accepted/replay/conflict/rejected;
- trigger processing claimed/reclaimed/completed;
- mapping changed;
- Autonomous Plan committed / Run created / Run creation replayed;
- budget reserved/consumed/released/held_unknown/reconciled;
- Time Window evaluated (safe decision reference only);
- Kill Switch enabled/disabled and rollout stage changed;
- dispatch guard allowed/denied;
- Step verification and reconciliation outcome.

Critical intent is required before side effects. Audit failure before dispatch means zero Runner invocations. Audit outcome failure after dispatch is an Unknown/audit-reconciliation condition; it must not rewrite a proven external result.

### 13.2 Metrics and logs

Metrics should be low-cardinality and never label by TriggerID, RunID, target name, namespace, principal ID, or arbitrary source-provided values. Suggested counters/gauges/histograms:

- accepted/rejected triggers by bounded SourceType/EventType and reason code;
- inbox age, lease expiry/reclaim count and processing duration;
- Plan/Run creation outcome;
- budget reservation/settlement outcomes and current usage by bounded metric/scope kind;
- time-window denials by reason class;
- Kill Switch denials by scope kind;
- dispatch guard outcomes;
- Unknown/reconciliation backlog and age;
- Web worker lease/fencing failures.

Structured logs include correlation ID, opaque internal IDs only where access-controlled, tenant-safe reason codes and trace IDs. Redaction applies before log formatting. Do not log event body, signature, authorization header, target labels/annotations, secrets or kubeconfig.

### 13.3 Retention

Define separate retention classes for inbox receipts, canonical payload digests, budget ledger, Kill Switch transition history, audit records and operational metrics. Retention must preserve deduplication for at least the maximum accepted replay horizon plus recovery window. Deleting a receipt while the source can still replay the same TriggerID would reopen duplicate processing; therefore receipt expiry and source maximum age must be coordinated. Critical Audit retention follows ADR-0038/0050 and must not be shortened by inbox cleanup.

## 14. Rollout, disable and operational safety

- Stage 0 is the only default: Observe-only, no Autonomous side effects. It must remain possible to run all contract tests without enabling a production Action.
- Canary admission is an explicit set of exact target identities and exact Action ID/version pairs, not a percentage or name selector.
- Controlled expansion is a new Policy/Profile/rollout revision with an explicit review record. It does not mutate an immutable Plan already committed.
- Kill Switch enable is a deny-only emergency action with a short, well-defined authorization path and durable audit. Disable requires equally explicit authorization and cannot silently restore a stale rollout revision.
- Define stop criteria before Canary: any Unknown outcome, repeated verification failure, budget ledger/control-store unavailability, audit failure, unexpected target UID change, or tenant/identity mismatch stops further admission and should activate the applicable switch according to the operational runbook.
- Recovery after process restart always begins with durable receipt/Run/Step readback and current SecurityGate evaluation. No local in-memory queue is authoritative.
- Operator runbooks must cover source revocation, key rotation, deployment-wide Kill Switch, organization/cluster/action switch, stuck Unknown, budget held_unknown, reconciliation, and safe re-enable.

## 15. Contract-to-source traceability and acceptance matrix

The following matrix ties the design to current source behavior and required proof. A row is not considered implemented merely because a type or table exists.

| Contract | Current source anchor | Required proof |
|---|---|---|
| Manual-only Run creation | internal/run/service.go, CreateRunService.CreateRun | Existing tests continue to reject autonomous/scheduled/unknown trigger kinds. |
| Atomic Run + Step manifest + idempotency | internal/run/commands.go, RunRepository, internal/pgstore/run.go | Concurrent same-key create returns one Run and one ordered manifest. |
| Plan provenance and digest | internal/plan/types.go, Payload.Provenance | Legacy canonical digest fixtures remain byte-for-byte compatible; new provenance has explicit schema version. |
| Policy restrictive composition | internal/autonomy/evaluator.go, ADR-0062/0068 | Per-Action union/intersection and unknown facts fail closed. |
| Revision fence | internal/pgstore/migrations/0020_*, 0022_*, internal/revisioncoord | Security mutations advance correct fence; usage counters do not create unrelated Plan conflicts. |
| PostgreSQL composition | internal/pgstore/store.go | All new repos use existing Store/pool; no second pool. |
| File composition | internal/store/phase3file/store.go | One process lock and one injected coordinator; no second coordinator. |
| Engine dispatch | internal/run/engine/engine.go, domainrepo.Repository.MarkDispatchBoundary | Kill Switch/budget and Step CAS have one transaction/linearization point. |
| Critical Audit | internal/audit, internal/pgstore/critical.go | Audit intent durable before Runner; ambiguous audit blocks dispatch. |
| Unknown/recovery | internal/run/engine/recovery.go, ADR-0047 | No blind redispatch; reservations remain held until reconciliation. |
| Web HA | internal/jobs, Web runtime composition | Multi-replica inbox claim and budget reservation tests use independent DB connections. |
| Desktop boundary | internal/store/phase3file, Desktop app composition | No Desktop worker/daemon; authorized server-backed configuration/observation only. |

### 15.1 Required concurrency proofs

The acceptance suite must explicitly prove these serializable outcomes (not just run a race detector):

1. Two replicas accept the same TriggerKey/digest: exactly one durable receipt; both callers resolve the same receipt.
2. Two replicas accept same TriggerKey/different digest: original digest wins; conflict is audited; no second Plan/Run.
3. Two workers claim one inbox row: one current fencing epoch; stale worker writes fail.
4. Two Run creators race on one receipt: one Run, one Step manifest, one concurrency reservation.
5. Two Runs race for the final budget unit: at most one reservation commits.
6. Kill Switch activation and dispatch boundary race for an existing row: whichever obtains the shared scope mutex first determines the order.
7. First-time Kill Switch activation races with dispatch while no switch row exists: the same advisory scope mutex serializes both; if activation wins, dispatch observes active; if dispatch wins, its boundary is ordered before activation. Test every scope kind, including deployment-wide scope through different Organization Store instances.
8. Security fact mutation races with dispatch for each revision-head domain: Source revoke, Source → ServicePrincipal remap, Mapping update, Policy/Profile/Binding update, Grant/Delegation change, ownership/Target Group change, credential/Execution Identity change, rollout/canary update, and Action allowlist update. If mutation commits first, stale Plan dispatch is denied; if dispatch obtains the head locks first, mutation waits until boundary commit.
9. A security mutation that changes a fact but fails to advance its required head is caught by a constraint/integration invariant or architecture test; no writer path may silently bypass the revision protocol.
10. Time Window closes while dispatch waits for a scope/head/budget lock: final SQL samples database clock_timestamp() only after locks and denies if the window is closed at that instant. Include a boundary test on both sides of start/end and DST gap/fold under the pinned PostgreSQL tzdata.
11. Cancellation and dispatch boundary race: preserve existing Run Engine ordering; do not weaken current cancellation semantics.
12. Lease takeover after dispatch boundary: old worker cannot invoke if fence validation fails; outcome remains conservative Unknown.
13. Budget settlement and retry race: one idempotent settlement per reservation/Attempt.
14. Unique-target admission races across independent connections: the full (OwnerScope, BudgetID, BudgetRevision, WindowStartUTC, TargetIdentity) unique key admits one target count only.
15. An Action whose ImpactContract is missing, changed, unbounded or exceeds its configured limit is denied even when its Plan contains only one target reference.
16. Deployment-wide switch and Organization-scoped dispatch on different Store instances: both observe the same deployment switch authority and serialize against the same advisory lock key.

### 15.2 Platform/test matrix

- PostgreSQL: supported version from CONTRIBUTING; real independent connections; migration upgrade from schema 0034 (the last active migration); rollback and checksum tests, including the proposal 0035 → active 0034 → 0033 → 0032 rollback order.
- File: single-process contract only, shared coordinator and atomic replacement; no claim of HA.
- Go: unit, integration, go test -race ./internal/... for concurrency-sensitive packages; fuzz strict envelope parsing and canonical digest.
- Frontend: localization completeness, lint, unit/e2e for any Lane F UI; no hardcoded text.
- CI: report exact job names/SHA; skipped required tests are not passing evidence.
- Windows/Git Bash: shell scripts and developer instructions must remain compatible with project contributor environment; do not assume GNU-only tools where the project supports Windows.

## 16. Open decisions and approval register

The contract deliberately separates normative invariants from implementation choices that need an explicit owner decision. No lane may silently resolve these by convenience.

### 16.1 Delivery ownership approval gate

| ID | Gate | Required approval | Owner / evidence |
|---|---|---|---|
| G-01 | A–G file ownership and dependency order | Architectural approval | Architect accepts the ownership/dependency table in §9, including one integration owner for every cross-lane file and migration. Lane owners confirm feasibility; the Lane E integrator coordinates migration sequencing. |

G-01 is an explicit freeze-exit gate, not an additional D-series architecture decision. It must be accepted before A–G implementation begins. The operational assignment of individual tasks within an already approved lane remains with that lane owner.

### 16.2 Immutable Phase 6 scope invariant

Phase 6 does not enable, add, or expand the production Action allowlist. The production allowlist remains empty throughout this phase. This is a fixed scope constraint, not an approval item and not a per-Action decision in this register. Any future production admission of an Action requires a separate, exact-version review of its ImpactContract, security evidence and allowlist authorization outside the Phase 6 freeze.


| ID | Decision | Proposed default | Decision class | Owner / gate |
|---|---|---|---|---|
| D-01 | Trigger transport authentication | Select mTLS or signed envelope after Lane A threat-model audit; if signed, use a strict versioned canonical profile and duplicate-key rejection. | Architectural approval | Architect before Lane A implementation. |
| D-02 | Source vs processor vs execution identity | Three independent typed references; do not overload Run.RequestedBy; source/processor attribution is immutable provenance, execution identity is per Action. | Architectural approval | Architect + Lane D. |
| D-03 | Autonomous provenance digest version | Add a new canonicalization/payload version; preserve existing version-1 Plan bytes and readers. | Architectural approval | Architect + Lane D before schema changes. |
| D-04 | Deployment-wide Global Kill Switch authority | One deployment-scoped record in the same PostgreSQL database/pool; mutation role explicitly restricted; global check participates in dispatch transaction. | Architectural approval | Architect + Lane C/D/E. |
| D-05 | Budget window/reset semantics | Fixed-duration windows use UTC buckets; calendar windows use explicit IANA zone and immutable revision; no retroactive reinterpretation. | Architectural approval | Architect + Lane B. |
| D-06 | Unique target and ImpactContract principles | Unique-target accounting uses the full owner/budget-revision/window/UID-bound target key. The architect approves the versioned ImpactContract schema, required evidence, measurable-impact principles, boundedness and fail-closed semantics; one Plan target does not imply one affected runtime object. Concrete impact units, observations, limits and indirect effects are Action-version-specific and are reviewed separately before allowlist admission. | Architectural approval of common contract | Architect approves the common accounting and ImpactContract rules; the Action owner and security reviewer validate each exact Action version's concrete ImpactContract at its separate allowlist-admission review. |
| D-07 | Unknown budget settlement | Hold reservation after boundary; release only with durable action-specific proof of no dispatch. | Architectural approval | Architect + Lane B/D. |
| D-08 | File budget support | Contract/reference adapter for File semantics; no File Autonomous execution authority in v1. | Architectural approval | Architect + Lane B. |
| D-09 | Timezone database provenance | Record zone and runtime tzdata identity where available; fail closed if evaluation cannot be deterministic. | Lane decision — ratify | Lane B proposes the concrete runtime representation; architect ratifies its compatibility with the frozen deterministic-time contract. |
| D-10 | Source revocation after receipt | Preserve authenticated historical receipt; block promotion before Plan Commit when source revoked; after Run creation apply current source-trust/security policy at each dispatch. | Architectural approval | Architect + Lane A/D. |
| D-11 | Processor principal representation | Separate field/union, not ActorRef{Kind:"system"} in RequestedBy; no implied permissions. | Architectural approval | Architect + Lane D. |
| D-12 | Global switch audit visibility | Deployment operators may inspect global state; Organization users see only a safe effective-denied result unless separately authorized. | Architectural approval | Architect + Lane C/F. |
| D-13 | Budget reservation transaction integration | Run creation + concurrent reservation atomic; dispatch boundary + attempt consume/hold + Kill Switch + Step CAS atomic. | Architectural approval | Architect + Lane B/D/E. |
| D-14 | Migration allocation | One integrator assigns contiguous versions starting after 0033 (0032 and 0033 are the D0 TRUNCATE migrations); no parallel numbering. | Integration decision | Lane E integrator assigns contiguous versions after reviewing the complete migration set; lane owners coordinate dependencies. This is not an architect approval gate. |

### 16.3 Approval status

**Architectural approval recorded: 2026-12-14.** The architect approved the Phase 6 semantic contract and the architectural formulations D-01–D-13, ratified D-09 within its stated compatibility boundary, and accepted delivery gate G-01 (the A–G ownership/dependency table in §9). ADR-0072 and ADR-0073 are Accepted.

D-14 remains an integration decision owned by the Lane E integrator: contiguous migration versions are assigned after reviewing the complete migration set. This does not block architectural freeze approval.

Accordingly, this document is **Accepted as the Phase 6 implementation contract**. Approval authorizes implementation lanes to proceed within the frozen contracts and ownership/dependency order; it does not authorize production Autonomous side effects or production Action admission.

The following restrictions remain in force:

- no production Action is enabled or added to the allowlist during Phase 6;
- no implementation may weaken Phase 5 semantics or the existing authorization, audit, fencing, verification, and recovery guarantees;
- production Action admission, if considered after Phase 6, requires a separate exact-version ImpactContract, security-evidence, and allowlist review.

## 16.4 Recorded architectural approval

On 2026-12-14 the architect approved D-01–D-13 as written in this register, including the common ImpactContract schema/principles in D-06; ratified D-09 within the deterministic-time compatibility boundary; and accepted G-01 and the A–G ownership/dependency table in §9. ADR-0072 and ADR-0073 were moved to Accepted.

D-14 is deliberately not included in this architectural approval: the Lane E integrator assigns contiguous migration versions after reviewing the complete migration set. Lane-owned implementation details remain subject to the constraints and ratification requirements already stated above.

This approval does not enable any production Action. The Phase 6 production Action allowlist remains empty.

## 17. Final freeze checklist

- [ ] CONTRIBUTING.md and current refactor source audited.
- [ ] ADR-0042–0047, 0052, 0056–0057, 0062, 0068, 0071–0073 reconciled.
- [ ] Lane prompts A–G checked for consistency with this contract.
- [ ] Every cross-lane file and migration has one integration owner.
- [ ] Manual CreateRun remains manual-only.
- [ ] Existing Run Engine, SecurityGate, Critical Audit, leases, fencing, verification and recovery reused.
- [ ] Source, processor and execution identities are separate.
- [ ] Trigger authentication/canonicalization profile explicitly decided before Lane A coding.
- [ ] Budget metric and reservation semantics explicit and testable.
- [ ] Timezone/DST rules deterministic.
- [ ] Deployment Global Kill Switch scope implementable with current Store/pool model.
- [ ] Kill Switch first-creation and dispatch races are serialized by the same transaction-scoped advisory scope mutex, including absent rows.
- [ ] Every mutable security fact participates in the final revision-head lock/compare protocol; Time Window is evaluated from database clock_timestamp() in the dispatch-marker statement.
- [ ] Unique-target accounting uses OwnerScope + BudgetID/Revision + WindowStartUTC + exact TargetIdentity.
- [ ] The common ImpactContract format and principles are architect-approved; each future production Action has a separately reviewed, bounded, measurable Action-specific ImpactContract before any later allowlist admission.
- [ ] File guarantees are not misrepresented as Web HA guarantees.
- [ ] Web Runtime owns Autonomous execution; Desktop has no local worker/daemon.
- [ ] Production Action allowlist remains empty throughout Phase 6 as an immutable scope invariant (not a per-Action approval decision).
- [x] Architect approved D-01–D-13 in their stated architectural formulations; D-09 ratified within its compatibility boundary; G-01 accepted; ADR-0072/0073 Accepted (2026-12-14). D-14 remains assigned to the Lane E integrator. Lane/integration decisions must still be recorded by their designated owners where required.

---

## Appendix A. Current-source audit notes

The following facts were verified on refactor at the time of this revision:

1. internal/run/service.go validates CreateRunCommand, authorizes the requester, resolves a committed Plan, and explicitly permits only trigger kinds user, manual, and api. Autonomous is rejected by the default branch.
2. internal/run/commands.go validates the complete Run + ordered Step manifest, exact Plan digest/provenance, idempotency key, request digest and target/identity bindings.
3. internal/run/engine/engine.go performs SecurityGate revalidation, precondition observation, a second pre-dispatch revalidation, BeginStepIntent, durable Critical Audit intent, another final revalidation, MarkDispatchBoundary, ValidateFence, then Runner.Invoke. Ambiguous invocation becomes Unknown.
4. internal/run/engine/domainrepo/repository.go implements MarkDispatchBoundary through the existing Step repository transition. The new guard must be composed into the same underlying PostgreSQL transaction; a check in the Engine immediately before this call leaves a race.
5. internal/pgstore/store.go owns one pgxpool.Pool and carries orgID/teamID scope. New repositories must reuse this Store; deployment-global control state needs an explicit deployment scope, not accidental Organization scope.
6. internal/autonomy/types.go defines TimeWindow{StartMinute, EndMinute, Days} without IANA timezone and Budget{MaxExecutions, Period, MaxConcurrent}; Phase 6 requires a versioned additive contract.
7. internal/plan/types.go defines current Plan Provenance{Initiator, TriggerKind, TriggerRef, CreatedAt} inside the immutable payload. Autonomous source/processor facts require versioned additive provenance and canonical digest compatibility.
8. internal/revisioncoord/coordinator.go is process-local serialization for one File store and documents exactly one coordinator per File graph. It is not a PostgreSQL HA coordinator.
9. internal/store/phase3file/store.go constructs and injects one coordinator into File-backed target, autonomy, identity, authorization, credentials and Run repositories. Any future File adapter must use this same instance.
10. internal/pgstore/migrations.go embeds migrations/*.sql; internal/migrate/migrate.go requires contiguous migration versions and both up/down files. Migration numbering cannot be independently assigned by parallel lanes.

The audit is tied to the referenced refactor revision. If refactor advances before implementation, re-run the source audit and update this appendix rather than assuming these details remain unchanged.

## Appendix B. Non-goals and explicit prohibitions

- No second Run Engine, queue framework, worker supervisor, PostgreSQL pool, or revision coordinator.
- No direct Trigger-to-Action/Kubernetes path.
- No implicit identity, permission, approval, credential, or target scope from the source event.
- No public autonomous Run creation endpoint.
- No exactly-once delivery or exactly-once external side-effect claim.
- No automatic retry, compensation, rollback, or fallback to Assisted.
- No Desktop-local autonomous execution or daemon.
- No percentage/random canary.
- No production Action enablement by phase completion.
- No weakening of Phase 5, tenant ownership, Grant/Delegation, RBAC, Critical Audit, lease/fencing, verification, or Unknown recovery.


## 16. D0 — обязательное выравнивание A/B/C перед Lane D

Lane D0 является обязательным integration gate после первоначальных Lane A/B/C и до начала Lane D implementation. D0 не меняет семантические решения ADR-0072/0073; он устраняет несоответствия между существующими реализациями и необходимой atomic dispatch boundary.

Нормативные дополнения:

1. **Source/mapping provenance.** В текущей модели Action mappings входят в `trigger.Source`, а `MutationDigest` покрывает полный Source. SourceRevision поэтому покрывает изменения mapping. Не вводить отдельный MappingRevision, пока mapping не станет независимо изменяемой сущностью. Durable receipt/processing context обязан сохранять SourceRevision, mapping digest, principal reference и receipt fencing epoch. До Plan creation процессор перечитывает актуальный Source и запрещает обработку при изменении/отзыве/disable или несовпадении revision/digest.
2. **Budget dimensions.** Action attempt counter становится Consumed ровно в транзакции dispatch boundary и не переводится обратно в HeldUnknown после committed boundary. HeldUnknown применяется только к тем reservation dimensions (например, concurrent Run capacity), для которых неизвестный внешний результат требует удержания. Каждая dimension имеет отдельные idempotent settlement semantics.
3. **StopCriteria.** Единица подсчёта — terminal Step, не Attempt; один Step учитывается один раз. Outcome writers и dispatch admission сериализуются на одном rollout advisory lock. Lane C предоставляет lock-only transaction API для outcome writers; они не вызывают полный GuardDispatchTx и продолжают записывать Failed/Unknown даже при активном Kill Switch.
4. **Dispatch transaction prerequisites.** GuardDispatchTx — первый lock class; далее Organization revision fence FOR SHARE, Budget rows, Run, Step, Attempt/receipt. Step и Attempt читаются заново под locks; stale pre-read не является authoritative. DB clock_timestamp считывается после locks, затем выполняются финальные Time Window и StopCriteria проверки.
5. **One transaction.** GuardDispatchTx, security revision validation, Budget consume/hold, lease/fencing/cancellation checks, Step CAS и durable dispatch receipt/evidence выполняются в одной PostgreSQL transaction. Ни один participant не открывает nested transaction. Runner вызывается только после подтверждённого commit и вне DB transaction.
6. **Replay/ambiguous commit.** Replay существующего dispatch receipt не даёт права на повторный Runner.Invoke. Ambiguous DB commit разрешается readback по тому же command key; readback не превращается в разрешение на повторный внешний вызов. При невозможности доказать, что side effect не был отправлен, состояние остаётся Unknown и проходит существующую reconciliation.
7. **Revision coverage.** Organization fence защищает только тех security writers, которые действительно используют его FOR UPDATE. D0 обязан перечислить и доказать покрытие каждого revision source в Plan vector; неохваченный source требует отдельной transaction-local lock/version check либо fail-closed.
8. **External facts.** Kubernetes RBAC/credential provider не становятся атомарными с PostgreSQL. Их freshness/age contract должен быть явным; недоступность или неподтверждённая свежесть означает deny.
9. **Production safety.** Production Action allowlist остаётся пустой. D0 не включает production execution, не меняет manual Phase 5 CreateRun и не переносит SQL proposals в active migrations.

D0 acceptance обязателен: Lane D implementation не начинается до merge D0, фиксации точных A/B/C interface signatures и независимого review transaction/lock ordering.

## 17. Autonomous local permissions (ADR-0077, Proposed)

An Action Grant never satisfies `RequiredLocalPermissions`. No ServicePrincipal local-permission model exists, so plan facts resolution, Plan commit, Run creation and dispatch all deny such Actions. Run creation must also repeat the execution-time revalidation of every fact bound to the Plan. Ingress and the Inbox worker stay disabled until a production `ReceiptProcessor` and an Autonomous evidence source exist.
