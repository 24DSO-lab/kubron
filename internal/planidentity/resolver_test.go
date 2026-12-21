// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/target"
)

type snapshotResolverFunc func(context.Context, string) (target.TargetSnapshot, error)

func (f snapshotResolverFunc) ResolveSnapshot(ctx context.Context, ref string) (target.TargetSnapshot, error) {
	return f(ctx, ref)
}

type clusterOwnerResolverFunc func(context.Context, string) (target.ClusterOwner, error)

func (f clusterOwnerResolverFunc) ResolveClusterOwner(ctx context.Context, id string) (target.ClusterOwner, error) {
	return f(ctx, id)
}

type grantEvaluatorFunc func(context.Context, authorization.GrantRequest) (authorization.GrantDecision, error)

func (f grantEvaluatorFunc) EvaluateKubronGrant(ctx context.Context, req authorization.GrantRequest) (authorization.GrantDecision, error) {
	return f(ctx, req)
}

type planIdentityResolverFunc func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error)

func (f planIdentityResolverFunc) ResolvePlanIdentity(ctx context.Context, o plan.OwnerScope, b plan.IdentityBinding) (identity.PrincipalRef, error) {
	return f(ctx, o, b)
}

func resolverGrantEvaluator() authorization.Evaluator {
	return grantEvaluatorFunc(func(_ context.Context, req authorization.GrantRequest) (authorization.GrantDecision, error) {
		return authorization.GrantDecision{
			Granted: true, PrincipalRevision: 3, GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{7},
		}, nil
	})
}

func resolverClusterOwner() ClusterOwnerResolver {
	return clusterOwnerResolverFunc(func(context.Context, string) (target.ClusterOwner, error) {
		return target.ClusterOwner{OrgID: "org-1"}, nil
	})
}

func resolverFixture(t *testing.T) (plan.Plan, target.TargetSnapshot, engine.ActionCall) {
	t.Helper()
	now := time.Date(2026, 12, 12, 0, 0, 0, 0, time.UTC)
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	targetOwner := target.OwnerScope{Kind: target.OwnerOrganization, OrgID: "org-1"}
	snapshot := target.TargetSnapshot{ID: "snapshot-1", GroupID: "group-1", GroupRevision: 1, Owner: targetOwner,
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: "user-1"}, ResolvedAt: now,
		Coverage: []target.ClusterCoverage{{ClusterID: "cluster-1", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: "cluster-1", Owner: targetOwner}},
		Targets:  []target.ResolvedTarget{{Identity: target.TargetIdentity{ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "production", Name: "api", UID: "uid-1"}, ResourceVersion: "42"}},
	}.Canonical()
	rawSnapshot, err := json.Marshal(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	ref := plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion}
	selector := base64.RawURLEncoding.EncodeToString([]byte("service\x00service-1"))
	binding := plan.IdentityBinding{Kind: plan.IdentityBindingTechnical, PrincipalRef: selector, PrincipalRevision: 3, CredentialBindingRef: "binding-1", CredentialBindingRevision: 4, CredentialVersion: 5, ClusterID: "cluster-1"}
	payload := plan.Payload{CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation:      plan.OperationPayload{Operation: plan.OperationRef{ID: "operation-1", Version: 1}, Actions: []plan.ActionInput{{Action: ref, SchemaVersion: 1, CanonicalInputs: []byte(`{"expectedReplicas":2,"replicas":3}`), InputDigest: plan.Digest([]byte("input"))}}},
		CatalogVersion: plan.Digest([]byte("catalog")), Target: plan.TargetBinding{SnapshotRef: snapshot.ID, SnapshotDigest: plan.Digest(rawSnapshot)},
		Identities: []plan.IdentityBinding{binding}, Provenance: plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "user-1"}, TriggerKind: "manual", CreatedAt: now},
		Revisions: plan.RevisionVector{FenceDomain: "organization", FenceRevision: 1, Items: []plan.Revision{
			{Domain: "target", Ref: "snapshot-1", Value: 1}, {Domain: "grant", Ref: "grant-1", Value: 7},
		}},
		Policy:    plan.PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Approvals: plan.ApprovalRequirements{Quorum: 1}, Expiry: plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour)}}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	committed := plan.Plan{ID: "plan-1", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now.Add(time.Second), AuditEventID: "audit-1"}
	if err := committed.Validate(); err != nil {
		t.Fatalf("invalid fixture Plan: %v", err)
	}
	call := engine.ActionCall{Owner: owner, Action: ref, Target: payload.Target, Identity: binding, CanonicalInputs: append([]byte(nil), payload.Operation.Actions[0].CanonicalInputs...)}
	return committed, snapshot, call
}

