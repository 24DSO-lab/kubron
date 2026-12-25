// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
)

func testTime() time.Time { return time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC) }

func TestRunTransitionTableMatchesADR0046(t *testing.T) {
	states := []RunState{RunDraft, RunPlanned, RunAwaitingApproval, RunApproved, RunQueued, RunRunning, RunVerifying,
		RunSucceeded, RunPartiallySucceeded, RunFailed, RunBlocked, RunCancelRequested, RunCancelled, RunInterrupted, RunUnknown, RunExpired}
	want := map[[2]RunState]bool{
		{RunQueued, RunRunning}: true, {RunQueued, RunBlocked}: true, {RunQueued, RunExpired}: true, {RunQueued, RunCancelRequested}: true,
		{RunRunning, RunVerifying}: true, {RunRunning, RunBlocked}: true, {RunRunning, RunCancelRequested}: true, {RunRunning, RunInterrupted}: true, {RunRunning, RunUnknown}: true,
		{RunVerifying, RunSucceeded}: true, {RunVerifying, RunPartiallySucceeded}: true, {RunVerifying, RunFailed}: true, {RunVerifying, RunUnknown}: true, {RunVerifying, RunCancelRequested}: true,
		{RunBlocked, RunQueued}: true, {RunBlocked, RunCancelRequested}: true, {RunInterrupted, RunQueued}: true, {RunInterrupted, RunUnknown}: true,
		{RunUnknown, RunQueued}: true, {RunUnknown, RunVerifying}: true,
		{RunCancelRequested, RunCancelled}: true, {RunCancelRequested, RunPartiallySucceeded}: true, {RunCancelRequested, RunUnknown}: true,
		{RunCancelRequested, RunVerifying}: true, {RunCancelRequested, RunFailed}: true,
	}
	for _, from := range states {
		for _, to := range states {
			if got := CanTransitionRun(from, to); got != want[[2]RunState{from, to}] {
				t.Errorf("Run transition %s -> %s: got %v", from, to, got)
			}
		}
	}
}

func TestStepTransitionTableMatchesADR0046(t *testing.T) {
	states := []StepState{StepPending, StepClaimed, StepPreconditionCheck, StepExecuting, StepVerificationPending,
		StepSucceeded, StepFailed, StepBlocked, StepRetryWait, StepCancelRequested, StepInterrupted, StepUnknown,
		StepCompensating, StepCompensated, StepCompensationFailed}
	want := map[[2]StepState]bool{
		{StepPending, StepClaimed}: true, {StepPending, StepBlocked}: true, {StepPending, StepCancelRequested}: true,
		{StepRetryWait, StepClaimed}: true, {StepRetryWait, StepBlocked}: true, {StepRetryWait, StepPending}: true, {StepRetryWait, StepCancelRequested}: true,
		{StepClaimed, StepPreconditionCheck}: true, {StepClaimed, StepPending}: true, {StepClaimed, StepBlocked}: true, {StepClaimed, StepCancelRequested}: true, {StepClaimed, StepInterrupted}: true,
		{StepPreconditionCheck, StepExecuting}: true, {StepPreconditionCheck, StepBlocked}: true, {StepPreconditionCheck, StepFailed}: true, {StepPreconditionCheck, StepCancelRequested}: true, {StepPreconditionCheck, StepInterrupted}: true,
		{StepExecuting, StepVerificationPending}: true, {StepExecuting, StepFailed}: true, {StepExecuting, StepUnknown}: true, {StepExecuting, StepCancelRequested}: true, {StepExecuting, StepInterrupted}: true,
		{StepVerificationPending, StepSucceeded}: true, {StepVerificationPending, StepFailed}: true, {StepVerificationPending, StepRetryWait}: true, {StepVerificationPending, StepUnknown}: true, {StepVerificationPending, StepCancelRequested}: true, {StepVerificationPending, StepInterrupted}: true,
		{StepBlocked, StepPending}: true, {StepBlocked, StepCancelRequested}: true,
		{StepUnknown, StepSucceeded}: true, {StepUnknown, StepFailed}: true, {StepUnknown, StepRetryWait}: true, {StepUnknown, StepBlocked}: true,
		{StepInterrupted, StepUnknown}: true, {StepInterrupted, StepPending}: true,
		{StepCancelRequested, StepSucceeded}: true, {StepCancelRequested, StepFailed}: true, {StepCancelRequested, StepUnknown}: true,
	}
	for _, from := range states {
		for _, to := range states {
			if got := CanTransitionStep(from, to); got != want[[2]StepState{from, to}] {
				t.Errorf("Step transition %s -> %s: got %v", from, to, got)
			}
		}
	}
}

func TestRunVersionConflictAndUnknownCannotBecomeFailed(t *testing.T) {
	now := testTime()
	r := Run{id: "run-1", state: RunQueued, version: 2, createdAt: now, updatedAt: now}
	tr, _ := NewRunTransition(RunRunning, "", now.Add(time.Second))
	if _, err := r.Transition(1, tr); !errors.Is(err, ErrVersionConflict) {
		t.Fatalf("want version conflict, got %v", err)
	}
	r.state = RunUnknown
	if _, err := r.Transition(2, func() RunTransition { x, _ := NewRunTransition(RunFailed, "failed", now.Add(time.Second)); return x }()); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("unknown must not become failed: %v", err)
	}
}

func TestStepCannotBypassDispatchAndVerification(t *testing.T) {
	now := testTime()
	s := Step{id: "step-1", state: StepPreconditionCheck, version: 2, updatedAt: now}
	exec, _ := NewStepTransition(StepExecuting, "", now.Add(time.Second))
	if _, err := s.Transition(2, exec.WithDispatchBoundary(Attempt{})); !errors.Is(err, ErrInvalid) {
		t.Fatalf("dispatch without durable intent must fail, got %v", err)
	}
	s.state = StepVerificationPending
	s.dispatchCommitted = true
	s.version = 3
	ok, _ := NewStepTransition(StepSucceeded, "", now.Add(2*time.Second))
	if _, err := s.Transition(3, ok); !errors.Is(err, ErrInvalid) {
		t.Fatalf("success without verification/audit must fail, got %v", err)
	}
	s.state = StepUnknown
	if _, err := s.Transition(3, func() StepTransition {
		x, _ := NewStepTransition(StepRetryWait, "retry", now.Add(2*time.Second))
		return x.WithRetryAt(now.Add(time.Hour))
	}()); !errors.Is(err, ErrInvalid) {
		t.Fatalf("retry without reconciliation evidence must fail, got %v", err)
	}
}

