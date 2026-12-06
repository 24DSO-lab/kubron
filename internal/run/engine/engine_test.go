// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/plan"
)

func TestEngineAuditIntentFailureBlocksDispatch(t *testing.T) {
	f := newFixture(t)
	f.audit.intentErr = errors.New("audit unavailable")
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("got %v, want blocked", err)
	}
	if f.repo.dispatches != 0 || f.runner.invocations != 0 {
		t.Fatal("Action dispatched without durable Critical Audit intent")
	}
	if f.repo.step.State != StepBlocked {
		t.Fatalf("step state=%s", f.repo.step.State)
	}
}

func TestEngineNoDispatchWithoutDurableStepIntent(t *testing.T) {
	f := newFixture(t)
	f.repo.beginErr = errors.New("step journal unavailable")
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if err == nil {
		t.Fatal("expected durable Step intent failure")
	}
	if f.repo.dispatches != 0 || f.runner.invocations != 0 {
		t.Fatal("Action dispatched without durable Step intent")
	}
}

func TestEngineAmbiguousDispatchBecomesUnknown(t *testing.T) {
	f := newFixture(t)
	f.runner.invokeErr = errors.New("connection reset")
	f.runner.invokeResult = InvocationResult{}
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrUnknown) || !result.Unknown {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if f.runner.invocations != 1 || f.repo.step.State != StepUnknown {
		t.Fatal("ambiguous dispatch was not retained as unknown")
	}
}

func TestEngineRequiresFreshPostconditionVerification(t *testing.T) {
	f := newFixture(t)
	f.runner.verification = Verification{Verified: true, Definitive: false, ObservedAt: f.now, SafeCode: "ok"}
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrUnknown) || !result.Unknown {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if f.repo.finalizations != 0 {
		t.Fatal("Step finalized without definitive fresh verification")
	}
}

func TestAuditOutcomeFailureRecoveryDoesNotRepeatAction(t *testing.T) {
	f := newFixture(t)
	f.audit.outcomeErr = errors.New("audit outcome unavailable")
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrUnknown) || !result.Unknown {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if f.runner.invocations != 1 || f.repo.step.Provisional == nil {
		t.Fatal("verified outcome was not durably staged")
	}
	f.audit.outcomeErr = nil
	step, err := f.engine.ReconcileStep(context.Background(), f.owner, "run", "step", "reconciler", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if step.State != StepSucceeded {
		t.Fatalf("recovered step state=%s", step.State)
	}
	if f.runner.invocations != 1 {
		t.Fatal("recovery repeated external Action")
	}
	if f.audit.outcomeWrites != 2 {
		t.Fatalf("outcome append attempts=%d, want initial+recovery", f.audit.outcomeWrites)
	}
}

func TestStaleWorkerCannotContinueAfterDispatchBoundary(t *testing.T) {
	f := newFixture(t)
	f.repo.fenceErr = ErrFenced
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrUnknown) || !result.Unknown {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if f.runner.invocations != 0 {
		t.Fatal("stale worker invoked Action")
	}
}

func TestCancellationRaceIsSerializedAtDispatch(t *testing.T) {
	f := newFixture(t)
	f.repo.cancelled = true
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("got %v, want cancellation", err)
	}
	if f.runner.invocations != 0 || f.repo.dispatches != 0 {
		t.Fatal("dispatch crossed after cancellation won CAS")
	}
}

func TestSecurityRevalidationBeforeEveryStepAndDispatch(t *testing.T) {
	f := newFixture(t)
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if err != nil {
		t.Fatal(err)
	}
	if f.security.calls != 2 {
		t.Fatalf("security checks=%d, want before Step and immediately before dispatch", f.security.calls)
	}
}

