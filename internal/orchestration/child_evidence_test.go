// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
)

type childTestTargets struct{ snapshot target.TargetSnapshot }

func (s *childTestTargets) GetSnapshot(context.Context, target.Actor, string) (target.TargetSnapshot, error) {
	return s.snapshot, nil
}

type childTestOwners struct{ owner target.ClusterOwner }

func (s *childTestOwners) ResolveClusterOwner(context.Context, string) (target.ClusterOwner, error) {
	return s.owner, nil
}

type childTestIdentity struct {
	binding   plan.IdentityBinding
	principal identity.PrincipalRef
}

func (s *childTestIdentity) ResolvePlanIdentity(_ context.Context, _ plan.OwnerScope, b plan.IdentityBinding) (identity.PrincipalRef, error) {
	if b != s.binding {
		return identity.PrincipalRef{}, ErrInvalid
	}
	return s.principal, nil
}

type childTestGrants struct {
	decision    authorization.GrantDecision
	principalID string
	clusterID   string
	uid         string
}

func (s *childTestGrants) EvaluateKubronGrant(_ context.Context, r authorization.GrantRequest) (authorization.GrantDecision, error) {
	principalID, clusterID, uid := s.principalID, s.clusterID, s.uid
	if principalID == "" {
		principalID = "svc"
	}
	if clusterID == "" {
		clusterID = "cluster-a"
	}
	if uid == "" {
		uid = "uid-a"
	}
	if r.Principal.ID != principalID || r.Target.ClusterID != clusterID || r.Target.UID != uid {
		return authorization.GrantDecision{}, ErrInvalid
	}
	return s.decision, nil
}

type childTestFacts struct{ facts plan.TrustedPlanFacts }

func (s *childTestFacts) ResolvePlanFacts(context.Context, plan.OwnerScope, plan.ActorRef, plan.TargetSelection, plan.OperationPayload) (plan.TrustedPlanFacts, error) {
	return s.facts, nil
}

func childEvidenceFixture(t *testing.T) (*CommittedChildPlans, ChildRunRequest, plan.OwnerScope, plan.Payload, *childTestFacts, *childTestIdentity, *childTestGrants, *childTestTargets) {
	t.Helper()
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org", TeamID: "team-b"}
	groupOwner := target.TeamOwner("org", "team-b")
	clusterOwner := target.TeamOwner("org", "team-b")
	actor := plan.ActorRef{Kind: "user", ID: "user-a"}
	snap := target.TargetSnapshot{
		ID: "snapshot-a", GroupID: "group-a", GroupRevision: 1, Owner: groupOwner,
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: actor.ID}, ResolvedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC),
		Owners:   []target.OwnerObservation{{ClusterID: "cluster-a", Owner: clusterOwner}},
		Coverage: []target.ClusterCoverage{{ClusterID: "cluster-a", Outcome: target.OutcomeComplete, Targets: 1}},
		Targets:  []target.ResolvedTarget{{Identity: target.TargetIdentity{ClusterID: "cluster-a", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid-a"}, ResourceVersion: "1"}},
	}
	raw, err := json.Marshal(snap.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	binding := plan.IdentityBinding{Kind: plan.IdentityBindingTechnical, PrincipalRef: "selector", PrincipalRevision: 2, CredentialBindingRef: "binding-a", CredentialBindingRevision: 3, CredentialVersion: 4, ClusterID: "cluster-a"}
	policy := plan.PolicyDecision{PolicyRef: "policy-a", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10}
	payload := plan.Payload{
		Target:     plan.TargetBinding{SnapshotRef: snap.ID, SnapshotDigest: plan.Digest(raw), TargetGroupID: snap.GroupID, TargetGroupRevision: 1},
		Identities: []plan.IdentityBinding{binding}, Provenance: plan.Provenance{Initiator: actor},
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "op", Version: 1}, Actions: []plan.ActionInput{{Action: plan.ActionRef{ID: "action", Version: 1}}}},
		Revisions: plan.RevisionVector{FenceDomain: "organization", FenceRevision: 1, Items: []plan.Revision{{Domain: "grant", Ref: "grant-a", Value: 2}, {Domain: "delegation", Ref: "delegation-b", Value: 3}}},
		Policy:    policy,
	}
	facts := &childTestFacts{plan.TrustedPlanFacts{Owner: owner, Target: payload.Target, Identities: []plan.IdentityBinding{binding}, Revisions: payload.Revisions, Policy: policy}}
	ids := &childTestIdentity{binding: binding, principal: identity.PrincipalRef{Kind: identity.PrincipalService, ID: "svc", OrgID: "org"}}
	grants := &childTestGrants{decision: authorization.GrantDecision{Granted: true, PrincipalRevision: 2, GrantIDs: []string{"grant-a"}, GrantRevisions: []uint64{2}, DelegationID: "delegation-b", DelegationRevision: 3}}
	targets := &childTestTargets{snap}
	service := &CommittedChildPlans{Targets: targets, Owners: &childTestOwners{target.ClusterOwner{OrgID: "org", TeamID: "team-b"}}, Identities: ids, Grants: grants, Facts: facts}
	return service, ChildRunRequest{Slot: Slot{ClusterID: "cluster-a", Owner: owner, Target: &snap.Targets[0].Identity}}, owner, payload, facts, ids, grants, targets
}

