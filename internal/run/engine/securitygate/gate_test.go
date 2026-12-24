// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package securitygate_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
)

var owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}

func testPlan(t *testing.T, quorum uint16) plan.Plan {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "operation-1", Version: 1}, Actions: []plan.ActionInput{{
			Action: plan.ActionRef{ID: "action-1", Version: 1}, SchemaVersion: 1,
			CanonicalInputs: []byte(`{"cluster_id":"cluster-1","safe":true}`), InputDigest: plan.Digest([]byte("input")),
		}}},
		CatalogVersion: plan.Digest([]byte("catalog")),
		Target:         plan.TargetBinding{SnapshotRef: "snapshot-1", SnapshotDigest: plan.Digest([]byte("snapshot"))},
		Identities:     []plan.IdentityBinding{{PrincipalRef: "principal-1", PrincipalRevision: 1, CredentialBindingRef: "credential-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}},
		Provenance:     plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "creator"}, TriggerKind: "manual", CreatedAt: now},
		Revisions:      plan.RevisionVector{FenceDomain: "organization", FenceRevision: 1, Items: []plan.Revision{{Domain: "target", Ref: "snapshot-1", Value: 1}}},
		Policy:         plan.PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Approvals:      plan.ApprovalRequirements{Quorum: quorum},
		Expiry:         plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour)},
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{ID: "plan-1", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now, AuditEventID: "audit-plan-1"}
	if err := p.Validate(); err != nil {
		t.Fatalf("invalid test plan: %v", err)
	}
	return p
}

type approvals struct {
	events []plan.ApprovalEvent
	err    error
}

func (a approvals) ListApprovals(context.Context, plan.OwnerScope, string) ([]plan.ApprovalEvent, error) {
	return a.events, a.err
}

type allow map[plan.ActionRef]bool

func (a allow) Allowed(r plan.ActionRef) bool { return a[r] }

type harness struct {
	p      plan.Plan
	facts  error
	appr   approvals
	allow  allow
	now    time.Time
	factsC int
}

func (h *harness) gate(t *testing.T) *securitygate.Gate {
	t.Helper()
	g, err := securitygate.New(securitygate.Config{
		Facts:     securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error { h.factsC++; return h.facts }),
		Approvals: h.appr, Allowlist: h.allow, Clock: func() time.Time { return h.now },
	})
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func newHarness(t *testing.T, quorum uint16) *harness {
	p := testPlan(t, quorum)
	return &harness{p: p, allow: allow{plan.ActionRef{ID: "action-1", Version: 1}: true}, now: time.Now().UTC()}
}

func (h *harness) request() engine.SecurityRequest {
	ref := plan.ActionRef{ID: "action-1", Version: 1}
	return engine.SecurityRequest{
		Plan: h.p,
		Run: engine.Run{ID: "run-1", Owner: owner, PlanID: h.p.ID, PlanDigest: h.p.Digest,
			Initiator: h.p.Payload.Provenance.Initiator, Trigger: h.p.Payload.Provenance,
			RequestedBy: h.p.Payload.Provenance.Initiator, CreatedAt: h.p.CommittedAt},
		Step:   engine.Step{ID: "step-1", RunID: "run-1", Owner: owner, Action: ref},
		Action: engine.ActionContract{Action: ref, ReadOnly: true, SideEffectFree: true}, BeforeDispatch: true,
	}
}

func TestGateAllowsOnlyWhenEveryCheckPasses(t *testing.T) {
	h := newHarness(t, 0)
	d, err := h.gate(t).Revalidate(context.Background(), h.request())
	if err != nil || !d.Allowed || d.DecisionRef == "" || !d.ExpiresAt.After(d.CheckedAt) || d.ExpiresAt.Sub(d.CheckedAt) > time.Minute {
		t.Fatalf("decision %+v err %v", d, err)
	}
	if h.factsC != 1 {
		t.Fatalf("durable facts must be revalidated on every call, got %d", h.factsC)
	}
}

func TestGateRequiresDedicatedFactsForScheduledRequester(t *testing.T) {
	h := newHarness(t, 0)
	req := h.request()
	req.Run.RequestedBy = plan.ActorRef{Kind: "scheduler", ID: "desktop"}
	req.Run.CorrelationRef = "schedule-1"
	_, err := h.gate(t).Revalidate(context.Background(), req)
	if !errors.Is(err, engine.ErrBlocked) {
		t.Fatalf("scheduler without dedicated facts: %v", err)
	}
	if h.factsC != 0 {
		t.Fatalf("ordinary fact path was called for scheduler: %d", h.factsC)
	}
}

