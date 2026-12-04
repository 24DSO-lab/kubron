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

func policyRevisionByRef(refs []PolicyFactRef) map[string]uint64 {
	out := make(map[string]uint64, len(refs))
	for _, ref := range refs {
		out[ref.Ref] = ref.Revision
	}
	return out
}

func TestDesktopAutonomyWorkloadScopeUsesExactUIDAndIgnoresOtherScopes(t *testing.T) {
	base := autonomy.ScopeRef{Kind: autonomy.ScopeWorkload, OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default", WorkloadUID: "deployment-uid"}
	selected := target.ResolvedTarget{Identity: target.TargetIdentity{ClusterID: "cluster-1", Namespace: "default", UID: "pod-uid"}}
	selected.OwnerChain = []target.TargetIdentity{{ClusterID: "cluster-1", Namespace: "default", UID: "deployment-uid"}}
	applies, err := desktopAutonomyScopeApplies(base, autonomy.ScopeRef{OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default"}, "group-1", selected)
	if err != nil || !applies {
		t.Fatalf("exact owner UID should apply: applies=%v err=%v", applies, err)
	}

	otherCluster := base
	otherCluster.ClusterID = "cluster-2"
	applies, err = desktopAutonomyScopeApplies(otherCluster, autonomy.ScopeRef{OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default"}, "group-1", target.ResolvedTarget{})
	if err != nil || applies {
		t.Fatalf("other-cluster workload must not apply: applies=%v err=%v", applies, err)
	}

	otherNamespace := base
	otherNamespace.Namespace = "other"
	applies, err = desktopAutonomyScopeApplies(otherNamespace, autonomy.ScopeRef{OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default"}, "group-1", target.ResolvedTarget{})
	if err != nil || applies {
		t.Fatalf("other-namespace workload must not apply: applies=%v err=%v", applies, err)
	}

	missingChain := selected
	missingChain.OwnerChain = nil
	applies, err = desktopAutonomyScopeApplies(base, autonomy.ScopeRef{OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default"}, "group-1", missingChain)
	if err == nil || applies {
		t.Fatalf("missing owner chain must fail closed: applies=%v err=%v", applies, err)
	}

	knownRoot := selected
	knownRoot.OwnerChain = []target.TargetIdentity{}
	applies, err = desktopAutonomyScopeApplies(base, autonomy.ScopeRef{OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default"}, "group-1", knownRoot)
	if err != nil || applies {
		t.Fatalf("known root target must not match another workload: applies=%v err=%v", applies, err)
	}

	knownDifferentChain := selected
	knownDifferentChain.OwnerChain = []target.TargetIdentity{{ClusterID: "cluster-1", Namespace: "default", UID: "other-workload-uid"}}
	applies, err = desktopAutonomyScopeApplies(base, autonomy.ScopeRef{OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default"}, "group-1", knownDifferentChain)
	if err != nil || applies {
		t.Fatalf("known non-matching owner chain must be inapplicable: applies=%v err=%v", applies, err)
	}

	selectedWorkload := target.ResolvedTarget{Identity: target.TargetIdentity{ClusterID: "cluster-1", Namespace: "default", UID: "deployment-uid"}}
	applies, err = desktopAutonomyScopeApplies(base, autonomy.ScopeRef{OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default"}, "group-1", selectedWorkload)
	if err != nil || !applies {
		t.Fatalf("exact selected-target UID must apply: applies=%v err=%v", applies, err)
	}

	legacy := base
	legacy.Workload, legacy.WorkloadUID = "api", ""
	applies, err = desktopAutonomyScopeApplies(legacy, autonomy.ScopeRef{OrganizationID: target.LocalOrgID, ClusterID: "cluster-1", Namespace: "default"}, "group-1", selected)
	if err == nil || applies {
		t.Fatalf("legacy name-only scope must fail closed: applies=%v err=%v", applies, err)
	}
}

func TestDesktopAggregateActionDecisionsIsRestrictiveAndPreservesPerActionFacts(t *testing.T) {
	observe := autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0}
	assisted := autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 40, RequiredApprovals: []string{"security"}}
	actions := []ActionPolicyDecision{
		{Action: ActionRef{ID: "action-a", Version: 1}, Decision: string(autonomy.Assisted), Allowed: true, MutatingAllowed: true, Risk: 20, Effective: &assisted, Policies: []PolicyFactRef{{Ref: "policy-a", Revision: 2}}},
		{Action: ActionRef{ID: "action-b", Version: 1}, Decision: string(autonomy.Observe), Allowed: false, MutatingAllowed: false, Risk: 0, Effective: &observe, ReasonCodes: []string{"no_applicable_policy"}, UnknownInputs: []string{"policies"}},
	}
	decision := desktopAggregateActionDecisions(actions, []PolicyFactRef{{Ref: "policy-a", Revision: 2}}, nil, nil)
	if decision.NoApplicablePolicy || decision.Allowed || decision.MutatingAllowed || decision.Decision != string(autonomy.Observe) || len(decision.ActionDecisions) != 2 {
		t.Fatalf("aggregate did not preserve restrictive composition: %+v", decision)
	}
	if err := decision.Validate(); err != nil {
		t.Fatalf("aggregate is invalid: %v", err)
	}
	if len(decision.ActionDecisions[0].Policies) != 1 || decision.ActionDecisions[0].Policies[0].Ref != "policy-a" {
		t.Fatalf("per-action policy provenance lost: %+v", decision.ActionDecisions)
	}
}

func TestDesktopAggregateAllNoPolicyActions(t *testing.T) {
	effective := autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0}
	actions := []ActionPolicyDecision{
		{Action: ActionRef{ID: "action-a", Version: 1}, Decision: string(autonomy.Observe), Effective: &effective, ReasonCodes: []string{"no_applicable_policy"}},
		{Action: ActionRef{ID: "action-b", Version: 1}, Decision: string(autonomy.Observe), Effective: &effective, ReasonCodes: []string{"no_applicable_policy"}},
	}
	decision := desktopAggregateActionDecisions(actions, nil, nil, nil)
	if !decision.NoApplicablePolicy || decision.Allowed || decision.MutatingAllowed || decision.Decision != string(autonomy.Observe) {
		t.Fatalf("all-no-policy aggregate is not fail-closed: %+v", decision)
	}
	if err := decision.Validate(); err != nil {
		t.Fatalf("aggregate is invalid: %v", err)
	}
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
