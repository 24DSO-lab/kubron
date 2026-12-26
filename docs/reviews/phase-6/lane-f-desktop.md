# Phase 6 — Lane F Desktop implementation status

- Current audited base: `refactor` HEAD `0ff2e755c620a2f88cda5a7c2c43f499cb83054a` (2026-12-22).
- Transport contract: ADR-0075 (Accepted, Option A).
- This document describes the actual current implementation and the integration gaps; it does not mark Lane F complete.

## Protected server APIs currently consumed

All routes below are implemented by `internal/webphase6.HTTPHandler`. Web browser requests use the server session/CSRF boundary; native Desktop requests use Bearer access tokens and server-side authorization.

| Route | Methods | Desktop use | Current status |
|---|---|---|---|
| `/api/triggers/sources` | GET, POST | List sources; enable/disable/revoke | Implemented |
| `/api/triggers/sources/{keyID}` | GET | Ordinary read or same-command idempotency readback | Implemented |
| `/api/autonomy/kill-switches` | GET, POST | Read and set deny-only switch | Implemented |
| `/api/autonomy/rollouts` | GET, POST | Read and return to observe-only | Implemented |
| `/api/triggers/receipts/{receiptID}` | GET | Minimal receipt status | Server route exists; no complete Desktop receipt/Run observation view |
| `/api/runs`, `/api/runs/{runID}` | — | Run/Step observation | Not implemented |
| Policy/Profile/Binding/Budget/Time Window routes | — | Configuration views | Not implemented |

No fictitious endpoints are used. Policy/Profile/Binding/Budget/Time Window remain unavailable to Desktop until safe real server routes and DTOs are implemented.

## Mutation idempotency lifecycle

Each logical mutation command is scoped to the current in-memory Desktop session (local user + server connection) and resource scope. The command creates one cryptographically random `Idempotency-Key` and binds it to a SHA-256 fingerprint of the logical command.

- The key is created by the resource command lifecycle, not hidden inside the HTTP transport helper.
- POST carries the exact pending key. The transport never creates a replacement key and never automatically retries a mutation.
- Network failure, timeout, redirect, malformed/ambiguous response, or 5xx after a possible send is `Unknown`.
- Readback uses the same GET resource/scope and sends the original `Idempotency-Key` header. The server routes use that key to derive the durable command identity and verify the Critical Audit outcome plus the exact resource event/revision.
- Dedicated readback-only Bridge methods (`ResolveTriggerSourceState`, `ResolveKillSwitch`, `ResolveRolloutObserveOnly`) check that the matching pending command still exists; if it does not, they return `Unknown` without creating a key or sending a mutation.
- The UI exposes an explicit “Resolve pending command” action. An ordinary GET/refocus may refresh the displayed resource, but it does not clear the Unknown state or re-enable mutations. Only a successful same-key readback or a definitive failure clears pending state. If readback cannot prove the result, the command remains `Unknown` and blocks a different mutation in the same scope.
- The key is memory-only. It is not written to logs or plaintext settings. Pending commands do not survive Desktop process restart; restart-safe recovery requires an ADR-compatible encrypted OS-vault design and is not claimed here.
- Switching local user, server origin, issuer/client binding, signing out, or shutting down drops the session and its pending state. A later startup never replays an unknown mutation.

## Authentication and native transport (ADR-0075)

- OIDC Authorization Code + PKCE S256 through the system browser and loopback callback; Desktop is a public client and contains no client secret.
- Discovery must explicitly advertise `S256`; missing/empty method lists and `plain`-only providers are rejected. There is no `plain` fallback.
- The access token is distinct from the ID token and must be a Bearer token for the configured API audience. JWT issuer/audience checks are defense in depth; the Server remains the authority for token validation and principal mapping.
- HTTPS, system trust roots and hostname verification are required. HTTP downgrade is rejected, proxy environment settings are not used, and redirects are disabled.
- Access token is memory-only. Refresh credential uses the OS credential vault; unavailable vault means memory-only login and re-authentication after restart.
- Credentials and remote cached state are scoped to the local user and connection binding. Session replacement clears old credentials/pending commands; shutdown cancels requests and clears the in-memory session.
- Desktop local identity, kubeconfig and local Kubernetes credentials are not server authorization evidence.

## Server authorization and visibility

The server derives principal, Organization, Team and permissions from the validated Bearer token and its existing identity/authorization model. Desktop-supplied Organization/Cluster values are selectors only. `DeploymentID` is server-owned and is not sent by Desktop. Global/server Action Kill Switch operations require deployment-operator authority; Organization Trigger Source operations require `users.manage`; Cluster/Rollout operations require server-side cluster authorization and ownership checks.

