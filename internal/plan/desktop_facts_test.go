// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/target"
)

type desktopTargetStub struct {
	snapshot target.TargetSnapshot
	group    target.Group
}

func (s desktopTargetStub) GetSnapshot(_ context.Context, _ target.Actor, id string) (target.TargetSnapshot, error) {
	if id != s.snapshot.ID {
		return target.TargetSnapshot{}, target.ErrNotFound
	}
	return s.snapshot.Canonical(), nil
}

func (s desktopTargetStub) GetGroup(_ context.Context, _ target.Actor, id string) (target.Group, error) {
	if id != s.group.ID {
		return target.Group{}, target.ErrNotFound
	}
	return s.group, nil
}

type desktopOwnerStub struct{}

func (desktopOwnerStub) ResolveClusterOwner(context.Context, string) (target.ClusterOwner, error) {
	return target.ClusterOwner{OrgID: target.LocalOrgID}, nil
}

type desktopCredentialStub struct{ records []credential.Meta }

func (s desktopCredentialStub) List(context.Context, string) ([]credential.Meta, error) {
	return append([]credential.Meta(nil), s.records...), nil
}

type desktopAutonomyFactsStub struct {
	policies []autonomy.Policy
	profiles []autonomy.Profile
	bindings []autonomy.Binding
}

func (s desktopAutonomyFactsStub) ListPolicies(context.Context, autonomy.OwnerScope, bool) ([]autonomy.Policy, error) {
	return append([]autonomy.Policy(nil), s.policies...), nil
}
func (s desktopAutonomyFactsStub) ListProfiles(context.Context, autonomy.OwnerScope, bool) ([]autonomy.Profile, error) {
	return append([]autonomy.Profile(nil), s.profiles...), nil
}
func (s desktopAutonomyFactsStub) ListBindings(context.Context, autonomy.OwnerScope, bool) ([]autonomy.Binding, error) {
	return append([]autonomy.Binding(nil), s.bindings...), nil
}

type desktopAutonomyStub struct{}

func (desktopAutonomyStub) ListPolicies(context.Context, autonomy.OwnerScope, bool) ([]autonomy.Policy, error) {
	return nil, nil
}
func (desktopAutonomyStub) ListProfiles(context.Context, autonomy.OwnerScope, bool) ([]autonomy.Profile, error) {
	return nil, nil
}
func (desktopAutonomyStub) ListBindings(context.Context, autonomy.OwnerScope, bool) ([]autonomy.Binding, error) {
	return nil, nil
}