func TestStepFencingTokenMonotonicAndLeaseCannotBeResurrected(t *testing.T) {
	now := testTime()
	pending := Step{id: "step-guard", state: StepPending, version: 1, updatedAt: now}
	claimTransition, _ := NewStepTransition(StepClaimed, "", now.Add(time.Second))
	if _, err := pending.Transition(1, claimTransition); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("generic transition bypassed fenced claim: %v", err)
	}
	s := Step{id: "step-1", owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"},
		runID: "run-1", state: StepPending, version: 1, createdAt: now, updatedAt: now}
	claimed, err := s.Claim(1, "worker-1", now.Add(time.Minute), now, RunQueued, LeaseExecution)
	if err != nil {
		t.Fatal(err)
	}
	firstToken := claimed.lease.fencing
	firstLeaseRevision := claimed.lease.revision
	if firstToken != 1 || claimed.attempt != 1 {
		t.Fatalf("unexpected first claim: token=%d attempt=%d", firstToken, claimed.attempt)
	}
	if _, err := claimed.RenewLease("worker-1", firstToken, claimed.lease.revision, now.Add(2*time.Minute), now.Add(time.Minute)); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expired lease renewal must fail: %v", err)
	}
	pendingTransition, _ := NewStepTransition(StepPending, "lease_expired", now.Add(2*time.Minute))
	pending, err = claimed.Transition(claimed.version, pendingTransition)
	if err != nil {
		t.Fatal(err)
	}
	reclaimed, err := pending.Claim(pending.version, "worker-2", now.Add(4*time.Minute), now.Add(2*time.Minute), RunRunning, LeaseExecution)
	if err != nil {
		t.Fatal(err)
	}
	if reclaimed.lease.fencing <= firstToken || reclaimed.lease.revision <= firstLeaseRevision || reclaimed.attempt != 2 {
		t.Fatalf("fencing/attempt did not increase: %+v", reclaimed)
	}
}

