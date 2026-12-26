# Phase 6 — Lane E Web Integration Readiness

- Status: **historical audit with current re-audit addendum below; Lane E is not complete**.
- Current audited branch: `refactor`, HEAD `0ff2e755c620a2f88cda5a7c2c43f499cb83054a` (2026-12-22).
- PR #405 and PR #406 are present in the `refactor` history. Their merge does not imply the Lane E/F acceptance criteria are complete.
- Earlier audit snapshots below are retained as history and must not be read as current source status.
- Audit date: 2026-12-21
- Target branch for this document: `refactor`
- Scope: Web/server composition, Trigger Inbox processing, APIs, HA/concurrency, migrations, and Lane D integration dependencies.
- Production-code changes: Lane E integration and follow-up corrections are committed directly to `refactor`; no PR is opened.

## PR #413 implementation delta — 2026-12-22

This delta records work on `phase6/lane-e-f-completion`; it does not rewrite the historical `refactor` audit above and does not declare Lane E complete.

| Area | Updated status | Implementation |
|---|---|---|
| Source-owned Target Binding | Implemented in PR | `Source.TargetBindings` maps an opaque Source-scoped reference to one immutable TargetSnapshot ref; the full Source mutation digest includes the map. Trigger payload still carries only the opaque reference. |
| Production TargetResolver | Implemented in PR | `internal/webphase6/autonomous_target.go` loads the snapshot, requires one target, enforces Organization-owned Source visibility, rechecks current cluster ownership, resolves the active Source service-principal credential binding/version, and performs a fresh exact-GVR Kubernetes GET with UID verification. |
| Autonomous Plan integration | Implemented in PR | `AutonomousService` now requires a TargetResolver; facts receive and must restate its exact target. The committed Plan target snapshot ref is checked against the Source binding on initial commit and replay. |
| Transaction-bound binding fence | Implemented in PR | `TriggerBackend.ValidateProcessingContextTx` compares the ProcessingContext binding with the locked current Source document before Plan persistence. |
| Contract coverage | Added in PR | Tests cover Source mutation digest, configured/unconfigured references, single-target resolution, ambiguity, deleted snapshot/object, UID replacement, ownership changes, Kubernetes unavailability, and Plan-bound credential identity reads. |

The remaining Lane E production blockers are unchanged: no production `AutonomousFactsResolver` for Action/Policy/Profile/Budget/Time Window/Controls facts, no production `AutonomousProcessingVerifier`, no complete `ReceiptProcessor`, and no production `AutonomousEvidence` composition. Consequently `cmd/kubron-server/main.go` must continue to keep Trigger ingress and Inbox processing disabled until those dependencies are implemented and transactionally verified. The production Action allowlist remains empty; no migration is introduced.

## Current re-audit — 2026-12-22 (`refactor` HEAD `0ff2e755c620a2f88cda5a7c2c43f499cb83054a`)

This section supersedes earlier implementation-status statements in this historical audit. Source interfaces, constructors, routes, migration registry and production composition were checked again at the audited HEAD.

| Area | Current status | Evidence / boundary |
|---|---|---|
| Receipt digest, accepted receipt readback, fencing epoch and lease claims | Implemented | `internal/trigger/**`, `internal/pgstore/trigger.go`; preserve these contracts |
| Receipt worker claim/process split | Implemented as a worker contract | `internal/trigger/worker.go`; scanner lock can be released before processing |
| Run-level Budget reservation | Implemented | `RunRepository.CreateRun` transaction; do not move to post-commit work |
| Attempt Budget resolver | Partially implemented | `internal/webphase6/attempt_budget.go`; unsupported evidence/dimensions must remain denied |
| TargetResolver production implementation | Missing | Only `trigger.TargetResolver` interface and `ExactTarget` contract were found |
| AutonomousFactsResolver production implementation | Missing | `plan.AutonomousFactsResolver` interface and service exist; no production implementation is composed |
| AutonomousProcessingVerifier production implementation | Missing | `run.AutonomousProcessingVerifier` interface exists; no production verifier is composed |
| ReceiptProcessor production implementation | Missing | `cmd/kubron-server/main.go` retains a nil `trigger.ReceiptProcessor` placeholder |
| Inbox job | Partially integrated | `NewInboxJob` and worker adapter exist, but job registration is conditional on the nil processor and therefore disabled |
| Trigger ingress | Fail-closed / disabled | `WithTriggerIngress` is registered only when a processor exists; no receipt acceptance without processing dependencies |
| AutonomousEvidence / SecurityGate | Fail-closed / incomplete | `internal/webphase6/dispatch.go` still composes `AutonomousEvidence: nil` |
| Run/Step observation API | Missing | Existing PostgreSQL `RunRepository`/`StepRepository` reads are not exposed by `webphase6.HTTPHandler` |
| Stable `autonomy_unknown_outcome` | Added in current implementation work | `internal/apierr`, `internal/run`, `internal/server` and frontend code registry; focused tests are being run |
| Active migrations | 0032–0037 | No migration was changed in this work; do not rewrite active migrations |

### Current production-composition blockers

1. No trusted Kubernetes TargetResolver currently binds Organization/Cluster ownership to a fresh API read and exact UID.
2. No production Autonomous facts resolver binds Source/Mapping/processor/Action catalog/Policy/Profile/Budget/Time Window/Controls revisions to one `ProcessingContext`.
3. No transaction-aware production processing verifier is supplied to `AutonomousRunService`.
4. Without the above, a production `ReceiptProcessor` cannot be safely constructed. Trigger ingress must remain disabled; the nil placeholder is fail-closed and must not be replaced with a permissive stub.
5. AutonomousEvidence remains nil and therefore dispatch is denied. Do not populate it from HTTP requests or Desktop state.
6. Existing Run/Step repositories are suitable observation sources, but protected tenant-scoped DTOs/routes and the Desktop observation view remain to be implemented.

No new migration is justified by the current source audit. Active migrations 0032–0037 remain unchanged. Production Action allowlist remains empty.

Validation snapshot: `go test ./internal/...` and `go vet ./internal/...` passed on the implementation worktree; focused `go test -count=1 ./internal/desktopremote ./internal/apierr ./internal/run ./internal/server` and focused race tests passed. Full `go test ./...` cannot complete because `frontend/dist` is absent, and PostgreSQL integration/HA tests were not run because `KUBRON_TEST_DATABASE_URL` and a runnable PostgreSQL service are unavailable in this environment.

## 1. Executive summary

Kubron already has a server-owned Web composition root, a durable PostgreSQL Run Engine runtime, shared PostgreSQL storage, per-replica lifecycle/draining, advisory-lock-based maintenance jobs, a Web RPC allowlist, and substantial Phase 6 domain/storage primitives. Lane E should extend these seams rather than introduce new infrastructure.

The key findings are:

1. **The Web composition root is `cmd/kubron-server/main.go`.** It constructs one `pgstore.Store`, injects it into app/store services, starts the existing RunRuntime, starts maintenance jobs, registers the HTTP handler in `internal/server.NewHandler`, and shuts the HTTP server down through `server.RunWith`. This is the correct integration point for the Lane A/B/C/D service graph.
2. **Lane A is not merely a proposal.** The current `refactor` branch contains `internal/trigger`, `internal/pgstore/trigger.go`, and `internal/server/trigger_ingress.go`. The PostgreSQL `TriggerBackend` implements both `trigger.Registry` and `trigger.Inbox` over the existing Store pool. The HTTP handler is deliberately not registered. The trigger package does not provide a Lane E-owned processor loop; the README explicitly assigns router registration and runtime composition to Lane E.
3. **Do not create a second processor or execution worker.** The existing `internal/jobs` lock pattern is appropriate for selecting a single inbox-scan leader, while inbox receipt claims/lease expiry/fencing must remain the per-item concurrency authority. The existing `RunRuntime` remains the only Run executor. The job leader lock is an optimization/supervisor, not a substitute for receipt-level fencing.
4. **The Lane D integration is active and materially advanced but not frozen.** The current refactor head commit is Lane D slice 2 and adds the atomic dispatch boundary integration. The Lane D prompt still requires a frozen service/API handoff before Lane E implementation. This audit therefore identifies known current contracts and leaves unresolved D interfaces explicitly blocked.
5. **Migration integration is the critical schema coordination task.** Active D0 migrations `0032`, `0033`, and `0034` are already in the active chain and must remain unchanged. A's `0035_trigger_ingress`, B's budget ledger, and C's autonomy controls remain proposals. Lane E must own final contiguous numbering and dependency ordering; do not activate any proposal in this readiness change.
6. **No production Actions are enabled.** The current Web RunRuntime is created from `production.Production()`; the Web Plan-bound runtime comment states the production allowlist remains empty. No Lane E API or composition work may change that.
7. **No test execution is claimed.** GitHub source inspection was possible, but a local checkout could not be obtained in this environment (the attempted clone failed because GitHub DNS/network access was unavailable). Consequently Go tests, migration tests, vet, race tests, and frontend checks were not run.

The implementation can proceed independently on composition scaffolding, API inventory/design, metrics/logging design, migration dependency analysis, and test harness planning. Wiring any processor that creates Plans/Runs, or exposing controls mutations, must wait for Lane D's exact constructors and authorization/transaction contracts.

## 2. Audit basis and evidence

### 2.1 Repository state

- Repository: `24DSO-lab/kubron`
- Base branch: `refactor`
- Audited refactor head: `d104584def04f6f2855e391bf4bd9e012d16628e`
- The head commit message is `feat(engine): cross the dispatch boundary only through the atomic repository (Lane D, slice 2)`.
- The commit message describes an `AtomicDispatcher + DispatchTrustResolver` pair, the `CommitDispatch` path, replay-as-Unknown semantics, definitive denial handling, and `domainrepo.Repository` mapping to the existing Run engine error vocabulary.

### 2.2 Contribution rules

`CONTRIBUTING.md` was read before the audit. Relevant constraints:

- Go/frontend source headers are required for new source files; this document is Markdown and does not require source headers.
- Existing Go, frontend, i18n, license and DCO checks are documented there.
- The migration test database is PostgreSQL 16 via `KUBRON_TEST_DATABASE_URL`.
- Day-to-day work targets `refactor` through a PR.
- Accepted ADRs must not be edited; material cross-layer choices need a new ADR.

### 2.3 Source files reviewed

The primary evidence set includes:

- `cmd/kubron-server/main.go`, `cmd/kubron-server/setup.go`, `cmd/kubron-server/jobs.go`
- `internal/server/server.go`, `internal/server/setup.go`, `internal/server/lifecycle.go`, `internal/server/rpc.go`, `internal/server/methods.go`, `internal/server/trigger_ingress.go`
- `internal/jobs/jobs.go`
- `internal/app/web_plan.go`, `internal/app/web_run_identity.go`
- `internal/trigger/README.md`, `internal/trigger/types.go`, `internal/trigger/receipt.go`, `internal/trigger/registry.go`, `internal/trigger/resolution.go`
- `internal/pgstore/trigger.go`, `internal/pgstore/run_dispatch_boundary.go`, `internal/pgstore/migrations.go`
- `internal/run/dispatch_boundary.go`, `internal/run/engine/securitygate/gate.go`
- `internal/autonomy/budget.go`, `internal/autonomy/dispatch_controls.go`, `internal/autonomy/killswitch.go`, `internal/autonomy/rollout.go`
- `internal/pgstore/migrations/0032_*.sql`, `0033_*.sql`, `0034_*.sql`
- `internal/pgstore/migration-proposals/0035_trigger_ingress.{up,down}.sql`
- `internal/pgstore/migrations/proposals/budget_ledger.{up,down}.sql`
- `internal/pgstore/proposals/lane_c_autonomy_controls.proposal.{up,down}.sql`
- `docs/prompts/phase-6/01-implementation-contract.md`
- `docs/prompts/phase-6/01-lane-a-trusted-trigger-ingress.md`, `02-lane-b-budget-time-enforcement.md`, `03-lane-c-kill-switch-rollout.md`, `04-lane-d-plan-run-securitygate-integration.md`, `05-lane-e-web-runtime.md`
- `docs/adr/0072-trusted-autonomous-triggers.md`, `0073-autonomous-execution-guardrails.md`, `0074-phase6-lane-d0-cross-lane-transaction-contracts.md`

The tree also contains `docs/reviews/phase-6/lane-f-readiness.md`, which was inspected as a neighboring lane artifact, not treated as an authority for current Lane D implementation details.

## 3. Current Web/server architecture

### 3.1 Startup and composition flow

The Web server's composition sequence is:

1. `cmd/kubron-server/main.go:main` loads `server.Config`, configures secrets/network policy, resolves a per-process `replicaID`, creates `server.Lifecycle`, and establishes a signal-cancelled root context.
2. It creates the HTTP event hub and Web platform, then `app.NewApp(platform)` and the immutable built-in Action Catalog.
3. If PostgreSQL is configured, `openPostgres` opens exactly one `pgstore.Store`, runs `pg.Migrate`, calls `pg.Init`, and stores that instance as `pgStore`. The same instance backs `store.FromPostgres(pg)`, web sessions, identity/credential/audit and other PostgreSQL adapters.
4. `app.SetupIncidents`, `setupBroker`, `app.OnStartup`, and `app.StartUserRefresh` initialize existing application services.
5. With PostgreSQL enabled, `app.NewWebPlanBoundRunRuntime(pgStore, catalog, broker, executionIdentities, ...)` constructs the existing durable Run Engine runtime and `Start(ctx)` starts its process-owned workers. A startup error aborts startup before serving traffic.
6. Existing cross-replica notifications are wired by `setupReplicaEvents`; the listener is started only after health monitor setup.
7. The main function builds `server.Guard`, session callbacks and terminal lifecycle, starts health monitoring and maintenance jobs, and creates the HTTP handler through `server.NewHandler`.
8. Metrics, port-forward host handling, allowed-host validation and request-ID middleware are wrapped around the handler.
9. `server.RunWith(ctx, cfg, handler, ShutdownPlan)` serves HTTP and coordinates draining/shutdown.

**Integration point:** add a dedicated composition helper called from `cmd/kubron-server/main.go` after the PostgreSQL Store and all required trusted services exist, but before handler construction and before any request is served. Prefer a typed `webPhase6Runtime`/composition result over wiring individual dependencies throughout `main`. Its exact type and constructors must follow Lane D's frozen interfaces, not be invented now.

### 3.2 Component map