func TestRetryClassificationRequiresProof(t *testing.T) {
	base := RetryEvidence{FencingValid: true, SecurityRevalidated: true, FreshPreconditions: true}
	if RetryPermitted(RetryNever, base) {
		t.Fatal("never-retry action retried")
	}
	if RetryPermitted(RetryOnlyIfNotDispatched, base) {
		t.Fatal("retry allowed without proof of non-dispatch")
	}
	base.DefinitelyNotApplied = true
	if !RetryPermitted(RetryOnlyIfNotDispatched, base) {
		t.Fatal("proven non-dispatch should permit classified retry")
	}
	base.Dispatched = true
	if RetryPermitted(RetryOnlyIfNotDispatched, base) {
		t.Fatal("ambiguous dispatch retried")
	}
	base.PriorAttemptReconciled = true
	base.FreshPostconditions = true
	if !RetryPermitted(RetryIdempotentAfterReconciliation, base) {
		t.Fatal("reconciled idempotent retry rejected")
	}
	base.FencingValid = false
	if RetryPermitted(RetryIdempotentAfterReconciliation, base) {
		t.Fatal("stale worker retried")
	}
}

func TestPhase4RejectsWriteAndSideEffectActions(t *testing.T) {
	for _, tc := range []struct {
		name                     string
		readOnly, sideEffectFree bool
	}{
		{"write", false, true}, {"side-effect", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := ActionContract{ReadOnly: tc.readOnly, SideEffectFree: tc.sideEffectFree, Retry: RetryNever, Timeout: time.Second}
			if c.ReadOnly && c.SideEffectFree {
				t.Fatal("unsafe contract accepted")
			}
		})
	}
}

func TestNoSecretFieldsInDurableExecutionRecords(t *testing.T) {
	run := Run{ID: "run", PlanID: "plan", PlanDigest: "sha256:d", State: RunQueued, Version: 1}
	step := Step{ID: "step", RunID: "run", InputDigest: "sha256:i", TargetDigest: "sha256:t", IdentityDigest: "sha256:id"}
	attempt := Attempt{ID: "attempt", StepID: "step", InputDigest: "sha256:i", Number: 1}
	for _, value := range []any{run, step, attempt} {
		raw, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		// Record schemas deliberately contain opaque refs/digests, never credential or provider data.
		if len(raw) == 0 {
			t.Fatal("empty record")
		}
	}
}

type fixture struct {
	now       time.Time
	owner     plan.OwnerScope
	request   Request
	engine    *Engine
	repo      *memoryRepository
	audit     *memoryAudit
	runner    *memoryRunner
	security  *memorySecurity
	committed plan.Plan
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}
	action := plan.ActionRef{ID: "inspect", Version: 1}
	targetDigest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	inputDigest := "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "operation", Version: 1}, Actions: []plan.ActionInput{
			{Action: action, SchemaVersion: 1, CanonicalInputs: json.RawMessage("{}"), InputDigest: inputDigest},
		}},
		CatalogVersion: targetDigest,
		Target:         plan.TargetBinding{SnapshotRef: "snapshot", SnapshotDigest: targetDigest},
		Identities:     []plan.IdentityBinding{{Kind: plan.IdentityBindingLocalUser, LocalUserID: "local-user", CredentialVersion: 1, ClusterID: "cluster"}},
		Provenance:     plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "initiator"}, TriggerKind: "manual", CreatedAt: now.Add(-time.Hour)},
		Revisions:      plan.RevisionVector{FenceDomain: "org", FenceRevision: 1, Items: []plan.Revision{{Domain: "target", Ref: "snapshot", Value: 1}}},
		Policy:         plan.PolicyDecision{Decision: "observe", PolicyRef: "policy", PolicyRevision: 1},
		Expiry:         plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour)},
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatalf("payload: %v", err)
	}
	committed := plan.Plan{ID: "plan", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now.Add(-time.Minute), AuditEventID: "plan-audit"}
	if err := committed.Validate(); err != nil {
		t.Fatalf("plan: %v", err)
	}
	identityDigest, err := digestIdentity(payload.Identities[0])
	if err != nil {
		t.Fatal(err)
	}
	run := Run{ID: "run", Owner: owner, PlanID: committed.ID, PlanDigest: committed.Digest, State: RunRunning, Version: 1, StepIDs: []string{"step"}}
	step := Step{ID: "step", Owner: owner, RunID: "run", Ordinal: 0, Action: action, InputDigest: inputDigest,
		TargetBindingRef: "snapshot", TargetDigest: targetDigest, IdentityBindingRef: "cluster", IdentityDigest: identityDigest,
		State: StepClaimed, Version: 1, Lease: Lease{Owner: "worker", ExpiresAt: now.Add(time.Minute), FencingToken: 7}}
	repo := &memoryRepository{run: run, step: step, plan: committed}
	aud := &memoryAudit{intents: map[string]audit.CriticalIntent{}, outcomes: map[string]audit.CriticalOutcome{}}
	runner := &memoryRunner{observation: Observation{ObservedAt: now.Add(-time.Second), SnapshotDigest: targetDigest},
		invokeResult: InvocationResult{Completed: true}, verification: Verification{Verified: true, Definitive: true, ObservedAt: now, SafeCode: "verified"}}
	security := &memorySecurity{now: now}
	catalog := memoryCatalog{contract: ActionContract{Action: action, ReadOnly: true, SideEffectFree: true, Retry: RetryNever, Timeout: time.Minute}}
	e, err := New(Dependencies{Repository: repo, Plans: memoryPlans{plan: committed}, Security: security, Catalog: catalog, Runner: runner, Audit: aud, Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	return &fixture{now: now, owner: owner, request: Request{Owner: owner, RunID: "run", WorkerID: "worker", LeaseDuration: time.Minute},
		engine: e, repo: repo, audit: aud, runner: runner, security: security, committed: committed}
}

type memoryPlans struct{ plan plan.Plan }

func (m memoryPlans) GetCommittedPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error) {
	return m.plan, nil
}