func rebindSnapshotForTest(t *testing.T, p *plan.Plan, s target.TargetSnapshot, c *engine.ActionCall) {
	t.Helper()
	raw, err := json.Marshal(s.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	p.Payload.Target.SnapshotDigest = plan.Digest(raw)
	c.Target = p.Payload.Target
	p.Digest, err = plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
}

func TestPrincipalSelectorEncodingSupportsUnderscoreIDs(t *testing.T) {
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service_with_underscore", OrgID: "org-1"}
	selector := base64.RawURLEncoding.EncodeToString([]byte("service\x00service_with_underscore"))
	binding := plan.IdentityBinding{
		Kind: plan.IdentityBindingTechnical, PrincipalRef: selector, PrincipalRevision: 1,
		CredentialBindingRef: "binding-1", CredentialBindingRevision: 1,
		CredentialVersion: 1, ClusterID: "cluster-1",
	}
	if err := binding.Validate(); err != nil {
		t.Fatalf("Plan rejected a valid immutable principal selector: %v", err)
	}
	if !principalSelectorMatches(principal, selector) {
		t.Fatal("encoded principal selector did not match the exact kind+ID")
	}
}

func TestResolverBindsExactCommittedPlanAndSnapshot(t *testing.T) {
	committed, snapshot, call := resolverFixture(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	resolver := NewResolver(snapshotResolverFunc(func(_ context.Context, ref string) (target.TargetSnapshot, error) {
		if ref != snapshot.ID {
			t.Fatalf("unexpected snapshot ref %q", ref)
		}
		return snapshot, nil
	}), planIdentityResolverFunc(func(_ context.Context, owner plan.OwnerScope, b plan.IdentityBinding) (identity.PrincipalRef, error) {
		if owner != committed.Owner || b != call.Identity {
			t.Fatal("trusted resolver received wrong immutable identity")
		}
		return principal, nil
	}), resolverClusterOwner(), resolverGrantEvaluator())
	got, snap, resolved, err := resolver.ResolvePlanCall(context.Background(), committed, call)
	if err != nil {
		t.Fatalf("ResolvePlanCall: %v", err)
	}
	if got.ClusterID != call.Identity.ClusterID || got.PrincipalRef != call.Identity.PrincipalRef || got.CredentialVersion != call.Identity.CredentialVersion || got.Owner != committed.Owner || snap.ID != snapshot.ID || resolved.Identity.UID != "uid-1" {
		t.Fatalf("wrong resolved identity/target: %+v %+v", got, resolved)
	}
}

func TestResolverAllowsTeamPlanToUseOrganizationOwnedClusterWithExplicitGrant(t *testing.T) {
	committed, snapshot, call := resolverFixture(t)
	teamOwner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	snapshot.Owner = target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-1", TeamID: "team-1"}
	// Target Group is Team-owned, while the immutable per-cluster observation is Organization-owned.
	committed.Owner = teamOwner
	call.Owner = teamOwner
	rebindSnapshotForTest(t, &committed, snapshot, &call)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	resolver := NewResolver(
		snapshotResolverFunc(func(context.Context, string) (target.TargetSnapshot, error) { return snapshot, nil }),
		planIdentityResolverFunc(func(_ context.Context, owner plan.OwnerScope, binding plan.IdentityBinding) (identity.PrincipalRef, error) {
			if owner != teamOwner || binding != call.Identity {
				t.Fatalf("unexpected Plan identity lookup: owner=%+v binding=%+v", owner, binding)
			}
			return principal, nil
		}),
		resolverClusterOwner(),
		resolverGrantEvaluator(),
	)
	if _, _, _, err := resolver.ResolvePlanCall(context.Background(), committed, call); err != nil {
		t.Fatalf("Team Plan with Organization-owned Cluster and explicit Organization Grant was denied: %v", err)
	}
}

func TestResolverAllowsOrganizationPlanWithTeamPrincipalOnItsOwnTeamCluster(t *testing.T) {
	committed, snapshot, call := resolverFixture(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalTeam, ID: "team-principal-1", OrgID: "org-1", TeamID: "team-1"}
	clusterOwner := target.OwnerScope{Kind: target.OwnerTeam, OrgID: "org-1", TeamID: "team-1"}
	snapshot.Owners[0].Owner = clusterOwner
	call.Identity.PrincipalRef = base64.RawURLEncoding.EncodeToString([]byte("team\x00team-principal-1"))
	committed.Payload.Identities[0].PrincipalRef = call.Identity.PrincipalRef
	rebindSnapshotForTest(t, &committed, snapshot, &call)
	resolver := NewResolver(
		snapshotResolverFunc(func(context.Context, string) (target.TargetSnapshot, error) { return snapshot, nil }),
		planIdentityResolverFunc(func(_ context.Context, owner plan.OwnerScope, binding plan.IdentityBinding) (identity.PrincipalRef, error) {
			if owner != committed.Owner || binding != call.Identity {
				t.Fatalf("unexpected Plan identity lookup: owner=%+v binding=%+v", owner, binding)
			}
			return principal, nil
		}),
		clusterOwnerResolverFunc(func(context.Context, string) (target.ClusterOwner, error) {
			return target.ClusterOwner{OrgID: "org-1", TeamID: "team-1"}, nil
		}),
		grantEvaluatorFunc(func(_ context.Context, req authorization.GrantRequest) (authorization.GrantDecision, error) {
			if req.Target.ClusterID != "cluster-1" {
				t.Fatalf("unexpected TeamPrincipal target: %+v", req.Target)
			}
			return authorization.GrantDecision{Granted: true, PrincipalRevision: 3, GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{7}}, nil
		}),
	)
	if _, _, _, err := resolver.ResolvePlanCall(context.Background(), committed, call); err != nil {
		t.Fatalf("Organization Plan with TeamPrincipal on its own Team cluster was denied: %v", err)
	}
}

func TestResolverRechecksCurrentClusterOwnerInsteadOfTrustingPlanOwner(t *testing.T) {
	committed, snapshot, call := resolverFixture(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	resolver := NewResolver(
		snapshotResolverFunc(func(context.Context, string) (target.TargetSnapshot, error) { return snapshot, nil }),
		planIdentityResolverFunc(func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error) {
			return principal, nil
		}),
		clusterOwnerResolverFunc(func(context.Context, string) (target.ClusterOwner, error) {
			// Same tenant, but the trusted catalog now reports a Team owner rather than
			// the Organization owner recorded in the immutable TargetSnapshot.
			return target.ClusterOwner{OrgID: "org-1", TeamID: "team-1"}, nil
		}),
		grantEvaluatorFunc(func(context.Context, authorization.GrantRequest) (authorization.GrantDecision, error) {
			t.Fatal("grant evaluator must not run after current Cluster Owner mismatch")
			return authorization.GrantDecision{}, nil
		}),
	)
	if _, _, _, err := resolver.ResolvePlanCall(context.Background(), committed, call); !errors.Is(err, ErrInvalidTargetSnapshot) {
		t.Fatalf("changed Cluster Owner must fail closed even when Plan Owner is unchanged: %v", err)
	}
}
func TestResolverRejectsUntrustedOrIncompleteTarget(t *testing.T) {
	basePlan, baseSnapshot, baseCall := resolverFixture(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	cases := map[string]struct {
		mutate func(*plan.Plan, *target.TargetSnapshot, *engine.ActionCall)
		rebind bool
	}{
		"snapshot digest mismatch": {mutate: func(_ *plan.Plan, _ *target.TargetSnapshot, c *engine.ActionCall) {
			c.Target.SnapshotDigest = plan.Digest([]byte("wrong"))
		}},
		"missing snapshot ref": {mutate: func(_ *plan.Plan, _ *target.TargetSnapshot, c *engine.ActionCall) { c.Target.SnapshotRef = "" }},
		"multiple targets": {mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			s.Targets = append(s.Targets, s.Targets[0])
		}},
		"snapshot ref mismatch": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) { s.ID = "other-snapshot" }},
		"target group revision mismatch": {rebind: true, mutate: func(p *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			p.Payload.Target.TargetGroupID = s.GroupID
			p.Payload.Target.TargetGroupRevision = s.GroupRevision + 1
		}},
		"wrong group": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			s.Targets[0].Identity.Group = "core"
		}},
		"wrong version": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			s.Targets[0].Identity.Version = "v2"
		}},
		"wrong kind": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			s.Targets[0].Identity.Kind = "StatefulSet"
		}},
		"wrong resource": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			s.Targets[0].Identity.Resource = "statefulsets"
		}},
		"missing uid": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) { s.Targets[0].Identity.UID = "" }},
		"missing namespace": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			s.Targets[0].Identity.Namespace = ""
		}},
		"missing name": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) { s.Targets[0].Identity.Name = "" }},
		"cluster mismatch": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			s.Targets[0].Identity.ClusterID = "other"
			s.Coverage[0].ClusterID = "other"
			s.Owners[0].ClusterID = "other"
		}},
		"snapshot owner mismatch": {rebind: true, mutate: func(_ *plan.Plan, s *target.TargetSnapshot, _ *engine.ActionCall) {
			other := target.OrganizationOwner("other-org")
			s.Owner = other
			s.Owners[0].Owner = other
		}},
		"local user": {mutate: func(_ *plan.Plan, _ *target.TargetSnapshot, c *engine.ActionCall) {
			c.Identity = plan.IdentityBinding{Kind: plan.IdentityBindingLocalUser, LocalUserID: "user-1", CredentialVersion: 1, ClusterID: "cluster-1"}
		}},
		"wrong action version": {mutate: func(_ *plan.Plan, _ *target.TargetSnapshot, c *engine.ActionCall) { c.Action.Version++ }},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			p, s, c := basePlan, baseSnapshot, baseCall
			tc.mutate(&p, &s, &c)
			if tc.rebind {
				rebindSnapshotForTest(t, &p, s, &c)
			}
			resolver := NewResolver(snapshotResolverFunc(func(context.Context, string) (target.TargetSnapshot, error) { return s, nil }), planIdentityResolverFunc(func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error) {
				return principal, nil
			}), resolverClusterOwner(), resolverGrantEvaluator())
			_, _, _, err := resolver.ResolvePlanCall(context.Background(), p, c)
			if err == nil {
				t.Fatal("invalid request accepted")
			}
		})
	}
}