func TestGateFailsClosed(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(h *harness, r *engine.SecurityRequest)
		want   error
	}{
		{"durable facts stale", func(h *harness, _ *engine.SecurityRequest) { h.facts = plan.ErrConflict }, engine.ErrBlocked},
		{"durable facts unavailable", func(h *harness, _ *engine.SecurityRequest) { h.facts = plan.ErrUnavailable }, engine.ErrBlocked},
		{"approval store unavailable", func(h *harness, _ *engine.SecurityRequest) { h.appr.err = errors.New("db down") }, engine.ErrBlocked},
		{"approval required but absent", func(h *harness, r *engine.SecurityRequest) {
			h.p = testPlan(t, 1)
			r.Plan = h.p
			r.Run.PlanID, r.Run.PlanDigest = h.p.ID, h.p.Digest
		}, engine.ErrBlocked},
		{"action not allowlisted", func(h *harness, _ *engine.SecurityRequest) { h.allow = allow{} }, engine.ErrUnsafeAction},
		{"action not read-only", func(_ *harness, r *engine.SecurityRequest) { r.Action.ReadOnly = false }, engine.ErrUnsafeAction},
		{"action has side effects", func(_ *harness, r *engine.SecurityRequest) { r.Action.SideEffectFree = false }, engine.ErrUnsafeAction},
		{"step action differs from contract", func(_ *harness, r *engine.SecurityRequest) { r.Action.Action.Version = 2 }, engine.ErrUnsafeAction},
		{"plan digest mismatch", func(_ *harness, r *engine.SecurityRequest) { r.Run.PlanDigest = "sha256:other" }, engine.ErrIntegrity},
		{"plan id mismatch", func(_ *harness, r *engine.SecurityRequest) { r.Run.PlanID = "plan-2" }, engine.ErrIntegrity},
		{"run owner mismatch", func(_ *harness, r *engine.SecurityRequest) {
			r.Run.Owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-2"}
		}, engine.ErrIntegrity},
		{"step owner mismatch", func(_ *harness, r *engine.SecurityRequest) {
			r.Step.Owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-2"}
		}, engine.ErrIntegrity},
		{"step belongs to another run", func(_ *harness, r *engine.SecurityRequest) { r.Step.RunID = "run-2" }, engine.ErrIntegrity},
		{"plan expired", func(h *harness, _ *engine.SecurityRequest) {
			h.now = h.p.Payload.Expiry.CommitExpiresAt.Add(time.Second)
		}, engine.ErrBlocked},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, 0)
			r := h.request()
			tc.mutate(h, &r)
			d, err := h.gate(t).Revalidate(context.Background(), r)
			if !errors.Is(err, tc.want) || d.Allowed || d.DecisionRef != "" {
				t.Fatalf("want %v with no decision, got %+v %v", tc.want, d, err)
			}
		})
	}
}

func TestGateRequiresPlanBoundKubernetesRBACReviewerForScale(t *testing.T) {
	h := newHarness(t, 1)
	p := h.p
	action := plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion}
	p.Payload.Operation.Actions[0].Action = action
	p.Payload.Operation.Actions[0].CanonicalInputs = []byte(`{"expectedReplicas":2,"replicas":3}`)
	p.Payload.Identities[0].CredentialVersion = 1
	p.Payload.Approvals.RequireApproverDistinctFromInitiator = true
	policyRef := plan.PolicyFactRef{Ref: "policy-1", Revision: 1}
	p.Payload.Policy = plan.PolicyDecision{
		Version: plan.PolicyDecisionVersion, Policies: []plan.PolicyFactRef{policyRef},
		Decision: string(autonomy.Assisted), Allowed: true, MutatingAllowed: true, Risk: 10,
		Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 100},
		ActionDecisions: []plan.ActionPolicyDecision{{
			Action: action, Decision: string(autonomy.Assisted), Allowed: true, MutatingAllowed: true, Risk: 10,
			Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 100},
			Policies:  []plan.PolicyFactRef{policyRef},
		}},
	}
	digest, err := plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	p.Digest = digest
	if err := p.Validate(); err != nil {
		t.Fatalf("scale plan: %v", err)
	}
	h.p = p
	h.now = p.CommittedAt.Add(time.Minute)
	h.allow = allow{action: true}
	scaleApproval := approvalEvent(p, "scale-approval", plan.DecisionApprove, "", p.CommittedAt.Add(time.Second))
	scaleApproval.PolicyRef, scaleApproval.PolicyRevision = "", 0
	scaleApproval.PolicyDecisionVersion = plan.PolicyDecisionVersion
	scaleApproval.PolicyDecisionDigest, err = plan.PolicyDecisionDigest(p.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	h.appr.events = []plan.ApprovalEvent{scaleApproval}
	r := h.request()
	r.Plan = p
	r.Run.PlanID, r.Run.PlanDigest = p.ID, p.Digest
	r.Run.Initiator, r.Run.Trigger = p.Payload.Provenance.Initiator, p.Payload.Provenance
	r.Run.RequestedBy, r.Run.CreatedAt = p.Payload.Provenance.Initiator, p.CommittedAt
	r.Step.Action, r.Step.ClusterID, r.Step.IdentityBindingRef = action, "cluster-1", "credential-1"
	r.Action = engine.ActionContract{Action: action, RequiresPreflight: true}

	decision, err := h.gate(t).Revalidate(context.Background(), r)
	if !errors.Is(err, engine.ErrPlanBoundRBACUnavailable) || decision.Allowed || decision.DecisionRef != "" {
		t.Fatalf("scale must fail closed without Plan-bound RBAC reviewer: %+v %v", decision, err)
	}
}

