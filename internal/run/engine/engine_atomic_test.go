// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
)

// fakeAtomic models the single atomic boundary on top of memoryRepository.
type fakeAtomic struct {
	repo        *memoryRepository
	calls       int
	commitFirst bool // the boundary commits, whatever is returned
	kind        AtomicBoundaryKind
	err         error
	last        AtomicDispatchRequest
}

func (f *fakeAtomic) CommitDispatch(_ context.Context, r AtomicDispatchRequest) (AtomicDispatchResult, error) {
	f.calls++
	f.last = r
	if f.commitFirst {
		f.repo.step.State = StepExecuting
		f.repo.step.Version++
		f.repo.step.DispatchStarted = true
		f.repo.dispatches++
	}
	if f.err != nil {
		return AtomicDispatchResult{}, f.err
	}
	return AtomicDispatchResult{Kind: f.kind, Step: f.repo.step}, nil
}

type fakeTrust struct {
	err   error
	calls int
}

func (f *fakeTrust) ResolveDispatchTrust(context.Context, Claim, Step, Attempt) (DispatchTrust, error) {
	f.calls++
	return DispatchTrust{Autonomous: true}, f.err
}

func atomicFixture(t *testing.T, a *fakeAtomic) *fixture {
	t.Helper()
	f := newFixture(t)
	a.repo = f.repo
	f.engine.deps.Atomic = a
	f.engine.deps.Trust = &fakeTrust{}
	return f
}

func TestEngineAtomicFreshBoundaryInvokesRunnerExactlyOnce(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	f := atomicFixture(t, a)
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if err != nil || !result.Dispatched {
		t.Fatalf("fresh boundary must dispatch: %+v %v", result, err)
	}
	if f.runner.invocations != 1 || a.calls != 1 {
		t.Fatalf("invocations=%d boundary calls=%d", f.runner.invocations, a.calls)
	}
	if a.last.CommandID == "" || a.last.AttemptID == "" || a.last.IntentAuditEventID == "" || a.last.PlanDigest != f.committed.Digest {
		t.Fatalf("boundary request lacks stable identifiers: %+v", a.last)
	}
}

func TestEngineAtomicReplayNeverInvokesRunner(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryReplay}
	f := atomicFixture(t, a)
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrUnknown) || !result.Unknown {
		t.Fatalf("replay must retain Unknown: %+v %v", result, err)
	}
	if f.runner.invocations != 0 || f.repo.step.State != StepUnknown {
		t.Fatalf("replayed boundary re-invoked the Runner or lost Unknown: invocations=%d state=%s", f.runner.invocations, f.repo.step.State)
	}
}

func TestEngineAtomicDenialBlocksWithoutInvocation(t *testing.T) {
	a := &fakeAtomic{err: ErrBlocked}
	f := atomicFixture(t, a)
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || f.runner.invocations != 0 || f.repo.step.State != StepBlocked || f.repo.dispatches != 0 {
		t.Fatalf("denied boundary: err=%v invocations=%d state=%s", err, f.runner.invocations, f.repo.step.State)
	}
}

func TestEngineAtomicTrustFailureBlocksBeforeBoundary(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	f := atomicFixture(t, a)
	f.engine.deps.Trust = &fakeTrust{err: errors.New("facts unavailable")}
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || a.calls != 0 || f.runner.invocations != 0 {
		t.Fatalf("trust failure must deny before the boundary: err=%v calls=%d invocations=%d", err, a.calls, f.runner.invocations)
	}
}

func TestEngineAtomicAmbiguousCommitNeverInvokesOrRetries(t *testing.T) {
	for _, committed := range []bool{false, true} {
		a := &fakeAtomic{commitFirst: committed, err: ErrUnknown}
		f := atomicFixture(t, a)
		result, err := f.engine.ExecuteNext(context.Background(), f.request)
		if !errors.Is(err, ErrUnknown) || !result.Unknown {
			t.Fatalf("committed=%v: ambiguous commit must be Unknown: %+v %v", committed, result, err)
		}
		if f.runner.invocations != 0 || a.calls != 1 {
			t.Fatalf("committed=%v: invocations=%d boundary calls=%d (no blind retry)", committed, f.runner.invocations, a.calls)
		}
		if committed && f.repo.step.State != StepUnknown {
			t.Fatalf("committed boundary with lost response must be retained Unknown, got %s", f.repo.step.State)
		}
	}
}

func TestEngineAtomicCancellationWinsWithoutInvocation(t *testing.T) {
	a := &fakeAtomic{err: ErrCancelled}
	f := atomicFixture(t, a)
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrCancelled) || f.runner.invocations != 0 {
		t.Fatalf("cancel: err=%v invocations=%d", err, f.runner.invocations)
	}
}

func TestEngineRequiresAtomicBoundaryAndTrustTogether(t *testing.T) {
	f := newFixture(t)
	d := f.engine.deps
	d.Atomic = &fakeAtomic{repo: f.repo}
	d.Trust = nil
	if _, err := New(d); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("Atomic without Trust must be rejected: %v", err)
	}
}

