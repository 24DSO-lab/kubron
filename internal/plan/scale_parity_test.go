// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/target"
)

type parityTechnicalIdentityStub struct{}

func (parityTechnicalIdentityStub) ResolvePlanIdentityBinding(_ context.Context, _ OwnerScope, _, clusterID string) (IdentityBinding, identity.PrincipalRef, error) {
	return IdentityBinding{
		Kind: IdentityBindingTechnical, PrincipalRef: "svc-principal-1", PrincipalRevision: 1,
		CredentialBindingRef: "binding-1", CredentialBindingRevision: 1, CredentialVersion: 7, ClusterID: clusterID,
	}, identity.PrincipalRef{Kind: identity.PrincipalService, ID: "svc-principal-1", OrgID: target.LocalOrgID}, nil
}

// parityCatalog is the builtin catalog plus one extra mutating Action cloned from Scale. The clone
// has identical trusted facts under a different identity: only the exact allowlist can reject it.
func parityCatalog(t *testing.T) *actioncatalog.Catalog {
	t.Helper()
	builtin, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	scale, err := builtin.Action(actioncatalog.Ref{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	scaleOp, err := builtin.Operation(actioncatalog.Ref{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	other := scale
	other.ID = "kubernetes.deployment.restart"
	otherOp := actioncatalog.OperationDefinition{
		ID: other.ID, Version: 1, ActionRefs: []actioncatalog.Ref{{ID: other.ID, Version: 1}},
	}
	incidentAction, err := builtin.Action(actioncatalog.Ref{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	incidentOp, err := builtin.Operation(actioncatalog.Ref{ID: "incident.investigate", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	cat, err := actioncatalog.New(
		actioncatalog.Definition{Action: &incidentAction}, actioncatalog.Definition{Operation: &incidentOp},
		actioncatalog.Definition{Action: &scale}, actioncatalog.Definition{Operation: &scaleOp},
		actioncatalog.Definition{Action: &other}, actioncatalog.Definition{Operation: &otherOp},
	)
	if err != nil {
		t.Fatal(err)
	}
	return cat
}

func parityScaleSnapshot(owner target.OwnerScope, org string) target.TargetSnapshot {
	return target.TargetSnapshot{
		ID: "snapshot-1", GroupID: "group-1", GroupRevision: 2, Owner: owner,
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: "user-1"},
		ResolvedAt:  time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC),
		Coverage:    []target.ClusterCoverage{{ClusterID: "cluster-1", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:      []target.OwnerObservation{{ClusterID: "cluster-1", Owner: owner}},
		Targets: []target.ResolvedTarget{{
			Identity: target.TargetIdentity{
				ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
				Namespace: "default", Name: "web", UID: "uid-1",
			},
			ResourceVersion: "10",
		}},
	}
}

func parityOperation(t *testing.T, cat *actioncatalog.Catalog, expected, replicas int) OperationPayload {
	t.Helper()
	raw, _ := json.Marshal(map[string]any{"expectedReplicas": expected, "replicas": replicas})
	op, _, err := CatalogAdapter{Catalog: cat}.NormalizeOperation(context.Background(),
		OperationRef{ID: "kubernetes.deployment.scale", Version: 1},
		[]ActionInput{{Action: ActionRef{ID: "kubernetes.deployment.scale", Version: 1}, CanonicalInputs: raw}})
	if err != nil {
		t.Fatal(err)
	}
	return op
}

// parityRuntimes builds the Web and Desktop resolvers over the very same snapshot, catalog,
// policy facts and technical identity facts; the only difference is the runtime wiring.
type parityRuntimes struct {
	web     *WebTrustedPlanFactsResolver
	desktop *DesktopTrustedPlanFactsResolver
}

func newParityRuntimes(t *testing.T, cat *actioncatalog.Catalog, snapshot func(org string) target.TargetSnapshot,
	policies func(org string) desktopAutonomyFactsStub) parityRuntimes {
	t.Helper()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	adapter := CatalogAdapter{Catalog: cat}
	grant := authorization.GrantDecision{Granted: true, PrincipalRevision: 1, GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{1}}
	granter := func() *webScaleGrantStub { return &webScaleGrantStub{decision: grant, onlyUID: "uid-1"} }

	// Web: organization "org-1".
	web := newWebScaleFixture(t, auth.PermRead, auth.PermOperate)
	webSnap := snapshot("org-1")
	web.resolver.d.Catalog = adapter
	web.resolver.d.Grants = granter()
	web.resolver.d.Targets = desktopTargetStub{snapshot: webSnap, group: target.Group{
		ID: "group-1", Owner: webSnap.Owner, State: target.GroupActive, Revision: 2}}
	web.resolver.d.Autonomy = policies("org-1")

	// Desktop: local organization.
	deskSnap := snapshot(target.LocalOrgID)
	user := auth.UserInfo{ID: "user-1", Role: auth.Role("operator"), Permissions: []auth.Permission{auth.PermRead, auth.PermOperate}}
	coordinator, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	desktop, err := NewDesktopTrustedPlanFactsResolver(DesktopTrustedPlanFactsDeps{
		Coordinator: coordinator,
		Targets: desktopTargetStub{snapshot: deskSnap, group: target.Group{
			ID: "group-1", Owner: deskSnap.Owner, State: target.GroupActive, Revision: 2}},
		Owners:              desktopOwnerStub{},
		Credentials:         desktopCredentialStub{records: []credential.Meta{}},
		TechnicalIdentities: parityTechnicalIdentityStub{}, TechnicalGrants: granter(),
		Autonomy:    policies(target.LocalOrgID),
		CurrentUser: func() (*auth.UserInfo, error) { return &user, nil },
		Catalog:     adapter, Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	web.operation = OperationPayload{} // set per call
	return parityRuntimes{web: web.resolver, desktop: desktop}
}

func (p parityRuntimes) resolve(t *testing.T, op OperationPayload, selector string) (webFacts, deskFacts TrustedPlanFacts, webErr, deskErr error) {
	t.Helper()
	webFacts, webErr = p.web.ResolvePlanFacts(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"},
		ActorRef{Kind: string(identity.ActorUser), ID: "user-1"},
		TargetSelection{SnapshotRef: "snapshot-1", PrincipalRef: selector}, op)
	deskFacts, deskErr = p.desktop.ResolvePlanFacts(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID},
		ActorRef{Kind: string(identity.ActorUser), ID: "user-1"},
		TargetSelection{SnapshotRef: "snapshot-1", PrincipalRef: selector}, op)
	return
}

const paritySelector = "c2VydmljZQBzdmMtcHJpbmNpcGFsLTE" // "service\x00svc-principal-1", raw URL base64

func TestWebAndDesktopAgreeOnScaleEligibility(t *testing.T) {
	cat := parityCatalog(t)
	validOp := parityOperation(t, cat, 2, 3)
	forgedInputs := func(raw string) OperationPayload {
		op := validOp
		op.Actions = append([]ActionInput(nil), validOp.Actions...)
		op.Actions[0].CanonicalInputs = json.RawMessage(raw)
		return op
	}
	withAction := func(ref ActionRef) OperationPayload {
		op := validOp
		op.Actions = append([]ActionInput(nil), validOp.Actions...)
		op.Actions[0].Action = ref
		return op
	}
	withOperation := func(ref OperationRef) OperationPayload {
		op := validOp
		op.Operation = ref
		return op
	}
	mutateTarget := func(f func(*target.ResolvedTarget)) func(string) target.TargetSnapshot {
		return func(org string) target.TargetSnapshot {
			s := parityScaleSnapshot(target.OrganizationOwner(org), org)
			f(&s.Targets[0])
			return s
		}
	}
	keep := func(*target.ResolvedTarget) {}

	cases := []struct {
		name     string
		snapshot func(*target.ResolvedTarget)
		op       OperationPayload
		selector string
		accept   bool
	}{
		{"exact Scale with explicit Assisted selector", keep, validOp, paritySelector, true},
		{"exact Scale with other valid replicas", keep, parityOperation(t, cat, 4, 6), paritySelector, true},
		{"no Assisted selector", keep, validOp, "", false},
		{"wrong Action ID", keep, withAction(ActionRef{ID: "kubernetes.deployment.restart", Version: 1}), paritySelector, false},
		{"wrong Action version", keep, withAction(ActionRef{ID: "kubernetes.deployment.scale", Version: 2}), paritySelector, false},
		{"wrong Operation version", keep, withOperation(OperationRef{ID: "kubernetes.deployment.scale", Version: 2}), paritySelector, false},
		{"other mutating Action with Scale-identical facts", keep, func() OperationPayload {
			raw, _ := json.Marshal(map[string]any{"expectedReplicas": 2, "replicas": 3})
			op, _, err := CatalogAdapter{Catalog: cat}.NormalizeOperation(context.Background(),
				OperationRef{ID: "kubernetes.deployment.restart", Version: 1},
				[]ActionInput{{Action: ActionRef{ID: "kubernetes.deployment.restart", Version: 1}, CanonicalInputs: raw}})
			if err != nil {
				t.Fatal(err)
			}
			return op
		}(), paritySelector, false},
		{"missing ResourceVersion", func(r *target.ResolvedTarget) { r.ResourceVersion = "" }, validOp, paritySelector, false},
		{"UID differs from the one Granted", func(r *target.ResolvedTarget) { r.Identity.UID = "uid-other" }, validOp, paritySelector, false},
		{"empty UID", func(r *target.ResolvedTarget) { r.Identity.UID = "" }, validOp, paritySelector, false},
		{"wrong API group", func(r *target.ResolvedTarget) { r.Identity.Group = "extensions" }, validOp, paritySelector, false},
		{"wrong Kind and Resource", func(r *target.ResolvedTarget) {
			r.Identity.Kind, r.Identity.Resource = "ReplicaSet", "replicasets"
		}, validOp, paritySelector, false},
		{"inputs carry kind/namespace/name", keep,
			forgedInputs(`{"expectedReplicas":2,"kind":"Deployment","name":"web","namespace":"default","replicas":3}`), paritySelector, false},
		{"replicas above maximum", keep, forgedInputs(`{"expectedReplicas":2,"replicas":99}`), paritySelector, false},
		{"delta above limit", keep, forgedInputs(`{"expectedReplicas":1,"replicas":9}`), paritySelector, false},
		{"replicas missing", keep, forgedInputs(`{"expectedReplicas":2}`), paritySelector, false},
		{"forged canonical bytes", keep, forgedInputs(`{"replicas":3,"expectedReplicas":2}`), paritySelector, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := newParityRuntimes(t, cat, mutateTarget(tc.snapshot), func(string) desktopAutonomyFactsStub { return desktopAutonomyFactsStub{} })
			_, _, webErr, deskErr := rt.resolve(t, tc.op, tc.selector)
			if (webErr == nil) != tc.accept {
				t.Errorf("Web accept=%t (err=%v), want %t", webErr == nil, webErr, tc.accept)
			}
			if (deskErr == nil) != tc.accept {
				t.Errorf("Desktop accept=%t (err=%v), want %t", deskErr == nil, deskErr, tc.accept)
			}
		})
	}
}

func parityScaleScope(org string) autonomy.ScopeRef {
	return autonomy.ScopeRef{
		Kind: autonomy.ScopeAction, OrganizationID: org, ClusterID: "cluster-1", Namespace: "default",
		ObjectUID: "uid-1", ActionID: "kubernetes.deployment.scale", ActionVersion: 1, TargetGroupID: "group-1",
	}
}

// parityPolicyFacts builds the Policy + Profile + Binding triple an explicit decision needs. A Policy
// alone yields Observe (profile_binding unknown), so every mode ceiling is exercised through the triple.
func parityPolicyFacts(org string, mode autonomy.Mode, policyRev, profileRev, bindingRev uint64) desktopAutonomyFactsStub {
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: org}
	constraints := autonomy.Constraints{ModeCeiling: mode, MaxRisk: 60}
	return desktopAutonomyFactsStub{
		policies: []autonomy.Policy{{ID: "policy-1", Owner: owner, Scope: parityScaleScope(org), Revision: policyRev,
			Lifecycle: autonomy.Active, Constraints: constraints, Provenance: webFactsTestProvenance()}},
		profiles: []autonomy.Profile{{ID: "profile-1", Owner: owner, Revision: profileRev,
			Lifecycle: autonomy.Active, Constraints: constraints, Provenance: webFactsTestProvenance()}},
		bindings: []autonomy.Binding{{ID: "binding-1", ProfileID: "profile-1", Owner: owner, Scope: parityScaleScope(org),
			Revision: bindingRev, Lifecycle: autonomy.Active, Provenance: webFactsTestProvenance()}},
	}
}

// Assisted Policy is an independent gate: Web and Desktop must derive the identical decision from
// identical policy facts, and permission/Grant/Approval never stand in for it.
func TestWebAndDesktopAgreeOnAssistedPolicyDecision(t *testing.T) {
	cat := parityCatalog(t)
	op := parityOperation(t, cat, 2, 3)
	snapshot := func(org string) target.TargetSnapshot { return parityScaleSnapshot(target.OrganizationOwner(org), org) }
	type revisions struct{ policy, profile, binding uint64 }
	cases := []struct {
		name         string
		policies     func(org string) desktopAutonomyFactsStub
		wantDecision autonomy.Mode
		wantMutating bool
		wantNoPolicy bool
		wantRevs     revisions
	}{
		{"no applicable policy is Observe and never mutating", func(string) desktopAutonomyFactsStub { return desktopAutonomyFactsStub{} },
			autonomy.Observe, false, true, revisions{}},
		{"explicit Assisted decision allows the Restricted Assisted branch", func(org string) desktopAutonomyFactsStub {
			return parityPolicyFacts(org, autonomy.Assisted, 1, 1, 1)
		}, autonomy.Assisted, true, false, revisions{1, 1, 1}},
		{"Observe ceiling never allows mutation", func(org string) desktopAutonomyFactsStub {
			return parityPolicyFacts(org, autonomy.Observe, 1, 1, 1)
		}, autonomy.Observe, false, false, revisions{1, 1, 1}},
		{"policy revision change is carried into the revision vector", func(org string) desktopAutonomyFactsStub {
			return parityPolicyFacts(org, autonomy.Assisted, 5, 1, 1)
		}, autonomy.Assisted, true, false, revisions{5, 1, 1}},
		{"profile revision change is carried into the revision vector", func(org string) desktopAutonomyFactsStub {
			return parityPolicyFacts(org, autonomy.Assisted, 1, 6, 1)
		}, autonomy.Assisted, true, false, revisions{1, 6, 1}},
		{"binding revision change is carried into the revision vector", func(org string) desktopAutonomyFactsStub {
			return parityPolicyFacts(org, autonomy.Assisted, 1, 1, 7)
		}, autonomy.Assisted, true, false, revisions{1, 1, 7}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rt := newParityRuntimes(t, cat, snapshot, tc.policies)
			webFacts, deskFacts, webErr, deskErr := rt.resolve(t, op, paritySelector)
			if webErr != nil || deskErr != nil {
				t.Fatalf("resolution failed: web=%v desktop=%v", webErr, deskErr)
			}
			for runtime, facts := range map[string]TrustedPlanFacts{"web": webFacts, "desktop": deskFacts} {
				if autonomy.Mode(facts.Policy.Decision) != tc.wantDecision ||
					facts.Policy.MutatingAllowed != tc.wantMutating || facts.Policy.NoApplicablePolicy != tc.wantNoPolicy {
					t.Errorf("%s policy decision = %+v", runtime, facts.Policy)
				}
				if tc.wantRevs != (revisions{}) &&
					(!hasRevision(facts.Revisions, "autonomy-policy", "policy-1", tc.wantRevs.policy) ||
						!hasRevision(facts.Revisions, "autonomy-profile", "profile-1", tc.wantRevs.profile) ||
						!hasRevision(facts.Revisions, "autonomy-binding", "binding-1", tc.wantRevs.binding)) {
					t.Errorf("%s revision vector lacks %+v: %+v", runtime, tc.wantRevs, facts.Revisions.Items)
				}
			}
		})
	}
}

// An Autonomous ceiling is representable in a Plan only as a policy fact; Phase 5 execution accepts
// exclusively an explicit Assisted decision (securitygate TestAssistedMutationPolicy rejects
// Autonomous). Here both runtimes must at least report the identical mode so the gate sees the same fact.
func TestWebAndDesktopReportAutonomousPolicyIdentically(t *testing.T) {
	cat := parityCatalog(t)
	op := parityOperation(t, cat, 2, 3)
	rt := newParityRuntimes(t, cat,
		func(org string) target.TargetSnapshot { return parityScaleSnapshot(target.OrganizationOwner(org), org) },
		func(org string) desktopAutonomyFactsStub { return parityPolicyFacts(org, autonomy.Autonomous, 1, 1, 1) })
	webFacts, deskFacts, webErr, deskErr := rt.resolve(t, op, paritySelector)
	if webErr != nil || deskErr != nil {
		t.Fatalf("resolution failed: web=%v desktop=%v", webErr, deskErr)
	}
	if webFacts.Policy.Decision != deskFacts.Policy.Decision ||
		webFacts.Policy.MutatingAllowed != deskFacts.Policy.MutatingAllowed {
		t.Fatalf("runtimes disagree: web=%+v desktop=%+v", webFacts.Policy, deskFacts.Policy)
	}
}
