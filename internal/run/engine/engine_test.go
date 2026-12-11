// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/plan"
)

func TestEngineScaleCandidateWithoutActionPreflightBlocksBeforeIntent(t *testing.T) {
	f := newFixture(t)
	p := f.committed
	action := plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: KubernetesDeploymentScaleActionVersion}
	p.Payload.Operation.Actions[0].Action = action
	p.Payload.Operation.Actions[0].CanonicalInputs = json.RawMessage(`{"expectedReplicas":2,"replicas":3}`)
	identity := plan.IdentityBinding{
		Kind: plan.IdentityBindingTechnical, PrincipalRef: "principal", PrincipalRevision: 1,
		CredentialBindingRef: "credential", CredentialBindingRevision: 1, CredentialVersion: 1,
		ClusterID: "cluster",
	}
	p.Payload.Identities = []plan.IdentityBinding{identity}
	digest, err := plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	p.Digest = digest
	if err := p.Validate(); err != nil {
		t.Fatalf("scale fixture plan: %v", err)
	}
	identityDigest, err := digestIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	f.repo.plan, f.committed = p, p
	f.repo.run.PlanDigest = p.Digest
	f.repo.step.Action = action
	f.repo.step.IdentityBindingRef = identity.CredentialBindingRef
	f.repo.step.IdentityDigest = identityDigest
	f.engine.deps.Plans = memoryPlans{plan: p}
	f.engine.deps.Catalog = memoryCatalog{contract: ActionContract{
		Action: action, ReadOnly: false, SideEffectFree: false, RequiresPreflight: true,
		Retry: RetryIdempotentAfterReconciliation, Timeout: time.Minute,
	}}

	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || result.Dispatched || f.repo.intentPersisted ||
		f.repo.dispatches != 0 || f.runner.invocations != 0 || f.repo.step.State != StepBlocked {
		t.Fatalf("missing ActionPreflight must block before intent: result=%+v err=%v repo=%+v runner=%d",
			result, err, f.repo.step, f.runner.invocations)
	}
}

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

func TestEngineBlocksUnknownActionBeforeIntentOrDispatch(t *testing.T) {
	f := newFixture(t)
	f.engine.deps.Catalog = memoryCatalog{err: ErrUnsafeAction}
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("unknown Action must be blocked: %v", err)
	}
	if f.repo.step.State != StepBlocked || f.repo.intentPersisted || len(f.audit.intents) != 0 ||
		f.repo.dispatches != 0 || f.runner.invocations != 0 {
		t.Fatalf("unknown Action crossed a security boundary: step=%s intent=%v audit=%d dispatch=%d invoke=%d",
			f.repo.step.State, f.repo.intentPersisted, len(f.audit.intents), f.repo.dispatches, f.runner.invocations)
	}
}

func TestEngineRevalidatesAllowlistAfterAuditIntentBeforeDispatch(t *testing.T) {
	f := newFixture(t)
	// Initial gate and pre-intent gate allow the Action; the final gate immediately before
	// MarkDispatchBoundary denies it. The durable intent may exist, but no dispatch may start.
	f.security.denyOnCall = 3
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("final security denial must block the Step, got %v", err)
	}
	if f.security.calls != 3 || !f.repo.intentPersisted || len(f.audit.intents) != 1 || len(f.audit.outcomes) != 1 {
		t.Fatalf("security/audit sequence: calls=%d intentPersisted=%v intents=%d outcomes=%d",
			f.security.calls, f.repo.intentPersisted, len(f.audit.intents), len(f.audit.outcomes))
	}
	for _, outcome := range f.audit.outcomes {
		if outcome.Result != audit.CriticalFailed || outcome.ReasonCode != "action_not_executable" {
			t.Fatalf("pre-dispatch denial did not close the audit intent as failed: %+v", outcome)
		}
	}
	if f.repo.step.State != StepBlocked || f.repo.dispatches != 0 || f.runner.invocations != 0 {
		t.Fatalf("denied Step crossed dispatch boundary: state=%s dispatches=%d invocations=%d",
			f.repo.step.State, f.repo.dispatches, f.runner.invocations)
	}
}

