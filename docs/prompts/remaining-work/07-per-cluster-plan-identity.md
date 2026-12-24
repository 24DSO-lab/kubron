# 07 — Per-Cluster Child Plan and Execution Identity

Build each child Run as an independently authorized, single-cluster execution.

1. Each child Run targets exactly one cluster.
2. Resolve Target, ownership, grants, delegation, credentials, policy and authorization independently for each child.
3. Assign Execution Identity explicitly to that child; never inherit Parent or sibling identity.
4. Bind CredentialBinding into that child's immutable Plan and Approval.
5. Changes to identity, credentials, delegation, Target Snapshot or policy do not mutate a committed Plan.
6. Cross-Team targets require explicit valid delegation for the exact ServicePrincipal and scope.
7. Parent ownership never substitutes for child Team ownership.
8. Reject multi-cluster target sets in a child Plan.
9. Validate cluster uniqueness and exact target identity server-side.
10. Preserve canonical Plan digest, revision vector and all existing security gates.

Test distinct identities across clusters, attempted identity inheritance, forged ClusterID, changed credentials, revoked delegation, different Team owners, stale target/policy and multi-cluster child rejection.

Deliver per-cluster Plan/Identity pipeline and isolation tests.
