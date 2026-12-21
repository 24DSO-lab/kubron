// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
)

func TestValidWebGrantDecisionRequiresExactPrincipalAndGrantRevisions(t *testing.T) {
	valid := authorization.GrantDecision{
		Granted: true, PrincipalRevision: 7,
		GrantIDs: []string{"grant-a", "grant-b"}, GrantRevisions: []uint64{2, 4},
		DelegationID: "delegation-a", DelegationRevision: 3,
	}
	if !validWebGrantDecision(valid, 7) {
		t.Fatal("valid exact grant decision rejected")
	}
	cases := map[string]func(*authorization.GrantDecision){
		"principal revision mismatch": func(d *authorization.GrantDecision) { d.PrincipalRevision = 8 },
		"missing grant":               func(d *authorization.GrantDecision) { d.GrantIDs = nil; d.GrantRevisions = nil },
		"missing grant revision":      func(d *authorization.GrantDecision) { d.GrantRevisions = []uint64{2} },
		"zero grant revision":         func(d *authorization.GrantDecision) { d.GrantRevisions[0] = 0 },
		"duplicate grant":             func(d *authorization.GrantDecision) { d.GrantIDs[1] = d.GrantIDs[0] },
		"delegation without revision": func(d *authorization.GrantDecision) { d.DelegationRevision = 0 },
		"revision without delegation": func(d *authorization.GrantDecision) { d.DelegationID = ""; d.DelegationRevision = 3 },
		"not granted":                 func(d *authorization.GrantDecision) { d.Granted = false },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			got := valid
			got.GrantIDs = append([]string(nil), valid.GrantIDs...)
			got.GrantRevisions = append([]uint64(nil), valid.GrantRevisions...)
			mutate(&got)
			if validWebGrantDecision(got, 7) {
				t.Fatalf("invalid decision accepted: %+v", got)
			}
		})
	}
}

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

type webFactsAuditStub struct{}

func (webFactsAuditStub) AppendIntent(context.Context, audit.CriticalIntent) error   { return nil }
func (webFactsAuditStub) AppendOutcome(context.Context, audit.CriticalOutcome) error { return nil }
func (webFactsAuditStub) GetOutcome(_ context.Context, _ string, eventID string) (audit.CriticalOutcome, error) {
	return audit.CriticalOutcome{EventID: eventID, Result: audit.CriticalSucceeded}, nil
}
func (webFactsAuditStub) ListPending(context.Context, string, int) ([]audit.CriticalIntent, error) {
	return nil, nil
}

type webFactsIdentityAdminAllow struct{}

func (webFactsIdentityAdminAllow) AuthorizeIdentityAdmin(context.Context, identity.ActorRef, identity.AdminAction, identity.OwnerScope) error {
	return nil
}

type webFactsClusterOwnerStub struct{ owner identity.OwnerScope }

func (s webFactsClusterOwnerStub) ResolveClusterOwner(context.Context, string) (identity.OwnerScope, error) {
	return s.owner, nil
}

type webFactsPrincipalStoreStub struct{ metas []credential.Meta }

func (s webFactsPrincipalStoreStub) Get(context.Context, credential.Key) (credential.Record, error) {
	return credential.Record{}, credential.ErrNotFound
}
func (s webFactsPrincipalStoreStub) Put(context.Context, credential.Record, int64) (credential.Meta, error) {
	return credential.Meta{}, credential.ErrInvalidKey
}
func (s webFactsPrincipalStoreStub) Delete(context.Context, credential.Key) error { return nil }
func (s webFactsPrincipalStoreStub) DeleteIfVersion(context.Context, credential.Key, int64) error {
	return nil
}
func (s webFactsPrincipalStoreStub) List(context.Context, string) ([]credential.Meta, error) {
	return nil, nil
}
func (s webFactsPrincipalStoreStub) Revoke(context.Context, credential.RevokeFilter) (int, error) {
	return 0, nil
}
func (s webFactsPrincipalStoreStub) ListPrincipal(context.Context, identity.PrincipalRef) ([]credential.Meta, error) {
	return append([]credential.Meta(nil), s.metas...), nil
}