func TestChildEvidenceIsolation(t *testing.T) {
	s, req, owner, p, _, _, _, _ := childEvidenceFixture(t)
	if err := s.validatePayload(context.Background(), req, owner, p); err != nil {
		t.Fatalf("valid cross-team evidence: %v", err)
	}
	cases := map[string]func(*ChildRunRequest, *plan.Payload, *childTestFacts, *childTestIdentity, *childTestGrants, *childTestTargets){
		"target substitution": func(r *ChildRunRequest, _ *plan.Payload, _ *childTestFacts, _ *childTestIdentity, _ *childTestGrants, _ *childTestTargets) {
			other := *r.Slot.Target
			other.UID = "other-uid"
			r.Slot.Target = &other
		},
		"cluster substitution": func(r *ChildRunRequest, _ *plan.Payload, _ *childTestFacts, _ *childTestIdentity, _ *childTestGrants, _ *childTestTargets) {
			r.Slot.ClusterID = "cluster-b"
		},
		"identity inheritance": func(_ *ChildRunRequest, p *plan.Payload, _ *childTestFacts, _ *childTestIdentity, _ *childTestGrants, _ *childTestTargets) {
			p.Identities[0].Kind = plan.IdentityBindingLocalUser
		},
		"credential rotation": func(_ *ChildRunRequest, _ *plan.Payload, f *childTestFacts, _ *childTestIdentity, _ *childTestGrants, _ *childTestTargets) {
			f.facts.Identities = append([]plan.IdentityBinding(nil), f.facts.Identities...)
			f.facts.Identities[0].CredentialVersion++
		},
		"binding revoked": func(_ *ChildRunRequest, _ *plan.Payload, _ *childTestFacts, i *childTestIdentity, _ *childTestGrants, _ *childTestTargets) {
			i.binding.CredentialBindingRevision++
		},
		"delegation revoked": func(_ *ChildRunRequest, _ *plan.Payload, _ *childTestFacts, _ *childTestIdentity, g *childTestGrants, _ *childTestTargets) {
			g.decision.Granted = false
		},
		"delegation missing": func(_ *ChildRunRequest, _ *plan.Payload, _ *childTestFacts, _ *childTestIdentity, g *childTestGrants, _ *childTestTargets) {
			g.decision.DelegationID = ""
			g.decision.DelegationRevision = 0
		},
		"policy changed": func(_ *ChildRunRequest, _ *plan.Payload, f *childTestFacts, _ *childTestIdentity, _ *childTestGrants, _ *childTestTargets) {
			f.facts.Policy.PolicyRevision++
		},
		"target changed": func(_ *ChildRunRequest, _ *plan.Payload, _ *childTestFacts, _ *childTestIdentity, _ *childTestGrants, s *childTestTargets) {
			s.snapshot.Targets[0].Identity.UID = "other"
		},
		"multiple clusters": func(_ *ChildRunRequest, _ *plan.Payload, _ *childTestFacts, _ *childTestIdentity, _ *childTestGrants, s *childTestTargets) {
			s.snapshot.Coverage = append(s.snapshot.Coverage, target.ClusterCoverage{ClusterID: "cluster-b", Outcome: target.OutcomeComplete, Targets: 1})
			s.snapshot.Owners = append(s.snapshot.Owners, target.OwnerObservation{ClusterID: "cluster-b", Owner: target.TeamOwner("org", "team-b")})
			other := s.snapshot.Targets[0]
			other.Identity.ClusterID = "cluster-b"
			other.Identity.UID = "uid-b"
			s.snapshot.Targets = append(s.snapshot.Targets, other)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s, req, owner, p, f, i, g, targets := childEvidenceFixture(t)
			mutate(&req, &p, f, i, g, targets)
			if err := s.validatePayload(context.Background(), req, owner, p); err == nil {
				t.Fatal("changed evidence accepted")
			}
		})
	}
}