func newDesktopResolverFixture(t *testing.T, disableLogs bool) (*DesktopTrustedPlanFactsResolver, OperationPayload, string, auth.UserInfo, time.Time) {
	t.Helper()
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	user := auth.UserInfo{ID: "user-1", Role: auth.Role("admin"), Permissions: []auth.Permission{auth.PermRead}}
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	adapter := CatalogAdapter{Catalog: catalog}
	raw, err := json.Marshal(map[string]any{
		"kind": "Pod", "namespace": "default", "name": "api", "disableLogs": disableLogs,
	})
	if err != nil {
		t.Fatal(err)
	}
	operation, version, err := adapter.NormalizeOperation(context.Background(),
		OperationRef{ID: "incident.investigate", Version: 1},
		[]ActionInput{{Action: ActionRef{ID: "incident.open", Version: 1}, CanonicalInputs: raw}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := target.TargetSnapshot{
		ID: "snapshot-1", GroupID: "group-1", GroupRevision: 2,
		Owner:       target.OrganizationOwner(target.LocalOrgID),
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: user.ID},
		ResolvedAt:  now,
		Coverage:    []target.ClusterCoverage{{ClusterID: "cluster-1", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:      []target.OwnerObservation{{ClusterID: "cluster-1", Owner: target.OrganizationOwner(target.LocalOrgID)}},
		Targets: []target.ResolvedTarget{{
			Identity: target.TargetIdentity{
				ClusterID: "cluster-1", Version: "v1", Kind: "Pod", Resource: "pods",
				Namespace: "default", Name: "api", UID: "uid-1",
			},
			ResourceVersion: "1",
		}},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("fixture snapshot invalid: %v", err)
	}
	coordinator, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	credentialMeta := credential.Meta{
		Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopeUser, OwnerID: user.ID},
		Kind: credential.KindStatic, Version: 1, UpdatedAt: now,
		KeyID: "key-1", EncFormat: credential.EncEnvelopeV1,
	}
	resolver, err := NewDesktopTrustedPlanFactsResolver(DesktopTrustedPlanFactsDeps{
		Coordinator: coordinator, Targets: desktopTargetStub{
			snapshot: snapshot,
			group:    target.Group{ID: "group-1", Owner: target.OrganizationOwner(target.LocalOrgID), State: target.GroupActive, Revision: 2},
		},
		Owners: desktopOwnerStub{}, Credentials: desktopCredentialStub{records: []credential.Meta{credentialMeta}},
		Autonomy: desktopAutonomyStub{}, CurrentUser: func() (*auth.UserInfo, error) { return &user, nil },
		Catalog: adapter, Clock: func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return resolver, operation, version, user, now
}

func TestDesktopTrustedPlanFactsResolverBuildsCompleteLocalDiagnosticFacts(t *testing.T) {
	resolver, operation, catalogVersion, user, _ := newDesktopResolverFixture(t, true)
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID}
	actor := ActorRef{Kind: "user", ID: user.ID}
	facts, err := resolver.ResolvePlanFacts(context.Background(), owner, actor, TargetSelection{SnapshotRef: "snapshot-1"}, operation)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Owner != owner || len(facts.Identities) != 1 ||
		facts.Identities[0].Kind != IdentityBindingLocalUser || facts.Identities[0].CredentialVersion != 1 ||
		facts.Policy.Version != PolicyDecisionVersion || !facts.Policy.NoApplicablePolicy {
		t.Fatalf("unexpected resolved facts: %+v", facts)
	}
	payload := Payload{
		CanonicalizationVersion: CanonicalizationVersion,
		Operation:               operation, CatalogVersion: catalogVersion,
	}
	facts.apply(&payload)
	if err := payload.Validate(); err != nil {
		t.Fatalf("resolved facts do not form a valid Plan payload: %v", err)
	}
}

func TestDesktopTrustedPlanFactsResolverFailsClosedForTechnicalActorAndLogCapture(t *testing.T) {
	resolver, operation, _, user, _ := newDesktopResolverFixture(t, false)
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID}
	if _, err := resolver.ResolvePlanFacts(context.Background(), owner, ActorRef{Kind: "service", ID: "service-1"},
		TargetSelection{SnapshotRef: "snapshot-1"}, operation); !errors.Is(err, ErrForbidden) {
		t.Fatalf("technical actor error = %v, want ErrForbidden", err)
	}
	if _, err := resolver.ResolvePlanFacts(context.Background(), owner, ActorRef{Kind: "user", ID: user.ID},
		TargetSelection{SnapshotRef: "snapshot-1"}, operation); !errors.Is(err, ErrForbidden) {
		t.Fatalf("log capture without diagnostics.logs error = %v, want ErrForbidden", err)
	}
}

func TestDesktopTrustedPlanFactsResolverRequiresExactUserCredential(t *testing.T) {
	resolver, operation, _, user, _ := newDesktopResolverFixture(t, true)
	resolver.d.Credentials = desktopCredentialStub{}
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID}
	if _, err := resolver.ResolvePlanFacts(context.Background(), owner, ActorRef{Kind: "user", ID: user.ID},
		TargetSelection{SnapshotRef: "snapshot-1"}, operation); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("missing credential error = %v, want ErrUnavailable", err)
	}
}

func TestDesktopTrustedPlanFactsResolverRejectsStaleTargetGroup(t *testing.T) {
	resolver, operation, _, user, _ := newDesktopResolverFixture(t, true)
	stub := resolver.d.Targets.(desktopTargetStub)
	stub.group.Revision++
	resolver.d.Targets = stub
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID}
	if _, err := resolver.ResolvePlanFacts(context.Background(), owner, ActorRef{Kind: "user", ID: user.ID},
		TargetSelection{SnapshotRef: "snapshot-1"}, operation); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale target group error = %v, want ErrConflict", err)
	}
}

