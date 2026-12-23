// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
)

func autonomousCommittedPlan(t *testing.T, owner plan.OwnerScope, withRollout bool) plan.Plan {
	t.Helper()
	base := validCommittedPlan(t, owner, 0)
	p := base.Payload
	action := p.Operation.Actions[0]
	created := p.Provenance.CreatedAt
	scope := autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: owner.OrganizationID}
	rule := autonomy.BudgetRule{SchemaVersion: 1, ID: "rule-a", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID},
		Scope: scope, Dimension: autonomy.BudgetActionAttempts, Limit: 3, Revision: 1, Lifecycle: autonomy.Active,
		Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, PolicyRef: "policy-1", PolicyRevision: 1,
		Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "u1", UpdatedByKind: "user", UpdatedByID: "u1", CreatedAt: created, UpdatedAt: created}}
	effective := &autonomy.EffectiveConstraints{Mode: autonomy.Autonomous, MaxRisk: 50, BudgetRules: []autonomy.BudgetRule{rule}}
	p.Provenance = plan.Provenance{Initiator: plan.ActorRef{Kind: "service", ID: "proc-1"}, TriggerKind: plan.TriggerKindAutonomous,
		TriggerRef: "trg-1", CreatedAt: created}
	p.Identities = []plan.IdentityBinding{{
		Kind: plan.IdentityBindingTechnical, PrincipalRef: "c2VydmljZQBzcmMtMQ", PrincipalRevision: 4,
		CredentialBindingRef: "source-binding", CredentialBindingRevision: 2,
		CredentialVersion: 2, ClusterID: p.Identities[0].ClusterID,
	}}
	p.Policy = plan.PolicyDecision{Version: plan.PolicyDecisionVersion, Decision: string(autonomy.Autonomous), Allowed: true, MutatingAllowed: true,
		Risk: 10, Effective: effective, Policies: []plan.PolicyFactRef{{Ref: "policy-1", Revision: 1}},
		ActionDecisions: []plan.ActionPolicyDecision{{Action: action.Action, Decision: string(autonomy.Autonomous), Allowed: true,
			MutatingAllowed: true, Risk: 10, Effective: effective}}}
	target := autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
		APIResource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"}
	digest := func(s string) string { return plan.Digest([]byte(s)) }
	p.Autonomous = &plan.AutonomousProvenance{SchemaVersion: plan.AutonomousProvenanceVersion,
		Source:                  plan.SourceProvenance{ID: "src-1", Type: "webhook", OrganizationID: owner.OrganizationID, Revision: 4, MappingDigest: digest("m")},
		Trigger:                 plan.TriggerProvenance{ID: "trg-1", EventType: "alert", EventVersion: 1, ObservedAt: created, CorrelationID: "corr-1", PayloadDigest: digest("e")},
		SourcePrincipal:         plan.PrincipalProvenance{Kind: "service", ID: "src-1", Revision: 4},
		ProcessorPrincipal:      plan.PrincipalProvenance{Kind: "service", ID: "proc-1", Revision: 2},
		ProcessingAuthorization: plan.ProcessingAuthorizationProvenance{OperationID: "phase6.autonomous", ActionID: "receipt.process", PrincipalRevision: 2, Grants: []plan.AuthorizationRevision{{ID: "grant-processing", Revision: 1}}},
		Receipt:                 plan.ReceiptProvenance{ID: "rcpt-1", Digest: digest("r"), State: "processing", FencingEpoch: 9},
		DeploymentID:            "deploy-1", Target: target, Action: action.Action, ActionInputDigest: action.InputDigest,
		Budgets: []plan.BudgetProvenance{{RuleID: "rule-a", Revision: 1, Dimension: string(autonomy.BudgetActionAttempts), Limit: 3}}}
	if withRollout {
		p.Autonomous.Rollout = &plan.RolloutProvenance{ID: "roll-1", Revision: 6, Stage: "canary", Target: target}
	}
	d, err := plan.PayloadDigest(p)
	if err != nil {
		t.Fatalf("autonomous test Plan payload invalid: %v", err)
	}
	out := plan.Plan{ID: "plan-auto-1", Owner: owner, Digest: d, Payload: p, CommittedAt: base.CommittedAt, AuditEventID: "audit-plan-auto-1"}
	if err := out.Validate(); err != nil {
		t.Fatalf("autonomous test Plan invalid: %v", err)
	}
	return out
}

