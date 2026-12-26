# ADR-0080: Team Resource Ownership and Visibility

- Status: Implemented (2026-12-26)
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
10. Autonomy policy/profile/binding reads use the same owner-resolution and membership contract. Team-owned configuration is read-only in this ADR: no Team-owned mutation API is added. Existing Organization-owned policy/profile/binding mutations remain Organization Admin-only, Critical-Audit-backed and governed by ADR-0079. Existing cluster-scoped KillSwitch and Rollout endpoints are also owner-aware: GET on a Team-owned Cluster requires Team `read`, POST requires Team `cluster.manage`; Organization-owned Cluster behavior remains Organization-admin-only. Organization-owned Trigger Sources remain Organization-admin-managed.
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

The initial Web observation and Desktop owner-display implementation is complete. The acceptance evidence and security review below supersede this historical planning note.


## Implementation status — 2026-12-26

**Status: Implemented.** The current `refactor` implementation and its tests satisfy this ADR. The previous status note incorrectly treated the skipped merge-commit jobs as missing CI evidence; the PR head itself completed the full required CI suite successfully before merge.

### Implementation and security review

An independent architecture/security review of the integrated code was completed against `refactor` at `b3b35565e2af7dcae722ec9a81a4cf0736018e02`. No blocking authorization or cross-tenant disclosure issue was found in the reviewed scope.

- Authenticated actor identity comes from the verified Web session/bearer path. `activeUser` re-reads the current user record and rejects disabled, password-change-required, missing or invalid users. ServicePrincipal actors are denied by interactive observation authorization.
- Organization-owned resources require active Organization administration. Team-owned resources require live membership and the exact Team role. Organization Admin does not inherit Team visibility or Team control permissions.
- PostgreSQL `MembershipsForUser` joins membership to a Team in the current Organization. Per-resource authorization rechecks `Members(teamID)`; directory failures return unavailable rather than broadening access.
- Run list/detail/Steps are queried by persisted owner scope. The PostgreSQL repository uses owner-scoped keys and validates Run/Step snapshots in a repeatable-read transaction. The HTTP layer rechecks authorization after reads and returns the same not-found result for unknown and inaccessible Run IDs.
- Global pagination recomputes owner scopes on every request and binds the cursor to their digest. Unauthorized scopes do not contribute rows or cursors. Parent/child observation independently checks every child owner and suppresses hidden child IDs, cluster IDs, states, aggregate outcomes and evidence.
- Autonomy configuration reads use the same owner contract. Team-owned writes are not introduced. Existing Organization-owned writes remain Organization Admin-only and Critical-Audit-backed under ADR-0079.
- Kill Switch and Rollout operations resolve the persisted Cluster owner; Team reads require `read`, mutations require `cluster.manage`, and Organization-owned behavior remains Organization-admin-only. Trigger Source management remains Organization-admin-only.
- Run creation has a second live authorization boundary in `webRunAuthorizer`; it checks the active user and current Team membership/`operate` role instead of relying solely on the cached application permission snapshot.
- Desktop consumes the server-returned persisted owner metadata; UI filtering is not used as an authorization boundary.

Targeted regression coverage includes `TestTeamRunOwnerResolutionUsesCurrentMembershipAndDoesNotInheritOrgAdmin`, `TestTeamRunOwnerResolutionFailsClosedOnDirectoryOutage`, `TestRunListMergesOnlyCurrentTeamScopesAndUsesIsolatedGlobalCursor`, `TestRunDetailAndStepsDoNotInheritParentOrOrganizationAdminOwnership`, `TestTeamAutonomyConfigurationReadUsesOnlyAuthorizedOwner`, `TestPostgresTeamRunVisibilityReadsMembershipLiveAndKeepsOrganizationAdminScoped`, `TestWebRunAuthorizerRechecksLiveTeamMembershipAndRole`, and `TestControlsAccessRequiresTenantAdminAndAuthoritativeClusterOwner`. Parent observation tests cover hidden child scopes and hidden dependency outcomes.

The review was a source-and-test security review, not an external penetration test. No code change or permission expansion was required by this review.

### CI evidence

- PR #422 head `97d3c8071c81d1cabed28e946b2ef084f72b67f7`: full CI run [51639211672](https://github.com/24DSO-lab/kubron/actions/runs/51639211672) completed successfully, including Go build/vet/test, Windows Go, PostgreSQL 16 migrations, Go race, frontend test/type-check/build, lint, dependency/security scans, restore check, PostgreSQL Teams E2E, HA E2E, Playwright/kind, Argo CD/Flux and verified-tree recording.
- Separate PR-head workflows: CodeQL [51639211649](https://github.com/24DSO-lab/kubron/actions/runs/51639211649), Firefox CSP E2E [51639211615](https://github.com/24DSO-lab/kubron/actions/runs/51639211615), and Keycloak integration [51639211663](https://github.com/24DSO-lab/kubron/actions/runs/51639211663) all succeeded.
- Merge-commit CI [51640301507](https://github.com/24DSO-lab/kubron/actions/runs/51640301507) skipped code/test jobs because the merge commit contained no source changes and the workflow path filters applied. This does not replace or negate the successful full PR-head CI run for the exact merged tree.
- DCO was skipped; DCO policy and signatures were not changed.

**Conclusion:** ADR-0080 is Implemented. The remaining-work prompt is complete and can be removed. No migration, new authorization subsystem, cross-Team delegation, or new Team-owned configuration write API was introduced.