| Concern | Current implementation | Current responsibility | Lane E integration point |
|---|---|---|---|
| Web process root | `cmd/kubron-server/main.go` | Configuration, single Store, app/services, runtime, jobs, HTTP handler | Add one Phase 6 composition helper and attach lifecycle |
| PostgreSQL authority | `internal/pgstore/store.go` (Store API referenced by `main.go`) | One pgxpool and domain repositories | Every new repository receives the same `pgStore`; no second pool |
| Application methods | `internal/app/**` | Business logic and authorization | Lane D services called from internal composition; never duplicate business rules in handlers |
| Web RPC | `internal/server/rpc.go`, `methods.go` | Reflective dispatch over explicit allowlist | Add only user-authorized read/configuration methods after service API freeze |
| HTTP routing | `internal/server/server.go` | RPC/session/auth routes, health/readiness, SPA fallback | Register the dedicated trigger handler with a separate auth boundary |
| Trigger ingress | `internal/server/trigger_ingress.go` | Bounded JSON POST to `trigger.Ingress`; no Plan/Run/dispatch | Register only after composition has durable Registry + Inbox |
| Trigger domain | `internal/trigger/types.go`, `registry.go`, `receipt.go`, `resolution.go` | Signature envelope, source lifecycle, receipts, typed trusted target resolver port | Wire concrete PostgreSQL backend and source admin service |
| Trigger persistence | `internal/pgstore/trigger.go` | PostgreSQL Registry + Inbox backend, transaction-bound processing context validation | Use `pgStore.TriggerBackend()` |
| Run Engine | `internal/app/web_run_identity.go` and Web RunRuntime composition | Existing durable Run/Step execution and recovery | Reuse existing RunRuntime; do not create another worker |
| Atomic dispatch | `internal/run/dispatch_boundary.go`, `internal/pgstore/run_dispatch_boundary.go` | Fenced DB transaction for controls, Plan, Budget, Step/Attempt and receipt | Supply Lane D's trusted dispatcher/guard composition |
| Background jobs | `internal/jobs/jobs.go`, `cmd/kubron-server/jobs.go` | Periodic tasks, optional distributed leader lock | Add a single inbox-scan job using existing locker pattern; receipt claims remain authoritative |
| HA session state | `internal/server/session.go`, `internal/server/replica.go`, `internal/websession/**` | Shared PostgreSQL sessions and replica resync | Preserve shared Store and replica identity |
| HTTP shutdown | `internal/server/lifecycle.go` | Drain, readiness transition, WebSocket close, graceful HTTP shutdown | Stop accepting/claiming inbox work before dependencies close; await bounded worker shutdown |
| Schema | `internal/pgstore/migrations.go`, migration dirs | Embed active migrations and load contiguous sequence | Single Lane E-owned migration integration |

### 3.3 Lifecycle and error handling

Existing lifecycle primitives:

- Root `ctx` is created from SIGINT/SIGTERM in `cmd/kubron-server/main.go`.
- `server.Lifecycle` tracks `Draining` and `Closing`; `Guard.refuseIfDraining` returns 503 and `Retry-After`.
- `server.ShutdownPlan` calls `Drain`, waits optional `DrainDelay`, calls `CloseConns`, then `http.Server.Shutdown` with a bounded timeout (default 10 seconds).
- RunRuntime is stopped in a deferred cleanup with a 20-second timeout; unfinished work is expected to be recovered on a later start.
- `jobs.Run` owns its goroutines and releases its leader lock on context cancellation; a job panic is recovered and logged by `Job.run`.
- `openPostgres` closes the Store on migration/init failure; `main` defers Store close on successful startup.

**Required Lane E lifecycle order:**

1. On process cancellation, mark lifecycle draining and stop new HTTP ingress as today.
2. Stop the inbox scheduler from taking new batches/claims. A worker already holding a claim must either finish a bounded durable stage or return; it must not start a Kubernetes side effect.
3. Cancel/stop the Phase 6 processor and wait with a bounded timeout while the Store and RunRuntime dependencies remain alive.
4. Do not release a live receipt lease early unless the repository provides an explicit fenced release transition. Otherwise let the DB lease expire and allow another replica to reclaim it with a new epoch.
5. Stop the existing RunRuntime using its current stop/recovery behavior.
6. Close notifier/session and PostgreSQL resources only after their consumers have stopped.

The current main function starts `jobs.Run(ctx, ...)` in a goroutine and relies on root context cancellation; a dedicated Phase 6 processor should expose an explicit `Stop(ctx)`/wait contract only if Lane D/A types require it. Do not assume a goroutine exit proves a durable claim was released.

### 3.4 Multi-instance startup

The server already resolves `replicaID` from configuration/hostname and supports shared sessions and cross-replica events. The RunRuntime uses durable PostgreSQL leases and fencing, while maintenance tasks use `pg.Leader(pgstore.JobsKey)` and `pg_try_advisory_lock`.

For Phase 6:
- PostgreSQL mode is mandatory for authoritative Trigger Inbox, autonomous Run, Budget, Kill Switch and Rollout state. File mode must not silently enable any of them.
- Every replica may start the processor supervisor, but only the replica holding the shared job lock should perform the periodic scan if that lock is selected for scheduling. This avoids unnecessary duplicate polling.
- Correctness must still hold if two replicas race a receipt claim: the inbox repository claim operation, DB time, lease expiry and fencing epoch determine the sole valid owner.
- The job advisory lock must not be held across long Kubernetes/API calls or the full Plan/Run flow. Use it to select a scanner/leader, claim a bounded batch, and return quickly; receipt claims carry per-item ownership. If implementation instead runs the entire batch while holding the global job lock, it increases failover latency and serializes unrelated work.
- A lost leader connection releases the advisory lock; another replica can resume polling. A stale processor's updates must fail against the receipt's current fencing epoch.
- A stale Run worker is independently rejected by the existing Run Engine lease/fencing token and atomic dispatch boundary.

## 4. Trigger Inbox processing integration plan

### 4.1 Existing Lane A ports and facts

The current branch contains:

- `trigger.Source` and source validation in `internal/trigger/types.go`.
- `trigger.Ingress` (used by `NewTriggerIngressHandler`) for signed event acceptance.
- `trigger.Registry` and `trigger.Inbox` ports implemented by `*pgstore.TriggerBackend`; `Store.TriggerBackend()` returns this backend over the existing pool.
- `trigger.ReceiptID(org, source, trigger)` deterministic tenant-scoped receipt key.
- `trigger.ProcessingContext` and immutable snapshots, including source revision/mapping digest/principal/audit references/fencing epoch.
- `TriggerBackend.ValidateProcessingContextTx(ctx, tx, processing)`, which rechecks source, principal, successful Critical Audit outcomes, exact receipt snapshot, mapping candidates and DB-clock lease while holding Organization/source/principal/inbox locks in the caller's Plan transaction.
- `trigger.TargetResolver` in `internal/trigger/resolution.go`; its contract requires organization/cluster ownership resolution and a fresh Kubernetes read returning UID-bound exact identity.
- `RegistryManager.Put` in `internal/trigger/registry.go`, which sequences human authorization, Critical Audit intent, revision-fenced repository mutation and Critical Audit outcome.

Authentication is Ed25519 signed envelope (`kubron-trigger-v1`), not Web session, IP, forwarded client certificate, or caller-supplied Authorization. The request is bounded to 64 KiB; the closed envelope rejects unknown fields, duplicate keys and trailing JSON. Key/source/principal revocation and durable source rate limiting are checked on acceptance. Raw payload/signature are not stored.

The PostgreSQL backend uses the same `pgstore.Store`; its source and inbox rows have immutable identity and terminal receipt rules. A claim takeover after lease expiry advances the fencing epoch. The README specifies the uniqueness key as `(OrganizationID, SourceID, TriggerID)`; same key+same digest returns the prior receipt; same key+different digest is a security conflict.

### 4.2 What is missing at the Web boundary

- `internal/server/trigger_ingress.go` has `NewTriggerIngressHandler`, but `internal/server/server.go:NewHandler` does not register it.
- `internal/trigger/README.md` explicitly states that router registration and Web runtime composition belong to Lane E.
- The handler only accepts and durably records an event; it does not resolve targets, create Plans/Runs, or dispatch.
- The current tree shows no standalone Lane A processor package or Lane E runtime wiring. No second processor should be added until exact Claim/Complete/Reject interface signatures are confirmed from Lane A's final API.
- Source management has a domain manager, but user-facing HTTP/RPC route wiring is not present in the inspected `NewHandler`/RPC allowlist.

### 4.3 Processor ownership and stage model

The processor is a Web-runtime supervisor around existing Lane A and Lane D services, not an independent execution engine:

1. Poll/claim a bounded number of `accepted` or lease-expired `processing` receipts through Lane A Inbox.
2. Verify claim snapshot and fencing epoch; re-check Source enabled/current revision and processor-principal trust.
3. Invoke Lane D's Autonomous Plan application service with the immutable `ProcessingContext` unchanged and the deterministic Plan idempotency key. Lane D owns Autonomous Plan construction through the existing trusted facts resolver and the normal Draft → Commit flow, including exact target resolution and ownership verification. Lane E only composes and injects the required trusted resolver dependencies; it must not implement target selection/resolution or make an independent target-ownership decision. Never accept tenant, cluster, namespace, name, Action or identity as authorization from event JSON.
4. Persist/resolve Plan commit receipt by the same key. On unknown commit, read back; do not create a new Plan key.
5. Call Lane D's dedicated Autonomous Run creation service with committed Plan ID+digest, processor principal, receipt and deterministic Run key.
6. Persist/resolve Run receipt by the same key.
7. Mark inbox terminal only through the Lane A fenced completion/rejection operation, linking Plan/Run IDs and safe reason code.
8. If a stage outcome is unknown, leave the receipt recoverable/in-progress and reconcile by readback. Never mark completed on timeout, never turn Unknown into retryable external dispatch.

The Plan, Run and inbox completion are separate idempotent transactions; do not pretend they form one distributed transaction. Each stage must be independently replay-safe and stable-keyed. No direct Runner invocation from the processor.

### 4.4 Retry, replay, idempotency, lease and recovery

| Condition | Required behavior |
|---|---|
| Same inbox key + same digest | Return existing receipt; do not create another Plan/Run |
| Same key + different digest | Conflict; preserve original receipt; security audit |
| Accepted receipt | Claim through Inbox; lease and fencing epoch from DB authority |
| Processing lease active | Another processor cannot claim |
| Lease expired | New owner claims and advances epoch; stale owner can no longer update |
| Source disabled/revoked or revision mismatch | Reject or stop before Plan; no permissive source fallback |
| Crash after Plan commit | Resume by deterministic Plan idempotency readback |
| Crash after Run creation | Resume by deterministic Run idempotency readback |
| Ambiguous DB commit | Read back by same stable key; never generate a replacement key |
| Unknown external Action outcome | Existing Run Engine reconciliation; no blind retry |
| Terminal receipt | Immutable; diagnostics/audit append-only |

Do not add a new retry table, event queue, lock manager or state machine. Backoff/poll interval belongs to the scheduler; per-event state/ownership belongs to Lane A Inbox.

### 4.5 Critical Audit and Unknown Outcome

- Trigger source creation/update/revoke already requires a human user actor, authorization, a Critical Audit intent, a revision-fenced mutation and a durable outcome. A source with missing/unknown audit outcome is unusable.
- Trigger processor itself uses a trusted server technical principal, distinct from the source principal and from the Action Execution Identity.
- A failed or unknown Critical Audit write must not be represented as success. Any state mutation whose outcome is unknown must remain denied until authoritative reconciliation proves the outcome.
- The processor must not complete a receipt if Plan/Run creation or its audit evidence is ambiguous.
- API responses should expose stable enum/reason codes (for example `unknown`, `critical_audit_unknown`) and safe correlation/receipt references only; never raw payload, signature, credentials, or cross-tenant source details.
- A read-only operator view may show “Unknown outcome — reconciliation required” and “Critical audit pending/unknown” with a non-success status. It must not offer a retry button that re-dispatches an Action; only the Run Engine's reconciliation operation may resolve execution outcome.

## 5. API inventory and proposed API plan

### 5.1 Existing HTTP/API surface

| Surface | Route / mechanism | Auth and access behavior | Relevant source |
|---|---|---|---|
| Web RPC | `POST /api/rpc/{method}` | Session Guard; RPC methods are explicit allowlist; each App method must perform its own authz | `internal/server/server.go`, `rpc.go`, `methods.go` |
| Session | `GET /api/session` | Session-backed identity/session data | `internal/server/server.go`, `session.go` |
| WebSocket | `GET /api/ws` | Guard/session and lifecycle protections | `internal/server/server.go`, `ws.go` |
| Terminal | `GET /api/terminal/{id}` | Guard, per-session ownership and terminal limits | `internal/server/server.go`, `terminal_ws.go` |
| OIDC/SSO | `/auth/cluster/callback`, `/auth/sso/*` | Explicit callback/SSO flow handlers | `internal/server/server.go`, `sso_http.go` |
| Health/readiness | `GET /healthz`, `GET /readyz` | Operational status; readiness consults lifecycle/DB readiness | `internal/server/server.go`, `readyz.go` |
| Metrics | Configured metrics handler | Operational/metrics auth and exposure configured in server startup | `cmd/kubron-server/main.go`, `cmd/kubron-server/metrics.go` |
| Trigger ingress handler | Not registered by `NewHandler` | Dedicated signed-source authentication, not browser session auth | `internal/server/trigger_ingress.go`, `internal/trigger/README.md` |

`internal/server/methods.go` is an explicit RPC allowlist; newly exported App methods do not become web-callable automatically. `Dispatcher.NewDispatcher` fails server construction if an allowlisted method is missing or has an invalid signature. `rpc.go` maps request/method/argument failures through the existing error mapper. User-facing RPC must not expose repository methods or generic TriggerKind fields.

### 5.2 API plan (all endpoints are proposals until Lane D/API review)

| API / operation | Purpose and handler | Service / repository | AuthN/AuthZ and restrictions | Error contract | Required tests |
|---|---|---|---|---|---|
| `POST /api/triggers` (or agreed dedicated path) | Signed external event acceptance; `TriggerIngressHandler` | `trigger.Ingress` + `pgStore.TriggerBackend()` | Ed25519 source signature; exact active Source/ServicePrincipal; no browser session or source-supplied execution identity; strict body/content type/size | 202 for accepted/replayed receipt; 400 malformed; 401/403 invalid/disabled source (avoid tenant enumeration); 409 digest conflict; 413 too large; 415 unsupported media; 429 rate limit; 503 durable store unavailable. Stable JSON error envelope should align with server error contract | Signature, duplicate key, oversized body, revoked source, DB unavailable, duplicate/replay/conflict, error format |
| Source list/get | Authorized configuration and status view | Lane A source service/Registry | Organization/team owner authorization; no public key private material; redact source key/public details if not required | Existing API error envelope; unknown/unauthorized non-enumerating behavior | Cross-tenant denial, owner boundaries, disabled/revoked visibility |
| Source create/update/revoke | Manage trusted source and mapping | `trigger.RegistryManager.Put` + source authorizer + Critical Audit + TriggerBackend | Human session actor only; admin/owner auth; expected revision CAS; every mutation Critical Audit intent/outcome; revoked terminal; no generic direct repository mutation | Conflict on revision/digest, forbidden, audit unknown/unavailable remains fail-closed | Intent/mutation/outcome ordering, replay, stale revision, unknown audit, source revocation |
| Trigger receipt list/get | Inspect receipt state and safe correlation | Lane A Inbox read port (confirm exact interface) | Organization-scoped permission; no raw payload/signature; no cross-tenant source enumeration | Stable status enum + safe reason code | Tenant isolation, field redaction, pagination, Unknown display |
| Autonomous Run list/get | Observe server-owned Runs | Lane D Run query service / existing RunRepository read APIs | Existing Run owner/tenant authorization; read-only; no user mutation of Autonomous provenance | Existing error mapping; expose execution status incl. Unknown separately | Tenant isolation, plan/run digest, unknown outcome, no execution identity leak |
| Critical Audit status | Show intent/outcome status and reconciliation-needed marker | `audit.CriticalRecorder` read path / Lane D audit integration | Deployment operators for global operations; tenant-scoped details for organization operators | `succeeded`, `failed`, `unknown` plus safe reason/reference; no assumption that absent outcome means success | Unknown remains deny; reconciliation transitions; redaction |
| Kill Switch read/effective state | Show applicable deny state | Lane C ControlsService / ControlsReader | Deployment-wide visibility restricted to deployment operators; tenant users see only safe effective-denied status unless separately authorized | unavailable/unknown is deny, not “off” | all scopes, missing scope, stale proof, cross-tenant concealment |
| Kill Switch mutation | Enable/disable controls | Lane C ControlsService + Critical Audit | Dedicated ControlsAccess; trusted server DeploymentID and DeploymentAuditOrganizationID; no client scope ownership override; Global/server Action special policy | Unknown audit outcome remains active/deny pending reconciliation | authorization matrix, intent/outcome, ambiguous disable, concurrent dispatch |
| Rollout read/update | Inspect and configure rollout | Lane C ControlsService | Organization/deployment ownership; exact targets/actions; audited revisions; rollout only restricts | invalid/stale revision conflict; unavailable denies dispatch | stage transition, canary exact identity, stop latch, stale revisions |