func TestStepIntentAndDispatchRequireFencedAttempt(t *testing.T) {
	now := testTime()
	s := Step{id: "step-1", owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"},
		runID: "run-1", state: StepPending, version: 1, createdAt: now, updatedAt: now,
		actionID: "action-1", actionVersion: 1, inputDigest: digestValue("input")}
	s, err := s.Claim(1, "worker-1", now.Add(time.Minute), now, RunQueued, LeaseExecution)
	if err != nil {
		t.Fatal(err)
	}
	pre, _ := NewStepTransition(StepPreconditionCheck, "", now.Add(time.Second))
	s, err = s.Transition(s.version, pre)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := NewAttempt(s, "attempt-1", "worker-1", s.lease.fencing, now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	s, err = s.RecordIntent(s.version, attempt, "audit-intent-1", now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	dispatch, _ := NewStepTransition(StepExecuting, "", now.Add(3*time.Second))
	dispatch = dispatch.WithDispatchBoundary(attempt)
	s, err = s.Transition(s.version, dispatch)
	if err != nil {
		t.Fatal(err)
	}
	dispatchedAttempt, ok := dispatch.Attempt()
	if !ok {
		t.Fatal("dispatch transition did not expose immutable Attempt snapshot")
	}
	if !s.dispatchCommitted || s.lastAttemptID != "attempt-1" || s.intentAuditEventID != "audit-intent-1" {
		t.Fatal("dispatch boundary did not preserve durable intent provenance")
	}
	outcome, err := dispatchedAttempt.WithOutcome("provider-result-1", "verification-1", "succeeded")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := outcome.WithOutcome("provider-result-2", "verification-2", "failed"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("immutable Attempt outcome was overwritten: %v", err)
	}
	if dispatchedAttempt.outcomeRef != "" {
		t.Fatal("WithOutcome mutated the original Attempt value")
	}
	s, err = s.RequestCancel(s.version, s.lease.owner, s.lease.fencing, s.lease.revision, now.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if s.lease.Empty() {
		t.Fatal("post-dispatch cancellation must retain lease for verification/reconciliation")
	}
	verified, _ := NewStepTransition(StepSucceeded, "", now.Add(5*time.Second))
	verified = verified.WithVerification("verification-1", "audit-outcome-1").WithAttemptOutcome(dispatchedAttempt, "provider-result-1", "verification-1", "succeeded")
	s, err = s.Transition(s.version, verified)
	if err != nil {
		t.Fatalf("cancelled in-flight Step must settle from verified result: %v", err)
	}
	if s.state != StepSucceeded || !s.lease.Empty() {
		t.Fatal("verified cancellation outcome not settled")
	}
}

func TestIdempotencyReplayAndConflict(t *testing.T) {
	d1 := digestValue(struct{ A string }{A: "same"})
	d2 := digestValue(struct{ A string }{A: "different"})
	replayed, err := CheckIdempotency(d1, d1)
	if err != nil || !replayed {
		t.Fatalf("identical command should replay: %v %v", replayed, err)
	}
	replayed, err = CheckIdempotency(d1, d2)
	if replayed || !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("different payload should conflict: %v %v", replayed, err)
	}
}

func TestOwnerScopeValidationAndCrossTenantRequestMismatch(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	if err := owner.Validate(); err != nil {
		t.Fatal(err)
	}
	if err := (plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-1"}).Validate(); err == nil {
		t.Fatal("team owner without team ID accepted")
	}
	r := CreateRunRequest{Plan: plan.Plan{}, Run: Run{owner: owner}}
	if err := r.Validate(); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("empty/non-committed Plan accepted: %v", err)
	}
}

type testPlanReader struct {
	p         plan.Plan
	approvals []plan.ApprovalEvent
	getErr    error
	listErr   error
	reads     int
}

func (r *testPlanReader) GetPlan(_ context.Context, _ OwnerScope, _ string) (plan.Plan, error) {
	r.reads++
	return r.p, r.getErr
}
func (r *testPlanReader) ListApprovals(context.Context, OwnerScope, string) ([]plan.ApprovalEvent, error) {
	return append([]plan.ApprovalEvent(nil), r.approvals...), r.listErr
}

type allowRunAuthorizer struct {
	err   error
	calls int
}

func (a *allowRunAuthorizer) AuthorizeCreateRun(context.Context, plan.ActorRef, OwnerScope, string) error {
	a.calls++
	return a.err
}

type allowActionValidator struct {
	err   error
	calls int
}

func (a *allowActionValidator) ValidateAction(context.Context, string, plan.OperationRef, plan.ActionRef) error {
	a.calls++
	return a.err
}

type captureRunRepository struct {
	request        CreateRunRequest
	calls          int
	existing       *CreateRunReceipt
	existingDigest Digest
}

func (r *captureRunRepository) CreateRun(_ context.Context, request CreateRunRequest) (CreateRunReceipt, error) {
	r.calls++
	r.request = request
	if err := request.Validate(); err != nil {
		return CreateRunReceipt{}, err
	}
	receipt, err := NewCreateRunReceipt(request.Run, request.Steps, false)
	if err != nil {
		return CreateRunReceipt{}, err
	}
	r.existing = &receipt
	r.existingDigest = request.RequestDigest
	return receipt, nil
}
func (r *captureRunRepository) ResolveCreateRunIdempotency(_ context.Context, owner OwnerScope, key IdempotencyKey, digest Digest) (CreateRunReceipt, error) {
	if r.existing == nil {
		return CreateRunReceipt{}, ErrNotFound
	}
	if !r.existing.run.owner.Equal(owner) || r.existing.run.idempotencyKey != key {
		return CreateRunReceipt{}, ErrNotFound
	}
	if r.existingDigest != digest {
		return CreateRunReceipt{}, ErrIdempotencyConflict
	}
	return NewCreateRunReceipt(r.existing.run, r.existing.steps, true)
}
func (*captureRunRepository) GetRun(context.Context, OwnerScope, RunID) (Run, error) {
	return Run{}, ErrNotFound
}
func (*captureRunRepository) ListRuns(context.Context, OwnerScope, RunFilter, PageCursor, int) ([]Run, PageCursor, error) {
	return nil, PageCursor{}, nil
}
func (*captureRunRepository) TransitionRun(context.Context, TransitionRunCommand) (TransitionRunReceipt, error) {
	return TransitionRunReceipt{}, ErrUnavailable
}
func (*captureRunRepository) UpdateOutcomeSummary(context.Context, UpdateOutcomeSummaryCommand) (TransitionRunReceipt, error) {
	return TransitionRunReceipt{}, ErrUnavailable
}
func (*captureRunRepository) RequestCancel(context.Context, CancelRunCommand) (CancelRunReceipt, error) {
	return CancelRunReceipt{}, ErrUnavailable
}

func validCommittedPlan(t *testing.T, owner plan.OwnerScope, quorum uint16) plan.Plan {
	t.Helper()
	now := testTime()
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
	p := plan.Plan{ID: "plan-1", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now.Add(time.Second), AuditEventID: "audit-plan-1"}
	if err := p.Validate(); err != nil {
		t.Fatalf("test plan invalid: %v", err)
	}
	return p
}

func TestCreateRunUsesOnlyCommittedPlanAndPreservesProvenance(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := validCommittedPlan(t, owner, 0)
	reader := &testPlanReader{p: p}
	auth := &allowRunAuthorizer{}
	actions := &allowActionValidator{}
	repo := &captureRunRepository{}
	ids := 0
	svc, err := NewCreateRunService(CreateRunServiceDeps{Plans: reader, Authorizer: auth, Actions: actions, Runs: repo,
		Clock: func() time.Time { return testTime().Add(2 * time.Second) },
		NewID: func() (string, error) { ids++; return fmt.Sprintf("runstep-%d", ids), nil }})
	if err != nil {
		t.Fatal(err)
	}
	cmd := CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-1", CorrelationRef: "request-1"}
	receipt, err := svc.CreateRun(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if repo.calls != 1 || actions.calls != 1 || auth.calls != 1 {
		t.Fatalf("unexpected calls: repo=%d actions=%d auth=%d", repo.calls, actions.calls, auth.calls)
	}
	got := receipt.Run()
	if got.State() != RunQueued || got.PlanID() != p.ID || got.Initiator() != p.Payload.Provenance.Initiator ||
		got.Trigger() != p.Payload.Provenance || got.RequestedBy() != cmd.RequestedBy {
		t.Fatal("Run did not preserve immutable Plan provenance/requester separation")
	}
	if len(receipt.Steps()) != 1 || receipt.Steps()[0].ActionID() != "action-1" ||
		receipt.Steps()[0].TargetBindingRef() != "snapshot-1" || receipt.Steps()[0].IdentityBindingRef() != "credential-1" {
		t.Fatal("Step manifest does not reference exact immutable Plan bindings")
	}
}

func TestCreateRunRejectsUncommittedOrDigestMismatchedPlan(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	reader := &testPlanReader{}
	auth := &allowRunAuthorizer{}
	actions := &allowActionValidator{}
	repo := &captureRunRepository{}
	svc, err := NewCreateRunService(CreateRunServiceDeps{Plans: reader, Authorizer: auth, Actions: actions, Runs: repo, Clock: func() time.Time { return testTime() }})
	if err != nil {
		t.Fatal(err)
	}
	cmd := CreateRunCommand{Owner: owner, PlanID: "plan-1", PlanDigest: digestValue("not-a-plan"), Provenance: validCommittedPlan(t, owner, 0).Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-1"}
	if _, err := svc.CreateRun(context.Background(), cmd); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("uncommitted Plan accepted: %v", err)
	}
	if repo.calls != 0 {
		t.Fatal("repository called for uncommitted Plan")
	}
	reader.p = validCommittedPlan(t, owner, 0)
	cmd.PlanDigest = digestValue("wrong-digest")
	if _, err := svc.CreateRun(context.Background(), cmd); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("digest mismatch accepted: %v", err)
	}
	if repo.calls != 0 {
		t.Fatal("repository called for mismatched Plan digest")
	}
}

func TestCreateRunRequiresSatisfiedApproval(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	reader := &testPlanReader{p: validCommittedPlan(t, owner, 1)}
	repo := &captureRunRepository{}
	svc, err := NewCreateRunService(CreateRunServiceDeps{Plans: reader, Authorizer: &allowRunAuthorizer{},
		Actions: &allowActionValidator{}, Runs: repo, Clock: func() time.Time { return testTime().Add(2 * time.Second) }})
	if err != nil {
		t.Fatal(err)
	}
	cmd := CreateRunCommand{Owner: owner, PlanID: reader.p.ID, PlanDigest: Digest(reader.p.Digest), Provenance: reader.p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-1"}
	if _, err := svc.CreateRun(context.Background(), cmd); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("Plan with pending approval accepted: %v", err)
	}
	if repo.calls != 0 {
		t.Fatal("repository called while approval requirement unsatisfied")
	}
}

func TestCreateRunDigestBindsRequesterAndCorrelationProvenance(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := validCommittedPlan(t, owner, 0)
	cmd := CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-1", CorrelationRef: "request-1"}
	a, err := createRunRequestDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	b, err := createRunRequestDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if a != b {
		t.Fatal("canonical CreateRun digest is not deterministic")
	}
	cmd.CorrelationRef = "request-2"
	c, err := createRunRequestDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if a != c {
		t.Fatal("transport correlation ID must not affect CreateRun digest")
	}
	cmd.CorrelationRef = "request-1"
	cmd.RequestedBy.ID = "different-actor"
	d, err := createRunRequestDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if a == d {
		t.Fatal("authenticated requester not included in CreateRun digest")
	}
	cmd.RequestedBy.ID = "operator"
	cmd.Provenance.TriggerRef = "different-trigger"
	e, err := createRunRequestDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if a == e {
		t.Fatal("normalized trigger provenance not included in CreateRun digest")
	}
	cmd.Provenance = p.Payload.Provenance
	cmd.Provenance.CreatedAt = cmd.Provenance.CreatedAt.Add(time.Hour)
	fresh, err := createRunRequestDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if a != fresh {
		t.Fatal("non-semantic provenance timestamp affected CreateRun digest")
	}
}

func TestRunOutcomeSummaryIsVersionedAndGuardsTerminalAggregation(t *testing.T) {
	now := testTime()
	r := Run{id: "run-1", state: RunVerifying, version: 1, createdAt: now, updatedAt: now, stepIDs: []StepID{"step-1", "step-2"}}
	summary, err := NewOutcomeSummary(2, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	r, err = r.UpdateOutcomeSummary(1, summary, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if r.Version() != 2 {
		t.Fatalf("summary mutation did not increment version: %d", r.Version())
	}
	transition, _ := NewRunTransition(RunSucceeded, "", now.Add(2*time.Second))
	r, err = r.Transition(2, transition)
	if err != nil || r.State() != RunSucceeded || r.Version() != 3 {
		t.Fatalf("valid aggregate transition failed: state=%s version=%d err=%v", r.State(), r.Version(), err)
	}
	if _, err = r.UpdateOutcomeSummary(3, summary, now.Add(3*time.Second)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("terminal Run outcome mutation accepted: %v", err)
	}
}

func TestRunTerminalAggregationRejectsPartialOrUnknownOutcomes(t *testing.T) {
	now := testTime()
	newRun := func() Run {
		return Run{id: "run-1", state: RunVerifying, version: 1, createdAt: now, updatedAt: now, stepIDs: []StepID{"step-1", "step-2"}}
	}
	failed, _ := NewOutcomeSummary(0, 1, 1, 0)
	r := newRun()
	r.outcome = failed
	toFailed, _ := NewRunTransition(RunFailed, "failed", now.Add(time.Second))
	if _, err := r.Transition(1, toFailed); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("partial failures aggregated as failed: %v", err)
	}
	unknown, _ := NewOutcomeSummary(1, 0, 0, 1)
	r = newRun()
	r.outcome = unknown
	if _, err := r.Transition(1, toFailed); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("unknown outcome aggregated as failed: %v", err)
	}
	toUnknown, _ := NewRunTransition(RunUnknown, "outcome_unknown", now.Add(time.Second))
	if got, err := r.Transition(1, toUnknown); err != nil || got.State() != RunUnknown {
		t.Fatalf("unknown aggregate rejected: %v", err)
	}
}

func TestLeaseCommandsShareMaximumDurationContract(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	claim := ClaimStepCommand{Owner: owner, RunID: "run-1", StepID: "step-1", WorkerID: "worker-1",
		ExpectedVersion: 1, CommandID: "claim-1", LeaseDuration: MaxLeaseDuration + time.Nanosecond, Purpose: LeaseExecution}
	claim.CommandDigest, _ = ClaimStepCommandDigest(claim)
	if !errors.Is(claim.Validate(), ErrInvalid) {
		t.Fatal("claim accepted a lease duration above the shared maximum")
	}
	renew := RenewLeaseCommand{Owner: owner, StepID: "step-1", WorkerID: "worker-1", FencingToken: 1,
		ExpectedLeaseRevision: 1, CommandID: "renew-1", LeaseDuration: MaxLeaseDuration + time.Nanosecond}
	renew.CommandDigest, _ = RenewLeaseCommandDigest(renew)
	if !errors.Is(renew.Validate(), ErrInvalid) {
		t.Fatal("renewal accepted a lease duration above the shared maximum")
	}
}

func TestTypedCommandDigestsBindVersionAndTransition(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	at := testTime().Add(time.Second)
	transition, _ := NewRunTransition(RunRunning, "", at)
	cmd := TransitionRunCommand{Owner: owner, RunID: "run-1", ExpectedVersion: 4, CommandID: "cmd-1", Transition: transition}
	digest, err := TransitionRunCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	cmd.CommandDigest = digest
	if err := cmd.Validate(); err != nil {
		t.Fatalf("valid command rejected: %v", err)
	}
	cmd.ExpectedVersion++
	if err := cmd.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("changed expected version retained old digest: %v", err)
	}
}