func TestResolverRequiresSnapshotAndIdentityResolversD3(t *testing.T) {
	p, _, c := resolverFixture(t)
	if _, _, _, err := NewResolver(nil, nil, nil, nil).ResolvePlanCall(context.Background(), p, c); err == nil {
		t.Fatal("missing resolver accepted")
	}
	resolver := NewResolver(snapshotResolverFunc(func(context.Context, string) (target.TargetSnapshot, error) { return target.TargetSnapshot{}, nil }), nil, resolverClusterOwner(), resolverGrantEvaluator())
	if _, _, _, err := resolver.ResolvePlanCall(context.Background(), p, c); err == nil {
		t.Fatal("missing identity resolver accepted")
	}
}

func TestGrantDecisionMustMatchCommittedGrantAndDelegationRevisions(t *testing.T) {
	vector := plan.RevisionVector{Items: []plan.Revision{
		{Domain: "grant", Ref: "grant-1", Value: 3},
		{Domain: "delegation", Ref: "delegation-1", Value: 5},
	}}
	cases := []struct {
		name     string
		decision authorization.GrantDecision
		want     bool
	}{
		{name: "exact revisions", decision: authorization.GrantDecision{
			PrincipalRevision: 3, GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{3},
			DelegationID: "delegation-1", DelegationRevision: 5,
		}, want: true},
		{name: "changed principal revision", decision: authorization.GrantDecision{
			PrincipalRevision: 4, GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{3},
			DelegationID: "delegation-1", DelegationRevision: 5,
		}},
		{name: "updated Organization Grant", decision: authorization.GrantDecision{
			GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{4},
			DelegationID: "delegation-1", DelegationRevision: 5,
		}},
		{name: "new applicable Grant", decision: authorization.GrantDecision{
			GrantIDs: []string{"grant-1", "grant-2"}, GrantRevisions: []uint64{3, 1},
			DelegationID: "delegation-1", DelegationRevision: 5,
		}},
		{name: "revoked Grant", decision: authorization.GrantDecision{
			DelegationID: "delegation-1", DelegationRevision: 5,
		}},
		{name: "revoked Team delegation", decision: authorization.GrantDecision{
			GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{3},
		}},
		{name: "updated Team delegation", decision: authorization.GrantDecision{
			GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{3},
			DelegationID: "delegation-1", DelegationRevision: 6,
		}},
		{name: "new applicable Team delegation", decision: authorization.GrantDecision{
			GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{3},
			DelegationID: "delegation-2", DelegationRevision: 1,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := grantDecisionMatchesPlan(tc.decision, vector, 3); got != tc.want {
				t.Fatalf("grantDecisionMatchesPlan() = %t, want %t", got, tc.want)
			}
		})
	}
}

