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

var scaleAction = plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion}

type evidenceSource struct {
	ev    securitygate.AutonomousEvidence
	err   error
	calls int
	last  securitygate.AutonomousEvidenceRequest
}

func (s *evidenceSource) ResolveAutonomousEvidence(_ context.Context, r securitygate.AutonomousEvidenceRequest) (securitygate.AutonomousEvidence, error) {
	s.calls++
	s.last = r
	return s.ev, s.err
}

type rbac struct {
	mutate func(*engine.PlanBoundKubernetesRBACReview)
	err    error
	calls  int
}

func (r *rbac) ReviewPlanBoundKubernetesRBAC(_ context.Context, q engine.PlanBoundKubernetesRBACRequest) (engine.PlanBoundKubernetesRBACReview, error) {
	r.calls++
	if r.err != nil {
		return engine.PlanBoundKubernetesRBACReview{}, r.err
	}
	id := q.Identity
	review := engine.PlanBoundKubernetesRBACReview{Owner: q.Owner, PlanID: q.PlanID, PlanDigest: q.PlanDigest, Action: q.Action,
		ClusterID: id.ClusterID, PrincipalRef: id.PrincipalRef, PrincipalRevision: id.PrincipalRevision,
		CredentialBindingRef: id.CredentialBindingRef, CredentialBindingRevision: id.CredentialBindingRevision, CredentialVersion: id.CredentialVersion,
		TargetSnapshotRef: q.Target.SnapshotRef, TargetSnapshotDigest: q.Target.SnapshotDigest,
		Target:      engine.KubernetesTargetIdentity{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"},
		TargetCount: 1, AllAllowed: true}
	for _, perm := range engine.RequiredDeploymentScalePermissions("prod") {
		review.Checks = append(review.Checks, engine.KubernetesPermissionCheck{Permission: perm, Allowed: true})
	}
	if r.mutate != nil {
		r.mutate(&review)
	}
	return review, nil
}

type autoHarness struct {
	p        plan.Plan
	now      time.Time
	events   []plan.ApprovalEvent
	evidence *evidenceSource
	rbac     *rbac
	facts    int
}

func newAutoHarness(t *testing.T) *autoHarness {
	t.Helper()
	p := testPlan(t, 1)
	pl := p.Payload
	pl.Operation.Actions[0].Action = scaleAction
	pl.Operation.Actions[0].CanonicalInputs = []byte(`{"expectedReplicas":2,"replicas":3}`)
	pl.Identities[0] = plan.IdentityBinding{
		Kind: plan.IdentityBindingTechnical, PrincipalRef: "c2VydmljZQBzcmMtMQ", PrincipalRevision: 4,
		CredentialBindingRef: "source-binding", CredentialBindingRevision: 2,
		CredentialVersion: 1, ClusterID: pl.Identities[0].ClusterID,
	}
	pl.Approvals.RequireApproverDistinctFromInitiator = true
	created := pl.Provenance.CreatedAt
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	rule := autonomy.BudgetRule{SchemaVersion: 1, ID: "rule-a", Owner: owner,
		Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Dimension: autonomy.BudgetActionAttempts, Limit: 3, Revision: 1, Lifecycle: autonomy.Active,
		Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, PolicyRef: "policy-1", PolicyRevision: 1,
		Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "u1", UpdatedByKind: "user", UpdatedByID: "u1", CreatedAt: created, UpdatedAt: created}}
	effective := &autonomy.EffectiveConstraints{Mode: autonomy.Autonomous, MaxRisk: 100, BudgetRules: []autonomy.BudgetRule{rule}}
	pl.Provenance = plan.Provenance{Initiator: plan.ActorRef{Kind: "service", ID: "proc-1"}, TriggerKind: plan.TriggerKindAutonomous,
		TriggerRef: "trg-1", CreatedAt: created}
	pl.Policy = plan.PolicyDecision{Version: plan.PolicyDecisionVersion, Decision: string(autonomy.Autonomous), Allowed: true, MutatingAllowed: true,
		Risk: 10, Effective: effective, Policies: []plan.PolicyFactRef{{Ref: "policy-1", Revision: 1}},
		ActionDecisions: []plan.ActionPolicyDecision{{Action: scaleAction, Decision: string(autonomy.Autonomous), Allowed: true, MutatingAllowed: true,
			Risk: 10, Effective: effective}}}
	target := autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
		APIResource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"}
	dg := func(s string) string { return plan.Digest([]byte(s)) }
	pl.Autonomous = &plan.AutonomousProvenance{SchemaVersion: plan.AutonomousProvenanceVersion,
		Source:                  plan.SourceProvenance{ID: "src-1", Type: "webhook", OrganizationID: "org-1", Revision: 4, MappingDigest: dg("m")},
		Trigger:                 plan.TriggerProvenance{ID: "trg-1", EventType: "alert", EventVersion: 1, ObservedAt: created, CorrelationID: "corr-1", PayloadDigest: dg("e")},
		SourcePrincipal:         plan.PrincipalProvenance{Kind: "service", ID: "src-1", Revision: 4},
		ProcessorPrincipal:      plan.PrincipalProvenance{Kind: "service", ID: "proc-1", Revision: 2},
		ProcessingAuthorization: plan.ProcessingAuthorizationProvenance{OperationID: "phase6.autonomous", ActionID: "receipt.process", PrincipalRevision: 2, Grants: []plan.AuthorizationRevision{{ID: "grant-processing", Revision: 1}}},
		Receipt:                 plan.ReceiptProvenance{ID: "rcpt-1", Digest: dg("r"), State: "processing", FencingEpoch: 9},
		DeploymentID:            "deploy-1", Target: target, Action: scaleAction, ActionInputDigest: pl.Operation.Actions[0].InputDigest,
		Budgets: []plan.BudgetProvenance{{RuleID: "rule-a", Revision: 1, Dimension: string(autonomy.BudgetActionAttempts), Limit: 3}},
		Rollout: &plan.RolloutProvenance{ID: "roll-1", Revision: 6, Stage: "canary", Target: target}}
	digest, err := plan.PayloadDigest(pl)
	if err != nil {
		t.Fatalf("autonomous payload: %v", err)
	}
	p.Payload, p.Digest = pl, digest
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	now := p.CommittedAt.Add(time.Minute)
	a := pl.Autonomous
	h := &autoHarness{p: p, now: now, rbac: &rbac{}}
	h.evidence = &evidenceSource{ev: securitygate.AutonomousEvidence{
		CheckedAt: now, DeploymentID: "deploy-1", ClusterOwned: true,
		SourceID: "src-1", SourceType: "webhook", SourceEnabled: true, SourceRevision: 4, MappingDigest: a.Source.MappingDigest,
		ReceiptID: "rcpt-1", ReceiptDigest: a.Receipt.Digest, ReceiptState: "processing", ReceiptLeaseUntil: now.Add(time.Minute), FencingEpoch: 9,
		Processor: a.ProcessorPrincipal, ProcessorAuthorized: true,
		Target: target, TargetOwned: true, PreconditionsCheckedAt: now,
		Budgets: append([]plan.BudgetProvenance(nil), a.Budgets...), Rollout: &securitygate.RolloutEvidence{RolloutProvenance: *a.Rollout},
		PrincipalRef: "c2VydmljZQBzcmMtMQ", PrincipalRevision: 4, CredentialBindingRef: "source-binding", CredentialBindingRevision: 2,
	}}
	approval := approvalEvent(p, "auto-approval", plan.DecisionApprove, "", p.CommittedAt.Add(time.Second))
	approval.PolicyRef, approval.PolicyRevision = "", 0
	approval.PolicyDecisionVersion = plan.PolicyDecisionVersion
	approval.PolicyDecisionDigest, err = plan.PolicyDecisionDigest(pl.Policy)
	if err != nil {
		t.Fatal(err)
	}
	h.events = []plan.ApprovalEvent{approval}
	return h
}