func TestCreateRunRejectsCrossTenantPlanAndUnauthorizedRequester(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	other := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-2"}
	reader := &testPlanReader{p: validCommittedPlan(t, other, 0)}
	auth := &allowRunAuthorizer{}
	repo := &captureRunRepository{}
	svc, err := NewCreateRunService(CreateRunServiceDeps{Plans: reader, Authorizer: auth, Actions: &allowActionValidator{}, Runs: repo,
		Clock: func() time.Time { return testTime().Add(2 * time.Second) }})
	if err != nil {
		t.Fatal(err)
	}
	cmd := CreateRunCommand{Owner: owner, PlanID: reader.p.ID, PlanDigest: Digest(reader.p.Digest), Provenance: reader.p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-1"}
	if _, err := svc.CreateRun(context.Background(), cmd); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("cross-tenant Plan accepted: %v", err)
	}
	if repo.calls != 0 {
		t.Fatal("cross-tenant Plan reached repository")
	}
	auth.err = ErrForbidden
	reader.p = validCommittedPlan(t, owner, 0)
	cmd.PlanDigest = Digest(reader.p.Digest)
	reader.reads = 0
	if _, err := svc.CreateRun(context.Background(), cmd); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unauthorized requester accepted: %v", err)
	}
	if reader.reads != 0 || repo.calls != 0 {
		t.Fatal("Plan read or create happened before authorization")
	}
}