func TestResolverRequiresSnapshotAndIdentityResolvers(t *testing.T) {
	p, _, c := resolverFixture(t)
	if _, _, _, err := NewResolver(nil, nil, nil, nil).ResolvePlanCall(context.Background(), p, c); err == nil {
		t.Fatal("missing snapshot resolver accepted")
	}
	snapshots := snapshotResolverFunc(func(context.Context, string) (target.TargetSnapshot, error) { return target.TargetSnapshot{}, nil })
	identities := planIdentityResolverFunc(func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error) {
		return identity.PrincipalRef{}, nil
	})
	if _, _, _, err := NewResolver(snapshots, identities, nil, nil).ResolvePlanCall(context.Background(), p, c); !errors.Is(err, ErrNoClusterOwnerResolver) {
		t.Fatalf("missing cluster owner resolver accepted: %v", err)
	}
	owners := clusterOwnerResolverFunc(func(context.Context, string) (target.ClusterOwner, error) {
		return target.ClusterOwner{OrgID: "org-1"}, nil
	})
	if _, _, _, err := NewResolver(snapshots, identities, owners, nil).ResolvePlanCall(context.Background(), p, c); !errors.Is(err, ErrNoGrantEvaluator) {
		t.Fatalf("missing grant evaluator accepted: %v", err)
	}
}