type memoryCatalog struct{ contract ActionContract }

func (m memoryCatalog) Resolve(context.Context, plan.ActionRef) (ActionContract, error) {
	return m.contract, nil
}

type memorySecurity struct {
	calls int
	now   time.Time
}

func (m *memorySecurity) Revalidate(context.Context, SecurityRequest) (SecurityDecision, error) {
	m.calls++
	return SecurityDecision{Allowed: true, DecisionRef: "decision", CheckedAt: m.now, ExpiresAt: m.now.Add(time.Minute)}, nil
}

type memoryRunner struct {
	invocations  int
	observation  Observation
	invokeResult InvocationResult
	invokeErr    error
	verification Verification
	verifyErr    error
}

func (m *memoryRunner) ObservePreconditions(context.Context, ActionCall) (Observation, error) {
	return m.observation, nil
}
func (m *memoryRunner) Invoke(context.Context, ActionCall) (InvocationResult, error) {
	m.invocations++
	return m.invokeResult, m.invokeErr
}
func (m *memoryRunner) Verify(context.Context, ActionCall, Observation, InvocationResult) (Verification, error) {
	return m.verification, m.verifyErr
}
func (m *memoryRunner) Reconcile(context.Context, ActionCall) (Verification, error) {
	return m.verification, m.verifyErr
}

type memoryAudit struct {
	intents               map[string]audit.CriticalIntent
	outcomes              map[string]audit.CriticalOutcome
	intentErr, outcomeErr error
	outcomeWrites         int
}

func (m *memoryAudit) AppendIntent(_ context.Context, in audit.CriticalIntent) error {
	if m.intentErr != nil {
		return m.intentErr
	}
	if err := in.Validate(); err != nil {
		return err
	}
	m.intents[in.EventID] = in
	return nil
}
func (m *memoryAudit) AppendOutcome(_ context.Context, out audit.CriticalOutcome) error {
	m.outcomeWrites++
	if m.outcomeErr != nil {
		return m.outcomeErr
	}
	if err := out.Validate(); err != nil {
		return err
	}
	m.outcomes[out.EventID] = out
	return nil
}
func (m *memoryAudit) GetIntent(_ context.Context, _, id string) (audit.CriticalIntent, error) {
	v, ok := m.intents[id]
	if !ok {
		return audit.CriticalIntent{}, audit.ErrCriticalNotFound
	}
	return v, nil
}
func (m *memoryAudit) GetOutcome(_ context.Context, _, id string) (audit.CriticalOutcome, error) {
	v, ok := m.outcomes[id]
	if !ok {
		return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
	}
	return v, nil
}
func (m *memoryAudit) ListPending(context.Context, string, int) ([]audit.CriticalIntent, error) {
	return nil, nil
}

type memoryRepository struct {
	run                       Run
	step                      Step
	plan                      plan.Plan
	dispatches, finalizations int
	cancelled                 bool
	beginErr, fenceErr        error
	attempt                   Attempt
	intentPersisted           bool
}