func TestDesktopApplicableAutonomyPreservesMultipleWorkloadFactsAndRevisions(t *testing.T) {
	resolver, operation, _, user, now := newDesktopResolverFixture(t, true)
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
	snapshot := resolver.d.Targets.(desktopTargetStub).snapshot
	snapshot.Targets[0].OwnerChain = []target.TargetIdentity{
		{ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "ReplicaSet", Resource: "replicasets", Namespace: "default", Name: "api-rs", UID: "rs-uid"},
		{ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "api", UID: "deployment-uid"},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("snapshot with trusted owner chain is invalid: %v", err)
	}
	action := operation.Actions[0].Action
	scope := autonomy.ScopeRef{
		Kind: autonomy.ScopeAction, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1",
		Namespace: "default", ObjectUID: "uid-1", ActionID: action.ID, ActionVersion: action.Version,
	}
	provenance := autonomy.Provenance{
		CreatedByKind: "user", CreatedByID: user.ID, UpdatedByKind: "user", UpdatedByID: user.ID,
		CreatedAt: now, UpdatedAt: now,
	}
	constraints := autonomy.Constraints{ModeCeiling: autonomy.Observe, MaxRisk: 100}
	workloadScopes := []autonomy.ScopeRef{
		{Kind: autonomy.ScopeWorkload, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default", WorkloadUID: "rs-uid"},
		{Kind: autonomy.ScopeWorkload, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default", WorkloadUID: "deployment-uid"},
	}
	policies := []autonomy.Policy{
		{ID: "policy-rs", Owner: owner, Scope: workloadScopes[0], Constraints: constraints, Revision: 2, Lifecycle: autonomy.Active, Provenance: provenance},
		{ID: "policy-deployment", Owner: owner, Scope: workloadScopes[1], Constraints: constraints, Revision: 3, Lifecycle: autonomy.Active, Provenance: provenance},
		{ID: "policy-other-cluster", Owner: owner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeWorkload, OrganizationID: target.LocalOrgID, ClusterID: "cluster-2", Namespace: "default", Workload: "api"}, Constraints: constraints, Revision: 8, Lifecycle: autonomy.Active, Provenance: provenance},
		{ID: "policy-other-namespace", Owner: owner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeWorkload, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "other", Workload: "api"}, Constraints: constraints, Revision: 9, Lifecycle: autonomy.Active, Provenance: provenance},
	}
	profiles := []autonomy.Profile{
		{ID: "profile-rs", Owner: owner, Constraints: constraints, Revision: 4, Lifecycle: autonomy.Active, Provenance: provenance},
		{ID: "profile-deployment", Owner: owner, Constraints: constraints, Revision: 5, Lifecycle: autonomy.Active, Provenance: provenance},
	}
	bindings := []autonomy.Binding{
		{ID: "binding-rs", ProfileID: "profile-rs", Owner: owner, Scope: workloadScopes[0], Revision: 6, Lifecycle: autonomy.Active, Provenance: provenance},
		{ID: "binding-deployment", ProfileID: "profile-deployment", Owner: owner, Scope: workloadScopes[1], Revision: 7, Lifecycle: autonomy.Active, Provenance: provenance},
		{ID: "binding-other-cluster", ProfileID: "missing-profile", Owner: owner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeWorkload, OrganizationID: target.LocalOrgID, ClusterID: "cluster-2", Namespace: "default", Workload: "api"}, Revision: 10, Lifecycle: autonomy.Active, Provenance: provenance},
	}
	matchedPolicies, matchedBindings, matchedProfiles, err := desktopApplicableAutonomy(
		policies, profiles, bindings, owner, scope, snapshot.GroupID, snapshot.Targets[0],
	)
	if err != nil {
		t.Fatalf("applicable autonomy facts were rejected: %v", err)
	}
	if len(matchedPolicies) != 2 || len(matchedBindings) != 2 || len(matchedProfiles) != 2 {
		t.Fatalf("foreign workload scopes were not filtered or applicable facts were lost: policies=%d bindings=%d profiles=%d",
			len(matchedPolicies), len(matchedBindings), len(matchedProfiles))
	}
	for _, policy := range matchedPolicies {
		if policy.Scope.Kind != autonomy.ScopeAction || policy.Scope.ActionID != action.ID {
			t.Fatalf("matched workload policy was not projected to exact action scope: %+v", policy.Scope)
		}
	}
	for _, binding := range matchedBindings {
		if binding.Scope.Kind != autonomy.ScopeAction || binding.Scope.ActionID != action.ID {
			t.Fatalf("matched workload binding was not projected to exact action scope: %+v", binding.Scope)
		}
	}
	actionFacts, err := resolver.d.Catalog.ActionFacts(operation.Operation, action)
	if err != nil {
		t.Fatal(err)
	}
	decision, policyRefs, profileRefs, bindingRefs, err := desktopEvaluateAutonomy(
		now, owner, scope, snapshot, action, actionFacts, matchedPolicies, matchedProfiles, matchedBindings,
	)
	if err != nil {
		t.Fatalf("multiple workload facts could not be evaluated: %v", err)
	}
	if decision.NoApplicablePolicy || len(policyRefs) != 2 || len(profileRefs) != 2 || len(bindingRefs) != 2 ||
		len(decision.ActionDecisions) != 1 {
		t.Fatalf("per-action facts/revisions were lost: decision=%+v policies=%+v profiles=%+v bindings=%+v",
			decision, policyRefs, profileRefs, bindingRefs)
	}
	if err := decision.Validate(); err != nil {
		t.Fatalf("multi-fact policy decision is invalid: %v", err)
	}
	assertPolicyFactRevisions(t, decision.ActionDecisions[0].Policies, map[string]uint64{"policy-rs": 2, "policy-deployment": 3})
	assertPolicyFactRevisions(t, decision.ActionDecisions[0].Profiles, map[string]uint64{"profile-rs": 4, "profile-deployment": 5})
	assertPolicyFactRevisions(t, decision.ActionDecisions[0].Bindings, map[string]uint64{"binding-rs": 6, "binding-deployment": 7})
}