type allowProcessingEvaluator struct{}

func (allowProcessingEvaluator) EvaluateKubronGrant(_ context.Context, req authorization.GrantRequest) (authorization.GrantDecision, error) {
	if req.OperationID != authorization.ProcessingOperationID || req.ActionID != authorization.ProcessingActionID {
		return authorization.GrantDecision{}, authorization.ErrForbidden
	}
	return authorization.GrantDecision{Granted: true, PrincipalRevision: 2,
		GrantIDs: []string{"grant-processing"}, GrantRevisions: []uint64{1}}, nil
}

type denyProcessingEvaluator struct{}

func (denyProcessingEvaluator) EvaluateKubronGrant(context.Context, authorization.GrantRequest) (authorization.GrantDecision, error) {
	return authorization.GrantDecision{Granted: false}, nil
}

type fakeVerifier struct {
	facts func(AutonomousProcessingFacts) AutonomousProcessingFacts
	err   error
	calls int
}

func (v *fakeVerifier) VerifyProcessing(_ context.Context, owner OwnerScope, receiptID string) (AutonomousProcessingFacts, error) {
	v.calls++
	f := AutonomousProcessingFacts{Owner: owner, TriggerID: "trg-1", SourceID: "src-1", SourceType: "webhook", SourceEnabled: true, SourceRevision: 4,
		MappingDigest: plan.Digest([]byte("m")), ReceiptID: receiptID, ReceiptDigest: plan.Digest([]byte("r")), ReceiptState: "processing",
		FencingEpoch: 9, Processor: plan.PrincipalProvenance{Kind: "service", ID: "proc-1", Revision: 2}, ProcessorAuthorized: true}
	if v.facts != nil {
		f = v.facts(f)
	}
	return f, v.err
}

type autonomousFixture struct {
	svc      *AutonomousRunService
	repo     *captureRunRepository
	verifier *fakeVerifier
	plans    *testPlanReader
	cmd      AutonomousRunCommand
}

func newAutonomousFixture(t *testing.T, withRollout bool) autonomousFixture {
	t.Helper()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := autonomousCommittedPlan(t, owner, withRollout)
	plans, repo, verifier := &testPlanReader{p: p}, &captureRunRepository{}, &fakeVerifier{}
	ids := 0
	svc, err := NewAutonomousRunService(AutonomousRunServiceDeps{Plans: plans, Actions: &allowActionValidator{}, Runs: repo, Verifier: verifier,
		ProcessingAuthorization: allowProcessingEvaluator{}, ProcessorPrincipals: map[string]string{owner.OrganizationID: "proc-1"},
		Clock: func() time.Time { return testTime().Add(2 * time.Second) },
		NewID: func() (string, error) { ids++; return fmt.Sprintf("auto-%d", ids), nil }})
	if err != nil {
		t.Fatal(err)
	}
	a := p.Payload.Autonomous
	return autonomousFixture{svc: svc, repo: repo, verifier: verifier, plans: plans, cmd: AutonomousRunCommand{Owner: owner, PlanID: p.ID,
		PlanDigest: Digest(p.Digest), Processor: a.ProcessorPrincipal, ReceiptID: a.Receipt.ID, ReceiptDigest: a.Receipt.Digest,
		FencingEpoch: a.Receipt.FencingEpoch, IdempotencyKey: "auto-run-1", CorrelationRef: "corr-1"}}
}