func (h *autoHarness) gate(t *testing.T, mutate func(*securitygate.Config)) *securitygate.Gate {
	t.Helper()
	cfg := securitygate.Config{
		Facts:     securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error { h.facts++; return nil }),
		Approvals: approvals{events: h.events}, Allowlist: allow{scaleAction: true}, Clock: func() time.Time { return h.now },
		KubernetesRBAC: h.rbac, Autonomous: h.evidence,
	}
	if mutate != nil {
		mutate(&cfg)
	}
	g, err := securitygate.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

func (h *autoHarness) request() engine.SecurityRequest {
	pr := h.p.Payload.Provenance
	return engine.SecurityRequest{Plan: h.p,
		Run: engine.Run{ID: "run-1", Owner: owner, PlanID: h.p.ID, PlanDigest: h.p.Digest, Initiator: pr.Initiator, Trigger: pr,
			RequestedBy: pr.Initiator, CreatedAt: h.p.CommittedAt},
		Step:   engine.Step{ID: "step-1", RunID: "run-1", Owner: owner, Action: scaleAction, ClusterID: "cluster-1", IdentityBindingRef: "source-binding"},
		Action: engine.ActionContract{Action: scaleAction, RequiresPreflight: true}, BeforeDispatch: true}
}

func TestAutonomousGateAllowsOnlyWithExactFreshEvidence(t *testing.T) {
	h := newAutoHarness(t)
	d, err := h.gate(t, nil).Revalidate(context.Background(), h.request())
	if err != nil || !d.Allowed || d.DecisionRef == "" {
		t.Fatalf("valid autonomous request: %+v %v", d, err)
	}
	if h.evidence.calls != 1 || h.facts != 1 || h.rbac.calls != 1 {
		t.Fatalf("every source must be consulted on every call: evidence=%d facts=%d rbac=%d", h.evidence.calls, h.facts, h.rbac.calls)
	}
	if h.evidence.last.Action != scaleAction || h.evidence.last.ClusterID != "cluster-1" || h.evidence.last.RunID != "run-1" {
		t.Fatalf("evidence must be requested for the exact Step: %+v", h.evidence.last)
	}
}