func assertPolicyFactRevisions(t *testing.T, got []PolicyFactRef, want map[string]uint64) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("policy fact reference count = %d, want %d: %+v", len(got), len(want), got)
	}
	for _, ref := range got {
		revision, ok := want[ref.Ref]
		if !ok || revision != ref.Revision {
			t.Fatalf("policy fact revision mismatch for %q: got %d, want %d", ref.Ref, ref.Revision, revision)
		}
		delete(want, ref.Ref)
	}
	if len(want) != 0 {
		t.Fatalf("policy fact references missing: %+v", want)
	}
}

func TestDesktopAggregateActionDecisionsFailsClosedOnEmptyAllowlistIntersection(t *testing.T) {
	effectiveA := autonomy.EffectiveConstraints{
		Mode: autonomy.Assisted, MaxRisk: 60,
		AllowedActions: []autonomy.ActionRef{{ID: "action-a", Version: 1}},
	}
	effectiveB := autonomy.EffectiveConstraints{
		Mode: autonomy.Assisted, MaxRisk: 50,
		AllowedActions: []autonomy.ActionRef{{ID: "action-b", Version: 1}},
	}
	actions := []ActionPolicyDecision{
		{Action: ActionRef{ID: "action-a", Version: 1}, Decision: string(autonomy.Assisted), Allowed: true, MutatingAllowed: true, Risk: 20, Effective: &effectiveA, Policies: []PolicyFactRef{{Ref: "policy-a", Revision: 1}}},
		{Action: ActionRef{ID: "action-b", Version: 1}, Decision: string(autonomy.Assisted), Allowed: true, MutatingAllowed: true, Risk: 30, Effective: &effectiveB, Policies: []PolicyFactRef{{Ref: "policy-b", Revision: 2}}},
	}
	decision := desktopAggregateActionDecisions(actions, []PolicyFactRef{{Ref: "policy-a", Revision: 1}, {Ref: "policy-b", Revision: 2}}, nil, nil)
	if decision.Allowed || decision.MutatingAllowed || !containsString(decision.ReasonCodes, "action_allowlist_conflict") {
		t.Fatalf("empty allowlist intersection was not restrictive: %+v", decision)
	}
	if err := decision.Validate(); err != nil {
		t.Fatalf("restrictive aggregate is invalid: %v", err)
	}
}

func desktopTestAutonomyFacts(policies []autonomy.Policy, profiles []autonomy.Profile, bindings []autonomy.Binding) desktopAutonomyFactsStub {
	return desktopAutonomyFactsStub{policies: policies, profiles: profiles, bindings: bindings}
}

func desktopTestProvenance(user auth.UserInfo, now time.Time) autonomy.Provenance {
	return autonomy.Provenance{CreatedByKind: "user", CreatedByID: user.ID, UpdatedByKind: "user", UpdatedByID: user.ID, CreatedAt: now, UpdatedAt: now}
}

