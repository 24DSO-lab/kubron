# 03 — Team Ownership, Authorization and Visibility

Implement Team-scoped visibility and management for Runs, Steps and supported Autonomy configuration.

1. Audit relevant ownership/delegation ADRs and existing Run/config APIs.
2. Define one server-side owner-resolution contract for Organization- and Team-owned resources.
3. Never trust OrganizationID/TeamID supplied by client query/header as proof of access.
4. Enforce Team membership, role, grants and delegation independently for every resource and operation.
5. Organization Admin receives only explicitly defined Organization-level rights; do not infer cross-Team access.
6. Parent Run ownership must not grant access to another Team's child Runs.
7. Cross-Team access requires the existing explicit delegation model.
8. Prevent existence leaks through errors, counts, pagination cursors, metadata or distinguishable response behavior.
9. Cover list, detail, Steps, pagination, filtering, configuration read/write and related endpoints.
10. Preserve Organization-owned behavior and compatibility.
11. Desktop must render real owner scopes; client-side filtering is not an authorization boundary.

Tests must cover two Teams in one Organization, Team Admin, Organization Admin, ordinary user, ServicePrincipal, revoked membership/delegation, forged IDs, guessed Run IDs and pagination isolation.

Deliver owner-resolution/authorization contract, APIs, Desktop UI and security tests.
