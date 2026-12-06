// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/target"
)

func webFactsTestProvenance() autonomy.Provenance {
	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	return autonomy.Provenance{
		CreatedByKind: "user", CreatedByID: "user-1",
		UpdatedByKind: "user", UpdatedByID: "user-1",
		CreatedAt: at, UpdatedAt: at,
	}
}

func webFactsTestScope(clusterID, objectUID, teamID string) autonomy.ScopeRef {
	return autonomy.ScopeRef{
		Kind: autonomy.ScopeAction, OrganizationID: "org-1", TeamID: teamID,
		ClusterID: clusterID, Namespace: "default", ObjectUID: objectUID,
		ActionID: "incident.open", ActionVersion: 1, TargetGroupID: "group-1",
	}
}

func webFactsTestPolicy(id string, owner autonomy.OwnerScope, scope autonomy.ScopeRef) autonomy.Policy {
	return autonomy.Policy{
		ID: id, Owner: owner, Scope: scope, Revision: 1, Lifecycle: autonomy.Active,
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe, MaxRisk: 0},
		Provenance:  webFactsTestProvenance(),
	}
}

func TestWebApplicableAutonomyIncludesOnlyPoliciesMatchingExactScope(t *testing.T) {
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	scope := webFactsTestScope("cluster-1", "uid-1", "team-1")
	resolved := target.ResolvedTarget{Identity: target.TargetIdentity{
		ClusterID: "cluster-1", Version: "v1", Resource: "pods", Kind: "Pod",
		Namespace: "default", Name: "api", UID: "uid-1",
	}}
	matching := webFactsTestPolicy("matching-policy", owner, scope)
	otherCluster := webFactsTestPolicy("other-cluster-policy", owner, webFactsTestScope("cluster-2", "uid-1", "team-1"))
	otherObject := webFactsTestPolicy("other-object-policy", owner, webFactsTestScope("cluster-1", "uid-2", "team-1"))

	policies, bindings, profiles, err := webApplicableAutonomy(
		[]autonomy.Policy{otherObject, matching, otherCluster}, nil, nil, owner, scope, "group-1", resolved,
	)
	if err != nil {
		t.Fatalf("resolve exact-scope autonomy: %v", err)
	}
	if len(policies) != 1 || policies[0].ID != matching.ID {
		t.Fatalf("only exact object/action policy should apply, got %+v", policies)
	}
	if len(bindings) != 0 || len(profiles) != 0 {
		t.Fatalf("unreferenced profiles/bindings must not be emitted, got bindings=%+v profiles=%+v", bindings, profiles)
	}
}

func TestWebApplicableAutonomyFailsClosedForApplicableBindingWithoutProfile(t *testing.T) {
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	scope := webFactsTestScope("cluster-1", "uid-1", "team-1")
	resolved := target.ResolvedTarget{Identity: target.TargetIdentity{
		ClusterID: "cluster-1", Version: "v1", Resource: "pods", Kind: "Pod",
		Namespace: "default", Name: "api", UID: "uid-1",
	}}
	binding := autonomy.Binding{
		ID: "binding-1", ProfileID: "missing-profile", Owner: owner, Scope: scope,
		Revision: 1, Lifecycle: autonomy.Active, Provenance: webFactsTestProvenance(),
	}
	_, _, _, err := webApplicableAutonomy(nil, nil, []autonomy.Binding{binding}, owner, scope, "group-1", resolved)
	if err != ErrUnavailable {
		t.Fatalf("applicable binding with missing Profile must fail closed, got %v", err)
	}
}

func TestWebAutonomyOwnersCompatibleRejectsCrossTeamProfileBinding(t *testing.T) {
	targetOwner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	profileOwner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-2"}
	bindingOwner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-2"}
	if webAutonomyOwnersCompatible(profileOwner, bindingOwner, targetOwner) {
		t.Fatal("a Profile/Binding owned by another Team must not be applicable")
	}
}

func TestWebApplicableAutonomyComposesOrganizationAndTeamPolicies(t *testing.T) {
	targetOwner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	scope := webFactsTestScope("cluster-1", "uid-1", "team-1")
	resolved := target.ResolvedTarget{Identity: target.TargetIdentity{
		ClusterID: "cluster-1", Version: "v1", Resource: "pods", Kind: "Pod",
		Namespace: "default", Name: "api", UID: "uid-1",
	}}
	organizationOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	organizationScope := scope
	organizationScope.TeamID = ""
	organizationPolicy := webFactsTestPolicy("organization-policy", organizationOwner, organizationScope)
	teamPolicy := webFactsTestPolicy("team-policy", targetOwner, scope)

	policies, bindings, profiles, err := webApplicableAutonomy(
		[]autonomy.Policy{teamPolicy, organizationPolicy}, nil, nil, targetOwner, scope, "group-1", resolved,
	)
	if err != nil {
		t.Fatalf("resolve composed Organization and Team policies: %v", err)
	}
	if len(policies) != 2 || policies[0].ID != "organization-policy" || policies[1].ID != "team-policy" {
		t.Fatalf("Organization and Team policies were not both composed in canonical order: %+v", policies)
	}
	if len(bindings) != 0 || len(profiles) != 0 {
		t.Fatalf("unexpected unreferenced bindings/profiles: bindings=%+v profiles=%+v", bindings, profiles)
	}
}

func TestWebNoApplicablePolicyRemainsObserveAndDeny(t *testing.T) {
	targetOwner := autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	scope := webFactsTestScope("cluster-1", "uid-1", "team-1")
	resolved := target.ResolvedTarget{Identity: target.TargetIdentity{
		ClusterID: "cluster-1", Version: "v1", Resource: "pods", Kind: "Pod",
		Namespace: "default", Name: "api", UID: "uid-1",
	}}
	policies, bindings, profiles, err := webApplicableAutonomy(nil, nil, nil, targetOwner, scope, "group-1", resolved)
	if err != nil || len(policies) != 0 || len(bindings) != 0 || len(profiles) != 0 {
		t.Fatalf("empty Web policy set resolved unexpectedly: policies=%+v bindings=%+v profiles=%+v err=%v",
			policies, bindings, profiles, err)
	}
	decision, _, _, _, err := desktopEvaluateAutonomy(
		time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC), targetOwner, scope,
		target.TargetSnapshot{GroupID: "group-1"}, ActionRef{ID: "incident.open", Version: 1},
		actioncatalog.ActionFacts{}, policies, profiles, bindings,
	)
	if err != nil {
		t.Fatalf("evaluate Web no-policy action: %v", err)
	}
	if !decision.NoApplicablePolicy || decision.Decision != string(autonomy.Observe) ||
		decision.Allowed || decision.MutatingAllowed || len(decision.ActionDecisions) != 1 ||
		decision.ActionDecisions[0].Allowed || decision.ActionDecisions[0].MutatingAllowed {
		t.Fatalf("NoApplicablePolicy must remain Observe/deny for Web Plan: %+v", decision)
	}
}