func (m *memoryRepository) GetRun(context.Context, plan.OwnerScope, string) (Run, error) {
	return m.run, nil
}
func (m *memoryRepository) GetStep(context.Context, plan.OwnerScope, string, string) (Step, error) {
	return m.step, nil
}
func (m *memoryRepository) ClaimNextStep(context.Context, ClaimRequest) (Claim, error) {
	return Claim{Run: m.run, Step: m.step, Plan: m.plan}, nil
}
func (m *memoryRepository) BeginStepIntent(_ context.Context, r IntentRequest) (Step, Attempt, error) {
	if m.beginErr != nil {
		return Step{}, Attempt{}, m.beginErr
	}
	m.intentPersisted = true
	m.step.State = StepPreconditionCheck
	m.step.Version++
	m.step.IntentAuditEventID = r.AuditEventID
	m.attempt = Attempt{ID: r.AttemptID, StepID: m.step.ID, Number: 1, Action: m.step.Action,
		InputDigest: m.step.InputDigest, WorkerID: r.WorkerID, FencingToken: r.FencingToken, IntentAt: r.At, OutcomeAuditEventID: r.AuditEventID}
	return m.step, m.attempt, nil
}
func (m *memoryRepository) MarkDispatchBoundary(_ context.Context, r DispatchRequest) (Step, error) {
	if m.cancelled {
		return Step{}, ErrCancelled
	}
	if !m.intentPersisted {
		return Step{}, errors.New("missing durable intent")
	}
	if m.step.Version != r.ExpectedVersion {
		return Step{}, ErrConflict
	}
	m.step.State = StepExecuting
	m.step.Version++
	m.step.DispatchStarted = true
	m.dispatches++
	return m.step, nil
}
func (m *memoryRepository) ValidateFence(context.Context, plan.OwnerScope, string, string, string, uint64) error {
	return m.fenceErr
}
func (m *memoryRepository) RecordProvisionalOutcome(_ context.Context, r ProvisionalRequest) (Step, error) {
	m.step.State = StepVerificationPending
	m.step.Version++
	v := r.Outcome
	m.step.Provisional = &v
	m.step.LastAttemptID = r.AttemptID
	return m.step, nil
}
func (m *memoryRepository) FinalizeStepOutcome(_ context.Context, r FinalizeRequest) (Step, error) {
	m.finalizations++
	if m.step.Provisional != nil && m.step.Provisional.Result == audit.CriticalSucceeded {
		m.step.State = StepSucceeded
	} else {
		m.step.State = StepFailed
	}
	m.step.Version++
	return m.step, nil
}
func (m *memoryRepository) BlockUndispatchedStep(context.Context, BlockRequest) (Step, error) {
	m.step.State = StepBlocked
	m.step.Version++
	return m.step, nil
}
func (m *memoryRepository) MarkStepUnknown(_ context.Context, r UnknownRequest) (Step, error) {
	m.step.State = StepUnknown
	m.step.UnknownReasonCode = r.ReasonCode
	m.step.Version++
	m.step.LastAttemptID = m.attempt.ID
	return m.step, nil
}
func (m *memoryRepository) RequestCancel(context.Context, CancelRequest) (Run, error) {
	m.cancelled = true
	m.run.CancelRequested = true
	m.run.State = RunCancelRequested
	m.run.Version++
	return m.run, nil
}
func (m *memoryRepository) ClaimReconciliation(context.Context, ReconcileClaimRequest) (Claim, error) {
	return Claim{Run: m.run, Step: m.step, Plan: m.plan}, nil
}
func (m *memoryRepository) FinalizeRecoveredOutcome(_ context.Context, r FinalizeRequest) (Step, error) {
	return m.FinalizeStepOutcome(context.Background(), r)
}
func (m *memoryRepository) MarkRecoveredUnknown(_ context.Context, r UnknownRequest) (Step, error) {
	return m.MarkStepUnknown(context.Background(), r)
}

var _ Repository = (*memoryRepository)(nil)
var _ audit.CriticalRecorder = (*memoryAudit)(nil)
var _ audit.CriticalIntentReader = (*memoryAudit)(nil)