func TestCommittedPlanCloneDetachesMutableSlices(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	original := validCommittedPlan(t, owner, 0)
	cloned, err := cloneCommittedPlan(original)
	if err != nil {
		t.Fatal(err)
	}
	original.Payload.Operation.Actions[0].Action.ID = "mutated-action"
	original.Payload.Identities[0].ClusterID = "mutated-cluster"
	if cloned.Payload.Operation.Actions[0].Action.ID != "action-1" || cloned.Payload.Identities[0].ClusterID != "cluster-1" {
		t.Fatal("committed Plan snapshot aliases mutable source slices")
	}
	if err := cloned.Validate(); err != nil {
		t.Fatalf("cloned immutable Plan no longer validates: %v", err)
	}
}

func TestRunCannotExpireBeforePlanExpiry(t *testing.T) {
	now := testTime()
	r := Run{id: "run-1", state: RunQueued, version: 1, createdAt: now, updatedAt: now, expiresAt: now.Add(time.Hour)}
	expired, _ := NewRunTransition(RunExpired, "expired", now.Add(time.Minute))
	if _, err := r.Transition(1, expired); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("Run expired early: %v", err)
	}
	expired, _ = NewRunTransition(RunExpired, "expired", now.Add(time.Hour))
	if _, err := r.Transition(1, expired); err != nil {
		t.Fatalf("Run did not expire at Plan expiry: %v", err)
	}
}

func TestRunCancellationUsesDedicatedVersionedCommand(t *testing.T) {
	now := testTime()
	r := Run{id: "run-1", state: RunQueued, version: 2, createdAt: now, updatedAt: now}
	generic, _ := NewRunTransition(RunCancelRequested, "user_requested", now.Add(time.Second))
	if _, err := r.Transition(2, generic); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("generic state transition bypassed RequestCancel: %v", err)
	}
	cancelled, err := r.RequestCancel(2, "user_requested", now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.State() != RunCancelRequested || cancelled.Version() != 3 ||
		cancelled.CancelRequestedAt() != now.Add(time.Second) || cancelled.CancelReasonCode() != "user_requested" {
		t.Fatal("dedicated cancellation transition did not record its immutable receipt fields")
	}
}

func TestUnknownStepCanRetryOnlyAfterExplicitEvidenceAndAudit(t *testing.T) {
	now := testTime()
	attempt := Attempt{id: "attempt-1", stepID: "step-1", number: 2, actionID: "action-1", actionVersion: 1,
		inputDigest: digestValue("input"), workerID: "worker-1", fencingToken: 3, intentAt: now,
		dispatchCommittedAt: now.Add(time.Second)}
	// Unknown classification clears the expired execution lease; the Attempt remains immutable.
	s := Step{id: "step-1", state: StepUnknown, version: 4, updatedAt: now.Add(time.Second),
		attempt: 2, actionID: "action-1", actionVersion: 1, inputDigest: digestValue("input"),
		lastAttemptID: "attempt-1", lastFencingToken: 4, lastLeaseRevision: 5, dispatchCommitted: true, unknownReasonCode: "transport_unknown"}
	retryTransition, _ := NewStepTransition(StepRetryWait, "retry_safe", now.Add(2*time.Second))
	retry := retryTransition.WithRetryAt(now.Add(time.Minute))
	if _, err := s.Transition(4, retry); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown outcome retried without evidence: %v", err)
	}
	recoveryLease, _ := NewLease("recovery-1", now.Add(time.Minute), 5, 6, LeaseReconciliation)
	retry = retry.WithVerification("reconciliation-1", "audit-outcome-1").WithAttemptOutcome(attempt, "provider-result-1", "reconciliation-1", "not_applied").WithRecoveryLease(recoveryLease)
	got, err := s.Transition(4, retry)
	if err != nil {
		t.Fatalf("evidence-backed retry rejected: %v", err)
	}
	if got.State() != StepRetryWait || got.DispatchCommitted() || !got.Lease().Empty() {
		t.Fatal("safe retry did not close the uncertain attempt before a new claim")
	}
}

func TestUnknownStepRequiresExplicitEvidenceForEveryResolution(t *testing.T) {
	now := testTime()
	s := Step{id: "step-unknown", state: StepUnknown, version: 4, updatedAt: now, unknownReasonCode: "dispatch_outcome_unknown"}
	success, _ := NewStepTransition(StepSucceeded, "", now.Add(time.Second))
	if _, err := s.Transition(4, success); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("unknown resolved without a reconciliation lease: %v", err)
	}
	failed, _ := NewStepTransition(StepFailed, "provider_error", now.Add(time.Second))
	if _, err := s.Transition(4, failed); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("unknown resolved without a reconciliation lease: %v", err)
	}
	blocked, _ := NewStepTransition(StepBlocked, "manual_review_required", now.Add(time.Second))
	if _, err := s.Transition(4, blocked); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("unknown resolved without a reconciliation lease: %v", err)
	}
	recoveryLease, _ := NewLease("recovery-1", now.Add(time.Minute), 5, 6, LeaseReconciliation)
	blocked = blocked.WithVerification("reconciliation-evidence-1", "audit-reconcile-1").WithRecoveryLease(recoveryLease)
	if got, err := s.Transition(4, blocked); err != nil || got.State() != StepBlocked {
		t.Fatalf("evidence-backed unknown block rejected: state=%s err=%v", got.State(), err)
	}
}

func TestInterruptedRecoveryUsesNewFencingAndPreservesDispatchClassification(t *testing.T) {
	now := testTime()
	oldLease, _ := NewLease("worker-1", now.Add(time.Second), 2, 3, LeaseExecution)
	recoveryLease, _ := NewLease("recovery-1", now.Add(time.Minute), 3, 4, LeaseReconciliation)
	s := Step{id: "step-1", state: StepExecuting, version: 4, updatedAt: now,
		lease: oldLease, lastFencingToken: 2, lastLeaseRevision: 3, dispatchCommitted: true,
		lastAttemptID: "attempt-1", attempt: 1}
	interrupted, _ := NewStepTransition(StepInterrupted, "worker_lost", now.Add(2*time.Second))
	interrupted = interrupted.WithRecoveryLease(recoveryLease).WithVerification("expired-lease-evidence", "audit-recovery-1")
	s, err := s.Transition(4, interrupted)
	if err != nil {
		t.Fatalf("recovery classification rejected: %v", err)
	}
	if s.State() != StepInterrupted || !s.DispatchCommitted() || s.Lease().Purpose() != LeaseReconciliation ||
		s.LastFencingToken() != 3 || s.LeaseRevision() != 4 {
		t.Fatal("interrupted classification lost dispatch marker or recovery fencing")
	}
	unknown, _ := NewStepTransition(StepUnknown, "dispatch_outcome_unresolved", now.Add(3*time.Second))
	if _, err := s.Transition(5, unknown); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown without reconciliation evidence accepted: %v", err)
	}
	unknown = unknown.WithVerification("evidence-1", "audit-reconcile-1")
	s, err = s.Transition(5, unknown)
	if err != nil {
		t.Fatalf("dispatched interrupted Step did not become unknown: %v", err)
	}
	if s.State() != StepUnknown || !s.DispatchCommitted() || !s.Lease().Empty() {
		t.Fatal("unknown recovery did not preserve dispatch uncertainty")
	}
}