func TestAutonomousRunUsesSharedFactoryAndPreservesPrincipalSeparation(t *testing.T) {
	f := newAutonomousFixture(t, false)
	receipt, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd)
	if err != nil {
		t.Fatal(err)
	}
	r := receipt.Run()
	if r.State() != RunQueued || r.Trigger().TriggerKind != plan.TriggerKindAutonomous || len(receipt.Steps()) != 1 {
		t.Fatalf("unexpected Run: %s %+v steps=%d", r.State(), r.Trigger(), len(receipt.Steps()))
	}
	if r.RequestedBy() != (plan.ActorRef{Kind: "service", ID: "proc-1"}) || r.Initiator() != r.RequestedBy() {
		t.Fatalf("processor must be the processing actor, not an interactive user: %+v %+v", r.RequestedBy(), r.Initiator())
	}
	if f.repo.request.Autonomous == nil || f.repo.request.Autonomous.FencingEpoch != 9 || f.repo.request.Autonomous.SourceRevision != 4 {
		t.Fatalf("receipt/source evidence missing from the request: %+v", f.repo.request.Autonomous)
	}
	if _, bound := receipt.Steps()[0].RolloutBinding(); bound {
		t.Fatal("a Plan without Rollout provenance must not produce a rollout-bound Run")
	}
}

func TestAutonomousRunReplayAcceptsNewReceiptLeaseEpoch(t *testing.T) {
	f := newAutonomousFixture(t, false)
	f.cmd.FencingEpoch++
	f.verifier.facts = func(x AutonomousProcessingFacts) AutonomousProcessingFacts {
		x.FencingEpoch = f.cmd.FencingEpoch
		return x
	}
	got, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd)
	if err != nil {
		t.Fatalf("reclaimed receipt should reuse the immutable Plan: %v", err)
	}
	if f.repo.request.Autonomous == nil || f.repo.request.Autonomous.FencingEpoch != f.cmd.FencingEpoch {
		t.Fatalf("Run binding must carry the current receipt epoch: %+v", f.repo.request.Autonomous)
	}
	stable, err := autonomousRunRequestDigest(f.plans.p, *f.repo.request.Autonomous)
	if err != nil {
		t.Fatal(err)
	}
	original := *f.repo.request.Autonomous
	original.FencingEpoch--
	previousDigest, err := autonomousRunRequestDigest(f.plans.p, original)
	if err != nil || stable != previousDigest {
		t.Fatalf("lease takeover changed the stable Run idempotency digest: %s %s %v", stable, previousDigest, err)
	}
	if got.Run().ID() == "" {
		t.Fatal("Run identity missing")
	}
}

func TestAutonomousRunBindsRolloutFromProvenance(t *testing.T) {
	f := newAutonomousFixture(t, true)
	receipt, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd)
	if err != nil {
		t.Fatal(err)
	}
	scope, revision, ok := receipt.Run().RolloutBinding()
	if !ok || revision != 6 || scope.DeploymentID != "deploy-1" || scope.ClusterID != "cluster-1" {
		t.Fatalf("Run rollout binding: %+v %d %v", scope, revision, ok)
	}
	binding, ok := receipt.Steps()[0].RolloutBinding()
	if !ok || binding.Target.UID != "uid-1" || binding.PlanDigest != f.plans.p.Digest || binding.Revision != 6 {
		t.Fatalf("Step rollout binding: %+v %v", binding, ok)
	}
}

func TestAutonomousRunIdempotencyAndConflict(t *testing.T) {
	f := newAutonomousFixture(t, false)
	first, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd)
	if err != nil {
		t.Fatal(err)
	}
	again, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd)
	if err != nil || again.Run().ID() != first.Run().ID() || f.repo.calls != 1 {
		t.Fatalf("same key and digest must return the existing Run: %v calls=%d", err, f.repo.calls)
	}
	// The same key under a different Plan is a security conflict, never an alias of the first Run.
	second := f.plans.p
	second.ID = "plan-auto-2"
	f.plans.p = second
	conflicting := f.cmd
	conflicting.PlanID = second.ID
	if _, err := f.svc.CreateAutonomousRun(context.Background(), conflicting); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key with another digest must conflict: %v", err)
	}
	if f.repo.calls != 1 {
		t.Fatalf("a conflicting request reached the repository: %d", f.repo.calls)
	}
}