func TestChildEvidenceKeepsClusterIdentitiesIndependent(t *testing.T) {
	a, ra, ownerA, pa, _, _, _, _ := childEvidenceFixture(t)
	b, rb, ownerB, pb, fb, ib, gb, tb := childEvidenceFixture(t)
	ownerB.TeamID = "team-c"
	rb.Slot.Owner = ownerB
	fb.facts.Owner = ownerB
	tb.snapshot.Owner = target.TeamOwner("org", "team-c")
	tb.snapshot.Owners[0].Owner = tb.snapshot.Owner
	b.Owners = &childTestOwners{target.ClusterOwner{OrgID: "org", TeamID: "team-c"}}
	gb.decision.DelegationID = "delegation-c"
	pb.Revisions.Items[1].Ref = "delegation-c"
	rb.Slot.ClusterID = "cluster-b"
	tb.snapshot.Owners[0].ClusterID = "cluster-b"
	tb.snapshot.Coverage[0].ClusterID = "cluster-b"
	tb.snapshot.Targets[0].Identity.ClusterID = "cluster-b"
	tb.snapshot.Targets[0].Identity.UID = "uid-b"
	raw, err := json.Marshal(tb.snapshot.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	pb.Target.SnapshotDigest = plan.Digest(raw)
	pb.Identities[0].ClusterID = "cluster-b"
	pb.Identities[0].PrincipalRef = "selector-b"
	pb.Identities[0].CredentialBindingRef = "binding-b"
	pb.Identities[0].CredentialVersion = 8
	ib.binding = pb.Identities[0]
	ib.principal.ID = "svc-b"
	gb.principalID, gb.clusterID, gb.uid = "svc-b", "cluster-b", "uid-b"
	fb.facts.Target = pb.Target
	fb.facts.Identities = pb.Identities
	if err := a.validatePayload(context.Background(), ra, ownerA, pa); err != nil {
		t.Fatal(err)
	}
	if err := b.validatePayload(context.Background(), rb, ownerB, pb); err != nil {
		t.Fatal(err)
	}
	inherited := pb
	inherited.Identities = append([]plan.IdentityBinding(nil), pb.Identities...)
	inherited.Identities[0] = pa.Identities[0]
	if err := b.validatePayload(context.Background(), rb, ownerB, inherited); err == nil {
		t.Fatal("identity inherited from another cluster")
	}
}

func TestChildScaleRejectsMultipleObjectsInOneCluster(t *testing.T) {
	s, req, owner, payload, _, _, _, targets := childEvidenceFixture(t)
	second := targets.snapshot.Targets[0]
	second.Identity.Name = "other"
	second.Identity.UID = "uid-other"
	targets.snapshot.Targets = append(targets.snapshot.Targets, second)
	targets.snapshot.Coverage[0].Targets = 2
	if err := targets.snapshot.Validate(); err != nil {
		t.Fatalf("multi-object snapshot should be valid in the target domain: %v", err)
	}
	raw, err := json.Marshal(targets.snapshot.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	payload.Target.SnapshotDigest = plan.Digest(raw)
	if err := s.validateBindings(context.Background(), req, owner, payload); err == nil {
		t.Fatal("Scale accepted multiple objects")
	}
}

func TestChildCredentialChangesRequireNewPlanDigest(t *testing.T) {
	_, _, _, payload, _, _, _, _ := childEvidenceFixture(t)
	payload.CanonicalizationVersion = plan.CanonicalizationVersion
	payload.CatalogVersion = plan.Digest([]byte("catalog"))
	payload.Operation.Actions[0].SchemaVersion = 1
	payload.Operation.Actions[0].CanonicalInputs = json.RawMessage("{}")
	payload.Operation.Actions[0].InputDigest = plan.Digest([]byte("input"))
	payload.Provenance.TriggerKind = "user"
	payload.Provenance.CreatedAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	payload.Expiry.CommitExpiresAt = payload.Provenance.CreatedAt.Add(time.Hour)
	original, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	changed := payload
	changed.Identities = append([]plan.IdentityBinding(nil), payload.Identities...)
	changed.Identities[0].CredentialVersion++
	rotated, err := plan.PayloadDigest(changed)
	if err != nil {
		t.Fatal(err)
	}
	again, err := plan.PayloadDigest(payload)
	if err != nil || original != again || original == rotated {
		t.Fatal("credential rotation must produce a new digest without changing the original")
	}
}