func TestInterruptedReconciliationLeaseCanBeTakenOverAfterExpiry(t *testing.T) {
	now := testTime()
	oldLease, _ := NewLease("worker-1", now.Add(time.Second), 3, 4, LeaseReconciliation)
	s := Step{id: "step-1", state: StepInterrupted, version: 5, updatedAt: now,
		lease: oldLease, lastFencingToken: 3, lastLeaseRevision: 4, dispatchCommitted: true,
		lastAttemptID: "attempt-1", attempt: 1}

	unknown, _ := NewStepTransition(StepUnknown, "dispatch_outcome_unresolved", now.Add(2*time.Second))
	staleLease, _ := NewLease("worker-2", now.Add(time.Minute), 3, 4, LeaseReconciliation)
	stale := unknown.WithVerification("evidence-1", "audit-1").WithRecoveryLease(staleLease)
	if _, err := s.Transition(5, stale); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expired reconciliation lease accepted a stale takeover fence: %v", err)
	}

	takeoverLease, _ := NewLease("worker-2", now.Add(time.Minute), 4, 5, LeaseReconciliation)
	takeover := unknown.WithVerification("evidence-1", "audit-1").WithRecoveryLease(takeoverLease)
	got, err := s.Transition(5, takeover)
	if err != nil {
		t.Fatalf("expired reconciliation lease could not be taken over with a higher fence: %v", err)
	}
	if got.State() != StepUnknown || !got.DispatchCommitted() || !got.Lease().Empty() ||
		got.LastFencingToken() != 4 || got.LeaseRevision() != 5 {
		t.Fatalf("takeover lost dispatch uncertainty or fencing: state=%s dispatch=%t lease=%+v token=%d revision=%d",
			got.State(), got.DispatchCommitted(), got.Lease(), got.LastFencingToken(), got.LeaseRevision())
	}
}

func TestInterruptedWithoutDispatchCanReturnToPending(t *testing.T) {
	now := testTime()
	oldLease, _ := NewLease("worker-1", now.Add(time.Second), 1, 1, LeaseExecution)
	recoveryLease, _ := NewLease("recovery-1", now.Add(time.Minute), 2, 2, LeaseReconciliation)
	s := Step{id: "step-1", state: StepPreconditionCheck, version: 2, updatedAt: now,
		lease: oldLease, lastFencingToken: 1, lastLeaseRevision: 1, dispatchCommitted: false}
	interrupted, _ := NewStepTransition(StepInterrupted, "worker_lost_before_dispatch", now.Add(2*time.Second))
	interrupted = interrupted.WithRecoveryLease(recoveryLease).WithVerification("no-dispatch-evidence", "audit-recovery-2")
	s, err := s.Transition(2, interrupted)
	if err != nil {
		t.Fatal(err)
	}
	pending, _ := NewStepTransition(StepPending, "dispatch_not_committed", now.Add(3*time.Second))
	pending = pending.WithVerification("no-dispatch-evidence", "audit-recovery-3")
	s, err = s.Transition(3, pending)
	if err != nil {
		t.Fatalf("undispatched interrupted Step did not return to pending: %v", err)
	}
	if s.State() != StepPending || s.DispatchCommitted() || !s.Lease().Empty() {
		t.Fatal("unsafe interrupted-to-pending result")
	}
}

func TestPendingRecoveryRequiresExpiredLeaseAndRetryDueTime(t *testing.T) {
	now := testTime()
	lease, _ := NewLease("worker-1", now.Add(time.Minute), 1, 1, LeaseExecution)
	claimed := Step{id: "step-1", state: StepClaimed, version: 2, updatedAt: now, lease: lease}
	toPending, _ := NewStepTransition(StepPending, "", now.Add(time.Second))
	if _, err := claimed.Transition(2, toPending); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("active claim returned to pending: %v", err)
	}
	if _, err := claimed.Transition(2, func() StepTransition {
		x, _ := NewStepTransition(StepPending, "", now.Add(2*time.Minute))
		return x
	}()); err != nil {
		t.Fatalf("expired undispatched claim did not recover: %v", err)
	}

	retry := Step{id: "step-retry", state: StepRetryWait, version: 3, updatedAt: now,
		nextAttemptAt: now.Add(time.Minute)}
	due, _ := NewStepTransition(StepPending, "", now.Add(time.Second))
	if _, err := retry.Transition(3, due); !errors.Is(err, ErrNotClaimable) {
		t.Fatalf("retry entered pending before NextAttemptAt: %v", err)
	}
	due, _ = NewStepTransition(StepPending, "", now.Add(time.Minute))
	if _, err := retry.Transition(3, due); err != nil {
		t.Fatalf("due retry did not return to pending: %v", err)
	}
}