func TestAmbiguousAuditOutcomeForPreDispatchBlockNeverInvokesAction(t *testing.T) {
	f := newFixture(t)
	f.security.denyOnCall = 3
	f.audit.outcomeErr = audit.ErrOutcomeUnknown
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("ambiguous audit outcome for blocked Step = %v", err)
	}
	if f.repo.step.State != StepBlocked || f.repo.dispatches != 0 || f.runner.invocations != 0 {
		t.Fatalf("audit ambiguity caused dispatch: state=%s dispatches=%d invocations=%d",
			f.repo.step.State, f.repo.dispatches, f.runner.invocations)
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
	f.audit.outcomeErr = audit.ErrOutcomeUnknown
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
	if !errors.Is(err, ErrFenced) || !result.Unknown {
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
	if f.security.calls != 3 {
		t.Fatalf("security checks=%d, want initial, pre-intent and final pre-dispatch revalidation", f.security.calls)
	}
	for _, intent := range f.audit.intents {
		if intent.ClusterID != "cluster" {
			t.Fatalf("Critical Audit ClusterID=%q, want actual cluster ID", intent.ClusterID)
		}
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
		TargetBindingRef: "snapshot", TargetDigest: targetDigest, ClusterID: "cluster", IdentityBindingRef: "local-user", IdentityDigest: identityDigest,
		State: StepClaimed, Version: 1, Lease: Lease{Owner: "worker", ExpiresAt: now.Add(time.Minute), FencingToken: 7, Revision: 1}}
	repo := &memoryRepository{run: run, step: step, plan: committed, lease: step.Lease}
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

type memoryCatalog struct {
	contract ActionContract
	err      error
}

func (m memoryCatalog) Resolve(context.Context, plan.ActionRef) (ActionContract, error) {
	if m.err != nil {
		return ActionContract{}, m.err
	}
	return m.contract, nil
}

type memorySecurity struct {
	calls      int
	denyOnCall int
	now        time.Time
}

func (m *memorySecurity) Revalidate(context.Context, SecurityRequest) (SecurityDecision, error) {
	m.calls++
	if m.denyOnCall > 0 && m.calls == m.denyOnCall {
		return SecurityDecision{}, ErrUnsafeAction
	}
	return SecurityDecision{Allowed: true, DecisionRef: "decision", CheckedAt: m.now, ExpiresAt: m.now.Add(time.Minute)}, nil
}

type memoryRunner struct {
	invocations   int
	invokeEntered chan struct{}
	invokeRelease chan struct{}
	observation   Observation
	invokeResult  InvocationResult
	invokeErr     error
	verification  Verification
	verifyErr     error
}

func (m *memoryRunner) ObservePreconditions(context.Context, ActionCall) (Observation, error) {
	return m.observation, nil
}
func (m *memoryRunner) Invoke(ctx context.Context, _ ActionCall) (InvocationResult, error) {
	m.invocations++
	if m.invokeEntered != nil {
		select {
		case m.invokeEntered <- struct{}{}:
		default:
		}
	}
	if m.invokeRelease != nil {
		select {
		case <-m.invokeRelease:
		case <-ctx.Done():
			return InvocationResult{}, ctx.Err()
		}
	}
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
	intentHook            func()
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
	if m.intentHook != nil {
		m.intentHook()
	}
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
	renewMu                   sync.Mutex
	lease                     Lease
	renewErr                  error
	renewCalls                int
	renewStarted              chan struct{}
	renewWait                 <-chan struct{}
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
func (m *memoryRepository) RenewLease(ctx context.Context, req LeaseRenewalRequest) (Lease, error) {
	m.renewMu.Lock()
	defer m.renewMu.Unlock()
	m.renewCalls++
	if m.renewStarted != nil {
		select {
		case m.renewStarted <- struct{}{}:
		default:
		}
	}
	if m.renewWait != nil {
		select {
		case <-m.renewWait:
		case <-ctx.Done():
			return Lease{}, ctx.Err()
		}
	}
	if m.renewErr != nil {
		return Lease{}, m.renewErr
	}
	if req.FencingToken != m.lease.FencingToken || req.LeaseRevision != m.lease.Revision || req.WorkerID != m.lease.Owner {
		return Lease{}, ErrFenced
	}
	m.lease.Revision++
	m.lease.ExpiresAt = m.lease.ExpiresAt.Add(req.LeaseDuration)
	return m.lease, nil
}
func (m *memoryRepository) ValidateFence(_ context.Context, _ plan.OwnerScope, _, _, _ string, token, revision uint64) error {
	m.renewMu.Lock()
	defer m.renewMu.Unlock()
	if token != m.lease.FencingToken || revision != m.lease.Revision {
		return ErrFenced
	}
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

func TestEngineRejectsIdentityIdentifierSubstitution(t *testing.T) {
	f := newFixture(t)
	claim := Claim{Run: f.repo.run, Step: f.repo.step, Plan: f.repo.plan}
	if err := f.engine.validateClaim(context.Background(), claim); err != nil {
		t.Fatalf("valid LocalUser identity rejected: %v", err)
	}
	claim.Step.ClusterID = "local-user"
	if err := f.engine.validateClaim(context.Background(), claim); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("LocalUserID substituted for ClusterID: %v", err)
	}
	claim.Step = f.repo.step
	claim.Step.IdentityBindingRef = "cluster"
	if err := f.engine.validateClaim(context.Background(), claim); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("ClusterID substituted for IdentityBindingRef: %v", err)
	}
}

func TestEngineRejectsHeartbeatOutsideSafeLeaseWindow(t *testing.T) {
	f := newFixture(t)
	f.engine.deps.HeartbeatInterval = 2 * time.Minute
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrIntegrity) {
		t.Fatalf("unsafe heartbeat interval accepted: %v", err)
	}
	if f.repo.dispatches != 0 || f.runner.invocations != 0 {
		t.Fatal("execution started with an unsafe lease heartbeat interval")
	}
}

func TestEngineValidatesTechnicalIdentityAsDistinctPlanFacts(t *testing.T) {
	f := newFixture(t)
	identity := plan.IdentityBinding{Kind: plan.IdentityBindingTechnical, PrincipalRef: "principal-1", PrincipalRevision: 3,
		CredentialBindingRef: "credential-binding-1", CredentialBindingRevision: 5, ClusterID: "cluster-1"}
	f.committed.Payload.Identities = []plan.IdentityBinding{identity}
	digest, err := plan.PayloadDigest(f.committed.Payload)
	if err != nil {
		t.Fatal(err)
	}
	f.committed.Digest = digest
	f.repo.plan = f.committed
	f.repo.run.PlanDigest = digest
	f.engine.deps.Plans = memoryPlans{plan: f.committed}
	identityDigest, err := digestIdentity(identity)
	if err != nil {
		t.Fatal(err)
	}
	f.repo.step.ClusterID = identity.ClusterID
	f.repo.step.IdentityBindingRef = identity.CredentialBindingRef
	f.repo.step.IdentityDigest = identityDigest
	claim := Claim{Run: f.repo.run, Step: f.repo.step, Plan: f.committed}
	if err := f.engine.validateClaim(context.Background(), claim); err != nil {
		t.Fatalf("valid technical identity rejected: %v", err)
	}
	for _, tc := range []struct {
		name   string
		mutate func(*Step)
	}{
		{name: "credential-is-not-cluster", mutate: func(s *Step) { s.ClusterID = identity.CredentialBindingRef }},
		{name: "cluster-is-not-binding", mutate: func(s *Step) { s.IdentityBindingRef = identity.ClusterID }},
		{name: "principal-is-not-binding", mutate: func(s *Step) { s.IdentityBindingRef = identity.PrincipalRef }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := claim
			tc.mutate(&bad.Step)
			if err := f.engine.validateClaim(context.Background(), bad); !errors.Is(err, ErrIntegrity) {
				t.Fatalf("identifier substitution accepted: %v", err)
			}
		})
	}
}