**Internal server-to-server operations (not public API):**

- Trigger processor claim/complete/reject/reconcile through Lane A Inbox interfaces.
- Autonomous Plan resolution/commit through Lane D's internal application service.
- Autonomous Run creation through Lane D's dedicated typed service (not manual CreateRun and not RPC).
- Lane D SecurityGate preflight and atomic dispatch-boundary calls.
- Budget reservation/settlement and Kill Switch/Rollout transaction calls through B/C/D ports.
- Reconciliation of ambiguous Plan/Run/dispatch/Critical Audit receipts by stable key.

No public API should accept arbitrary Plan ID/digest, Action candidate, tenant, Execution Identity, DeploymentID, audit organization, or `TriggerKind=autonomous` as authority. Client requests can identify a resource to read/change, but the service resolves ownership and trusted context server-side.

### 5.3 Error format and status semantics

Existing RPC uses the shared `MapError`/safe error path; the Trigger handler currently writes plain `http.Error` tokens. Before publishing the endpoint, normalize errors to the server's stable JSON error envelope and ensure response bodies do not leak parser/signature details. Keep status distinctions useful to integrations but do not reveal whether a source exists in another tenant.

Unknown is a domain state, not an HTTP success. A successful acceptance response says only that the event was durably accepted, not that a Plan/Run exists or execution succeeded. Critical Audit `unknown` is not `failed` and not `succeeded`; it requires reconciliation and keeps the guarded operation denied.

## 6. HA and concurrency analysis

### 6.1 Existing coordination primitives

| Primitive | Existing owner | Semantics | Phase 6 use |
|---|---|---|---|
| Process identity | `server.ResolveReplicaID`, `Lifecycle` | Unique configured/hostname replica identity | Diagnostics, lease owner identity |
| Maintenance leader | `pgstore.Store.Leader(pgstore.JobsKey)` | PostgreSQL advisory lock; one scheduler leader while DB session alive | Optional single inbox poller; not per-receipt ownership |
| Job loop | `internal/jobs.Job` | Periodic, context-cancelled, panic-contained task | Schedule bounded inbox claim batches |
| Trigger receipt lease | Lane A `Inbox` / `TriggerBackend` | DB-time lease, fencing epoch, terminal immutability | Authoritative ownership of each receipt |
| Run/Step lease | Existing Run repository/Engine | Durable lease + fencing token + CAS | Authoritative execution worker ownership |
| Organization revision fence | `pgstore` revision fence | Serialize Plan-vector writers with final Plan validation | Preserve Lane D/Trigger provenance transaction order |
| Atomic dispatch boundary | `run.AtomicDispatchBoundaryRepository`, `pgstore.DispatchBoundaryRepository` | One DB transaction for controls, Plan, budget, Run/Step/Attempt and durable receipt | Final dispatch linearization |
| Replica notifications | `pgstore.Notifier`, `replicaevents` | LISTEN/NOTIFY-like event propagation with DB resync | UI/session invalidation only; not correctness lock |

### 6.2 Required multi-replica invariants

- Multiple Web servers may run the same supervisor. No process-local mutex or in-memory queue is an HA authority.
- Every claim must be atomic in PostgreSQL, keyed by `OrganizationID + SourceID + TriggerID`; claim takeover increments the fencing epoch and uses database time.
- The processor carries the immutable `ProcessingContext`; completion must compare its epoch and receipt snapshot. Old workers must fail after takeover.
- Duplicate deliveries and duplicate polling must converge to the same receipt, Plan and Run via deterministic keys.
- A scanner leader lock may reduce contention but cannot replace claim fencing. Correctness must hold even if a duplicate scanner runs due to a lost advisory-lock connection.
- No Kubernetes/API operation is performed while a DB transaction is open. The only required long-lived DB transaction in the documented A→D flow is the specific Plan-commit transaction that calls `ValidateProcessingContextTx` and persists the Plan atomically with source/receipt validation. External target discovery occurs before that transaction; do not hold DB locks over Kubernetes network I/O.
- The atomic dispatch boundary does not execute Kubernetes calls inside the transaction. It commits a fenced durable boundary first; only the fresh boundary result authorizes the existing Runner to invoke the external Action.
- Do not use LISTEN/NOTIFY as a source of truth. Notifications are wakeups; polling/recovery reads authoritative DB state.

### 6.3 Risk register

| Risk | Evidence / failure mode | Mitigation / acceptance condition |
|---|---|---|
| Duplicate processor work | Multiple replicas or duplicate job loop | Inbox claim CAS + epoch; idempotent Plan/Run stage keys |
| Stale processor updates | Lease expired and another replica claimed | All writes validate epoch and snapshot in DB |
| Leader lock held too long | Long Kubernetes call under scheduler lock | Claim bounded batch; release leader lock before external resolution/work |
| Ambiguous Plan/Run commit | Network timeout after DB commit | Read back same idempotency key; no new key |
| Ambiguous dispatch | Commit response lost | Existing atomic boundary readback; replay never invokes Runner |
| Split-brain execution | Duplicate Run workers | Existing Run lease/fencing; do not add another engine |
| PostgreSQL unavailable | No authoritative claim/control state | Fail closed; no File-store fallback |
| Shutdown during processing | Cancellation mid-stage | Stop new claims; preserve receipt; recover via lease and stage readback |
| Cross-replica cache staleness | Process-local facts differ | Authoritative source/control read at defined transaction/dispatch boundary |

## 7. Migration integration matrix

### 7.1 Current migration inventory

The active chain in `internal/pgstore/migrations` currently ends at `0034_immutable_rollout_binding`. `Migrations()` embeds only `migrations/*.sql` and calls `migrate.Load`; the separate proposal directories are not loaded into the active chain.

| Existing/proposal artifact | Status | Depends on | Lane E disposition |
|---|---|---|---|
| `0032_revision_fence_truncate` up/down | Active D0 | Existing revision-fence schema/functions | Keep active and byte-for-byte unchanged |
| `0033_immutable_evidence_truncate` up/down | Active D0 | Durable Plan/Run/Step/Attempt and audit evidence tables | Keep active and byte-for-byte unchanged |
| `0034_immutable_rollout_binding` up/down | Active D0 | Durable Run/Step snapshots and rollout binding fields | Keep active and byte-for-byte unchanged |
| `0035_trigger_ingress` up/down | Proposal in `migration-proposals/`; number explicitly provisional | 0032/0033 functions; organizations, technical identities, Critical Audit intents; Trigger source/inbox tables | Include only after Lane A/B/C/D proposal audit; allocate final contiguous version (may remain 0035 if no conflict) |
| `budget_ledger` up/down | Lane B proposal in `migrations/proposals/` | durable_runs, durable_attempts / durable_attempt_reservations, Plan and owner keys | Assign next free version after proposal dependency validation |
| `lane_c_autonomy_controls.proposal` up/down | Lane C proposal in `internal/pgstore/proposals/` | Kill Switch/Rollout ownership and durable control/audit tables; D0 rollout binding/Run evidence | Assign next free version after dependency validation |
| Lane D integration schema changes | Not assumed; pending frozen D handoff | Autonomous Plan provenance and Run snapshot/idempotency schema, if any | Inventory actual D diff before final numbering; do not invent a migration here |

### 7.2 Proposed dependency ordering (DAG, not final numbers)

1. Preserve active 0032 → 0033 → 0034 without edits.
2. Integrate Lane A Trigger source/inbox schema. It adds a uniqueness constraint on `technical_identities(principal_kind, principal_id, org_id)`, source/inbox tables and their guards; it relies on existing Critical Audit and revision/evidence guard functions.
3. Integrate Lane B Budget ledger schema. Its reservations reference existing durable Run/Attempt ownership and store budget rule snapshots, usage buckets, target uniqueness, frequency state and append-only transitions. Its own comment explicitly assigns version selection to Lane E.
4. Integrate Lane C control schema for durable Kill Switch/Rollout configuration, outcomes and stop state after verifying its references and D0 lock/order assumptions.
5. Add any confirmed Lane D schema changes only where their actual foreign keys/columns require them; the final order must be a topological sort of all actual references and SQL function dependencies, not an assumed A-B-C-D numbering.

A and B/C may be independent after the active D0 base; the order above is a proposed review order, not a semantic dependency between unrelated domains. Before assigning versions, compare every up/down file, SQL object name, FK, trigger, function, backfill, and index across all lane branches. A number in a proposal filename is not authority to activate it.

### 7.3 Upgrade, rollback and migration test requirements

- Upgrade from every supported active schema through 0034 must work on PostgreSQL 16 with existing data; test empty database and representative populated DB.
- Preserve contiguous numbering because `migrate.Load` expects a complete sequence. Test active embedded FS does not accidentally include proposal folders.
- Run each migration up and down in isolation on disposable DBs; validate dependency teardown order and that down scripts do not remove D0-owned functions/triggers.
- Rollback of a proposal must be explicit and data-safe. For append-only receipts, Critical Audit, budget transitions and control history, prefer forward corrective migrations over destructive down migrations in production. Document any down migration that necessarily drops durable evidence as non-production rollback only.
- Test migration re-run/idempotency according to the migrator's actual contract; do not assume SQL is idempotent if it uses CREATE without guards.
- Test 0035 FK/unique key behavior and trigger receipt constraints; B budget reservation key uniqueness and held_unknown preservation; C control history and stop-latch monotonicity.
- Test migration lock/transaction behavior and concurrent startup of two Web replicas; only one process should apply schema migrations successfully while others wait/fail safely under current migrator behavior.
- Validate `0032`–`0034` rollback dependencies, but do not modify their SQL. New proposal down scripts must remove only objects they own and must not weaken protections established by D0.
- Validate schema version ahead behavior in `openPostgres`: current code warns when schema is newer and enters compatibility mode. Phase 6 runtime must additionally refuse to start if required tables/columns or migration capabilities are missing; warning-only compatibility cannot activate an incomplete autonomous runtime.

## 8. Lane D dependency matrix

The Lane D prompt assigns Plan, Run, SecurityGate, Engine and dispatch-boundary integration to D; Lane E must consume the frozen contracts. Current refactor contains D implementation work, but the current Lane D handoff is not treated as complete merely because some types exist.

| Contract | What exists now | Lane D work / current state | Needed frozen handoff for E | E can prepare independently | Must remain blocked until D |
|---|---|---|---|---|---|
| Autonomous Plan provenance | Existing immutable Plan/Draft/Commit flow, `plan.Provenance`, PlanRepository revision fence and validation | Lane D owns versioned autonomous provenance and legacy digest compatibility; implementation underway | Exact provenance schema/version, typed source/processor refs, receipt context, and `SourceRevision + MappingDigest` (mapping is part of `trigger.Source`; mapping changes advance `SourceRevision`, with no separate `MappingRevision`), trusted facts resolver integration, commit idempotency key and readback semantics | Composition dependency slots, receipt→Plan correlation model, safe logs/metrics, migration inventory | Creating/committing Autonomous Plans or relying on incomplete provenance |
| Autonomous Run creation | Manual `CreateRun` and shared RunRepository transaction already exist; manual trigger kinds remain guarded | Lane D owns separate typed Autonomous Run service reusing same factory/repository | Constructor, request/result types, processor principal semantics, durable idempotency receipt/readback, authorization contract | Internal service boundary, no public RPC exposure, tests for stage orchestration | Calling generic/manual CreateRun with autonomous trigger or inventing a parallel Run factory |
| Trusted Trigger context | Lane A ProcessingContext and TriggerBackend.ValidateProcessingContextTx exist | Lane D must consume it during Plan commit after Lane C locks; D prompt requires exact provenance | Exact transaction adapter signature, lock ordering, when/how E obtains immutable context and error mapping | Wire existing TriggerBackend; unit test composition dependency presence | Plan creation without same-tx source/receipt/fencing validation |
| SecurityGate | Existing Phase 5 `internal/run/engine/securitygate` and WebFacts path | D extends it with Phase 6 trusted policy/source/budget/control/time evidence | Final constructor, facts resolver, mandatory gate list and failure/error semantics | API exposure policy, observability labels, fail-closed startup validation | Any bypass, handler-side authorization substitute, or dispatch with incomplete evidence |
| Budget consumption | Existing autonomy budget rule model and Lane B PostgreSQL repository/proposal; atomic boundary accepts Budget keys | D wires reserve/consume/settle semantics into Run/Step/Attempt and dispatch | Exact BudgetRepository/guard interfaces, reservation-key version, transaction ownership and unknown settlement semantics | Confirm proposal dependencies, DB metrics and HA test design | Independent ledger, best-effort writes, dispatch without required reservation |
| Kill Switch and Rollout | Existing domain types, deny-only evaluation and Lane C proposal; dispatch boundary expects controls guard | D wires controls proof and atomic transaction guard | Exact ControlsService, ControlsAccess, DispatchGuard, DispatchAuditTrust types and lock rank/ordering | Server-owned config validation slots; role/visibility matrix; API route design | Any client-provided deployment/audit identity or preflight-only dispatch enforcement |
| Atomic Dispatch Boundary | Existing `run.AtomicDispatchBoundaryRepository`, `pgstore.DispatchBoundaryRepository`, Run Engine integration; current head is D slice 2 | D currently integrates `AtomicDispatcher + DispatchTrustResolver`; contract remains subject to D completion | Exact runtime constructor and resolver signatures, command semantics, receipt readback and replay result semantics | Main composition insertion point, shutdown ordering, multi-replica tests | Calling Runner without fresh boundary result; external Kubernetes call inside DB tx |
| Unknown Outcome | Run Engine and boundary distinguish fresh vs replay; unknown dispatch outcome is not safe to retry | D integrates replay/lost-commit behavior and reconciliation | Exact statuses/errors, readback API and reconciliation owner; mapping from Plan/Run/dispatch uncertainty | API status representation, safe UI contract, metrics/backlog definitions | Treating unknown as success/failure or automatic redispatch |
| Critical Audit | Existing `audit.CriticalRecorder`, intent/outcome records and Trigger source checks require succeeded outcome | D integrates audit intent at dispatch and Phase 6 action audit | Exact critical event lifecycle for Autonomous Plan/Run, Controls mutation, dispatch and reconciliation | Reuse recorder, define safe status API and alert dimensions | Any side effect or control mutation when audit intent/outcome is unknown |

### 8.1 Lane D interface freeze checklist

Before Lane E wires runtime, request one checked-in handoff from D containing:

- Exact constructors and Go interface signatures with package paths.
- Exact transaction owner for Plan commit, Run create, budget reservation, controls guard and dispatch.
- Stable idempotency key derivation and readback method for Plan, Run and dispatch.
- Typed processor principal vs source principal vs Action execution identity semantics.
- Error taxonomy: denied vs conflict vs unavailable vs unknown commit; no collapsing unknown into ordinary failure.
- SecurityGate facts and revision-age requirements, including external Kubernetes RBAC refresh.
- Controls lock order (deployment → organization → cluster → action → rollout) and compatibility with Lane C outcome locks.
- Critical Audit intent/outcome ordering and Unknown reconciliation behavior.
- PostgreSQL integration test evidence on two independent connections and multiple Web runtime instances.
- Confirmed empty production Action allowlist.