## Current gaps (not accepted as complete)

1. Run/Step observation DTOs and protected API routes are missing. PostgreSQL Run/Step read repositories exist but are not exposed through `webphase6.HTTPHandler`.
2. Desktop Run/Step observation UI, including provenance, verification, Budget status, reconciliation state, timestamps and correlation references, is missing.
3. Policy/Profile/Binding/Budget/Time Window views are missing because safe corresponding server API routes are not present. Desktop must remain read-only rather than synthesize endpoints or update local state.
4. Pending mutation keys do not survive application restart. The safe v1 behavior is to retain Unknown during the process lifetime, not retry after restart. A future restart-safe mechanism must store encrypted command identity/key material in an OS vault and be explicitly designed without plaintext persistence.
5. Production Trigger → Autonomous Plan → Run processing is not composed on the server. Trigger ingress remains disabled and Autonomous dispatch remains fail-closed while Lane E dependencies are incomplete.
6. Real OS vault, IdP, TLS certificate/hostname, refresh rotation/reuse, account switch, and Wails lifecycle need platform integration tests.

## Tests added/updated in current implementation work

- PKCE discovery: empty method list, absent list, `plain` only, explicit `S256`, malformed discovery.
- Mutation lifecycle: same-key readback, pending Unknown retention, blocking a different command, readback-only resolver with no pending command, and no blind mutation retry.
- UI resource state: ordinary GET does not resolve Unknown; explicit readback-only callback does.
- Stable `autonomy_unknown_outcome` API code is registered in Go and frontend error-code mirrors.

Validation performed on the implementation worktree:

- `gofmt -l` for changed Go files: clean.
- `go test -count=1 ./internal/desktopremote ./internal/apierr ./internal/run ./internal/server`: passed.
- `go test -race -count=1 ./internal/desktopremote ./internal/apierr ./internal/run`: passed.
- `go vet ./internal/...`: passed.
- `go test ./internal/...`: passed.
- `npm run i18n:check`: passed (21 existing literal/unused-key warnings; no new `resolveUnknown` key warning).

Not run / blocked: frontend Vitest and production build because `npm ci --offline` cannot retrieve uncached `yocto-queue` and the available Node `v22.16.0` is below the lockfile toolchain requirement; Wails build is blocked by the missing `frontend/dist`. PostgreSQL integration and HA tests were not run because `KUBRON_TEST_DATABASE_URL` is unset and no runnable PostgreSQL server is available. The uploaded Ubuntu PostgreSQL package also has an unresolved `libicu74` dependency in this container.

## Current implementation re-audit — 2026-12-26

The implementation-status statements above are historical snapshots and are superseded by this addendum.

**Lane F Desktop result: Implemented for the accepted server-owned scope.**

- Native Desktop transport uses the protected authenticated server API and the server's owner/authorization decisions.
- Run and Step list/detail observation is implemented with bounded DTOs, server-side owner scoping, pagination and authorization rechecks.
- Parent/child observation is implemented. A child Run is authorized by its own persisted owner, not by the Parent owner; inaccessible child scopes do not contribute IDs, cluster metadata, aggregate states or evidence.
- Team-owned Run visibility is available only to current Team members. Organization Admin does not automatically inherit Team-owned data. Team membership/role revocation is checked live.
- Autonomy configuration reads are owner-scoped. Existing Organization-owned writes remain supported under ADR-0079; Team-owned writes are intentionally not introduced by ADR-0080.
- Cluster Kill Switch and Rollout controls use the persisted Cluster owner and Team role contract. No Desktop-local control authority is introduced.
- Desktop displays owner metadata returned by the server; UI filtering is not a security boundary.
- No Desktop daemon, local Autonomous trigger worker or Desktop-local server-owned Run execution is introduced.

Evidence: PR #422 full CI run [51639211672](https://github.com/24DSO-lab/kubron/actions/runs/51639211672); PostgreSQL Team visibility test `TestPostgresTeamRunVisibilityReadsMembershipLiveAndKeepsOrganizationAdminScoped`; live Run creation authorization test `TestWebRunAuthorizerRechecksLiveTeamMembershipAndRole`; Team control tests in `TestControlsAccessRequiresTenantAdminAndAuthoritativeClusterOwner`; Team visibility review recorded in ADR-0080.

**Remaining product boundary:** no production Autonomous mutating Action is enabled. This is not a Desktop parity defect. The production Action allowlist and action-specific activation remain separately gated by ADR-0052.