func TestGateDoesNotValidateFactsWhenCheaperChecksFail(t *testing.T) {
	h := newHarness(t, 0)
	h.allow = allow{}
	if _, err := h.gate(t).Revalidate(context.Background(), h.request()); err == nil || h.factsC != 0 {
		t.Fatalf("err=%v factsCalls=%d", err, h.factsC)
	}
}

func TestGateCancelledContextDoesNotAllow(t *testing.T) {
	h := newHarness(t, 0)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if d, err := h.gate(t).Revalidate(ctx, h.request()); err == nil || d.Allowed {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestNewRejectsMissingDependencies(t *testing.T) {
	ok := securitygate.Config{
		Facts:     securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error { return nil }),
		Approvals: approvals{}, Allowlist: allow{}, Clock: time.Now,
	}
	for name, mutate := range map[string]func(*securitygate.Config){
		"facts":     func(c *securitygate.Config) { c.Facts = nil },
		"approvals": func(c *securitygate.Config) { c.Approvals = nil },
		"allowlist": func(c *securitygate.Config) { c.Allowlist = nil },
		"clock":     func(c *securitygate.Config) { c.Clock = nil },
		"long ttl":  func(c *securitygate.Config) { c.DecisionTTL = 2 * time.Minute },
		"neg ttl":   func(c *securitygate.Config) { c.DecisionTTL = -time.Second },
	} {
		c := ok
		mutate(&c)
		if g, err := securitygate.New(c); err == nil || g != nil {
			t.Fatalf("%s: a gate must not be built without every production dependency", name)
		}
	}
	if _, err := securitygate.New(ok); err != nil {
		t.Fatal(err)
	}
	if _, err := securitygate.WebFacts(nil); err == nil {
		t.Fatal("nil Web facts source must be rejected")
	}
	if _, err := securitygate.DesktopFacts(nil); err == nil {
		t.Fatal("nil Desktop revision validator must be rejected")
	}
}

func approvalEvent(p plan.Plan, id string, decision plan.ApprovalDecision, revokes string, at time.Time) plan.ApprovalEvent {
	return plan.ApprovalEvent{
		ID: id, AuditEventID: "audit-" + id, PlanID: p.ID, PlanDigest: p.Digest, Owner: owner,
		Approver: plan.ActorRef{Kind: "user", ID: "approver"}, Decision: decision, Scope: []string{},
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef,
		PolicyRevision: p.Payload.Policy.PolicyRevision, Risk: p.Payload.Policy.Risk, OccurredAt: at, RevokesEventID: revokes,
	}
}

func TestGateRequiresApprovalBoundToTheExactPlan(t *testing.T) {
	h := newHarness(t, 1)
	r := h.request()
	at := h.now.Add(-time.Minute)

	h.appr.events = []plan.ApprovalEvent{approvalEvent(h.p, "approval-1", plan.DecisionApprove, "", at)}
	if d, err := h.gate(t).Revalidate(context.Background(), r); err != nil || !d.Allowed {
		t.Fatalf("approved Plan must pass: %+v %v", d, err)
	}

	// An approval of a different Plan digest must not satisfy this Plan.
	other := h.p
	other.Digest = plan.Digest([]byte("another plan"))
	h.appr.events = []plan.ApprovalEvent{approvalEvent(other, "approval-2", plan.DecisionApprove, "", at)}
	if d, err := h.gate(t).Revalidate(context.Background(), r); err == nil || d.Allowed {
		t.Fatalf("approval bound to another Plan digest was accepted: %+v %v", d, err)
	}

	// A revoked approval no longer authorizes execution.
	h.appr.events = []plan.ApprovalEvent{
		approvalEvent(h.p, "approval-1", plan.DecisionApprove, "", at),
		approvalEvent(h.p, "revoke-1", plan.DecisionRevoke, "approval-1", at.Add(time.Second)),
	}
	if d, err := h.gate(t).Revalidate(context.Background(), r); !errors.Is(err, engine.ErrBlocked) || d.Allowed {
		t.Fatalf("revoked approval must block: %+v %v", d, err)
	}
}