## 9. Security risks and fail-closed requirements

1. **Trigger is not authorization.** A valid signature authenticates a registered source only. It cannot grant permissions, approval, Action selection, target ownership, credentials or execution identity.
2. **Three identities remain distinct.** Source ServicePrincipal, server-owned Trigger processor principal, and per-Action Execution Identity must never be conflated.
3. **No permissive fallback.** Missing DB, source registry, inbox, processor principal, Plan resolver, policy evidence, controls, budget or audit must block the relevant operation. No File store, browser identity or operator identity fallback.
4. **No duplicate engines.** The existing Run Engine is the only Run executor. The inbox processor only orchestrates durable stages and hands off to Lane D.
5. **No independent policy/ledger/control.** Reuse Lane B Budget repository, Lane C Kill Switch/Rollout and existing SecurityGate. Handlers are transport adapters only.
6. **No network calls inside DB transactions.** Resolve Kubernetes target facts before Plan transaction. Dispatch transaction commits the durable boundary; Runner invokes Kubernetes only after fresh commit.
7. **Unknown is deny.** Unknown Plan/Run/dispatch/Critical Audit outcome must be reconciled by stable-key readback. Never auto-retry external side effects.
8. **Critical Audit is a gate.** Missing, pending, failed or unknown intent/outcome cannot be presented as success; any mutation whose audit outcome is unknown remains unusable/denied until reconciliation.
9. **Controls are deny-only.** Kill Switch active at any applicable scope denies; missing/stale/partial controls snapshot denies. Rollout can only narrow.
10. **Deployment identity is server-owned.** DeploymentID and DeploymentAuditOrganizationID must come from validated server config; do not infer from current user Organization or trigger.
11. **Tenant boundaries are enforced in service and storage.** Never reveal other tenants' source/trigger/Run/target data through error messages or status APIs.
12. **No Action allowlist expansion.** Phase 6 readiness, source mapping, rollout stage or user role cannot activate a Production Action.
13. **No desktop authority.** Autonomous runtime is PostgreSQL/Web-owned; no desktop-local worker, local kubeconfig or local file authority.
14. **Migration compatibility is a security boundary.** If the schema is ahead or incomplete, do not start autonomous processor/controls runtime in compatibility mode.

## 10. Lane E implementation tasks in dependency order

### E0 — Contract and migration preflight (no production behavior)
- Record exact Lane A/B/C merged API signatures and migration proposal commits.
- Record Lane D merge/head SHA and frozen API handoff.
- Confirm DeploymentID and DeploymentAuditOrganizationID configuration owner and validation rules.
- Inventory all Lane D schema diffs before assigning migration versions.
- Confirm Production Action allowlist remains empty.

### E1 — Composition design and constructors
- Add a small typed Web Phase 6 composition function under the existing app/server composition boundary.
- Reuse the one `pgstore.Store`, its CriticalRecorder, TriggerBackend, Plan/Run repositories and the existing RunRuntime.
- Wire trusted source/processor/Execution Identity resolvers separately.
- Validate mandatory dependencies at startup; missing dependency must fail startup or keep the specific endpoint unregistered/503, never partial-permissive.
- Make Web runtime PostgreSQL-only; explicitly reject File mode for autonomous features.

### E2 — Source configuration and ingress API
- Add source list/get/create/update/revoke application operations with explicit authz and Critical Audit ordering.
- Register `TriggerIngressHandler` on a dedicated route with independent signed-source authentication.
- Normalize its error body to the existing server API error envelope while preserving stable status semantics.
- Ensure route is not protected by browser-session CSRF as a substitute for source signature, and ensure it is not accidentally exposed through generic RPC.
- Add request metrics and structured safe logging.

