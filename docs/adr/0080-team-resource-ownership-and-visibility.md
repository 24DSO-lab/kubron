# ADR-0080: Team Resource Ownership and Visibility

- Status: In Progress
- Date: 2026-12-24
- Related: ADR-0012, ADR-0037, ADR-0040, ADR-0046, ADR-0049, ADR-0053, ADR-0071

## Context

Durable Runs and Autonomy configuration already carry an explicit Organization or Team owner. The Web observation API, however, treated every Run as Organization-owned and required Organization administration. That made Team-owned data invisible to its members while also making it unsafe to add Team visibility by trusting request-supplied owner identifiers.

## Decision

1. Resource ownership is the persisted `OwnerScope` of the resource, not a query parameter, header, initiator, parent Run, Plan owner inferred by the client, or execution identity.
2. The server resolves the authenticated human actor from the verified session/bearer identity and verifies that the user is active before resolving owner scopes.
3. An Organization-owned Run or Autonomy configuration resource is visible only to an active Organization administrator in the exact configured Organization.
4. A Team-owned Run, Step, or Autonomy configuration resource is visible only to an active user with current membership in that exact Team and a role containing `read`. Team Admin is not a wildcard; it is still scoped to that Team.
5. Organization administration does not imply membership in, or visibility into, any Team. A user who belongs to multiple Teams receives the union of those exact Team scopes. No other Team is included.
6. ServicePrincipal and other non-interactive actors are denied by these user-facing observation endpoints. Technical grants and Cross-Team Delegation remain execution authorization mechanisms under ADR-0037/0071; they do not become interactive user-read grants.
7. A Run is resolved independently within each owner scope the actor is currently authorized to access. A child Run is authorized by its own persisted owner, never by its parent Run's owner. Steps are read only after resolving and rechecking the exact owner of their Run.
8. The list API resolves authorized owner scopes on every request, reads each scope using the existing tenant-scoped Run repository, and merges results by the repository's canonical `(created_at DESC, run_id DESC)` ordering. The opaque page cursor contains only the global ordering position; every page recomputes membership and scopes. Hidden scopes do not contribute rows, counts, or cursors.
9. Detail lookup failures for unknown and inaccessible Runs use the same not-found response. Invalid owner evidence, membership lookup failures, or repository failures never broaden access; operational lookup failures return unavailable where doing so does not reveal resource existence.
10. Autonomy policy/profile/binding reads use the same owner-resolution and membership contract. The current Web/Desktop policy/profile/binding API is read-only; no unsupported write API is invented. Existing cluster-scoped KillSwitch and Rollout endpoints are also owner-aware: GET on a Team-owned Cluster requires Team `read`, POST requires Team `cluster.manage`; Organization-owned Cluster behavior remains Organization-admin-only. Organization-owned Trigger Sources remain Organization-admin-managed.
11. Grants and Cross-Team Delegation are independently enforced by the existing technical-principal authorization evaluator and Plan/Run execution SecurityGate for each target/action. They are not interactive user-read permissions and do not replace Team membership/role checks. ServicePrincipal cannot use these user-facing observation endpoints; a ServicePrincipal accessing a Team-owned execution target still requires its exact Grant and current owner-Team delegation. Revoked delegation continues to deny execution on the next SecurityGate evaluation.
12. Run creation independently rechecks the authenticated active user and live Team membership/role at the RunAuthorizer boundary; it does not rely solely on the app's cached Team permission snapshot. The immutable committed Plan and execution SecurityGate remain responsible for grants/delegation and other per-action execution checks.
13. No new ownership catalog, authorization ledger, delegation type, or database migration is introduced. The implementation uses the existing PostgreSQL Team Directory, active-user source, durable Run repository, Autonomy Service, Cluster Owner resolver, authorization evaluator, and execution SecurityGate.

## Consequences

- Web Run list/detail/Steps and Autonomy configuration reads are scoped to current membership on every request.
- Desktop receives and displays the actual owner scope returned by the server; client-side filtering is presentation only.
- Membership revocation affects subsequent requests without relying on the general-purpose cached cluster access snapshot.
- Organization-owned resource behavior remains Organization Admin-only.
- No interactive human cross-Team delegation is introduced. Until such a separately specified model exists, membership in the destination Team is required. Existing Cross-Team Delegation remains mandatory for ServicePrincipal execution on another Team's targets.
- The contract requires security tests for two Teams in one Organization, Team Admin, Organization Admin, ordinary users, ServicePrincipal, revoked membership/delegation, spoofed owner identifiers, guessed Run IDs, parent/child isolation, and merged pagination. Existing delegation-revocation coverage includes `TestPostgresPlanExecutionRejectsRevokedTeamDelegation` and the Phase 5/F1 execution matrix.

## Implementation status

The initial Web observation and Desktop owner-display implementation is in progress. The status must not move to Implemented until full CI, PostgreSQL-backed membership/revocation coverage, and independent security review are complete.


## Implementation status — 2026-12-26

The implementation was merged in PR #422, including live Team-membership resolution, owner-scoped Run/Step and Autonomy reads, Team-scoped Cluster controls, owner display in Desktop, and PostgreSQL membership-revocation coverage. However, the check runs on the merge commit skipped the Go build/test, PostgreSQL migration, PostgreSQL Teams E2E, Go race, and frontend test/type-check/build jobs; only selected static-analysis and browser E2E jobs completed successfully. No independent security review is recorded. Keep In Progress until those required checks run successfully and the security review is recorded. The test `TestPostgresTeamRunVisibilityReadsMembershipLiveAndKeepsOrganizationAdminScoped` exists but its PostgreSQL CI job was skipped on that merge commit.