func TestAutonomousGateAllowsReceiptTakeoverAndCompletedHandoff(t *testing.T) {
	for name, mutate := range map[string]func(*autoHarness){
		"processing after takeover": func(h *autoHarness) { h.evidence.ev.FencingEpoch = 10 },
		"completed handoff": func(h *autoHarness) {
			h.evidence.ev.ReceiptState = "completed"
			h.evidence.ev.ReceiptLeaseUntil = time.Time{}
			h.evidence.ev.ReceiptPlanID = h.p.ID
			h.evidence.ev.ReceiptPlanDigest = h.p.Digest
			h.evidence.ev.ReceiptRunID = "run-1"
			h.evidence.ev.FencingEpoch = 10
		},
	} {
		t.Run(name, func(t *testing.T) {
			h := newAutoHarness(t)
			mutate(h)
			d, err := h.gate(t, nil).Revalidate(context.Background(), h.request())
			if err != nil || !d.Allowed {
				t.Fatalf("valid receipt lifecycle evidence must allow dispatch: %+v %v", d, err)
			}
		})
	}
}

func TestAutonomousGateFailsClosed(t *testing.T) {
	cases := map[string]func(h *autoHarness, r *engine.SecurityRequest){
		"evidence unavailable":      func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.err = errors.New("provider down") },
		"evidence stale":            func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.CheckedAt = h.now.Add(-time.Minute) },
		"evidence timestamp absent": func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.CheckedAt = time.Time{} },
		"evidence from the future":  func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.CheckedAt = h.now.Add(time.Hour) },
		"preconditions stale": func(h *autoHarness, _ *engine.SecurityRequest) {
			h.evidence.ev.PreconditionsCheckedAt = h.now.Add(-time.Hour)
		},
		"cluster not owned":     func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.ClusterOwned = false },
		"other deployment":      func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.DeploymentID = "deploy-2" },
		"source disabled":       func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.SourceEnabled = false },
		"source revision moved": func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.SourceRevision++ },
		"mapping changed": func(h *autoHarness, _ *engine.SecurityRequest) {
			h.evidence.ev.MappingDigest = plan.Digest([]byte("x"))
		},
		"receipt accepted": func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.ReceiptState = "accepted" },
		"completed receipt wrong run": func(h *autoHarness, _ *engine.SecurityRequest) {
			h.evidence.ev.ReceiptState = "completed"
			h.evidence.ev.ReceiptLeaseUntil = time.Time{}
			h.evidence.ev.ReceiptPlanID = h.p.ID
			h.evidence.ev.ReceiptPlanDigest = h.p.Digest
			h.evidence.ev.ReceiptRunID = "run-other"
		},
		"receipt lease expired": func(h *autoHarness, _ *engine.SecurityRequest) {
			h.evidence.ev.ReceiptLeaseUntil = h.now.Add(-time.Second)
		},
		"fencing epoch moved back": func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.FencingEpoch-- },
		"processor revoked":        func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.ProcessorAuthorized = false },
		"processor revision moved": func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.Processor.Revision++ },
		"target uid replaced":      func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.Target.UID = "uid-2" },
		"target not owned":         func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.TargetOwned = false },
		"budget limit changed":     func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.Budgets[0].Limit++ },
		"budget rule missing":      func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.Budgets = nil },
		"time window appeared": func(h *autoHarness, _ *engine.SecurityRequest) {
			h.evidence.ev.TimeWindow = &plan.TimeWindowProvenance{RuleRef: "tw", RuleRevision: 1, TimeZone: "UTC", TZDataVersion: "x"}
		},
		"rollout missing":       func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.Rollout = nil },
		"rollout revision":      func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.Rollout.Revision++ },
		"rollout stage":         func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.Rollout.Stage = "full" },
		"stop criteria tripped": func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.Rollout.Stopped = true },
		"principal revision":    func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.PrincipalRevision++ },
		"credential binding":    func(h *autoHarness, _ *engine.SecurityRequest) { h.evidence.ev.CredentialBindingRevision++ },
		"rbac unavailable":      func(h *autoHarness, _ *engine.SecurityRequest) { h.rbac.err = errors.New("apiserver down") },
		"rbac denies": func(h *autoHarness, _ *engine.SecurityRequest) {
			h.rbac.mutate = func(r *engine.PlanBoundKubernetesRBACReview) { r.AllAllowed = false }
		},
		"rbac reviewed another object": func(h *autoHarness, _ *engine.SecurityRequest) {
			h.rbac.mutate = func(r *engine.PlanBoundKubernetesRBACReview) { r.Target.UID = "uid-2" }
		},
		"run requested by a user": func(_ *autoHarness, r *engine.SecurityRequest) {
			r.Run.RequestedBy = plan.ActorRef{Kind: "user", ID: "operator"}
		},
		"run trigger differs": func(_ *autoHarness, r *engine.SecurityRequest) { r.Run.Trigger.TriggerRef = "trg-2" },
		"plan expired": func(h *autoHarness, _ *engine.SecurityRequest) {
			h.now = h.p.Payload.Expiry.CommitExpiresAt.Add(time.Second)
		},
		"approval missing": func(h *autoHarness, _ *engine.SecurityRequest) { h.events = nil },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h := newAutoHarness(t)
			r := h.request()
			mutate(h, &r)
			d, err := h.gate(t, nil).Revalidate(context.Background(), r)
			if err == nil || d.Allowed || d.DecisionRef != "" {
				t.Fatalf("%s must deny: %+v %v", name, d, err)
			}
		})
	}
}