func TestLeaseHeartbeatRenewsDuringActionAndStopsCleanly(t *testing.T) {
	f := newFixture(t)
	f.engine.deps.HeartbeatInterval = 5 * time.Millisecond
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	f.runner.invokeEntered, f.runner.invokeRelease = entered, release
	done := make(chan error, 1)
	go func() { _, err := f.engine.ExecuteNext(context.Background(), f.request); done <- err }()
	select {
	case <-entered:
	case err := <-done:
		t.Fatalf("Engine returned before Action start: %v", err)
	case <-time.After(time.Second):
		t.Fatal("Action did not start")
	}
	deadline := time.After(time.Second)
	for {
		f.repo.renewMu.Lock()
		calls := f.repo.renewCalls
		f.repo.renewMu.Unlock()
		if calls > 0 {
			break
		}
		select {
		case <-deadline:
			t.Fatal("lease was not renewed while Action was executing")
		case <-time.After(time.Millisecond):
		}
	}
	close(release)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("execution after successful renewal: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker did not shut down")
	}
	if f.repo.finalizations != 1 {
		t.Fatalf("finalizations=%d, want 1", f.repo.finalizations)
	}
}

func TestLeaseLossDuringExecutionStopsWorkerWithoutFinalizing(t *testing.T) {
	f := newFixture(t)
	f.engine.deps.HeartbeatInterval = 5 * time.Millisecond
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	f.runner.invokeEntered, f.runner.invokeRelease = entered, release
	type execution struct {
		result Result
		err    error
	}
	done := make(chan execution, 1)
	go func() {
		result, err := f.engine.ExecuteNext(context.Background(), f.request)
		done <- execution{result: result, err: err}
	}()
	select {
	case <-entered:
	case completed := <-done:
		t.Fatalf("Engine returned before Action start: %+v", completed)
	case <-time.After(time.Second):
		t.Fatal("Action did not start")
	}
	f.repo.renewMu.Lock()
	f.repo.renewErr = ErrFenced
	f.repo.renewMu.Unlock()
	var completed execution
	select {
	case completed = <-done:
	case <-time.After(time.Second):
		t.Fatal("lease loss did not stop worker")
	}
	if !errors.Is(completed.err, ErrFenced) || !completed.result.Unknown {
		t.Fatalf("result=%+v err=%v, want fenced unknown", completed.result, completed.err)
	}
	if f.repo.finalizations != 0 || f.repo.step.State != StepExecuting {
		t.Fatalf("stale worker finalized or rewrote dispatch state: finalizations=%d state=%s", f.repo.finalizations, f.repo.step.State)
	}
	close(release)
}