func TestAutonomousRunFailsClosed(t *testing.T) {
	cases := []struct {
		name    string
		mutate  func(*autonomousFixture)
		want    error
		noCalls bool
	}{
		{"source revision advanced", func(f *autonomousFixture) {
			f.verifier.facts = func(x AutonomousProcessingFacts) AutonomousProcessingFacts { x.SourceRevision++; return x }
		}, ErrPlanMismatch, false},
		{"mapping changed", func(f *autonomousFixture) {
			f.verifier.facts = func(x AutonomousProcessingFacts) AutonomousProcessingFacts {
				x.MappingDigest = plan.Digest([]byte("x"))
				return x
			}
		}, ErrPlanMismatch, false},
		{"fencing epoch moved on", func(f *autonomousFixture) {
			f.verifier.facts = func(x AutonomousProcessingFacts) AutonomousProcessingFacts { x.FencingEpoch++; return x }
		}, ErrPlanMismatch, false},
		{"receipt no longer processing", func(f *autonomousFixture) {
			f.verifier.facts = func(x AutonomousProcessingFacts) AutonomousProcessingFacts { x.ReceiptState = "completed"; return x }
		}, ErrPlanMismatch, false},
		{"source disabled", func(f *autonomousFixture) {
			f.verifier.facts = func(x AutonomousProcessingFacts) AutonomousProcessingFacts { x.SourceEnabled = false; return x }
		}, ErrForbidden, false},
		{"processor not authorized", func(f *autonomousFixture) {
			f.verifier.facts = func(x AutonomousProcessingFacts) AutonomousProcessingFacts { x.ProcessorAuthorized = false; return x }
		}, ErrForbidden, false},
		{"other tenant facts", func(f *autonomousFixture) {
			f.verifier.facts = func(x AutonomousProcessingFacts) AutonomousProcessingFacts {
				x.Owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-2"}
				return x
			}
		}, ErrPlanMismatch, false},
		{"verifier unavailable", func(f *autonomousFixture) { f.verifier.err = errors.New("db down") }, ErrUnavailable, false},
		{"verifier forbids", func(f *autonomousFixture) { f.verifier.err = ErrForbidden }, ErrForbidden, false},
		{"digest mismatch", func(f *autonomousFixture) { f.cmd.PlanDigest = digestValue("other") }, ErrPlanMismatch, true},
		{"wrong receipt digest", func(f *autonomousFixture) { f.cmd.ReceiptDigest = plan.Digest([]byte("other")) }, ErrPlanMismatch, true},
		{"fencing epoch predates Plan", func(f *autonomousFixture) { f.cmd.FencingEpoch = 8 }, ErrPlanMismatch, true},
		{"wrong processor", func(f *autonomousFixture) { f.cmd.Processor.ID = "proc-2" }, ErrPlanMismatch, true},
		{"expired plan", func(f *autonomousFixture) {
			f.svc.clock = func() time.Time { return testTime().Add(48 * time.Hour) }
		}, ErrPlanMismatch, false},
		{"catalog rejects action", func(f *autonomousFixture) { f.svc.actions = &allowActionValidator{err: ErrPlanMismatch} }, ErrPlanMismatch, false},
		{"manual plan through autonomous service", func(f *autonomousFixture) {
			f.plans.p = validCommittedPlan(t, f.cmd.Owner, 0)
			f.cmd.PlanID, f.cmd.PlanDigest = f.plans.p.ID, Digest(f.plans.p.Digest)
		}, ErrPlanMismatch, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAutonomousFixture(t, false)
			tc.mutate(&f)
			_, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if f.repo.calls != 0 {
				t.Fatal("repository must not be called")
			}
			if tc.noCalls && f.verifier.calls != 0 {
				t.Fatal("verifier must not be consulted before the immutable Plan matches")
			}
		})
	}
}