func TestAutonomousPlanIsBlockedWithoutEvidenceSource(t *testing.T) {
	h := newAutoHarness(t)
	d, err := h.gate(t, func(c *securitygate.Config) { c.Autonomous = nil }).Revalidate(context.Background(), h.request())
	if !errors.Is(err, engine.ErrBlocked) || d.Allowed || h.facts != 0 {
		t.Fatalf("an Autonomous Plan must be blocked without an evidence source: %+v %v facts=%d", d, err, h.facts)
	}
}

func TestAutonomousPolicyNeverFallsBackToAssistedOrObserve(t *testing.T) {
	for name, mode := range map[string]autonomy.Mode{"assisted": autonomy.Assisted, "observe": autonomy.Observe} {
		t.Run(name, func(t *testing.T) {
			h := newAutoHarness(t)
			// Rebuild an otherwise valid payload whose decision is not Autonomous: the Plan itself is
			// rejected, and the gate must never accept it by reinterpreting the mode.
			p := h.p
			p.Payload.Policy.Decision = string(mode)
			p.Payload.Policy.Effective = &autonomy.EffectiveConstraints{Mode: mode, MaxRisk: 100}
			r := h.request()
			r.Plan = p
			if d, err := h.gate(t, nil).Revalidate(context.Background(), r); err == nil || d.Allowed {
				t.Fatalf("%s decision on an autonomous Plan was accepted: %+v", name, d)
			}
		})
	}
}

func TestEvidenceAgeBoundIsValidatedAndLegacyPlansIgnoreAutonomousSource(t *testing.T) {
	base := securitygate.Config{
		Facts:     securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error { return nil }),
		Approvals: approvals{}, Allowlist: allow{}, Clock: time.Now,
	}
	for _, age := range []time.Duration{-time.Second, time.Minute} {
		c := base
		c.MaxEvidenceAge = age
		if _, err := securitygate.New(c); err == nil {
			t.Fatalf("evidence age %s accepted", age)
		}
	}
	// A legacy Plan is unaffected by a configured source and never consults it.
	h := newHarness(t, 0)
	src := &evidenceSource{}
	g, err := securitygate.New(securitygate.Config{
		Facts:     securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error { return nil }),
		Approvals: h.appr, Allowlist: h.allow, Clock: func() time.Time { return h.now }, Autonomous: src,
	})
	if err != nil {
		t.Fatal(err)
	}
	if d, err := g.Revalidate(context.Background(), h.request()); err != nil || !d.Allowed || src.calls != 0 {
		t.Fatalf("legacy Plan must not touch the autonomous source: %+v %v calls=%d", d, err, src.calls)
	}
}
