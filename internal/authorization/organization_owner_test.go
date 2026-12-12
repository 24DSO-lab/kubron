// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package authorization_test

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestEvaluator_ServicePrincipalOrganizationGrantIsExplicitAndClusterBound(t *testing.T) {
	w := newWorld(t)

	// Membership/ownership alone is not authority.
	w.wantDenied(svc1, restart, "c-org", authorization.ReasonGrantRequired)

	grant := w.grant(svc1, []authorization.OperationAction{restart},
		authorization.TargetScope{OrgID: "org-a", ClusterIDs: []string{"c-org"}},
		authorization.ConstraintSet{})

	decision := w.wantGranted(svc1, restart, "c-org")
	if len(decision.GrantIDs) != 1 || decision.GrantIDs[0] != grant.ID ||
		len(decision.GrantRevisions) != 1 || decision.GrantRevisions[0] != grant.Revision ||
		decision.DelegationID != "" || decision.DelegationRevision != 0 {
		t.Fatalf("Organization-owned Cluster must use only the exact Organization Grant: %+v", decision)
	}

	// Grant is not Organization-wide: another cluster is outside its explicit scope.
	w.wantDenied(svc1, restart, "c-org2", authorization.ReasonGrantRequired)

	// An Organization Grant cannot replace the Team owner's delegation.
	w.grant(svc1, []authorization.OperationAction{restart},
		authorization.TargetScope{OrgID: "org-a", ClusterIDs: []string{"c-a1"}},
		authorization.ConstraintSet{})
	w.wantDenied(svc1, restart, "c-a1", authorization.ReasonDelegationRequired)

	// TeamPrincipal cannot use an Organization-owned cluster.
	w.wantDenied(tpA, restart, "c-org", authorization.ReasonTargetNotAccessible)

	// Principal from another Organization cannot use this Organization-owned cluster.
	foreign := svc2
	foreign.OrgID = "org-b"
	w.ids.set(foreign, identity.IdentityActive)
	w.wantDenied(foreign, restart, "c-org", authorization.ReasonTargetNotAccessible)

	// A forged PrincipalRef owner must not override the owner stored in the trusted identity catalog.
	spoof := svc1
	spoof.OrgID = "org-b"
	w.ids.set(spoof, identity.IdentityActive)
	w.ids.setOwner(spoof, identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: "org-a"})
	w.wantDenied(spoof, restart, "c-org", authorization.ReasonPrincipalUnknown)
}
\nfunc TestEvaluator_UnknownTargetOwnerKindFailsClosed(t *testing.T) {
	w := newWorld(t)
	w.cat.clusters["c-org"] = authorization.TargetFacts{OrgID: "org-a", Environment: "prod"}
	w.wantDenied(svc1, restart, "c-org", authorization.ReasonTargetNotAccessible)
}