### E3 — Inbox processor supervisor
- Add the one periodic inbox job using `internal/jobs` and the existing PostgreSQL leader lock (or D's approved alternative).
- Use bounded batch size and short claim transaction; never hold global scheduler lock across Kubernetes calls.
- Use only Lane A Inbox Claim/Complete/Reject methods and their immutable ProcessingContext.
- Add graceful stop, context propagation and bounded shutdown before Store close.
- Orchestrate D's Plan and Run services via stable idempotency/readback keys; no business logic in handler or worker.

### E4 — Controls and Budget composition
- Wire Lane B Budget and Lane C Controls through D's approved DispatchGuard/atomic boundary.
- Supply validated server-owned deployment identity and DispatchAuditTrust.
- Implement user-visible control configuration/observation only through dedicated authorized services.
- Keep global visibility restricted; expose only effective deny state to ordinary tenant users.
- Ensure Unknown Critical Audit on control disable leaves control effective/deny until reconciled.

### E5 — API and observability
- Add protected read APIs for Trigger receipts, Autonomous Runs, Critical Audit and effective controls status.
- Add audited mutation APIs only where ownership/role matrix is explicit.
- Correlate Trigger receipt → Plan → Run → Step → Attempt → Critical Audit reference.
- Add metrics for receipt accepted/rejected/duplicate/conflict, queue age, lease takeover, worker errors, Plan/Run handoff, Unknown/reconciliation backlog, held_unknown budget and control denies/unavailability.
- Redact raw payload, signature, keys, credentials, normalized Action input and sensitive target details.

### E6 — Migration integration
- Finalize dependency DAG and assign the contiguous versions after 0034.
- Integrate proposals in one migration owner change; do not change 0032–0034.
- Update embedded active chain only after up/down review; keep proposal-only directories out of active embed.
- Add upgrade/rollback and concurrent migration startup tests on PostgreSQL 16.
- Add compatibility guard so Phase 6 runtime cannot start against schema missing required Phase 6 structures.

### E7 — HA, recovery and acceptance
- Exercise two independent Web runtime instances against one PostgreSQL database.
- Test simultaneous claim, lease takeover, stale epoch update, duplicate event, same-key conflict, lost Plan/Run response, worker crash at each stage, shutdown during claim and DB outage.
- Verify no Kubernetes call occurs in a DB transaction and no stale/unknown boundary invokes Runner.
- Run all Go, race, migration, vet, frontend/i18n and static checks in CI/local environment.
- Publish final frozen contracts and test evidence in PR before enabling any production behavior.

## 11. Acceptance criteria and test matrix

| Area | Acceptance criteria | Test level / evidence |
|---|---|---|
| Composition | All Phase 6 repos use the same Store/pool; runtime is built once; missing dependencies fail closed | Unit composition tests; PostgreSQL integration; inspect dependency identity |
| Startup | PostgreSQL schema ready before Phase 6 services start; incompatible schema prevents processor startup | startup tests with absent/ahead schema and injected failures |
| Ingress | Only valid signed bounded JSON accepted; source revocation and rate limits enforced; handler registered only in Web server | HTTP handler tests + router integration |
| Inbox | One active fenced claim; terminal immutable; old epoch cannot complete; deterministic Plan/Run idempotency | PostgreSQL concurrent test with independent connections |
| Processor | One orchestration path; no direct dispatch; each durable stage can recover after crash | fault injection after claim, Plan commit, Run create and inbox completion |
| Run engine | Existing RunRuntime only; no duplicate worker or manual API expansion | composition test + Run Engine integration |
| SecurityGate | Every side effect checks current Plan/policy/authorization/source/identity/budget/time/controls facts | Gate tests + dispatch boundary PostgreSQL integration |
| Atomic boundary | Only fresh boundary commit authorizes Runner; replay/unknown never invoke Runner | race/replay/commit-loss tests |
| Budget | Reservations and durable attempt transitions are atomic/idempotent; held_unknown is not released prematurely | Lane B PostgreSQL tests + dispatch transaction tests |
| Kill Switch/Rollout | All applicable scopes read under ordered locks; unknown/stale/missing denies; stop latch monotonic | two-connection lock-order/race tests |
| Critical Audit | intent/outcome ordering enforced; unknown state remains denied; reconciliation is explicit | audit integration tests and API status tests |
| API/AuthZ | No generic autonomous create endpoint; all user APIs tenant-scoped; global operations deployment-authorized | HTTP/RPC authz matrix and cross-tenant tests |
| Migration | contiguous chain upgrades from supported pre-Phase-6 versions; proposals not accidentally embedded | migration suite, schema diff and upgrade matrix |
| Shutdown | no new claims after drain; in-flight work bounded; lease recovery works after forced stop | lifecycle tests and process integration |
| Observability | structured logs/metrics correlate stable IDs and never include raw payload/secrets | logger/metrics tests and redaction tests |

### 11.1 Minimum concurrent PostgreSQL scenarios

- Two independent connections claim the same accepted receipt concurrently: one epoch wins.
- Old worker completes after lease takeover: rejected by fencing.
- Two replicas receive same event concurrently: one durable receipt; same digest replay.
- Same tenant/source/trigger key with different digest: conflict, original receipt unchanged.
- Processor crashes after Plan commit but before acknowledgement: Plan readback returns same Plan.
- Processor crashes after Run creation but before inbox completion: Run readback returns same Run.
- Kill Switch update races dispatch: exactly one serial order at the atomic boundary.
- Critical Audit outcome is unknown during control disable: disable cannot make dispatch permissive.
- Budget reservation and dispatch commit race/replay: no double consume or premature release.
- PostgreSQL disappears while scanner leader is active: lock/claim expires; another replica recovers without stale completion.
- SIGTERM while a claim is held: no new claim, no unbounded wait, lease expiry/takeover recovers.

## 12. Open architectural questions (only genuine decisions)

1. **Processor scheduler lock scope:** should the existing global `pgstore.JobsKey` lock be shared with maintenance jobs, or should Lane E define a dedicated stable lock key for Trigger polling? Recommendation: use a dedicated key to avoid coupling Trigger backlog to maintenance jobs, but keep the same existing `pg.Leader(key)` primitive. Confirm key allocation and lifecycle.
2. **Claim batch and processing concurrency:** what bounded batch size and per-replica concurrency should be used? Decide from DB pool limits, expected event rate and Kubernetes API budgets; it must not affect fencing correctness.
3. **Trigger endpoint path and response receipt shape:** current handler has no registered route and Lane A README does not freeze a public URL. Confirm whether `POST /api/triggers` is the canonical external endpoint and what minimal receipt metadata is returned.
4. **Deployment configuration ownership:** which config source supplies DeploymentID and DeploymentAuditOrganizationID, how are they validated/rotated, and what is the supported behavior when absent? D's Lane E prompt requires these to be server-owned.
5. **Control API visibility:** confirm exact role/capability names for deployment operators vs Organization users, particularly global Kill Switch and server-owned Action scopes.
6. **Critical Audit reconciliation ownership:** identify the service/job and API responsible for reconciling Unknown control mutations and dispatch audit outcomes; no Lane E duplicate audit worker should be introduced.
7. **Migration rollback policy:** confirm production policy for destructive down migrations that would remove append-only Trigger receipts, Budget transitions, or control history. Recommendation: forward-fix only after release; down migrations are for disposable test DBs.

## 13. Verification performed and not performed

### Performed
- Read `CONTRIBUTING.md` on `refactor`.
- Inspected the `refactor` branch head and recursive repository tree.
- Inspected relevant Phase 6 contracts/prompts, ADRs, Web startup, server router/RPC allowlist, lifecycle, job scheduler, Trigger domain/handler/PostgreSQL backend, Run dispatch boundary, autonomy controls/budget types and migration files/proposals.
- Confirmed active migration files through `0034` and proposal locations for A/B/C.
- Confirmed `NewHandler` does not register TriggerIngressHandler.
- Confirmed current Web RunRuntime composition uses the existing runtime and production allowlist constructor.
- Confirmed no new production code was changed by this readiness audit; intended change is this document only.

### Not performed
- `go test`, `go test -race`, `go vet`, `gofmt`
- PostgreSQL migration/integration tests
- Frontend tests, lint, i18n check
- Static analysis or local documentation link checker

Reason: local `git clone` failed because the execution environment could not resolve `github.com`; the GitHub API source inspection was available but cannot execute repository tests. CI must provide these checks before merge.

## 14. Definition of Done for Lane E readiness

- This document is the sole intended file change in the readiness branch.
- No production Go, SQL, Vue, workflow, DCO or CI configuration is changed.
- Lane D dependencies and explicit blocked items are tracked in §8.
- Migration strategy preserves active D0 migrations and leaves A/B/C proposals inactive until the integrator's reviewed allocation.
- Lane E tasks are ordered in §10 and acceptance criteria are testable in §11.
- PR is opened against `refactor` as a preparatory architecture review, not as Lane E implementation.


## 15. Lane E implementation update — 2026-12-21

This section supersedes conflicting statements in the original readiness audit, especially the
claims that Lane D was not merged, that active migrations ended at 0034, that Trigger ingress was
not registered, and that no production code had changed.

### 15.1 Audited branch and merged lane references

- Repository: `24DSO-lab/kubron`
- Branch: `refactor`
- Audited HEAD before this document update: `0a220714523927dea4fe7e0b7c564e8620da010c`
- Lane A Trigger Ingress: PR #389, merge `a36e4f30fb4bb4e24b9b3d48c818b07814fc9af6`.
- Lane B autonomy foundation: PR #302, merge `900c51034a13b120e5e78890a062451384ff82ce`; BudgetRules/TimeWindowSets: PR #391, merge `9d887ae1a7f505799ba626866e12e862f572857c`.
- Lane C Controls: PR #390, merge `dff284c26a8b0213ecf7178b54b6a86f204c6457`.
- D0 cross-lane transaction corrections: PR #393, merge `de9d9419901ce473d0e29b5b7501eed52248d445`.
- Lane D: PR #404, merge `00564f218e77cf7c7a0e714e3ae16fdddae00935`.

The current implementation was inspected directly on `refactor`; these merge SHAs are provenance,
not substitutes for the current source contracts.

### 15.2 Actual merged API contracts inspected

- Trigger: `trigger.Ingress`, `trigger.Registry`, `trigger.Inbox`,
  `trigger.ProcessingContext`, `trigger.TargetResolver`, and
  `(*pgstore.TriggerBackend).ValidateProcessingContextTx`.
- Autonomous Plan: `plan.NewAutonomousService`,
  `AutonomousService.CreateAutonomousPlan`, and the transaction-owning
  `plan.AutonomousCommitRepository.CommitAutonomousPlan`.
- Autonomous Run: `run.NewAutonomousRunService`,
  `AutonomousRunService.CreateAutonomousRun`, and
  `run.AutonomousProcessingVerifier`.
- Budget: `pgstore.BudgetRepositories` with caller-transaction reservation/settlement methods
  consumed by `run.AtomicDispatchBoundaryRepository`.
- Controls: `autonomy.ControlsService`, `autonomy.DispatchGuard`,
  `GuardDispatchTx`, and rollout outcome locking.
- Dispatch: `run.AtomicDispatchBoundaryRepository` and
  `pgstore.DispatchBoundaryRepository`; D owns the dispatch transaction and its replay/Unknown
  semantics. Lane E does not create an alternate transaction boundary.
- Web RunRuntime: `app.NewWebPlanBoundRunRuntimeWithComposition` extends the existing
  process-owned runtime; it does not create another Run executor.

### 15.3 Current Web composition and security state

Already connected on `refactor`:

- `cmd/kubron-server/main.go` opens one `pgstore.Store`; Trigger, controls, Plan, Run,
  Critical Audit and dispatch repositories are built from that Store/pool.
- `POST /api/triggers` is registered through `server.WithTriggerIngress` and uses the signed
  Trigger ingress boundary, separate from browser-session/CSRF authentication.
- Protected source-management and autonomy-control routes are registered through
  `server.WithPhase6Handler`.
- `DeploymentID` and `DeploymentAuditOrganizationID` are read from server configuration and
  passed into `webphase6.NewRunRuntimeComposition`; the dispatch repository receives
  `pgstore.DispatchAuditTrust` from the server-owned audit Organization.
- Critical Audit reconciliation for ambiguous Kill Switch disable outcomes is exposed as a job
  and included in the existing PostgreSQL maintenance job group. The reconciliation reads durable
  intent/history and never changes the Kill Switch state.
- The existing production Action allowlist remains empty.
- Manual dispatch trust is now composed in `app.webDispatchTrustResolver` from the existing
  `planidentity.Resolver` and Lane C `DispatchGuard`; it resolves the exact committed target/identity,
  requires one unambiguous Profile reference, and passes the resulting Controls proof into the same
  D-owned atomic boundary. Autonomous Plans continue to delegate to the Lane D resolver.

Important limitations — the current code is not yet a complete Autonomous Web Runtime:

- `webphase6.NewRunRuntimeComposition` currently leaves `AutonomousEvidence` nil. The
  SecurityGate therefore blocks Autonomous dispatch; this is intentional fail-closed behavior,
  not a working autonomous execution path.
- Its attempt-budget resolver currently returns unavailable. It is not a production Budget
  implementation and must be replaced with a resolver based on the frozen Plan/Budget facts.
- There is no composed `ReceiptProcessor` connecting `AutonomousService` to
  `AutonomousRunService`; the inbox job adapter exists but is not registered in the main job
  graph. Consequently, accepted receipts are durably stored but are not yet processed into
  Autonomous Plans/Runs.
- The trusted `AutonomousFactsResolver`, `AutonomousProcessingVerifier`, and
  `AutonomousEvidenceSource` are not yet concretely composed. In particular, the source-side
  target reference is only an opaque lookup hint; it cannot be used as a Kubernetes selector or
  as authorization.
- The Lane D `AutonomousProcessingVerifier.VerifyProcessing(ctx, owner, receiptID)` port cannot
  currently be implemented using only Lane A's frozen `trigger.Inbox`: `Inbox.Get` requires
  OrganizationID + SourceID + TriggerID, while the verifier receives only ReceiptID. A typed
  receipt-by-ID reader or a revised verifier command is required. In addition, A exposes no shared
  canonical Receipt digest function, although D compares an immutable `ReceiptDigest` across Plan,
  Run creation and SecurityGate. E must not invent a second digest algorithm. Request the exact
  receipt lookup/digest contract from the A/D owners before composing the verifier.
- A further Lane B/Plan contract gap was found: `autonomy.EffectiveConstraints` carries
  `BudgetRules` and `TimeWindowSets`, but `plan.canonicalEffectiveConstraints` and the
  `PolicyDecision.Validate` projection currently copy/validate only legacy `Budgets` and
  `AllowedTimeWindows`. The new fields can therefore be omitted from canonical Plan handling and
  cannot safely serve as immutable Budget/TimeWindow evidence until the owning Plan contract is
  corrected and covered by digest/replay tests.
- Run-level Budget dimensions are not yet reserved by the current Autonomous Run composition.
  `AutonomousRunService` persists the Run through `RunRepository.CreateRun`; the current
  `AttemptBudget` reserves at Attempt dispatch and its terminal hook only settles Run-level keys
  that already exist. The current dispatch trust adapter explicitly skips
  `runs_per_window` and `concurrent_runs`. This is a material enforcement gap, not a reason to
  silently treat those dimensions as advisory. A same-transaction Run creation reservation path
  must be supplied by the owning Lane B/D contract before enabling Autonomous processing.
- The current synchronous receipt Worker holds a processing lease while its processor runs.
  It must be integrated with a bounded supervisor/scanner design that does not hold the shared
  maintenance leader lock across a long Plan/Run flow.
- Full protected status APIs, metrics and correlation logging for receipt → Plan → Run → Step →
  Attempt are still outstanding.

No claim is made that the Autonomous execution path is enabled or production-ready.

### 15.4 Migration inventory and allocation

The active chain on the audited HEAD is contiguous through `0037`:

| Version | Active migration | Source proposal | Reviewed purpose |
|---|---|---|---|
| 0032–0034 | Existing D0 migrations | Already active before Lane E | Revision-fence truncate protection, immutable evidence protection, immutable Rollout Binding; unchanged |
| 0035 | `0035_trigger_ingress` | `migration-proposals/0035_trigger_ingress` | Trigger sources, inbox receipts and source rate limits |
| 0036 | `0036_budget_ledger` | `migrations/proposals/budget_ledger` | Budget reservations, usage, target/frequency and transition evidence |
| 0037 | `0037_autonomy_controls` | `proposals/lane_c_autonomy_controls.proposal` | Kill Switch, rollout and stop/outcome state |

The active sequence was assigned after re-reading the current branch; it is not inferred from proposal
filenames. Proposal copies remain outside the embedded active migration directory. The active
migrations were checked for dependencies and data-preserving rollback guards. The Trigger source
revision fence uses the existing 0032 truncate function; Trigger Inbox and Budget/Controls evidence
tables use the 0033 append-only truncate guard. The rate-limit table is operational state, not
receipt/audit evidence. Migration 0035 down quoting was corrected to a valid `DO $$ ... $$;`
block after the PostgreSQL migration workflow exposed the malformed delimiter.

### 15.5 CI findings and verification status

The previous implementation HEAD `5ac144aa550e1f266c044f82198728c70ee5dedf` had failing CI
checks. The failures identified were:

- missing Phase 6 dependency fields in `runRuntimeParts`;
- passing the full PostgreSQL controls adapter instead of its `Reader` to `DispatchGuard`;
- use of a non-existent `log.Printf` reference in the server composition;
- Worker tests not supplying the required lease renewer;
- Go formatting differences in the touched Go files;
- missing backend error translations in English, Russian and Chinese;
- malformed dollar quoting in Trigger migration 0035 down.

Corrections for those findings were committed after that HEAD, through
`0a220714523927dea4fe7e0b7c564e8620da010c`. They have not yet been verified by a subsequent
successful CI run. A local checkout of the exact current branch was unavailable because this execution environment
could not resolve GitHub. The uploaded repository ZIP is an earlier snapshot and does not contain
a usable vendor tree (only the `.test/build vendor` helper); `-mod=vendor` therefore fails before
compilation, while `-mod=mod` cannot download modules in this network-restricted environment.
Therefore no current-HEAD Go tests, race tests, vet, PostgreSQL migration suite or frontend checks
are claimed.

### 15.6 Remaining Lane E work before sign-off

1. Compose the real server-owned Autonomous facts resolver: current source/mapping, trusted
   processor principal, exact target ownership and fresh UID-bound Kubernetes read, Action Catalog,
   policy, identity binding, Budget rules and time-window facts. No event payload may supply these.
2. Implement the Run-time processing verifier and SecurityGate evidence source using current
   Trigger/identity/Plan/Controls/Budget repositories; missing or stale facts must deny.
3. Replace the unavailable Budget resolver with dimension-specific charges and correct
   HeldUnknown/settlement semantics; preserve the D-owned transaction boundary.
4. Resolve the Plan canonicalization gap for `BudgetRules` and `TimeWindowSets` with the
   owning domain lane, including immutable digest/replay coverage.
5. Add atomic Run-level reservation creation for `runs_per_window` and
   `concurrent_runs`; do not rely on Attempt-time reservation or an out-of-transaction side write.
6. Compose one idempotent receipt processor that calls the frozen Autonomous Plan and Run services,
   uses stable keys/readback after ambiguous outcomes, and never invokes Runner.
5. Add a dedicated inbox scanner leader key plus bounded processing concurrency and shutdown
   ownership. Do not hold the maintenance leader lock while waiting for a Run to finish.
6. Add multi-instance PostgreSQL tests for duplicate delivery, claim takeover, stale fencing,
   Plan/Run lost-response recovery, revoked source, controls-vs-dispatch races, Budget Unknown and
   shutdown/restart.
7. Add safe metrics/logging and protected status/observation APIs; do not expose raw payload,
   signatures, credentials or sensitive Action inputs.
8. Run the full Go, race, vet, migration, frontend/i18n and static-analysis suites on the updated
   branch, then publish the exact verification evidence.

This update is a progress record, not a Lane E completion sign-off. The user requested direct work on
`refactor` without opening a PR; changes remain on that branch.


## 15.7 Lane E feature-branch implementation — 2026-12-21

- Working branch: `feature/phase-6-lane-e-web-runtime`.
- Base: `refactor` at `98931982dac0f6508bfa2a788ca5e02f83d17b9c`.
- The inbox scanner now has a reserved advisory-lock key (`pgstore.TriggerInboxJobsKey`) distinct from the maintenance group key. This prevents a future long-running inbox handoff from monopolizing the maintenance leader connection.
- `webphase6.NewInboxJob` requires an explicit dedicated leader lock but deliberately leaves `jobs.Job.Lock` unset: the existing jobs runner retains that lock for the entire lifetime of a periodic job.
- `trigger.Worker` now separates `ClaimPending` from `ProcessClaimed`. The scanner leader lock covers only candidate listing, one durable claim and provenance reload; it is released before Plan/Run processing.
- A claim batch contains at most one live receipt, preventing a serial processor from holding multiple leases while waiting behind an earlier handoff. Receipt-level lease renewal and fencing remain authoritative during processing.
- `maintenanceJobs` preserves explicit locks for other jobs and assigns the shared maintenance lock only when no lock is supplied.
- Added unit coverage for split claim/handoff phases and for acquiring/releasing the scanner lock within one job tick.
- These changes establish the intended short scanner-lock boundary but do **not** register an inbox worker: the concrete ReceiptProcessor and verified facts/receipt digest contracts remain unresolved. No autonomous processing is enabled by this change.
- Verification: the feature branch is ahead of its base; the exact comparison is available from GitHub. No CI workflow run or status check was returned for the latest commit. Local Go tests could not be run against the exact branch because the environment cannot resolve `github.com`; the uploaded ZIP predates this branch and does not contain its current Lane E files.

Remaining integration blockers are unchanged: receipt-by-ID plus canonical receipt digest ownership, immutable Plan canonicalization of BudgetRules/TimeWindowSets, trusted Autonomous facts/processing verification, and same-transaction Run-level Budget reservations. These require explicit A/B/D contract ownership before production composition can safely be enabled.


## 15.8 Migration re-inventory on the Lane E feature branch — 2026-12-21

A fresh recursive-tree inspection and direct SQL comparison was performed on the feature branch
HEAD after the Lane E lock commits. The active embedded migration chain is contiguous through
`0037`, not `0034`:

- `0032_revision_fence_truncate`
- `0033_immutable_evidence_truncate`
- `0034_immutable_rollout_binding`
- `0035_trigger_ingress`
- `0036_budget_ledger`
- `0037_autonomy_controls`

No new migration was allocated by this Lane E feature work. Migrations `0032–0037` were not
modified on this branch.

The proposal directories still contain copies of the A/B/C SQL. They are **not byte-identical
authorities** for the active chain:

- Trigger `0035` up: active and proposal SQL have identical executable non-comment lines.
  Trigger `0035` down: active SQL adds a guarded `DO $$ ... $$` check that refuses rollback
  after any source or inbox receipt has been provisioned; the proposal copy lacks that guard.
- Budget `0036` up: active SQL adds append-only UPDATE/DELETE protections and
  `BEFORE TRUNCATE` evidence guards for reservations, usage, targets, frequency and transitions;
  these protections are absent from the proposal copy. Active down SQL refuses rollback of a
  populated ledger and removes the added guards in dependency-safe order; the proposal down
  copy does not contain those protections.
- Controls `0037` up: active and proposal SQL have identical executable non-comment lines.
  Active down SQL also refuses rollback when live Kill Switch or Rollout rows exist, whereas the
  proposal down copy checks only history tables.

Therefore the active embedded migrations are the schema authority. The proposal copies are stale
review artifacts and must not be copied over active SQL or independently re-activated. This
comparison also confirms the G-2-style truncate protection is present in the active Budget evidence
tables, while the Trigger operational rate-limit table is not treated as append-only evidence.
No SQL change is warranted from this inventory alone; any future schema change requires a new
forward migration after reviewing the active chain and proposal dependencies.

The Lane E scheduler-lock work does not change schema. Autonomous processing remains disabled
until the receipt-by-ID/digest, immutable Plan facts and atomic Run-level Budget contracts are
resolved by their owning lanes.


## 15.9 Scanner lock lifetime correction — 2026-12-21

Inspection of `internal/jobs/jobs.go` showed that `jobs.Run` calls `Locker.Acquire` for the
periodic task and defers `Release` until the task exits; the lock is not scoped to one `Tick`.
Consequently, assigning the Trigger scanner lock to `Job.Lock` would retain it throughout a
long Plan/Run handoff and would not satisfy the Lane E requirement.

The feature branch now scopes the dedicated lock explicitly inside `NewInboxJob.Run`:

1. Acquire `pgstore.TriggerInboxJobsKey`.
2. Call `Worker.ClaimPending`, which lists candidates, claims at most one live receipt, and
   reloads the immutable processing context. Any verified permanent source/receipt rejection
   is recorded in this short phase.
3. Release the advisory lock immediately after the claim phase, including on errors.
4. Call `Worker.ProcessClaimed` outside the advisory lock. The receipt lease is not renewed
   while the Plan/Run handoff runs. The processor must resolve the same stable receipt and
   idempotency keys durably; if the lease expires, another worker may reclaim the receipt with a
   higher fencing epoch. Completion/rejection from the stale worker is rejected by the inbox fence.
5. The periodic `jobs.Job` has no persistent `Lock`, so the jobs package cannot retain the
   scanner lock across ticks or handoff processing.

The Worker one-shot `Tick` API remains as a convenience wrapper around the two phases.
The claim batch intentionally contains no more than one live receipt because the Worker processes
a handoff synchronously; claiming multiple leases and then processing them serially could allow
later leases to expire while waiting. Replicas may scan again while another replica is processing
a different receipt, and PostgreSQL claim fencing prevents duplicate ownership.

The generic `jobs.Job.NoDefaultLock` opt-out prevents `maintenanceJobs` from silently
reintroducing the long-lived shared maintenance lock. Its helper now preserves explicit locks,
assigns the shared lock by default, and respects this opt-out. Tests added cover (a) no processor
invocation during `ClaimPending`, (b) durable processing state before handoff, (c) successful
completion in `ProcessClaimed`, (d) scanner lock acquisition/release within one job invocation,
and (e) default/explicit/opt-out lock assignment in the server job composition. Full Go test
execution is still pending; these tests have not yet been run in this environment.


## 15.10 Tenant-scoped receipt observation API — 2026-12-21

Added a read-only `GET /api/triggers/receipts/{receiptId}` endpoint to the protected
`webphase6.HTTPHandler`. It uses the existing authenticated Web session/CSRF boundary and
requires the current Organization's tenant-admin permission. The persistence read is scoped by
both `organization_id` and `receipt_id`, even though receipt IDs are unique in the schema;
cross-Organization lookups return the same not-found result as missing receipts.

The response is a deliberately restricted status projection: receipt/source/trigger IDs, state,
fencing epoch, safe rejection reason code, Plan ID, Run ID and timestamps. It does not expose
the signed envelope, target reference, payload digest, public key or other source credentials.
The PostgreSQL read validates tenant identity, receipt snapshot, state and timestamps before
returning data. Integration coverage checks accepted/completed status and cross-tenant denial.

This is an observation endpoint only. It does not create, retry, claim, complete or otherwise
mutate receipts, and it does not imply that an Autonomous ReceiptProcessor is currently wired.


## 15.11 Branch and verification status — 2026-12-21

- Feature branch HEAD at this update: `4e5b7df443bae48e19ea08ac277a1164aa74346f`.
- Original base: `refactor` at `98931982dac0f6508bfa2a788ca5e02f83d17b9c`.
- The live `refactor` branch has since advanced to `0a992e9a4cb01ea88bd15c1e27a53808833fbc03`
  (four commits). Its changes are limited to ADR-0075, the Lane F prompt, one RunRuntime line and
  a dispatch-trust test; none overlap the files changed by this Lane E branch.
- The feature branch therefore remains four commits behind current `refactor` and 29 commits ahead
  of it at the time of this check. It has not been rebased or merged into `refactor`.
- GitHub Actions reports only the `Mirror to GitLab` push workflow, currently queued; no CI status
  checks are present. No local Go tests, race tests, vet, PostgreSQL integration tests or frontend
  checks have been executed. Added tests are source changes only, not verified passing tests.
- No PR was opened. The feature branch is separate and the `refactor` ref was not modified by this
  work.


## 15.12 Lane E follow-up on isolated feature branch — 2026-12-21

This section supersedes earlier statements in this document about writing directly to
`refactor`. The user subsequently directed that all implementation remain on a separate
feature branch. No PR has been opened and no changes from this work have been written directly
to `refactor`.

- Feature branch: `feature/phase-6-lane-e-web-runtime`.
- Current feature HEAD at this update: `7ed4966a0f4b05c585e28e6e4bc55da1d1745963`.
- Current `refactor` HEAD at this update: `67b0ee65dcc91a4658d18084fab8ba1d61942c32`.
- GitHub compare reports the feature branch 133 commits ahead and 22 behind current `refactor`.
  It has not been merged or rebased onto those 22 newer commits; the original feature base remains
  `98931982dac0f6508bfa2a788ca5e02f83d17b9c`.
- The branch now includes protected OIDC API bearer authentication, explicit JWT validation
  profile configuration, tenant-scoped external-user resolution, TLS enforcement for bearer
  requests, Helm configuration/schema, and localized documentation. The SSO verifier checks the
  configured issuer/audience/client, short token lifetime, JTI, scopes and signature; JWKS
  rotation and provider outage cases have test coverage in source.
- The protected Phase 6 HTTP adapter now requires stable `Idempotency-Key` values for source,
  Kill Switch and Rollout mutations. It derives domain-separated command IDs without persisting
  or logging the raw key, authorizes before readback, resolves Critical Audit outcomes, and
  returns explicit `unknown` responses instead of claiming success when an outcome cannot be
  proven. Trigger source retries compare the durable intent digest and server-owned source fields.
  Control retries continue through the existing ControlsService and PostgreSQL event-id
  idempotency checks; the Web adapter does not bypass the domain digest validation.
- A successful retry uses the original durable Critical Audit intent timestamp when constructing
  the control command, preserving the original request digest. A durable intent without a proven
  outcome is not replayed blindly.
- Production Autonomous receipt processing remains disabled. There is still no concrete
  `ReceiptProcessor` because receipt-by-ID/canonical digest, trusted facts/processing verification,
  immutable Plan BudgetRules/TimeWindowSets and same-transaction Run-level Budget reservation
  contracts remain unresolved with their owning lanes. The production Action allowlist remains
  empty.
- Verification on the current HEAD: GitHub returned only the `Mirror to GitLab` workflow in
  `queued` state and no commit status checks. The exact branch could not be checked out in the
  execution environment, so no Go tests, race tests, vet, PostgreSQL integration/migration tests,
  or frontend/i18n checks are claimed as passing.

The branch is not ready for Lane E sign-off. Before merge/review, reconcile the 22 commits now
ahead on `refactor`, inspect any overlapping paths, and run the complete repository validation
suite against the final feature HEAD.

## ADR-0075 native API authentication gate (HEAD 0a992e9)

The accepted ADR-0075 makes native Desktop Bearer authentication part of Lane E. The existing
implementation has been audited, but it does not yet provide this contract:

- `internal/sso.Provider` implements browser Authorization Code + PKCE and verifies the returned
  **ID token** against the browser OIDC client ID. It is not an API access-token verifier.
- `server.Guard` and the current protected Phase 6 handler authenticate browser sessions with the
  session cookie/CSRF flow. There is no native Bearer-token middleware or API principal context.
- `auth.LoginExternal` stores stable issuer+subject mappings, but it opens the browser auth session
  and can optionally link an existing account by username. It must not be reused as a per-request
  native API authenticator or allowed to auto-link by email/name.
- Existing `KUBRON_OIDC_ISSUER` / `KUBRON_OIDC_CLIENT_ID` configuration is for browser sign-in.
  There is no explicit Kubron API audience, public Desktop client registration, access-token type,
  API scopes, introspection configuration or API revocation/session policy.
- `internal/idpnet` already provides the hardened IdP HTTP client and is a candidate for reuse for
  discovery/JWKS/introspection, but it does not define the missing token contract.

Do not accept an ID token as an API bearer token and do not infer an access-token format from the
existing browser flow. Before implementing the verifier/middleware, Lane F must confirm the
provider contract through ADR-0075: exact API audience and public-client registration, JWT
access-token type/required claims or introspection mode, stable issuer+subject principal mapping,
scope/role claim semantics, revocation/session guarantees, and which API routes accept Bearer
versus browser cookie/CSRF authentication. No open Lane F PR was available at this audit point.
This is a blocking integration dependency, not permission to invent a provider-specific protocol.

### CI evidence at this audit point

On the latest code-bearing CI run before the ADR-0075 documentation commit (run `50733389659`),
Go build/vet/unit tests, golangci-lint, Windows build, frontend tests/type-check/build, Wails
frontend+server build, govulncheck, npm/OSV dependency checks, dependency licenses and PostgreSQL
restore checks passed. Web Playwright and Web-on-PostgreSQL teams E2E completed successfully.
PostgreSQL integration tests, race tests and HA E2E were cancelled when a newer commit updated
ADR-0075 on the same branch; they are not claimed as passed.

- Receipt processing completes as soon as the stable receipt/idempotency keys resolve to one durable Plan/Run handoff. The receipt lease is not held or renewed for the lifetime of the Run; the existing Run Engine owns execution, recovery and terminal state independently.


## 15.13 Current integration and verification — 2026-12-21

This section supersedes the earlier branch/ADR status notes above.

- Feature branch: `feature/phase-6-lane-e-web-runtime`.
- Feature HEAD before this readiness-note commit: `1e52e7151790df413836c1fc8f93683f5159bf03`.
- Current `refactor` HEAD: `67b0ee65dcc91a4658d18084fab8ba1d61942c32`.
- GitHub compare: feature branch is 144 commits ahead and 0 behind; 35 paths differ. The current `refactor` history is an ancestor of the feature branch. No PR was opened and no implementation was written directly to `refactor`.
- The GitHub `Mirror to GitLab` workflow completed successfully (run 6211). This is mirror evidence only: no Go/test/CI status checks were reported for the feature HEAD.

### Native API authentication

ADR-0075's server-side Bearer path is implemented on this branch. The API verifier accepts only the explicitly configured `jwt` profile and requires a signed `at+jwt` access token, exact configured issuer and single audience, allowlisted `client_id`, configured scopes, `jti`, bounded `iat`/`nbf`/`exp`, and a signature verified against the current OIDC JWKS. Bearer requests require HTTPS (direct TLS or a configured trusted TLS-terminating proxy). The issuer+subject pair is resolved to an existing active user in the current PostgreSQL organization; there is no auto-create, email/name linking, or role/tenant trust from token claims.

This release does **not** implement introspection or an online per-token JTI revocation list. IdP access-token revocation is therefore bounded by the enforced five-minute token lifetime; disabling/unmapping the local user is checked on every API request. An IdP that requires opaque tokens or online introspection is not supported by this profile and must remain disabled until that mode is implemented.

### Mutation idempotency and inbox scheduling

- Source, Kill Switch and Rollout mutations require a stable `Idempotency-Key`; corresponding GET routes can read back the durable Critical Audit outcome using the same key. The raw key is reduced to domain-separated deterministic IDs and is not stored or logged.
- Control retries reuse the original durable intent timestamp so the ControlsService sees the same intent. A known failed/unknown outcome, or an intent without a proven outcome, is not replayed. A successful outcome is resolved through the domain service and event-ID repository readback; digest conflicts are not promoted to success.
- Trigger source retries compare the durable intent digest, actor, resource, revision and server-owned source fields. A committed source whose audit outcome cannot be proven remains `unknown`.
- `NewInboxJob` separates the short candidate/claim phase from receipt processing. Its dedicated `TriggerInboxJobsKey` advisory lock is released before `ProcessClaimed`; `NoDefaultLock` prevents the generic maintenance lock from being held for the inbox job's lifetime. Tests exercise the lock boundary and durable receipt handoff.
- Production Trigger ingress and the inbox job remain **disabled** in `main`: no receipt is accepted until the trusted Autonomous facts resolver, Run processing verifier and same-transaction Budget reservation contract can be composed. This avoids accumulating accepted receipts that cannot safely produce a Plan/Run handoff.

### Remaining Lane E dependencies

1. A concrete trusted `AutonomousFactsResolver` and `AutonomousProcessingVerifier` must be supplied by their owning lanes; Web composition must not fabricate target, principal, mapping or processing facts.
2. Plan `BudgetRules` and `TimeWindowSets` need an immutable canonical representation owned by the Plan/Policy lanes.
3. Run-level Budget reservation must be committed atomically with the Run's durable processing state; no Web-side second reservation or external Action retry is permitted.
4. The production `ReceiptProcessor` and its server-owned processor identity remain unwired until those contracts are available. Receipt observation by tenant-scoped receipt ID is implemented, but it does not imply processing readiness.
5. The production Action allowlist remains empty. Unknown Run/Action outcomes remain unknown; no blind external retry was added.

### Verification status

No Go tests, race tests, `go vet`, PostgreSQL multi-connection/HA tests, migration tests, frontend tests, type-check, build, or i18n checks have been executed against this feature HEAD. The uploaded ZIP predates the current feature branch and cannot validate this tree. The Mirror to GitLab workflow succeeded, but no repository CI checks were reported. Added tests are not claimed as passing.

Lane E is not ready for sign-off until the missing owner contracts are integrated and the full repository validation suite passes against the final feature HEAD.


## 15.14 Follow-up verification snapshot — 2026-12-21

- Feature HEAD before this snapshot commit: `cd2cf55e74f1b8e40301ce72e479a13cd2502b90`.
- `refactor` HEAD: `67b0ee65dcc91a4658d18084fab8ba1d61942c32`.
- Compare: 155 commits ahead, 0 behind, 35 changed paths. The feature branch includes the current `refactor` tip; the work remains isolated to the feature branch.
- `Mirror to GitLab` completed successfully for this HEAD (run 6223). Combined GitHub commit status contains no test/check entries. This does not establish that Go or PostgreSQL tests passed.
- Since section 15.13, the inbox job adapter was tightened to reject incomplete workers and its test now verifies the dedicated scanner lock is released before receipt processing. The main composition now explicitly keeps Trigger ingress disabled while the trusted processor dependencies remain unavailable. Documentation for the native API profile and receipt-status readback was localized/clarified in the Russian docs.
- No PR was created. No Go tests, race tests, `go vet`, PostgreSQL HA/multi-connection tests, Helm lint, frontend tests, or build were run. The feature remains blocked from sign-off by the missing trusted Autonomous facts/processing verifier and atomic Run-level Budget reservation contracts described above.


## Current integration audit — 2026-12-21 (feature branch)

This addendum supersedes the older status statements above where they conflict. It is based on
the current Lane E feature branch HEAD `8e45706e961428f92203a26d77712a58ac51ed23`, with
PR #405 targeting `refactor` at base SHA `67b0ee65dcc91a4658d18084fab8ba1d61942c32`.
The historical audit sections are retained as a record of the earlier baseline.

### Implemented on the current branch

- `internal/trigger/worker.go` provides a two-phase worker: bounded candidate scan/claim,
  then processing after the scanner lock is released. Receipt leases are not renewed during
  handoff; the fencing epoch rejects stale terminal writes.
- `internal/webphase6/jobs.go` adapts that worker to the existing jobs scheduler and takes
  the dedicated advisory lock only around scanning/claiming.
- `internal/webphase6/http.go` composes protected Trigger source/receipt observation and
  autonomy controls endpoints; it uses the existing Guard and tenant/deployment authorization.
- `cmd/kubron-server/main.go` composes one PostgreSQL Store, the existing RunRuntime and
  trusted dispatch configuration. Trigger ingress remains deliberately unregistered while
  the autonomous processing dependencies below are incomplete. This is fail-closed behavior,
  not a working autonomous processing path.
- Active migrations now include `0035_trigger_ingress`, `0036_budget_ledger`, and
  `0037_autonomy_controls`, following immutable active migrations `0032–0034`. The
  remaining proposal copies are not additional active migrations and must not be re-numbered
  or re-applied. The active migration chain ends at `0037` on this branch.

### Remaining production blockers

1. **Trusted target resolution:** `trigger.TargetResolver` is only a port in
   `internal/trigger/resolution.go`; no concrete `ResolveFresh` implementation is present.
   A correct implementation must prove tenant/cluster ownership and perform a fresh Kubernetes
   read that returns UID-bound exact identity. Name-only resolution is not acceptable.
2. **Autonomous Plan facts:** `plan.AutonomousFactsResolver` is only an interface in
   `internal/plan/autonomous_service.go`; no concrete `ResolveAutonomousPlanFacts`
   implementation is present. It must compose the one mapped Action with server-owned target,
   identity, policy, Budget and Time Window facts. The event payload must not supply any of them.
3. **Run processing verifier:** `run.AutonomousProcessingVerifier` is only an interface in
   `internal/run/autonomous_service.go`; no concrete verifier is wired to re-read the receipt,
   Source revision/mapping and processor principal before Run creation.
4. **Atomic Run-level Budget reservation:** `RunRepository.CreateRun` currently persists
   Run and Step rows, validates snapshots, then commits. It does not reserve the Plan's
   `concurrent_runs` Budget dimension in that same transaction. The existing
   `BudgetRepositories.ReserveInTransactionAtDatabaseTime` helper is transaction-capable,
   but the Run-creation boundary does not yet invoke it. A separate post-commit reservation
   would introduce an unsafe gap and is not an acceptable substitute.
5. **End-to-end processor composition:** because blockers 1–4 are unresolved, main keeps
   `receiptProcessor` nil and does not register signed Trigger ingress or start the inbox job.
   Do not replace this with a placeholder processor or enable ingress before all four contracts
   are composed and tested against PostgreSQL.

### Validation status

- The Firefox E2E workflow on the previous head failed before tests because
  `internal/sso/sso.go` used `sort.Strings` without importing `sort`. This was fixed in
  commit `8e45706e961428f92203a26d77712a58ac51ed23`; the access-token test now also asserts
  deterministic scope ordering.
- CI, Firefox E2E, CodeQL, Keycloak integration and image/Helm workflows for that commit
  were still running at the time of this audit. No local Go, race, vet, PostgreSQL integration
  or frontend test result is claimed.
- PR #405 remains open and unmerged. Production Action allowlist remains empty.


## 15.15 Plan Budget canonicalization correction — 2026-12-21

- `internal/plan/types.go` now validates the complete immutable `EffectiveConstraints` value, including
  `BudgetRules` and every `TimeWindowSets` group. Invalid rule snapshots and duplicate time-window
  identities inside one policy/profile set fail closed.
- Plan canonicalization now sorts Budget rules and nested Time Window sets using the exact
  canonical comparators owned by `internal/autonomy`. This preserves the established ordering
  used by Autonomy evaluation and avoids a second, subtly different digest ordering.
- `internal/plan/autonomous_provenance_test.go` adds order-independence, digest-binding and
  invalid-effective-rule coverage.
- The first CI attempt on this change reported only a `gofmt` alignment difference in the new
  test map; that formatting was corrected in commit `eb0e528e`. The exact current HEAD has
  not yet completed CI, so no passing test result is claimed here.
- The separate production blockers remain: concrete fresh Target resolver, trusted Autonomous
  Plan facts resolver, receipt processing verifier, transaction-bound Run-level Budget
  reservations, and end-to-end processor/job composition. Trigger ingress remains disabled and
  the production Action allowlist remains empty.



## 15.16 Run-level Budget reservation — 2026-12-21

- RunRepository.CreateRun now reserves runs_per_window, concurrent_runs, unique_targets and
  minimum_interval from the immutable
  Plan's effective BudgetRules inside the same PostgreSQL transaction as the Run and Steps.
  A reservation failure aborts the complete Run creation transaction.
- The reservation command is bound to the committed Plan digest, exact Action/Target, Run owner,
  and (for Autonomous Runs) the processing receipt. Policy/Profile source revisions are pinned
  with the immutable rule snapshots. Target-group rules remain fail-closed until matching group
  evidence is available.
- runs_per_window, unique_targets and minimum_interval are consumed at creation and never refunded.
  concurrent_runs remains reserved
  until reliable terminal settlement; only this concurrent capacity is released at terminal.
  Budget exhaustion is a non-claimable result; a database window conflict remains retryable.
- PostgreSQL integration coverage now exercises the real AutonomousRunService to RunRepository
  CreateRun path, reservation creation, idempotent replay, and terminal settlement semantics.
  The E2E fixture uses the same reservation helper.
- This change has been committed, but the exact branch HEAD has no Go CI workflow run attached.
  GitHub API ref updates are updating the PR head/check summaries, but they have not started the
  repository's Actions workflows. Therefore these new integration tests are not yet executed;
  no passing test claim is made.
- Remaining production blockers: concrete fresh Target/identity resolver, trusted Autonomous
  Plan facts resolver, receipt processor that creates Plans/Runs and completes receipts, trusted
  Attempt Budget charge resolver, inbox worker registration in the server job graph, and
  protected status/metrics/correlation plus HA race/restart verification. AutonomousEvidence
  remains nil and the production Action allowlist remains empty, so Autonomous dispatch stays
  fail-closed.



## 15.16 Receipt provenance and Run-level Budget integration — 2026-12-21

This section supersedes the Run-level Budget blocker recorded in section 15.15.

- Run-level Budget reservation is now wired into RunRepository.CreateRun: the Run and Step
  rows, immutable Plan/snapshot validation, runs_per_window consumption and concurrent_runs
  reservation share one PostgreSQL transaction. Budget failure aborts Run creation; an
  ambiguous commit is resolved only through the original owner-scoped idempotency key.
- AttemptBudget includes Run-level reservations in terminal settlement. runs_per_window
  remains consumed; concurrent_runs remains held until terminal evidence is definitive.
- TestAutonomousRunCreateReservesRunBudgetsInTheCreateTransaction exercises creation,
  replay and terminal settlement. The current feature branch includes follow-up fixes for
  source-revision grouping and retryable database-window conflicts.
- trigger.ReceiptDigest now defines one domain-separated canonical digest over immutable
  accepted receipt provenance. It intentionally excludes lease/state/fencing and Plan/Run
  handoff fields so receipt takeover does not change event identity. The same package exposes
  ReceiptReaderByID; PostgreSQL TriggerBackend implements the tenant-scoped readback port.
- The receipt digest is an enabling Lane A contract; no production resolver or Run verifier is
  claimed by this change. The remaining production blockers are still the concrete fresh
  UID-bound Target resolver, the trusted Autonomous Plan facts resolver, the processing
  verifier with transaction-bound final checks, and their end-to-end ReceiptProcessor
  composition. Trigger ingress remains disabled and the production Action allowlist remains
  empty.

### Verification for this increment

- go test ./internal/trigger passed with Go 1.27.5 against the uploaded source snapshot plus
  this change. The Trigger package was unchanged by the six subsequent Run/Budget commits on
  the feature branch.
- gofmt is clean for the changed Go files.
- Full repository tests, race, vet, PostgreSQL integration/HA tests, frontend checks and builds
  are not claimed: this execution environment has no vendored dependencies or populated Go
  module cache, and DNS resolution for the Go module proxy/GitHub is unavailable.


## 15.17 Attempt Budget resolver composition — 2026-12-21

- Added a production Attempt Budget resolver and wired it into NewRunRuntimeComposition. It derives
  Action-attempt charges only from the committed Plan's effective BudgetRules and the durable
  Run/Step/Attempt records. The command is bound to the exact Plan digest, owner, Run, Step,
  Attempt, Action and Autonomous target.
- The resolver filters out Run-admission dimensions already reserved atomically at Run creation.
  It fails closed for missing Action-attempt rules, TargetGroup-scoped rules without trusted group
  evidence, and mixed Policy/Profile source revisions because ReservationCommand currently carries
  only one revision scalar. Blast-radius rules also remain unavailable until fresh ImpactEvidence
  can be resolved.
- Added unit coverage for Action-attempt rule selection, mismatched Attempt binding, missing rules,
  and mixed source revisions. The new files were formatted with Go 1.27.5. The repository's Go
  tests and full CI still have not run on this exact HEAD; no passing test claim is made.
- AutonomousEvidence is still nil and there is no concrete receipt-to-Plan/Run processor or
  registered inbox worker. The server therefore continues to fail closed before Autonomous
  dispatch. The remaining architectural blocker is a trusted TargetReference-to-exact-target
  mapping contract and its fresh Kubernetes resolver, followed by Autonomous facts/evidence
  composition and worker registration.



## 15.17 Autonomous Run/receipt fencing and dispatch lifecycle — 2026-12-21

- Run creation now performs a final transaction-bound read of the accepted receipt, enabled Source,
  Source service principal and server processor principal. It locks the Organization revision fence,
  Source, both technical identities and receipt row through the Run/Step/Budget commit. It verifies
  current revisions, successful Critical Audit outcomes, canonical ReceiptDigest, exact source/event
  provenance, current fencing epoch and a non-expired lease. Source revocation or receipt takeover
  cannot race the durable Run creation.
- The immutable Plan retains the receipt epoch at Plan creation. A later worker lease may have a
  greater epoch; Run creation accepts only a current epoch greater than or equal to the Plan epoch.
  The Run idempotency digest excludes the mutable lease epoch but still binds Source revision,
  mapping, ReceiptDigest, Plan and processor, so a takeover cannot turn a replay into a new Run.
- SecurityGate distinguishes the two valid receipt lifecycle states: a processing receipt must have
  a live lease and a current epoch not older than the Plan; a completed receipt must carry the exact
  Plan ID/digest and Run ID handoff. Accepted, rejected, expired, stale or mismatched receipts deny
  dispatch. This removes the race where a queued Run could be blocked solely because the worker
  had not yet written its terminal receipt handoff.
- PostgreSQL fixtures now provision a separately audited server processor identity and use the
  canonical Lane A ReceiptDigest. The Run/Budget integration test asserts that creation retains
  the current processing receipt for the worker handoff.
- These checks close the Run/receipt transaction and replay contracts; they do not supply the
  missing production Autonomous facts/evidence resolvers or ReceiptProcessor. Trigger ingress
  remains disabled and Autonomous dispatch remains fail-closed until those components exist and
  are tested end to end.

### Verification

- The canonical Trigger package test passed locally under Go 1.27.5.
- The new Run, SecurityGate and PostgreSQL integration tests were formatted but could not be run
  locally because the source archive does not include vendor dependencies and the Go module proxy
  is unreachable from this environment. No Actions CI run is attached to the latest ref update;
  no full-suite pass is claimed.

## Working-branch re-audit — 2026-12-22 (PR #413)

- Working branch: `phase6/lane-e-f-completion`
- Audited HEAD: `9831265ede18b9ff15f31b6e177df4917b86527c`
- Base: `refactor` at `0ff2e755c620a2f88cda5a7c2c43f499cb83054a`; comparison is 46 commits ahead, 0 behind.
- PR: [#413](https://github.com/24DSO-lab/kubron/pull/413), open and mergeable.
- CI evidence for this HEAD: GitHub Actions `CI`, `CodeQL`, and `E2E (Firefox, CSP)` completed successfully. This confirms the branch checks; it does not satisfy the remaining Phase 6 runtime acceptance criteria.

### Reconfirmed production blockers

| Area | Current fact on the working branch | Safe next step |
|---|---|---|
| Target resolution | `trigger.TargetReference` contains only an opaque `Reference`; `trigger.TargetResolver` is an interface with no production implementation. The Source mapping maps EventType/EventVersion to Action candidates, not to a target/catalog record. | Lane A + architect must freeze how an opaque reference resolves to one server-owned target/catalog identity. It must not be interpreted as a Kubernetes selector or trusted scope. |
| Autonomous Plan facts | `plan.AutonomousFactsResolver` and `AutonomousService` exist, but no production resolver composes fresh target, identity, authorization, Policy/Profile/Binding, Budget and Time Window facts. | Lane A supplies the target-resolution contract/port; Lane E composes only the already-owned server facts and existing repositories after those inputs are concrete. |
| Autonomous Run verification | `run.AutonomousProcessingVerifier` is an interface; no production implementation is wired. | Lane E must implement it against the existing Trigger backend and authoritative processor-principal state, preserving tenant and receipt fencing. |
| Receipt processing | `cmd/kubron-server/main.go` still has a nil `trigger.ReceiptProcessor` placeholder; ingress and inbox job remain disabled intentionally. | Keep disabled until the real Plan/Run composition and transaction contracts are available. No permissive processor or synthetic handoff. |
| Autonomous dispatch evidence | `webphase6.NewRunRuntimeComposition` deliberately supplies `AutonomousEvidence: nil`. | Do not fill this from trigger/request/UI data. Compose only from authoritative Lane A–D facts and the existing SecurityGate contract. |
| Run/Step read DTOs | Domain repositories provide tenant-scoped reads, but no approved Phase 6 observation DTO/API contract is present. Implementation Contract §5.2 assigns Run/Step read DTOs to Lane D and API composition to Lane E. | Lane D must freeze the safe DTO/provenance fields and error semantics before Lane E exposes routes or Lane F consumes them. |

### Contract boundary requiring an owner decision

The current signed event carries an opaque target hint, but the Source registry has no target mapping and the existing Action mapping cannot safely double as one. Choosing whether the hint resolves through an existing Target Group/catalog record or a separately versioned source-owned target binding changes the trusted event-to-target contract and potentially Source revision/storage semantics. This is not a local implementation detail. Do not invent a mapping, infer a Kubernetes object from the hint, or add a new schema/endpoint until the architect and Lane A owner settle that contract.

No active migration was added or changed by this re-audit. The production Action allowlist remains empty. Trigger ingress remains fail-closed and disabled until all production dependencies are composed.


## Architect-approved Target Binding contract — 2026-12-22

The architect approved a source-owned `Source → Target` binding. `TargetReference.Reference` is an opaque key scoped to one Trigger Source; it is not a Kubernetes selector, resource name, or TargetGroup ID. The binding points to an immutable TargetSnapshot, and resolution must produce exactly one exact target. TargetGroup remains an ownership/authorization constraint only.

Implementation facts verified against the source model:

- `trigger.Source` is already persisted as a JSON aggregate in `trigger_sources.document`.
- `trigger.MutationDigest` hashes the complete Source aggregate. `RegistryManager.Put` records Critical Audit intent/outcome, and `TriggerBackend.PutSource` applies organization revision fencing plus Source CAS. A Source-owned TargetBindings field therefore participates in the existing mutation digest, audit, CAS, and SourceRevision without a new migration.
- Accepted receipts already pin SourceRevision and source mutation/audit provenance. `Ingress.ProcessingContext` reloads the Source and rejects a revision/mutation mismatch, so a changed binding cannot redirect an old receipt.
- Existing `target.TargetSnapshot` is immutable, carries UID-bound TargetIdentity and separate ResourceVersion, and existing Plan commit validation already rejects snapshots with anything other than one target.
- The Source aggregate now has a validated `TargetBindings` map from opaque Reference to SnapshotRef. Focused package tests pass on the supplied refactor source archive with Go 1.27.5 and the supplied vendor tree.

### Remaining production integration boundary

The current production Kubernetes reader is `app.targetClusterReader`. It explicitly accepts only `target.ActorUser`, starts operations through a web-session-bound `App.beginOp`, and verifies `auth.Current()`. It cannot be used by the background Inbox worker, which has no user session. The existing Plan-bound Kubernetes connection path (`planidentity.ClientProvider` / `k8s.Manager.ConnectionForPlan`) requires a fully resolved technical identity, credential binding revision, and credential version before it can read a target. The current Autonomous facts composition does not yet produce that identity/read adapter.

The next implementation step is to compose the fresh exact-object GET through the existing Plan-bound technical identity path, reusing current identity/credential/ownership/grant services. It must compare the returned GVR, namespace/name and UID with the bound snapshot, preserve ResourceVersion separately, and treat NotFound/UID mismatch as permanent rejection while treating transport/API unavailability as retryable. No user-session impersonation, ambient cluster connection, or fallback to name-only identity is permitted.

Until this production read path and the complete Autonomous facts/Run verifier composition are wired and covered by PostgreSQL contract tests, Trigger ingress and Inbox processing remain disabled. No new migration is currently justified; active migrations 0032–0037 remain unchanged and the production Action allowlist remains empty.


## Processor principal authorization contract (2026-12-22)

- The processor is an explicitly configured Organization-owned ServicePrincipal. Server configuration uses
  `KUBRON_PHASE6_PROCESSOR_PRINCIPALS=org-id=service-principal-id[,org-id-2=service-principal-id-2]`;
  duplicate Organizations, malformed IDs and missing per-Organization mappings fail closed. There is no
  Source-principal, interactive-user, default-principal or Trigger-payload fallback.
- Processing authority reuses the existing Organization Grant and Team Delegation model. The only new
  authorization tuple is the reserved, internal, non-dispatchable pair
  `phase6.autonomous/receipt.process`. It is not an Action Catalog entry and cannot authorize a Kubernetes
  Action or mutation. Team-owned targets still require an explicit Delegation from that exact Team.
- The production evaluator is composed from PostgreSQL identity, grants, delegations, cluster ownership and
  Critical Audit readers. It has no Kubernetes Action resolver; all other action pairs remain unknown.
- Autonomous Plan provenance schema version 2 records the exact processor identity revision, Grant IDs and
  revisions, and optional Team Delegation ID/revision. PostgreSQL rechecks identity ownership/state, Grant
  and Delegation state/scope/expiry/constraints, exact permission tuple and successful Critical Audit in the
  Plan commit transaction. Autonomous Run creation independently re-evaluates the same permission, binds
  its exact Grant/Delegation revisions into the Run idempotency digest, and PostgreSQL rechecks them while
  holding the Organization fence through Run/Step/Budget commit. No new migration or parallel authorization
  lifecycle is required.
- The processor permission authorizes only receipt processing and Plan/Run handoff. Existing Policy,
  SecurityGate, Target ownership, Kubernetes Authorization API and dispatch checks remain independent and
  mandatory. The production Action allowlist remains empty.
- This does not enable Trigger ingress or the Inbox worker: the full production Autonomous facts resolver and
  ReceiptProcessor composition are still incomplete. Missing composition or authorization evidence remains
  fail-closed.

## PR #413 implementation update — Autonomous facts and Source execution identity (2026-12-23)

The architect approved using the Source ServicePrincipal as the execution identity for the one exact Action in its server-owned mapping. Autonomous provenance is version 3 to bind that Source principal to the exact Plan IdentityBinding. No separate execution-principal field or identity lifecycle is introduced. This is a narrow clarification to ADR-0072; the Processor ServicePrincipal remains distinct and is used only for receipt processing/Plan-Run handoff.

| Area | Updated implementation | Remaining boundary |
|---|---|---|
| Autonomous Plan facts | `plan.AutonomousWebFactsResolver` now resolves the immutable Source mapping, exact TargetSnapshot, active Source ServicePrincipal, its exact active CredentialBinding/credential version, ordinary Action Grant, and Policy/Profile/Binding-derived Autonomous decision and Budget/Time Window provenance. | A missing/ambiguous identity, binding, credential, Grant, ownership fact, or revision fence fails closed. |
| Execution identity | Plan `IdentityBinding` is populated from the Source ServicePrincipal. Autonomous provenance cross-checks its encoded principal and exact principal revision against that binding and requires a distinct Processor principal. | Existing dispatch-time identity, credential, Grant, Kubernetes Authorization API, SecurityGate, typed preflight and provenance checks remain mandatory. |
| Production composition | `app.NewWebAutonomousFactsResolver` composes PostgreSQL identity, credentials, Grants/Delegations, ownership, Critical Audit, TargetSnapshot and autonomy repositories. | It is not yet connected to a production `ReceiptProcessor`; Trigger ingress and Inbox worker remain disabled. |
| Contract tests | Tests cover successful Source-principal identity/Grant/credential resolution, absent/revoked Action Grant, absent/mismatched binding or credential, Organization mismatch, Processor/Source separation, and immutable Plan identity binding. | Full PostgreSQL receipt-to-Plan-to-Run composition and HA race tests remain required before enabling ingestion. |

The resolver does not use the Processor or initiating user as an Action credential fallback. It also does not treat an Action Grant as a substitute for any separate interactive local-permission requirement: such Actions remain denied until the existing authorization model can prove that constraint for a ServicePrincipal. The production Action allowlist remains empty, and no migration was added.

## Audit update — local permissions and revalidation (2026-12-23)

- `CommitAutonomousPlan`, Run creation and the dispatch boundary now deny Autonomous Plans whose Actions require a local permission (ADR-0077, Proposed). Before this, only the facts resolver did.
- Run creation now repeats the execution-time revalidation (identity, Action Grant, credential, policy, target) in its own transaction.
- The facts resolver uses `ValidateCommitAction` and reads Autonomy facts through `store.NewAutonomyService`.
- **No Action can currently pass the resolver:** the only Plan-eligible mutating Action requires `operate`. Its success path is unreachable and therefore not covered end to end.
- Dynamic mapping stays impossible: neither Receipt nor Envelope retains the payload.
- **Not wired into a production processing path:** `AutonomousWebFactsResolver`, `AutonomousTargetResolver`, `PostgresAutonomousProcessingVerifier`, `AutonomousService`, `AutonomousRunService`. There is no production `ReceiptProcessor`; `AutonomousEvidence` is nil; SecurityGate admits no other mutating Action than scale. Trigger ingress and the Inbox worker stay disabled.
- Known gap for the future processor: the preflight verifier does not check the processor identity's Critical Audit outcome itself (the Run creation transaction does).
- The production Action allowlist is empty. No migration was added.


## Re-audit addendum — 2026-12-23 (phase-6-lane-e-security-closure)

The current branch corrects one concrete provenance defect: TriggerProvenance.PayloadDigest continues to carry the accepted payload digest, while ReceiptProvenance.Digest is now populated from the versioned trigger.ReceiptDigest(receipt) canonical digest. A plan provenance test asserts that these two values remain independent. No digest algorithm or version was changed.

The read-only PostgresAutonomousProcessingVerifier preflight now also requires the configured Processor ServicePrincipal's LastAuditEventID to resolve to a successful Critical Audit outcome for the same Organization and exact principal revision. Missing/failed outcomes deny; audit-store errors are unavailable and deny. This remains preliminary evidence only: the existing Run transaction remains the authoritative authorization/fencing gate. This preflight does not establish or replace the processing grant; that is still required by the transaction-bound path.

Lane E remains NOT READY / NOT COMPLETE. There is still no production trigger.ReceiptProcessor, no complete production dependency composition for Target/Facts/Run, and AutonomousEvidence remains nil in NewRunRuntimeComposition. Trigger ingress and Inbox worker therefore remain disabled. No migrations were added or changed; 0032–0037 remain untouched. Production Action allowlist remains empty.


## Local verification update — 2026-12-23

On the local Go 1.27.5 worktree with the supplied `vendor` tree, the following uncached focused suites passed:

- `go test -count=1 ./cmd/kubron-server ./internal/plan ./internal/webphase6 ./internal/trigger ./internal/run`
- `go vet ./internal/plan ./internal/webphase6 ./internal/trigger ./internal/run ./cmd/kubron-server`

Processor preflight tests now also reject a Critical Audit outcome with a mismatched EventID, stale ResourceRevision, or malformed outcome (in addition to missing, failed, and unavailable outcomes). These tests validate only the read-only preflight; they do not prove transaction-bound Plan/Run creation or authorize enabling Trigger ingress.

A full `go test ./...` run did not finish within the available execution window; PostgreSQL 16 integration tests were not run because no compatible local PostgreSQL 16 server is installed. `npm ci --offline` could not complete because `yocto-queue@0.1.0` is absent from the npm cache. No frontend checks are claimed. Lane E and Lane F remain NOT READY / NOT COMPLETE; production Action allowlist remains empty, Trigger ingress and Inbox worker remain disabled, and migrations 0032–0037 remain unchanged.


## Implementation continuation — production composition gate (2026-12-23)

A fresh source-level composition review was performed after the restart-safe desktop mutation journal work.

### Lane E: why a production ReceiptProcessor is still not safe to enable

The existing components are now present individually:

- `app.NewWebAutonomousFactsResolver` composes PostgreSQL-backed Source execution identity, credential, Grant, ownership, policy/profile/binding, Budget and Time Window facts.
- `webphase6.AutonomousTargetResolver` composes the Source-owned immutable TargetSnapshot with a Plan-bound technical identity read and a fresh exact-GVR/name/UID Kubernetes GET.
- `webphase6.PostgresAutonomousProcessingVerifier` performs read-only receipt/Source/processor identity and Critical Audit preflight. The Plan and Run repositories remain the transaction-bound authorities.
- `plan.AutonomousService` and `run.AutonomousRunService` provide the domain Plan and Run creation boundaries.
- The worker and Inbox job preserve receipt lease/fencing and do not dispatch Actions themselves.

However, wiring these constructors together would not produce a valid production path today. `plan.AutonomousWebFactsResolver.ResolveAutonomousPlanFacts` rejects any Action whose catalog facts contain `RequiredLocalPermissions`. The only Plan-eligible mutating built-in Action, `kubernetes.deployment.scale`, requires local `operate`. ADR-0077 is still Proposed and defines user/session-scoped local permissions; it does not define an equivalent authorization proof for a background ServicePrincipal. The same restriction is independently enforced at Plan commit, Run creation and dispatch. An Action Grant or the reserved `phase6.autonomous/receipt.process` permission is not a substitute for local `operate`.

Therefore the successful Plan → Run path is intentionally unreachable with the current built-in mutating Action set. A `ReceiptProcessor` composed now would either be permanently unable to create Plans or would require bypassing an authorization boundary. Neither is acceptable. No processor was added and `cmd/kubron-server/main.go` retains the nil processor, with Trigger ingress and Inbox job disabled.

**Required decision before implementation can proceed:** ADR-0077 (or a successor accepted ADR) must define whether and how a ServicePrincipal may satisfy each `RequiredLocalPermissions` constraint, including tenant scope, revocation, audit provenance, revision binding and transaction-time revalidation. Until that is accepted and implemented at every existing enforcement boundary, keep the Action allowlist empty and deny these Actions.

### Lane F: observation API boundary

The PostgreSQL Run repository already exposes tenant-scoped `GetRun`, `ListRuns`, `GetStep` and `ListSteps` with integrity validation. The current `webphase6.HTTPHandler` exposes Trigger Source/Receipt status and Autonomy controls, but has no Run/Step observation routes or approved public observation DTO contract. Reusing raw domain structs as HTTP responses would risk exposing internal provenance, credential/identity metadata or mutable implementation fields. A safe next slice needs an explicit DTO allowlist, owner-resolution/authorization rules for Organization and Team scopes, bounded pagination/filter semantics, and tests for cross-tenant non-disclosure before routes are added.

### Verification and state

This continuation is a source/contract audit, not a claim that Lane E/F is complete. It adds no migrations and does not change runtime enablement. The previous focused desktopremote/trigger tests remain the only newly executed tests in this work segment; PostgreSQL integration and full frontend checks remain outstanding. Lane E and Lane F remain **NOT READY / NOT COMPLETE**.

## Cross-lane verification update — 2026-12-23

The Lane F read-only server API slice is now present in the current branch: `GET /api/runs`, `GET /api/runs/{runId}`, `GET /api/runs/{runId}/steps`, and `GET /api/autonomy/configuration`. These routes use the authenticated server session/Bearer boundary and Organization-admin authorization; ownership is derived from server configuration, pagination is bounded, and responses are explicit allowlisted DTOs. Team-owned visibility and configuration mutations remain unavailable. This closes the earlier observation-API absence noted above, but does not change the Lane E processing gate or enable Trigger ingress.

Repository verification with Go 1.27.5 and the supplied vendor tree: `go test -mod=vendor ./...` passed and `go vet -mod=vendor ./...` passed. PostgreSQL integration tests requiring a live PostgreSQL 16 instance were skipped because no compatible local server was available. Frontend type-check/build and component tests remain unverified because npm dependencies could not be installed in this environment.

## Security closure follow-up — PR #415 review findings

The production composition gate remains unchanged: `ReceiptProcessor` is nil, so `WithTriggerIngress` and the Inbox worker are not registered. Do not infer completion from the presence of individual constructors. The only Plan-eligible mutating built-in Action currently requires local `operate`, and no accepted authorization contract proves that permission for a background ServicePrincipal. Action Grant and `phase6.autonomous/receipt.process` do not satisfy it. ADR-0077 remains Proposed; `kubernetes.deployment.scale@1` remains outside the production allowlist. No migration or CI workflow changes were made.

The Lane F read routes now have HTTP-level authorization and tenant-scope tests in `internal/webphase6/observation_http_integration_test.go`. The Autonomy configuration response is bounded at the SQL read and serialized HTTP response boundaries; overflow fails the whole request with 503. Lane E and Lane F remain **NOT READY / NOT COMPLETE** until the accepted ServicePrincipal local-permission contract and platform-specific OS-vault evidence are available.

## Актуальный повторный аудит по refactor после PR #437 — 2026-12-26

Этот addendum supersedes все более ранние status snapshots в этом историческом readiness-документе, которые утверждают, что production resolver/processor/evidence отсутствуют или что LocalPermissionGrant не существует.

### Что уже реализовано

- `app.NewWebAutonomousFactsResolver` — production composition facts resolver; LocalPermissionGrant включён в facts/revision vector и проверяется на resolve/Plan commit/Run creation/dispatch.
- `webphase6.AutonomousTargetResolver` — exact TargetSnapshot ownership, Plan-bound principal и fresh exact-GVR/name/UID read.
- `webphase6.PostgresAutonomousProcessingVerifier` и `phase6handoff.Processor` — processing preflight и Receipt → Plan → Run handoff.
- `webphase6.NewAutonomousReceiptProcessor` — production wrapper над handoff processor.
- `webphase6.NewRunRuntimeComposition` — PostgreSQL boundary, Lane B Budget lifecycle и условная AutonomousEvidence composition.
- `cmd/kubron-server/main.go` — создаёт ReceiptProcessor и регистрирует Trigger ingress + Inbox worker, когда заданы `Phase6ProcessorPrincipals` и evidence composition успешно собрана. Иначе оставляет их отключёнными fail-closed.
- `RunRepository.CreateRun` — Run-level Budget reservation в одной транзакции с Run/Steps.
- Migration chain включает 0035 Trigger ingress, 0036 Budget ledger, 0037 Autonomy controls и 0042 LocalPermissionGrant.
- Lane F read-only Run/Step APIs и explicit DTOs уже присутствуют; старое утверждение об отсутствии этих маршрутов устарело.

### Что доказывает PR #437 — и чего не доказывает

`TestPostgresAutonomousLocalPermissionDispatchEndToEnd` доказывает положительный PostgreSQL путь: accepted receipt → Plan facts → LocalPermissionGrant revision → Plan commit/approval → Run creation → durable Attempt/Budget reservation → fresh `CommitDispatchBoundary` → `AuthorizesRunner`. Отдельный expiry-race test доказывает отказ при истечении LocalPermissionGrant во время ожидания Run row lock.

Но тест самостоятельно подготавливает Step/Attempt/Budget reservation и вызывает repository boundary. Он не запускает полноценный production Engine с production Action adapter и не выполняет Kubernetes mutation.

### Текущий статус

Lane E больше нельзя считать заблокированной отсутствием production ReceiptProcessor или LocalPermissionGrant: эти утверждения опровергнуты текущим кодом и PR #437. Runtime включение Trigger ingress остаётся конфигурационно условным и fail-closed.

Phase 6 overall acceptance всё ещё не закрыта для live Autonomous Kubernetes execution: `production.Production()` возвращает пустой allowlist, поэтому production Runner не имеет разрешённого Action adapter. Это осознанный activation gate; не следует обходить его через `ScaleRegistry` или расширять allowlist в рамках документационного исправления.

Полный CI для PR #437 (head `fb755d55de34281508b315149066132d8d7cb999`) завершился успешно: Go build/vet/test, Windows Go, PostgreSQL 16 migrations, Go race, frontend test/type-check/build, lint, HA two-replica E2E, web/PostgreSQL Teams E2E, Playwright/kind и Argo CD/Flux E2E. Отдельные CodeQL и Firefox CSP workflows также завершились успешно. DCO job был skipped; DCO policy не менялась.

**Вывод:** исторические блокеры production composition, Run-level Budget, migrations, LocalPermissionGrant и Run/Step observation API закрыты. Оставшаяся граница — не готовность Lane E, а отсутствие отдельного разрешённого production Action adapter и live Runner/Kubernetes mutation acceptance.