func TestManualCreateRunStillRefusesAutonomousPlan(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := autonomousCommittedPlan(t, owner, false)
	repo := &captureRunRepository{}
	svc, err := NewCreateRunService(CreateRunServiceDeps{Plans: &testPlanReader{p: p}, Authorizer: &allowRunAuthorizer{}, Actions: &allowActionValidator{},
		Runs: repo, Clock: func() time.Time { return testTime().Add(2 * time.Second) }})
	if err != nil {
		t.Fatal(err)
	}
	cmd := CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "manual-1"}
	if _, err := svc.CreateRun(context.Background(), cmd); !errors.Is(err, ErrPlanMismatch) || repo.calls != 0 {
		t.Fatalf("manual CreateRun accepted an autonomous Plan: %v calls=%d", err, repo.calls)
	}
}

func TestCreateRunRequestRejectsAutonomousMismatchAtTheRepositoryBoundary(t *testing.T) {
	f := newAutonomousFixture(t, false)
	if _, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd); err != nil {
		t.Fatal(err)
	}
	req := f.repo.request
	noBinding := req
	noBinding.Autonomous = nil
	if err := noBinding.Validate(); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("an autonomous Plan without binding must be invalid: %v", err)
	}
	tampered := req
	b := *req.Autonomous
	b.ReceiptDigest = string(Digest([]byte("tampered receipt evidence")))
	tampered.Autonomous = &b
	if err := tampered.Validate(); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("tampered receipt evidence must change the digest: %v", err)
	}
	manual := validCommittedPlan(t, f.cmd.Owner, 0)
	withBinding := CreateRunRequest{Plan: manual, Autonomous: req.Autonomous}
	if err := withBinding.Validate(); err == nil {
		t.Fatal("a manual Plan with an autonomous binding must be invalid")
	}
}

func TestAutonomousRunAmbiguousCreateResolvesByReadbackOnSameKey(t *testing.T) {
	f := newAutonomousFixture(t, false)
	lost := &lostResponseRepo{captureRunRepository: f.repo}
	f.svc.runs = lost
	receipt, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd)
	if err != nil || !receipt.Replayed() {
		t.Fatalf("ambiguous create must resolve through readback: %v replayed=%v", err, receipt.Replayed())
	}
	if f.repo.calls != 1 {
		t.Fatalf("no second create may be attempted, calls=%d", f.repo.calls)
	}
}

// lostResponseRepo commits the Run but loses the response.
type lostResponseRepo struct{ *captureRunRepository }

func (r *lostResponseRepo) CreateRun(ctx context.Context, request CreateRunRequest) (CreateRunReceipt, error) {
	if _, err := r.captureRunRepository.CreateRun(ctx, request); err != nil {
		return CreateRunReceipt{}, err
	}
	return CreateRunReceipt{}, ErrOutcomeUnknown
}

func TestAutonomousRunRequiresConfiguredProcessorAndCurrentGrant(t *testing.T) {
	t.Run("missing Organization mapping", func(t *testing.T) {
		f := newAutonomousFixture(t, false)
		f.svc.processorPrincipals["org-1"] = "another-service"
		if _, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd); !errors.Is(err, ErrForbidden) {
			t.Fatalf("mismatched configured processor must be forbidden, got %v", err)
		}
		if f.verifier.calls != 0 {
			t.Fatal("processing must not begin when the Organization processor mapping mismatches")
		}
	})
	t.Run("missing processing Grant", func(t *testing.T) {
		f := newAutonomousFixture(t, false)
		f.svc.processingAuthz = denyProcessingEvaluator{}
		if _, err := f.svc.CreateAutonomousRun(context.Background(), f.cmd); !errors.Is(err, ErrForbidden) {
			t.Fatalf("missing processing Grant must be forbidden, got %v", err)
		}
		if f.verifier.calls != 1 {
			t.Fatalf("receipt and Source must be revalidated before authorization, calls=%d", f.verifier.calls)
		}
	})
}