func webFactsTechnicalIdentityFixture(t *testing.T, principal identity.PrincipalRef, meta credential.Meta) *WebTrustedPlanFactsResolver {
	t.Helper()
	ctx := context.Background()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	backend, err := identity.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "user-1"}
	owner, err := principal.Owner()
	if err != nil {
		t.Fatal(err)
	}
	_, err = backend.Create(ctx, identity.Identity{
		Ref: principal, Owner: owner, DisplayName: "technical principal", State: identity.IdentityActive,
		CreatedBy: actor, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "create-principal", LastAuditEventID: "audit-principal",
	})
	if err != nil {
		t.Fatalf("create principal: %v", err)
	}
	_, err = backend.PutBinding(ctx, identity.CredentialBinding{
		ID: "binding-1", Principal: principal, ClusterID: "cluster-1",
		State: identity.BindingPending, CreatedBy: actor, CreatedAt: now,
	}, 0, "create-binding", "audit-binding")
	if err != nil {
		t.Fatalf("create binding: %v", err)
	}
	if _, err := backend.ActivateBinding(ctx, "binding-1", 1, "activate-binding", "audit-binding-active"); err != nil {
		t.Fatalf("activate binding: %v", err)
	}
	identities, err := identity.NewService(
		backend, webFactsAuditStub{}, webFactsIdentityAdminAllow{},
		webFactsClusterOwnerStub{owner: owner}, identity.WithClock(func() time.Time { return now }),
	)
	if err != nil {
		t.Fatal(err)
	}
	return &WebTrustedPlanFactsResolver{d: WebTrustedPlanFactsDeps{
		Identities: identities, Credentials: webFactsPrincipalStoreStub{metas: []credential.Meta{meta}},
		Outcomes: webFactsAuditStub{},
	}}
}

func TestWebTechnicalIdentityUsesIndependentTeamOwnerForOrganizationPlan(t *testing.T) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalTeam, ID: "team-principal-1", OrgID: "org-1", TeamID: "team-1"}
	meta := credential.Meta{
		Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: principal, BindingID: "binding-1"},
		Kind: credential.KindStatic, Version: 7, UpdatedAt: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
		KeyID: "master-key-1", EncFormat: credential.EncEnvelopeV1, LastAuditEventID: "audit-credential-1",
	}
	resolver := webFactsTechnicalIdentityFixture(t, principal, meta)
	binding, got, revisions, err := resolver.resolveTechnicalIdentity(
		context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"},
		target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-1", TeamID: "team-1"},
		"cluster-1", "", time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
	)
	if err != nil {
		t.Fatalf("TeamPrincipal on its own Team target in Organization Plan: %v", err)
	}
	if got != principal || binding.CredentialBindingRef != "binding-1" || len(revisions) != 3 {
		t.Fatalf("wrong TeamPrincipal binding resolved: principal=%+v binding=%+v revisions=%+v", got, binding, revisions)
	}
}

func TestWebTechnicalIdentityRejectsCredentialForDifferentPrincipal(t *testing.T) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalTeam, ID: "team-principal-1", OrgID: "org-1", TeamID: "team-1"}
	other := identity.PrincipalRef{Kind: identity.PrincipalTeam, ID: "team-principal-2", OrgID: "org-1", TeamID: "team-1"}
	meta := credential.Meta{
		Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: other, BindingID: "binding-1"},
		Kind: credential.KindStatic, Version: 7, UpdatedAt: time.Date(2026, 12, 11, 0, 0, 0, 0, time.UTC),
		KeyID: "master-key-1", EncFormat: credential.EncEnvelopeV1, LastAuditEventID: "audit-credential-1",
	}
	resolver := webFactsTechnicalIdentityFixture(t, principal, meta)
	_, _, _, err := resolver.resolveTechnicalIdentity(
		context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"},
		target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-1", TeamID: "team-1"},
		"cluster-1", "", time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
	)
	if err != ErrForbidden {
		t.Fatalf("foreign credential principal must fail closed, got %v", err)
	}
}