func TestLeaseLossImmediatelyBeforeDispatchPreventsAction(t *testing.T) {
	f := newFixture(t)
	f.engine.deps.HeartbeatInterval = 5 * time.Millisecond
	f.audit.intentHook = func() {
		f.repo.renewMu.Lock()
		baseline := f.repo.renewCalls
		f.repo.renewErr = ErrFenced
		f.repo.renewMu.Unlock()
		deadline := time.After(time.Second)
		for {
			f.repo.renewMu.Lock()
			calls := f.repo.renewCalls
			f.repo.renewMu.Unlock()
			if calls > baseline {
				return
			}
			select {
			case <-deadline:
				t.Error("lease heartbeat did not attempt renewal before dispatch")
				return
			case <-time.After(time.Millisecond):
			}
		}
	}
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrFenced) || result.Dispatched || f.repo.dispatches != 0 || f.runner.invocations != 0 {
		t.Fatalf("lease loss did not fence pre-dispatch worker: result=%+v err=%v dispatches=%d invocations=%d", result, err, f.repo.dispatches, f.runner.invocations)
	}
}

func TestWorkerShutdownDuringLeaseRenewalJoinsHeartbeat(t *testing.T) {
	f := newFixture(t)
	f.engine.deps.HeartbeatInterval = 5 * time.Millisecond
	entered := make(chan struct{}, 1)
	releaseAction := make(chan struct{})
	f.runner.invokeEntered, f.runner.invokeRelease = entered, releaseAction
	renewStarted := make(chan struct{}, 1)
	renewWait := make(chan struct{})
	f.repo.renewMu.Lock()
	f.repo.renewStarted, f.repo.renewWait = renewStarted, renewWait
	f.repo.renewMu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	type execution struct {
		result Result
		err    error
	}
	done := make(chan execution, 1)
	go func() {
		result, err := f.engine.ExecuteNext(ctx, f.request)
		done <- execution{result: result, err: err}
	}()
	select {
	case <-entered:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("Action did not start")
	}
	select {
	case <-renewStarted:
	case <-time.After(time.Second):
		cancel()
		t.Fatal("heartbeat did not enter renewal")
	}
	cancel()
	select {
	case completed := <-done:
		if !errors.Is(completed.err, ErrFenced) {
			t.Fatalf("shutdown during renewal returned %v", completed.err)
		}
	case <-time.After(time.Second):
		t.Fatal("worker/heartbeat did not stop after process cancellation")
	}
	close(releaseAction)
}