func TestDesktopResolverEvaluatesTargetGroupPolicyFromTrustedSnapshot(t *testing.T) {
	resolver, operation, _, user, now := newDesktopResolverFixture(t, true)
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
	provenance := desktopTestProvenance(user, now)
	policy := autonomy.Policy{
		ID: "group-policy", Owner: owner,
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: target.LocalOrgID, TargetGroupID: "group-1"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 100},
		Revision:    11, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	profile := autonomy.Profile{ID: "org-profile", Owner: owner,
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 100},
		Revision:    17, Lifecycle: autonomy.Active, Provenance: provenance}
	binding := autonomy.Binding{ID: "org-binding", ProfileID: profile.ID, Owner: owner,
		Scope:    autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: target.LocalOrgID},
		Revision: 18, Lifecycle: autonomy.Active, Provenance: provenance}
	resolver.d.Autonomy = desktopTestAutonomyFacts([]autonomy.Policy{policy}, []autonomy.Profile{profile}, []autonomy.Binding{binding})
	facts, err := resolver.ResolvePlanFacts(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID},
		ActorRef{Kind: "user", ID: user.ID}, TargetSelection{SnapshotRef: "snapshot-1"}, operation)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Policy.NoApplicablePolicy || len(facts.Policy.Policies) != 1 || facts.Policy.Policies[0] != (PolicyFactRef{Ref: "group-policy", Revision: 11}) {
		t.Fatalf("Target Group policy was not evaluated and retained: %+v", facts.Policy)
	}
	if !hasRevision(facts.Revisions, "autonomy-policy", "group-policy", 11) {
		t.Fatalf("Target Group policy revision missing from revision vector: %+v", facts.Revisions)
	}
}

func TestDesktopResolverEvaluatesTargetGroupBindingAndProfile(t *testing.T) {
	resolver, operation, _, user, now := newDesktopResolverFixture(t, true)
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
	provenance := desktopTestProvenance(user, now)
	policy := autonomy.Policy{
		ID: "group-policy", Owner: owner,
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: target.LocalOrgID, TargetGroupID: "group-1"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 100},
		Revision:    12, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	profile := autonomy.Profile{
		ID: "group-profile", Owner: owner, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe, MaxRisk: 40},
		Revision: 13, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	binding := autonomy.Binding{
		ID: "group-binding", ProfileID: profile.ID, Owner: owner,
		Scope:    autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: target.LocalOrgID, TargetGroupID: "group-1"},
		Revision: 14, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	resolver.d.Autonomy = desktopTestAutonomyFacts([]autonomy.Policy{policy}, []autonomy.Profile{profile}, []autonomy.Binding{binding})
	facts, err := resolver.ResolvePlanFacts(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID},
		ActorRef{Kind: "user", ID: user.ID}, TargetSelection{SnapshotRef: "snapshot-1"}, operation)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts.Policy.Profiles) != 1 || facts.Policy.Profiles[0] != (PolicyFactRef{Ref: "group-profile", Revision: 13}) ||
		len(facts.Policy.Bindings) != 1 || facts.Policy.Bindings[0] != (PolicyFactRef{Ref: "group-binding", Revision: 14}) {
		t.Fatalf("Target Group binding/profile was not evaluated and retained: %+v", facts.Policy)
	}
	if facts.Policy.Decision != string(autonomy.Observe) || facts.Policy.MutatingAllowed {
		t.Fatalf("Target Group profile restriction was not composed: %+v", facts.Policy)
	}
	if !hasRevision(facts.Revisions, "autonomy-profile", "group-profile", 13) ||
		!hasRevision(facts.Revisions, "autonomy-binding", "group-binding", 14) {
		t.Fatalf("Target Group profile/binding revisions missing: %+v", facts.Revisions)
	}
}

func TestDesktopResolverIgnoresForeignTargetGroupPolicyAndBinding(t *testing.T) {
	resolver, operation, _, user, now := newDesktopResolverFixture(t, true)
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
	provenance := desktopTestProvenance(user, now)
	policy := autonomy.Policy{
		ID: "foreign-group-policy", Owner: owner,
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: target.LocalOrgID, TargetGroupID: "group-foreign"},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe, MaxRisk: 100},
		Revision:    15, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	binding := autonomy.Binding{
		ID: "foreign-group-binding", ProfileID: "missing-profile", Owner: owner,
		Scope:    autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: target.LocalOrgID, TargetGroupID: "group-foreign"},
		Revision: 16, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	resolver.d.Autonomy = desktopTestAutonomyFacts([]autonomy.Policy{policy}, nil, []autonomy.Binding{binding})
	facts, err := resolver.ResolvePlanFacts(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID},
		ActorRef{Kind: "user", ID: user.ID}, TargetSelection{SnapshotRef: "snapshot-1"}, operation)
	if err != nil {
		t.Fatal(err)
	}
	if !facts.Policy.NoApplicablePolicy || len(facts.Policy.Policies)+len(facts.Policy.Bindings)+len(facts.Policy.Profiles) != 0 {
		t.Fatalf("foreign Target Group facts affected the Plan: %+v", facts.Policy)
	}
}