func TestCreateRunReplayPrecedesPlanExpiryAndChangedDigestConflicts(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := validCommittedPlan(t, owner, 0)
	reader := &testPlanReader{p: p}
	repo := &captureRunRepository{}
	now := p.CommittedAt.Add(2 * time.Second)
	svc, err := NewCreateRunService(CreateRunServiceDeps{Plans: reader, Authorizer: &allowRunAuthorizer{},
		Actions: &allowActionValidator{}, Runs: repo, Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	cmd := CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: Digest(p.Digest),
		Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"},
		IdempotencyKey: "launch-replay", CorrelationRef: "transport-1"}
	first, err := svc.CreateRun(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	reads := reader.reads
	now = p.Payload.Expiry.CommitExpiresAt.Add(time.Second)
	second, err := svc.CreateRun(context.Background(), cmd)
	if err != nil {
		t.Fatalf("same key/digest did not replay after Plan expiry: %v", err)
	}
	if !second.Replayed() || second.Run().ID() != first.Run().ID() || repo.calls != 1 || reader.reads != reads {
		t.Fatal("CreateRun replay created new records or re-read expired Plan")
	}
	changed := cmd
	changed.RequestedBy.ID = "different-actor"
	if _, err := svc.CreateRun(context.Background(), changed); !errors.Is(err, ErrIdempotencyConflict) {
		t.Fatalf("same key with changed requester did not conflict: %v", err)
	}
	if repo.calls != 1 || reader.reads != reads {
		t.Fatal("idempotency conflict reached Plan validation or CreateRun")
	}
}

func TestPreDispatchStepCancellationIsTerminalAndCannotInventOutcome(t *testing.T) {
	now := testTime()
	step := Step{id: "step-1", state: StepClaimed, version: 2, updatedAt: now}
	lease, _ := NewLease("worker-1", now.Add(time.Minute), 1, 1, LeaseExecution)
	step.lease = lease
	cancelAt := now.Add(time.Second)
	cancelled, err := step.RequestCancel(2, "worker-1", 1, 1, cancelAt)
	if err != nil {
		t.Fatal(err)
	}
	if cancelled.State() != StepCancelRequested || !cancelled.State().TerminalWithoutDispatch() ||
		!cancelled.Lease().Empty() || !cancelled.FinishedAt().Equal(cancelAt) {
		t.Fatal("pre-dispatch cancellation did not settle terminally")
	}
	success, _ := NewStepTransition(StepSucceeded, "", now.Add(2*time.Second))
	if _, err := cancelled.Transition(cancelled.Version(), success); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("pre-dispatch cancellation fabricated a successful outcome: %v", err)
	}
}

func TestAttemptProviderOutcomePrecedesVerification(t *testing.T) {
	now := testTime()
	step := Step{id: "step-1", owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"},
		runID: "run-1", state: StepPending, version: 1, createdAt: now, updatedAt: now,
		actionID: "action-1", actionVersion: 1, inputDigest: digestValue("input")}
	step, err := step.Claim(1, "worker-1", now.Add(time.Minute), now, RunQueued, LeaseExecution)
	if err != nil {
		t.Fatal(err)
	}
	pre, _ := NewStepTransition(StepPreconditionCheck, "", now.Add(time.Second))
	step, err = step.Transition(step.Version(), pre)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := NewAttempt(step, "attempt-1", "worker-1", step.lease.fencing, now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	step, err = step.RecordIntent(step.Version(), attempt, "audit-intent-1", now.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	dispatch, _ := NewStepTransition(StepExecuting, "", now.Add(3*time.Second))
	dispatch = dispatch.WithDispatchBoundary(attempt)
	step, err = step.Transition(step.Version(), dispatch)
	if err != nil {
		t.Fatal(err)
	}
	dispatched, _ := dispatch.Attempt()
	pending, _ := NewStepTransition(StepVerificationPending, "", now.Add(4*time.Second))
	pending = pending.WithAttemptProviderOutcome(dispatched, "provider-result-1", "response_received")
	step, err = step.Transition(step.Version(), pending)
	if err != nil {
		t.Fatalf("provider outcome could not enter verification: %v", err)
	}
	providerAttempt, ok := pending.Attempt()
	if !ok || providerAttempt.VerificationRef() != "" {
		t.Fatal("provider result prematurely claimed verification")
	}
	success, _ := NewStepTransition(StepSucceeded, "", now.Add(5*time.Second))
	success = success.WithVerification("verification-1", "audit-outcome-1").WithAttemptOutcome(providerAttempt, "provider-result-1", "verification-1", "response_received")
	step, err = step.Transition(step.Version(), success)
	if err != nil || step.State() != StepSucceeded {
		t.Fatalf("verified outcome did not settle: state=%s err=%v", step.State(), err)
	}
}

func TestRunCancellationAggregatesWithoutInventingCancelledStepState(t *testing.T) {
	now := testTime()
	newCancelRequested := func() Run {
		return Run{id: "run-1", state: RunCancelRequested, version: 2, createdAt: now, updatedAt: now,
			cancelRequestedAt: now.Add(time.Second), stepIDs: []StepID{"step-1", "step-2", "step-3"}}
	}
	r := newCancelRequested()
	cancelled, _ := NewOutcomeSummary(0, 0, 0, 0)
	r.outcome = cancelled
	toCancelled, _ := NewRunTransition(RunCancelled, "", now.Add(2*time.Second))
	if got, err := r.Transition(2, toCancelled); err != nil || got.State() != RunCancelled {
		t.Fatalf("no-effect cancellation did not settle: state=%s err=%v", got.State(), err)
	}
	r = newCancelRequested()
	blocked, _ := NewOutcomeSummary(0, 0, 1, 0)
	r.outcome = blocked
	if got, err := r.Transition(2, toCancelled); err != nil || got.State() != RunCancelled {
		t.Fatalf("blocked undispatched work prevented truthful cancellation: state=%s err=%v", got.State(), err)
	}
	r = newCancelRequested()
	partial, _ := NewOutcomeSummary(1, 0, 0, 0)
	r.outcome = partial
	toPartial, _ := NewRunTransition(RunPartiallySucceeded, "", now.Add(2*time.Second))
	if got, err := r.Transition(2, toPartial); err != nil || got.State() != RunPartiallySucceeded {
		t.Fatalf("successful Step plus cancelled remainder did not aggregate partial: state=%s err=%v", got.State(), err)
	}
	r = newCancelRequested()
	failed, _ := NewOutcomeSummary(0, 1, 1, 0)
	r.outcome = failed
	toFailed, _ := NewRunTransition(RunFailed, "failed", now.Add(2*time.Second))
	if got, err := r.Transition(2, toFailed); err != nil || got.State() != RunFailed {
		t.Fatalf("definitive failed cancellation did not settle: state=%s err=%v", got.State(), err)
	}
}

func TestRunCanEnterVerifyingBeforeEveryOutcomeIsFinal(t *testing.T) {
	now := testTime()
	r := Run{id: "run-1", state: RunRunning, version: 2, createdAt: now, updatedAt: now,
		stepIDs: []StepID{"step-1", "step-2"}}
	partial, _ := NewOutcomeSummary(1, 0, 0, 0)
	r.outcome = partial
	toVerifying, _ := NewRunTransition(RunVerifying, "", now.Add(time.Second))
	if got, err := r.Transition(2, toVerifying); err != nil || got.State() != RunVerifying {
		t.Fatalf("aggregate verification rejected incomplete verified counts: state=%s err=%v", got.State(), err)
	}
}

func TestExpiredPostDispatchCancellationRequiresRecoveryLease(t *testing.T) {
	now := testTime()
	oldLease, _ := NewLease("worker-1", now.Add(time.Second), 2, 3, LeaseExecution)
	s := Step{id: "step-1", state: StepCancelRequested, version: 5, updatedAt: now,
		lease: oldLease, lastFencingToken: 2, lastLeaseRevision: 3, attempt: 1,
		lastAttemptID: "attempt-1", dispatchCommitted: true}
	unknown, _ := NewStepTransition(StepUnknown, "cancelled_dispatch_unresolved", now.Add(2*time.Second))
	unknown = unknown.WithVerification("recovery-evidence", "audit-recovery")
	if _, err := s.Transition(5, unknown); !errors.Is(err, ErrLeaseLost) {
		t.Fatalf("expired cancellation lease classified without recovery fencing: %v", err)
	}
	recoveryLease, _ := NewLease("recovery-1", now.Add(time.Minute), 3, 4, LeaseReconciliation)
	unknown = unknown.WithRecoveryLease(recoveryLease)
	got, err := s.Transition(5, unknown)
	if err != nil {
		t.Fatalf("recovery-fenced cancellation did not become unknown: %v", err)
	}
	if got.State() != StepUnknown || !got.Lease().Empty() || got.LastFencingToken() != 3 || got.LeaseRevision() != 4 {
		t.Fatal("unknown cancellation lost recovery fencing or uncertainty")
	}
}

func TestReconciledUnknownBlockCanResumeAsFreshAttempt(t *testing.T) {
	now := testTime()
	s := Step{id: "step-1", owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"},
		runID: "run-1", state: StepUnknown, version: 4, updatedAt: now, actionID: "action-1",
		actionVersion: 1, inputDigest: digestValue("input"), attempt: 2, lastAttemptID: "attempt-2",
		lastFencingToken: 4, lastLeaseRevision: 5, dispatchCommitted: true, unknownReasonCode: "transport_unknown"}
	recoveryLease, _ := NewLease("recovery-1", now.Add(time.Minute), 5, 6, LeaseReconciliation)
	blocked, _ := NewStepTransition(StepBlocked, "manual_review_required", now.Add(time.Second))
	blocked = blocked.WithVerification("reconciliation-evidence", "audit-reconcile").WithRecoveryLease(recoveryLease)
	s, err := s.Transition(4, blocked)
	if err != nil || s.State() != StepBlocked || s.DispatchCommitted() || !s.Lease().Empty() {
		t.Fatalf("reconciled blocked Step retained dispatch uncertainty: state=%s err=%v", s.State(), err)
	}
	pending, _ := NewStepTransition(StepPending, "", now.Add(2*time.Second))
	pending = pending.WithVerification("fresh-validation", "audit-resume")
	s, err = s.Transition(s.Version(), pending)
	if err != nil {
		t.Fatalf("evidence-backed blocked Step could not resume: %v", err)
	}
	s, err = s.Claim(s.Version(), "worker-2", now.Add(time.Minute), now.Add(3*time.Second), RunQueued, LeaseExecution)
	if err != nil {
		t.Fatalf("resumed Step could not claim a fresh attempt: %v", err)
	}
	if s.Attempt() != 3 || s.LastAttemptID() != "" || s.VerificationRef() != "" || s.ResultCode() != "" {
		t.Fatal("fresh claim retained prior Attempt outcome metadata")
	}
}

func TestCreateRunRejectsSingleIdentityForDifferentActionCluster(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := validCommittedPlan(t, owner, 0)
	p.Payload.Identities[0].ClusterID = "cluster-2"
	digest, err := plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	p.Digest = digest
	reader, repo := &testPlanReader{p: p}, &captureRunRepository{}
	ids := 0
	svc, err := NewCreateRunService(CreateRunServiceDeps{
		Plans: reader, Authorizer: &allowRunAuthorizer{}, Actions: &allowActionValidator{}, Runs: repo,
		Clock: func() time.Time { return testTime().Add(2 * time.Second) },
		NewID: func() (string, error) { ids++; return fmt.Sprintf("opaque-id-%d", ids), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	command := CreateRunCommand{
		Owner: owner, PlanID: p.ID, PlanDigest: Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "identity-cluster-mismatch",
	}
	if _, err := svc.CreateRun(context.Background(), command); !errors.Is(err, ErrPlanMismatch) {
		t.Fatalf("single identity for another cluster accepted: %v", err)
	}
	if repo.request.Plan.ID != "" {
		t.Fatal("Run was persisted with an identity bound to a different Action cluster")
	}
}

func TestCreateRunPreservesDistinctLocalAndTechnicalIdentityFacts(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	base := validCommittedPlan(t, owner, 0)
	for _, tc := range []struct {
		name     string
		identity plan.IdentityBinding
		wantRef  string
	}{
		{name: "technical", identity: plan.IdentityBinding{Kind: plan.IdentityBindingTechnical, PrincipalRef: "principal-1", PrincipalRevision: 1, CredentialBindingRef: "credential-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}, wantRef: "credential-1"},
		{name: "local-user", identity: plan.IdentityBinding{Kind: plan.IdentityBindingLocalUser, LocalUserID: "local-user-1", CredentialVersion: 1, ClusterID: "cluster-1"}, wantRef: "local-user-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := base
			p.Payload.Identities = []plan.IdentityBinding{tc.identity}
			digest, err := plan.PayloadDigest(p.Payload)
			if err != nil {
				t.Fatal(err)
			}
			p.Digest = digest
			reader, repo := &testPlanReader{p: p}, &captureRunRepository{}
			ids := 0
			svc, err := NewCreateRunService(CreateRunServiceDeps{Plans: reader, Authorizer: &allowRunAuthorizer{}, Actions: &allowActionValidator{}, Runs: repo, Clock: func() time.Time { return testTime().Add(2 * time.Second) }, NewID: func() (string, error) { ids++; return fmt.Sprintf("opaque-id-%d", ids), nil }})
			if err != nil {
				t.Fatal(err)
			}
			cmd := CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "identity-launch"}
			if _, err = svc.CreateRun(context.Background(), cmd); err != nil {
				t.Fatal(err)
			}
			step := repo.existing.Run().StepIDs()
			_ = step
			created := repo.request.Steps[0]
			if created.ClusterID() != "cluster-1" || created.IdentityBindingRef() != tc.wantRef {
				t.Fatalf("identity facts collapsed: cluster=%q binding=%q", created.ClusterID(), created.IdentityBindingRef())
			}
		})
	}
}