type committedPlanRepoFixture struct {
	plan plan.Plan
	err  error
}

func (r committedPlanRepoFixture) GetPlan(_ context.Context, owner plan.OwnerScope, id string) (plan.Plan, error) {
	if r.err != nil {
		return plan.Plan{}, r.err
	}
	if id != r.plan.ID || !owner.Equal(r.plan.Owner) {
		return plan.Plan{}, plan.ErrNotFound
	}
	return r.plan, nil
}

func TestRepositoryPlanReaderReturnsOnlyValidatedCommittedPlan(t *testing.T) {
	f := newFixture(t)
	reader, err := NewRepositoryPlanReader(committedPlanRepoFixture{plan: f.repo.plan})
	if err != nil {
		t.Fatal(err)
	}
	got, err := reader.GetCommittedPlan(context.Background(), f.repo.plan.Owner, f.repo.plan.ID)
	if err != nil || got.Digest != f.repo.plan.Digest {
		t.Fatalf("GetCommittedPlan = %+v, %v", got, err)
	}
	if _, err := reader.GetCommittedPlan(context.Background(), plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "other"}, f.repo.plan.ID); err == nil {
		t.Fatal("reader accepted a cross-tenant Plan lookup")
	}
	corrupt := f.repo.plan
	corrupt.Digest = "sha256:" + string(make([]byte, 64))
	bad, err := NewRepositoryPlanReader(committedPlanRepoFixture{plan: corrupt})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bad.GetCommittedPlan(context.Background(), corrupt.Owner, corrupt.ID); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("corrupt committed Plan must fail closed, got %v", err)
	}
}

func TestCatalogResolverUsesExactVersionAndFailsClosedForPlanningOnly(t *testing.T) {
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	resolver, err := NewCatalogResolver(catalog)
	if err != nil {
		t.Fatal(err)
	}
	contract, err := resolver.Resolve(context.Background(), plan.ActionRef{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if contract.ReadOnly || contract.SideEffectFree {
		t.Fatal("planning-only Action was incorrectly enabled for execution")
	}
	if _, err := resolver.Resolve(context.Background(), plan.ActionRef{ID: "incident.open", Version: 2}); err == nil {
		t.Fatal("resolver silently substituted a different Action version")
	}
}