func hasRevision(vector RevisionVector, domain, ref string, revision uint64) bool {
	for _, item := range vector.Items {
		if item.Domain == domain && item.Ref == ref && item.Value == revision {
			return true
		}
	}
	return false
}

func TestDesktopResolverEvaluatesMultipleActionsIndependentlyAndComposesRestrictively(t *testing.T) {
	resolver, _, _, user, now := newDesktopResolverFixture(t, true)
	kind := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeString, Enum: []string{"Pod"}}
	namespace := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeString, MinLength: desktopUint32Ptr(1), MaxLength: desktopUint32Ptr(63)}
	name := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeString, MinLength: desktopUint32Ptr(1), MaxLength: desktopUint32Ptr(253)}
	schema := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeObject,
		Properties: map[string]actioncatalog.Schema{"kind": kind, "namespace": namespace, "name": name},
		Required:   []string{"kind", "namespace", "name"}}
	makeAction := func(id string) actioncatalog.ActionDefinition {
		return actioncatalog.ActionDefinition{
			ID: id, Version: 1, ContractVersion: actioncatalog.SupportedActionContractVersion,
			Execution:   actioncatalog.ExecutionPlanning,
			Risk:        actioncatalog.Risk{Score: 5, Level: "low", Impact: "diagnostic", BlastRadius: "single-object"},
			InputSchema: schema,
			Targets: &actioncatalog.TargetConstraints{Scope: actioncatalog.ResourceScopeObject, RequireUID: true,
				AllowedKinds: []actioncatalog.ResourceKind{{Version: "v1", Kind: "Pod", Resource: "pods", Scope: actioncatalog.ResourceScopeNamespace}}},
			Authorization: &actioncatalog.AuthorizationRequirements{RequiredLocalPermissions: []string{"read"}},
			Budget:        &actioncatalog.ExecutionBudget{TimeoutMillis: 120000, MaxTargets: 1, MaxRequests: 32},
			Audit:         &actioncatalog.AuditRequirements{Events: []string{"incident.open"}},
		}
	}
	actionA := ActionRef{ID: "incident.open", Version: 1}
	actionB := ActionRef{ID: "incident.followup", Version: 1}
	catalog, err := actioncatalog.New(
		actioncatalog.Definition{Action: ptrAction(makeAction(actionA.ID))},
		actioncatalog.Definition{Action: ptrAction(makeAction(actionB.ID))},
		actioncatalog.Definition{Operation: &actioncatalog.OperationDefinition{
			ID: "incident.investigate", Version: 1,
			ActionRefs: []actioncatalog.Ref{{ID: actionA.ID, Version: actionA.Version}, {ID: actionB.ID, Version: actionB.Version}},
		}},
	)
	if err != nil {
		t.Fatalf("multi-action catalog: %v", err)
	}
	adapter := CatalogAdapter{Catalog: catalog}
	raw, err := json.Marshal(map[string]any{"kind": "Pod", "namespace": "default", "name": "api"})
	if err != nil {
		t.Fatal(err)
	}
	operation, _, err := adapter.NormalizeOperation(context.Background(), OperationRef{ID: "incident.investigate", Version: 1}, []ActionInput{
		{Action: actionA, CanonicalInputs: raw}, {Action: actionB, CanonicalInputs: raw},
	})
	if err != nil {
		t.Fatalf("normalize multi-action operation: %v", err)
	}
	resolver.d.Catalog = adapter
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
	provenance := desktopTestProvenance(user, now)
	policyA := autonomy.Policy{ID: "policy-a", Owner: owner,
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default", ObjectUID: "uid-1", ActionID: actionA.ID, ActionVersion: actionA.Version},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 80}, Revision: 21, Lifecycle: autonomy.Active, Provenance: provenance}
	policyB := autonomy.Policy{ID: "policy-b", Owner: owner,
		Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default", ObjectUID: "uid-1", ActionID: actionB.ID, ActionVersion: actionB.Version},
		Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 40}, Revision: 22, Lifecycle: autonomy.Active, Provenance: provenance}
	profileA := autonomy.Profile{ID: "profile-a", Owner: owner, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 70},
		Revision: 23, Lifecycle: autonomy.Active, Provenance: provenance}
	bindingA := autonomy.Binding{ID: "binding-a", ProfileID: profileA.ID, Owner: owner,
		Scope:    autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default", ObjectUID: "uid-1", ActionID: actionA.ID, ActionVersion: actionA.Version},
		Revision: 24, Lifecycle: autonomy.Active, Provenance: provenance}
	profileB := autonomy.Profile{ID: "profile-b", Owner: owner, Constraints: autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 1},
		Revision: 25, Lifecycle: autonomy.Active, Provenance: provenance}
	bindingB := autonomy.Binding{ID: "binding-b", ProfileID: profileB.ID, Owner: owner,
		Scope:    autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default", ObjectUID: "uid-1", ActionID: actionB.ID, ActionVersion: actionB.Version},
		Revision: 26, Lifecycle: autonomy.Active, Provenance: provenance}
	resolver.d.Autonomy = desktopTestAutonomyFacts([]autonomy.Policy{policyA, policyB}, []autonomy.Profile{profileA, profileB}, []autonomy.Binding{bindingA, bindingB})
	facts, err := resolver.ResolvePlanFacts(context.Background(), OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID},
		ActorRef{Kind: "user", ID: user.ID}, TargetSelection{SnapshotRef: "snapshot-1"}, operation)
	if err != nil {
		t.Fatal(err)
	}
	decision := facts.Policy
	if len(decision.ActionDecisions) != 2 {
		t.Fatalf("got %d action decisions, want 2", len(decision.ActionDecisions))
	}
	byAction := map[string]ActionPolicyDecision{}
	for _, item := range decision.ActionDecisions {
		byAction[item.Action.ID] = item
	}
	if len(byAction[actionA.ID].Policies) != 1 || byAction[actionA.ID].Policies[0].Ref != "policy-a" ||
		len(byAction[actionA.ID].Profiles) != 1 || byAction[actionA.ID].Profiles[0].Ref != "profile-a" ||
		len(byAction[actionA.ID].Bindings) != 1 || byAction[actionA.ID].Bindings[0].Ref != "binding-a" {
		t.Fatalf("first action provenance incorrect: %+v", byAction[actionA.ID])
	}
	if len(byAction[actionB.ID].Policies) != 1 || byAction[actionB.ID].Policies[0].Ref != "policy-b" ||
		len(byAction[actionB.ID].Profiles) != 1 || byAction[actionB.ID].Profiles[0].Ref != "profile-b" ||
		len(byAction[actionB.ID].Bindings) != 1 || byAction[actionB.ID].Bindings[0].Ref != "binding-b" {
		t.Fatalf("second action provenance incorrect: %+v", byAction[actionB.ID])
	}
	if decision.Allowed || decision.MutatingAllowed || decision.Decision != string(autonomy.Assisted) {
		t.Fatalf("denied action was not restrictively composed: %+v", decision)
	}
	assertPolicyFactRevisions(t, decision.Policies, map[string]uint64{"policy-a": 21, "policy-b": 22})
	assertPolicyFactRevisions(t, decision.Profiles, map[string]uint64{"profile-a": 23, "profile-b": 25})
	assertPolicyFactRevisions(t, decision.Bindings, map[string]uint64{"binding-a": 24, "binding-b": 26})
	if !hasRevision(facts.Revisions, "autonomy-policy", "policy-a", 21) ||
		!hasRevision(facts.Revisions, "autonomy-policy", "policy-b", 22) ||
		!hasRevision(facts.Revisions, "autonomy-profile", "profile-a", 23) ||
		!hasRevision(facts.Revisions, "autonomy-profile", "profile-b", 25) ||
		!hasRevision(facts.Revisions, "autonomy-binding", "binding-a", 24) ||
		!hasRevision(facts.Revisions, "autonomy-binding", "binding-b", 26) {
		t.Fatalf("revision vector lost action-specific autonomy revisions: %+v", facts.Revisions)
	}
	if err := decision.Validate(); err != nil {
		t.Fatalf("multi-action provenance invalid: %v", err)
	}
}

func ptrAction(action actioncatalog.ActionDefinition) *actioncatalog.ActionDefinition {
	return &action
}

func desktopUint32Ptr(value uint32) *uint32 {
	return &value
}
