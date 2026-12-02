// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"testing"
	"time"
)

func committedPlan(t *testing.T) Plan {
	t.Helper()
	p := validPayload()
	d, err := PayloadDigest(p)
	if err != nil {
		t.Fatal(err)
	}
	return Plan{ID: "plan-1", Owner: OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}, Digest: d, Payload: p, CommittedAt: time.Now().UTC(), AuditEventID: "audit-1"}
}
func TestApprovalQuorumAndSeparationOfDuties(t *testing.T) {
	p := committedPlan(t)
	now := time.Now().UTC()
	event := ApprovalEvent{ID: "approval-1", AuditEventID: "audit-ap-1", PlanID: p.ID, PlanDigest: p.Digest, Owner: p.Owner, Approver: p.Payload.Provenance.Initiator, Decision: DecisionApprove,
		Scope: []string{}, TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision, Risk: p.Payload.Policy.Risk, OccurredAt: now}
	got, err := EffectiveApproval(p, []ApprovalEvent{event}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != ApprovalPending {
		t.Fatalf("initiator must not approve own Plan: %s", got.State)
	}
	event.ID = "approval-2"
	event.AuditEventID = "audit-ap-2"
	event.Approver = ActorRef{Kind: "user", ID: "reviewer"}
	got, err = EffectiveApproval(p, []ApprovalEvent{event}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.State != ApprovalApproved {
		t.Fatalf("expected approved, got %s", got.State)
	}
}
func TestApprovalRejectsWrongPlanDigest(t *testing.T) {
	p := committedPlan(t)
	e := ApprovalEvent{ID: "approval-1", AuditEventID: "audit-ap-1", PlanID: p.ID, PlanDigest: Digest([]byte("wrong")), Owner: p.Owner, Approver: ActorRef{Kind: "user", ID: "reviewer"},
		Decision: DecisionApprove, TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: 1, Risk: 10, OccurredAt: time.Now()}
	if _, err := EffectiveApproval(p, []ApprovalEvent{e}, time.Now()); err == nil {
		t.Fatal("expected digest mismatch")
	}
}

func TestEffectiveApprovalRequiresDurableAppendOrder(t *testing.T) {
	p := committedPlan(t)
	now := time.Now().UTC()
	approved := ApprovalEvent{ID: "approval-ordered", AuditEventID: "audit-ordered", PlanID: p.ID, PlanDigest: p.Digest, Owner: p.Owner,
		Approver: ActorRef{Kind: "user", ID: "reviewer"}, Decision: DecisionApprove, Scope: []string{},
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk, OccurredAt: now}
	revoked := ApprovalEvent{ID: "revoke-ordered", AuditEventID: "audit-revoke-ordered", PlanID: p.ID, PlanDigest: p.Digest, Owner: p.Owner,
		Approver: ActorRef{Kind: "user", ID: "owner"}, Decision: DecisionRevoke, RevokesEventID: approved.ID,
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk, OccurredAt: now.Add(time.Second)}
	got, err := EffectiveApproval(p, []ApprovalEvent{approved, revoked}, now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if got.State != ApprovalPending {
		t.Fatalf("revoked approval should no longer count: %s", got.State)
	}
	if _, err := EffectiveApproval(p, []ApprovalEvent{revoked, approved}, now.Add(2*time.Second)); err == nil {
		t.Fatal("out-of-order event list must be rejected")
	}
}

func TestEffectiveApprovalRejectsMultipleRevocationsOfOneApproval(t *testing.T) {
	p := committedPlan(t)
	now := time.Now().UTC()
	approved := ApprovalEvent{ID: "approval-once", AuditEventID: "audit-approval-once", PlanID: p.ID, PlanDigest: p.Digest, Owner: p.Owner,
		Approver: ActorRef{Kind: "user", ID: "reviewer"}, Decision: DecisionApprove, Scope: []string{},
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk, OccurredAt: now}
	first := ApprovalEvent{ID: "revoke-once-a", AuditEventID: "audit-revoke-once-a", PlanID: p.ID, PlanDigest: p.Digest, Owner: p.Owner,
		Approver: ActorRef{Kind: "user", ID: "owner"}, Decision: DecisionRevoke, RevokesEventID: approved.ID,
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk, OccurredAt: now.Add(time.Second)}
	second := first
	second.ID, second.AuditEventID = "revoke-once-b", "audit-revoke-once-b"
	second.OccurredAt = now.Add(2 * time.Second)
	if _, err := EffectiveApproval(p, []ApprovalEvent{approved, first, second}, now.Add(3*time.Second)); err == nil {
		t.Fatal("multiple revocations of the same approval must be rejected")
	}
}