// autonomousPayload turns the fixture payload into a fully valid Autonomous one.
func autonomousPayload(base plan.Payload) plan.Payload {
	p := base
	action := p.Operation.Actions[0]
	created := p.Provenance.CreatedAt
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	rule := autonomy.BudgetRule{SchemaVersion: 1, ID: "rule-a", Owner: owner,
		Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Dimension: autonomy.BudgetActionAttempts, Limit: 3, Revision: 1, Lifecycle: autonomy.Active,
		Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, PolicyRef: "policy-1", PolicyRevision: 1,
		Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "u1", UpdatedByKind: "user", UpdatedByID: "u1", CreatedAt: created, UpdatedAt: created}}
	effective := &autonomy.EffectiveConstraints{Mode: autonomy.Autonomous, MaxRisk: 50, BudgetRules: []autonomy.BudgetRule{rule}}
	p.Provenance = plan.Provenance{Initiator: plan.ActorRef{Kind: "service", ID: "proc-1"}, TriggerKind: plan.TriggerKindAutonomous,
		TriggerRef: "trg-1", CreatedAt: created}
	p.Identities = []plan.IdentityBinding{{
		Kind: plan.IdentityBindingTechnical, PrincipalRef: "c2VydmljZQBzcmMtMQ", PrincipalRevision: 1,
		CredentialBindingRef: "source-binding", CredentialBindingRevision: 1,
		CredentialVersion: 2, ClusterID: p.Identities[0].ClusterID,
	}}
	p.Policy = plan.PolicyDecision{Version: plan.PolicyDecisionVersion, Decision: string(autonomy.Autonomous), Allowed: true, MutatingAllowed: true,
		Risk: 10, Effective: effective, Policies: []plan.PolicyFactRef{{Ref: "policy-1", Revision: 1}},
		ActionDecisions: []plan.ActionPolicyDecision{{Action: action.Action, Decision: string(autonomy.Autonomous), Allowed: true,
			MutatingAllowed: true, Risk: 10, Effective: effective}}}
	target := autonomy.TargetRef{ClusterID: p.Identities[0].ClusterID, APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
		APIResource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"}
	digest := func(s string) string { return plan.Digest([]byte(s)) }
	p.Autonomous = &plan.AutonomousProvenance{SchemaVersion: plan.AutonomousProvenanceVersion,
		Source:                  plan.SourceProvenance{ID: "src-1", Type: "webhook", OrganizationID: "org-1", Revision: 1, MappingDigest: digest("m")},
		Trigger:                 plan.TriggerProvenance{ID: "trg-1", EventType: "alert", EventVersion: 1, ObservedAt: created, CorrelationID: "corr-1", PayloadDigest: digest("e")},
		SourcePrincipal:         plan.PrincipalProvenance{Kind: "service", ID: "src-1", Revision: 1},
		ProcessorPrincipal:      plan.PrincipalProvenance{Kind: "service", ID: "proc-1", Revision: 1},
		ProcessingAuthorization: plan.ProcessingAuthorizationProvenance{OperationID: "phase6.autonomous", ActionID: "receipt.process", PrincipalRevision: 1, Grants: []plan.AuthorizationRevision{{ID: "grant-processing", Revision: 1}}},
		Receipt:                 plan.ReceiptProvenance{ID: "rcpt-1", Digest: digest("r"), State: "processing", FencingEpoch: 1},
		DeploymentID:            "deploy-1", Target: target, Action: action.Action, ActionInputDigest: action.InputDigest,
		Budgets: []plan.BudgetProvenance{{RuleID: "rule-a", Revision: 1, Dimension: string(autonomy.BudgetActionAttempts), Limit: 3}}}
	return p
}

func TestEngineAutonomousPlanWithoutAtomicBoundaryIsBlocked(t *testing.T) {
	f := newFixture(t)
	p := f.repo.plan
	p.Payload = autonomousPayload(p.Payload)
	digest, err := plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatalf("fixture must be a valid autonomous payload: %v", err)
	}
	p.Digest = digest
	if err := p.Validate(); err != nil {
		t.Fatalf("fixture Plan invalid: %v", err)
	}
	f.repo.plan, f.repo.run.PlanDigest = p, digest
	identityDigest, err := digestIdentity(p.Payload.Identities[0])
	if err != nil {
		t.Fatal(err)
	}
	f.repo.step.IdentityDigest = identityDigest
	f.repo.step.IdentityBindingRef = "source-binding"
	f.engine.deps.Plans = memoryPlans{plan: p}
	_, err = f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || f.runner.invocations != 0 || f.repo.dispatches != 0 || f.repo.step.State != StepBlocked {
		t.Fatalf("autonomous Plan crossed the legacy boundary: err=%v invocations=%d state=%s", err, f.runner.invocations, f.repo.step.State)
	}
}
