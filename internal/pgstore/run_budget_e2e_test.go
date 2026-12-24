// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// The end-to-end tests below drive the real Engine over real PostgreSQL repositories, the real
// atomic dispatch boundary and the real Budget ledger. Only the external Action adapter, the
// SecurityGate decision and the charge/trust resolvers (owned by Lane A/E) are test doubles.

type e2ePlans struct{ r *PlanRepository }

func (p e2ePlans) GetCommittedPlan(ctx context.Context, o plan.OwnerScope, id string) (plan.Plan, error) {
	return p.r.GetPlan(ctx, o, id)
}

type e2eGate struct{}

func (e2eGate) Revalidate(context.Context, engine.SecurityRequest) (engine.SecurityDecision, error) {
	now := time.Now().UTC()
	return engine.SecurityDecision{Allowed: true, DecisionRef: "decision-e2e", CheckedAt: now, ExpiresAt: now.Add(time.Minute)}, nil
}

type e2eCatalog struct{}

func (e2eCatalog) Resolve(_ context.Context, ref plan.ActionRef) (engine.ActionContract, error) {
	return engine.ActionContract{Action: ref, ReadOnly: true, SideEffectFree: true, Retry: engine.RetryNever, Timeout: 5 * time.Second}, nil
}

type pgBudgetRunVerifier struct {
	facts runDomain.AutonomousProcessingFacts
}

func (v pgBudgetRunVerifier) VerifyProcessing(_ context.Context, owner runDomain.OwnerScope, receiptID string) (runDomain.AutonomousProcessingFacts, error) {
	facts := v.facts
	facts.Owner, facts.ReceiptID = owner, receiptID
	return facts, nil
}

type pgBudgetActionCatalog struct{}

func (pgBudgetActionCatalog) ValidateAction(context.Context, string, plan.OperationRef, plan.ActionRef) error {
	return nil
}

type pgPhase6IdentityReader struct{ backend *IdentityBackend }

func (r pgPhase6IdentityReader) Resolve(ctx context.Context, principal identity.PrincipalRef) (identity.Identity, error) {
	return r.backend.Get(ctx, principal)
}

func TestPostgresAutonomousReceiptProcessorCreatesAndReplaysDurablePlanRunHandoff(t *testing.T) {
	s := newControlsStore(t)
	restore := setPlanFixture(s, func(o *planFixtureOptions) { o.triggerKind = plan.TriggerKindAutonomous })
	defer restore()
	applyBudgetProposal(t, s)
	committed, owner, _, plans, processing := insertAutonomousRunPlanFixtureWithService(t, s, "processor-handoff")

	approval := approvalFixture(committed, owner, "approval-processor-handoff", "audit-approval-processor-handoff",
		plan.DecisionApprove, "", time.Now().UTC().Truncate(time.Microsecond))
	approval.PolicyRef = ""
	approval.PolicyRevision = 0
	approval.PolicyDecisionVersion = plan.PolicyDecisionVersion
	policyDigest, err := plan.PolicyDecisionDigest(committed.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	approval.PolicyDecisionDigest = policyDigest
	approvalDigest := plan.Digest([]byte("approve-processor-handoff"))
	appendApprovalIntent(t, s, approval, approvalDigest)
	planRepo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := planRepo.AppendApproval(context.Background(), owner, "approval-processor-handoff-key", approvalDigest, approval); err != nil {
		t.Fatalf("approve Plan fixture: %v", err)
	}

	auto := committed.Payload.Autonomous
	verifier, err := phase6handoff.NewProcessingVerifier(s.TriggerBackend(), s.TriggerBackend(),
		pgPhase6IdentityReader{backend: s.IdentityBackend()}, s.CriticalRecorder(),
		map[string]string{owner.OrganizationID: auto.ProcessorPrincipal.ID})
	if err != nil {
		t.Fatalf("build PostgreSQL ProcessingVerifier: %v", err)
	}
	runs, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	runService, err := runDomain.NewAutonomousRunService(runDomain.AutonomousRunServiceDeps{
		Plans: planRepo, Actions: pgBudgetActionCatalog{}, Runs: runs, Verifier: verifier,
		ProcessingAuthorization: allowProcessingEvaluator{},
		ProcessorPrincipals:     map[string]string{owner.OrganizationID: auto.ProcessorPrincipal.ID},
	})
	if err != nil {
		t.Fatalf("build PostgreSQL Autonomous Run service: %v", err)
	}
	processor, err := phase6handoff.New(plans, runService, verifier)
	if err != nil {
		t.Fatalf("build receipt processor: %v", err)
	}
	otherProcessor, err := phase6handoff.New(plans, runService, verifier)
	if err != nil {
		t.Fatalf("build second receipt processor: %v", err)
	}
	type handoffResult struct {
		handoff trigger.Handoff
		err     error
	}
	results := make([]handoffResult, 2)
	start := make(chan struct{})
	var workers sync.WaitGroup
	for i, service := range []*phase6handoff.Processor{processor, otherProcessor} {
		workers.Add(1)
		go func(index int, service *phase6handoff.Processor) {
			defer workers.Done()
			<-start
			results[index].handoff, results[index].err = service.ProcessReceipt(context.Background(), processing)
		}(i, service)
	}
	close(start)
	workers.Wait()
	first := results[0].handoff
	for i, result := range results {
		if result.err != nil || result.handoff != first {
			t.Fatalf("concurrent durable receipt handoff %d = %+v, %v; first=%+v", i, result.handoff, result.err, first)
		}
	}
	var durableRuns int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_runs WHERE plan_id=$1`, committed.ID).Scan(&durableRuns); err != nil || durableRuns != 1 {
		t.Fatalf("same receipt produced %d durable Runs, err=%v", durableRuns, err)
	}
	var durablePlans int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM plan_idempotency WHERE plan_id=$1`, committed.ID).Scan(&durablePlans); err != nil || durablePlans != 1 {
		t.Fatalf("same receipt produced %d durable Plan idempotency records, err=%v", durablePlans, err)
	}
	receipt, err := s.TriggerBackend().GetReceiptByID(context.Background(), owner.OrganizationID, auto.Receipt.ID)
	if err != nil || receipt.State != trigger.ReceiptProcessing {
		t.Fatalf("Run creation should leave receipt completion to the fenced worker: %+v, %v", receipt, err)
	}
	completed, err := s.TriggerBackend().Complete(context.Background(), owner.OrganizationID, receipt.SourceID, receipt.TriggerID,
		receipt.LeaseOwner, receipt.FencingEpoch, first.PlanID, first.PlanDigest, first.RunID)
	if err != nil || completed.State != trigger.ReceiptCompleted || completed.PlanID != first.PlanID ||
		completed.PlanDigest != first.PlanDigest || completed.RunID != first.RunID {
		t.Fatalf("fenced durable handoff completion = %+v, %v", completed, err)
	}
}

func TestAutonomousRunCreateReservesRunBudgetsInTheCreateTransaction(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	setPlanFixture(s, func(o *planFixtureOptions) { o.triggerKind = plan.TriggerKindAutonomous })
	applyBudgetProposal(t, s)
	committed, owner, _ := insertAutonomousRunPlanFixture(t, s, "pg-budget-create")
	// The shared Plan fixture requires one approval. This test exercises Run-level Budget
	// reservation, so satisfy that requirement explicitly instead of bypassing production checks.
	approval := approvalFixture(committed, owner, "approval-pg-budget-create", "audit-approval-pg-budget-create",
		plan.DecisionApprove, "", time.Now().UTC().Truncate(time.Microsecond))
	approval.PolicyRef = ""
	approval.PolicyRevision = 0
	approval.PolicyDecisionVersion = plan.PolicyDecisionVersion
	policyDigest, err := plan.PolicyDecisionDigest(committed.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	approval.PolicyDecisionDigest = policyDigest
	approvalDigest := plan.Digest([]byte("approve-pg-budget-create"))
	appendApprovalIntent(t, s, approval, approvalDigest)
	approvalRepo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := approvalRepo.AppendApproval(context.Background(), owner, "approval-key-pg-budget-create", approvalDigest, approval); err != nil {
		t.Fatalf("approve Autonomous Plan fixture: %v", err)
	}
	auto := committed.Payload.Autonomous
	facts := runDomain.AutonomousProcessingFacts{
		Owner: owner, TriggerID: auto.Trigger.ID, SourceID: auto.Source.ID, SourceType: auto.Source.Type,
		SourceEnabled: true, SourceRevision: auto.Source.Revision, MappingDigest: auto.Source.MappingDigest,
		ReceiptID: auto.Receipt.ID, ReceiptDigest: auto.Receipt.Digest, ReceiptState: auto.Receipt.State,
		FencingEpoch: auto.Receipt.FencingEpoch, Processor: auto.ProcessorPrincipal, ProcessorAuthorized: true,
	}
	plans, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	service, err := runDomain.NewAutonomousRunService(runDomain.AutonomousRunServiceDeps{
		Plans: plans, Actions: pgBudgetActionCatalog{}, Runs: runs, Verifier: pgBudgetRunVerifier{facts: facts},
		ProcessingAuthorization: allowProcessingEvaluator{}, ProcessorPrincipals: map[string]string{owner.OrganizationID: auto.ProcessorPrincipal.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	command := runDomain.AutonomousRunCommand{
		Owner: owner, PlanID: committed.ID, PlanDigest: runDomain.Digest(committed.Digest),
		Processor: auto.ProcessorPrincipal, ReceiptID: auto.Receipt.ID, ReceiptDigest: auto.Receipt.Digest,
		FencingEpoch: auto.Receipt.FencingEpoch, IdempotencyKey: "auto-budget-create-1", CorrelationRef: "budget-create-1",
	}
	// The Source Action Grant is revoked between Plan commit and Run creation: no Run, Step or
	// Budget reservation may be written. Restoring the exact Grant lets the same command succeed.
	setGrant := func(state string) {
		tag, err := s.pool.Exec(context.Background(), `UPDATE authorization_grants SET state=$1::text,
			document=jsonb_set(document,'{State}',to_jsonb($1::text)) WHERE grant_id='source-grant'`, state)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("set Source Grant state: %v", err)
		}
	}
	setGrant("revoked")
	if _, err := service.CreateAutonomousRun(context.Background(), command); !errors.Is(err, runDomain.ErrPlanMismatch) {
		t.Fatalf("Run created after the Source Action Grant was revoked: %v", err)
	}
	var written int
	if err := s.pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM durable_runs)+(SELECT count(*) FROM autonomy_budget_reservations)`).Scan(&written); err != nil || written != 0 {
		t.Fatalf("refused Run left durable rows: %d %v", written, err)
	}
	setGrant("active")
	receipt, err := service.CreateAutonomousRun(context.Background(), command)
	if err != nil {
		t.Fatalf("create autonomous Run: %v", err)
	}
	runID := string(receipt.Run().ID())
	currentReceipt, receiptErr := s.TriggerBackend().GetReceiptByID(context.Background(), owner.OrganizationID, auto.Receipt.ID)
	if receiptErr != nil || string(currentReceipt.State) != "processing" || currentReceipt.FencingEpoch != auto.Receipt.FencingEpoch ||
		!currentReceipt.LeaseUntil.After(time.Now()) {
		t.Fatalf("Run creation must retain the live, fenced receipt for the worker handoff: %+v err=%v", currentReceipt, receiptErr)
	}
	if got := runReservationState(t, s, runID, autonomy.BudgetRunsPerWindow); got != "consumed" {
		t.Fatalf("runs_per_window state=%s, want consumed at Run creation", got)
	}
	if got := runReservationState(t, s, runID, autonomy.BudgetConcurrentRuns); got != "reserved" {
		t.Fatalf("concurrent_runs state=%s, want reserved at Run creation", got)
	}
	for _, dimension := range []autonomy.BudgetDimension{autonomy.BudgetUniqueTargets, autonomy.BudgetMinimumInterval} {
		if got := runReservationState(t, s, runID, dimension); got != "consumed" {
			t.Fatalf("%s state=%s, want consumed at Run creation", dimension, got)
		}
	}
	replayed, err := service.CreateAutonomousRun(context.Background(), command)
	if err != nil || !replayed.Replayed() {
		t.Fatalf("same Run request must replay without reserving twice: replayed=%v err=%v", replayed.Replayed(), err)
	}
	var reservationCount int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_budget_reservations WHERE run_id=$1`, runID).Scan(&reservationCount); err != nil || reservationCount != 4 {
		t.Fatalf("Run replay changed Budget reservations: count=%d err=%v", reservationCount, err)
	}
	budget, err := domainrepo.NewAttemptBudget(s.BudgetRepositories(), noCharges{})
	if err != nil {
		t.Fatal(err)
	}
	settlement := engine.AttemptBudgetSettlement{Owner: owner, RunID: runID, PlanID: committed.ID, PlanDigest: committed.Digest,
		Kind: guardrails.SettlementRunTerminal, Reconciled: true, NoFurtherDispatch: true, EvidenceRef: "run-budget-terminal"}
	if err := budget.SettleAttempt(context.Background(), settlement); err != nil {
		t.Fatalf("settle terminal Run budget: %v", err)
	}
	if got := runReservationState(t, s, runID, autonomy.BudgetRunsPerWindow); got != "consumed" {
		t.Fatalf("runs_per_window was refunded at terminal: %s", got)
	}
	if got := runReservationState(t, s, runID, autonomy.BudgetConcurrentRuns); got != "released" {
		t.Fatalf("concurrent_runs state=%s, want released at terminal", got)
	}
	for _, dimension := range []autonomy.BudgetDimension{autonomy.BudgetUniqueTargets, autonomy.BudgetMinimumInterval} {
		if got := runReservationState(t, s, runID, dimension); got != "consumed" {
			t.Fatalf("%s was refunded at terminal: %s", dimension, got)
		}
	}
}

func runReservationState(t *testing.T, s *Store, runID string, dimension autonomy.BudgetDimension) string {
	t.Helper()
	var state string
	if err := s.pool.QueryRow(context.Background(), `SELECT state FROM autonomy_budget_reservations WHERE run_id=$1 AND dimension=$2`, runID, string(dimension)).Scan(&state); err != nil {
		t.Fatalf("read %s Run reservation: %v", dimension, err)
	}
	return state
}

// e2eAdapter is the Runner.Invoke side: dispatches counts every external call.
type e2eAdapter struct {
	dispatches atomic.Int32
	definitive atomic.Bool
	// every other Runner entry point, so a test can prove that recovery never touches the Runner
	observes, verifies, reconciles atomic.Int32
}

func (a *e2eAdapter) runnerCalls() int32 {
	return a.dispatches.Load() + a.observes.Load() + a.verifies.Load() + a.reconciles.Load()
}

func (a *e2eAdapter) Observe(_ context.Context, c engine.ActionCall) (engine.Observation, error) {
	a.observes.Add(1)
	return engine.Observation{ObservedAt: time.Now().UTC(), TargetRevision: "1", SnapshotDigest: c.Target.SnapshotDigest, SafeCode: "observed"}, nil
}
func (a *e2eAdapter) Dispatch(context.Context, engine.ActionCall) (engine.InvocationResult, error) {
	a.dispatches.Add(1)
	return engine.InvocationResult{Completed: true, SafeCode: "done", ProviderRevision: "1"}, nil
}
func (a *e2eAdapter) VerifyFresh(_ context.Context, _ engine.ActionCall, o engine.Observation, _ engine.InvocationResult) (engine.Verification, error) {
	a.verifies.Add(1)
	return engine.Verification{Verified: true, Definitive: true, ObservedAt: time.Now().UTC(), TargetRevision: o.TargetRevision, SafeCode: "verified"}, nil
}
func (a *e2eAdapter) ReconcileFresh(context.Context, engine.ActionCall) (engine.Verification, error) {
	a.reconciles.Add(1)
	if !a.definitive.Load() {
		return engine.Verification{Verified: false, Definitive: false, ObservedAt: time.Now().UTC(), SafeCode: "provider_unreachable"}, nil
	}
	return engine.Verification{Verified: true, Definitive: true, ObservedAt: time.Now().UTC(), TargetRevision: "1", SafeCode: "verified"}, nil
}

// crashAtomic ends the worker goroutine right after the boundary transaction committed and before
// Runner.Invoke: nothing the Engine would do after the boundary runs, exactly as for a killed process.
type crashAtomic struct {
	inner engine.AtomicDispatcher
	armed atomic.Bool
	mu    sync.Mutex
	last  engine.AtomicDispatchRequest
	calls atomic.Int32
}

func (c *crashAtomic) CommitDispatch(ctx context.Context, req engine.AtomicDispatchRequest) (engine.AtomicDispatchResult, error) {
	c.calls.Add(1)
	res, err := c.inner.CommitDispatch(ctx, req)
	if err == nil && res.Kind == engine.AtomicBoundaryFresh {
		c.mu.Lock()
		c.last = req
		c.mu.Unlock()
		if c.armed.Load() {
			runtime.Goexit()
		}
	}
	return res, err
}

type e2eTrust struct{ facts autonomy.DispatchFacts }

func (t e2eTrust) ResolveDispatchTrust(context.Context, engine.Claim, engine.Step, engine.Attempt) (engine.DispatchTrust, error) {
	return engine.DispatchTrust{Facts: t.facts, Autonomous: true}, nil
}

// e2eCharges resolves the Budget charges of the exact Attempt. It mirrors what Lane A/E
// composition provides: the Plan, Run, Step, Attempt, Action and Target all come from the request.
type e2eCharges struct{ owner plan.OwnerScope }

func e2eAttemptRule(owner plan.OwnerScope, at time.Time) autonomy.BudgetRule {
	return autonomy.BudgetRule{SchemaVersion: 1, ID: "action-attempts", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID},
		Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: owner.OrganizationID},
		Dimension: autonomy.BudgetActionAttempts, Limit: 3, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour},
		Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active,
		Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "user-1", UpdatedByKind: "user", UpdatedByID: "user-1", CreatedAt: at, UpdatedAt: at}}
}

func e2eReservation(owner plan.OwnerScope, p plan.Plan, runID, stepID, attemptID string, rule autonomy.BudgetRule, at time.Time) (guardrails.ReservationCommand, error) {
	window, err := guardrails.ResolveBudgetWindow(rule, at)
	if err != nil {
		return guardrails.ReservationCommand{}, err
	}
	target := guardrails.TargetIdentity{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "default", Name: "workload", UID: "uid-" + p.ID}
	// An Autonomous Plan pins its own target: AutonomousService assigns the Plan ID, so the
	// UID cannot be derived from it.
	if auto := p.Payload.Autonomous; auto != nil {
		t := auto.Target
		target = guardrails.TargetIdentity{ClusterID: t.ClusterID, APIGroup: t.APIGroup, APIVersion: t.APIVersion, Kind: t.Kind,
			APIResource: t.APIResource, Namespace: t.Namespace, Name: t.Name, UID: t.UID}
	}
	a := p.Payload.Operation.Actions[0].Action
	return guardrails.ReservationCommand{
		KeyBase: guardrails.ReservationKey{OrganizationID: owner.OrganizationID, Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID},
			PlanID: p.ID, PlanDigest: p.Digest, RunID: runID, StepID: stepID, AttemptID: attemptID},
		PlanDigest: p.Digest, Action: autonomy.ActionRef{ID: a.ID, Version: a.Version},
		Target:         target,
		PolicyRevision: 1, At: at, Charges: []guardrails.BudgetCharge{{Rule: rule, Amount: 1, Window: window}}, AuditRef: "audit-budget-e2e"}, nil
}

func (c e2eCharges) ResolveAttemptReservation(_ context.Context, r engine.AttemptBudgetRequest) (guardrails.ReservationCommand, error) {
	return e2eReservation(c.owner, r.Plan, r.Run.ID, r.Step.ID, r.Attempt.ID, e2eAttemptRule(c.owner, time.Now().UTC()), time.Now().UTC().Truncate(time.Microsecond))
}

type e2eRig struct {
	s       *Store
	cfg     DispatchBoundaryConfig
	owner   plan.OwnerScope
	runID   string
	stepID  string
	repo    *domainrepo.Repository
	eng     *engine.Engine
	adapter *e2eAdapter
	crash   *crashAtomic
	facts   autonomy.DispatchFacts
}

func newE2ERig(t *testing.T, facts func(autonomy.DispatchFacts) autonomy.DispatchFacts) *e2eRig {
	return newE2ERigWrapped(t, facts, nil)
}

func newE2ERigWrapped(t *testing.T, facts func(autonomy.DispatchFacts) autonomy.DispatchFacts, wrap func(domainrepo.BudgetLedger) domainrepo.BudgetLedger) *e2eRig {
	t.Helper()
	// These tests exercise the autonomous Budget lifecycle. The shared Plan fixture defaults
	// to manual (Phase 5), for which the Engine correctly skips autonomous Budget reservations.
	s := newControlsStore(t)
	setPlanFixture(s, func(o *planFixtureOptions) { o.triggerKind = plan.TriggerKindAutonomous })
	applyBudgetProposal(t, s)
	owner, runID, stepID := insertRunFixtureNamed(t, s, "pg-fixture", true)
	f := rolloutFactsForFixture(s)
	f.ProfileID, f.ProfileRevision = "prof-1", 1
	rollout := setCanary(t, s, f, 0)
	bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	if facts != nil {
		f = facts(f)
	}
	plans, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	cfg := DispatchBoundaryConfig{AuditTrust: ctlAuditTrust, Plans: plans, Budgets: s.BudgetRepositories()}
	// AutonomousService assigns the committed Plan identity; resolve it from the durable
	// Run instead of assuming the ordinary manual fixture's deterministic ID.
	var planID string
	if err := s.pool.QueryRow(context.Background(), `SELECT plan_id FROM durable_runs WHERE run_id=$1`, string(runID)).Scan(&planID); err != nil {
		t.Fatalf("read E2E Run Plan ID: %v", err)
	}
	committed, err := plans.GetPlan(context.Background(), owner, planID)
	if err != nil {
		t.Fatal(err)
	}
	// Reuse the production helper to model the Run-creation transaction for this direct-SQL fixture.
	runRepo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	createdRun, err := runRepo.GetRun(context.Background(), owner, runID)
	if err != nil {
		t.Fatal(err)
	}
	auto := committed.Payload.Autonomous
	binding := &runDomain.AutonomousRunBinding{SourceID: auto.Source.ID, SourceRevision: auto.Source.Revision,
		MappingDigest: auto.Source.MappingDigest, ReceiptID: auto.Receipt.ID, ReceiptDigest: auto.Receipt.Digest,
		FencingEpoch: auto.Receipt.FencingEpoch, Processor: auto.ProcessorPrincipal,
		ProcessingAuthorization: auto.ProcessingAuthorization}
	request := runDomain.CreateRunRequest{Plan: committed, Run: createdRun, Autonomous: binding}
	tx, err := s.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := reserveAutonomousRunBudgetTx(context.Background(), tx, request, s.BudgetRepositories()); err != nil {
		_ = tx.Rollback(context.Background())
		t.Fatalf("reserve Run-level Budgets: %v", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("commit Run-level Budgets: %v", err)
	}
	adapter := &e2eAdapter{}
	st := buildE2EStack(t, s, owner, f, adapter, wrap, nil)
	return &e2eRig{s: s, cfg: cfg, owner: owner, runID: string(runID), stepID: string(stepID), repo: st.repo, eng: st.eng, adapter: adapter, crash: st.crash, facts: f}
}

// e2eStack is one "process": repositories, Budget adapter and Engine wired over a Store. Building a
// second stack over another Store connection models a restart of the component.
type e2eStack struct {
	repo  *domainrepo.Repository
	eng   *engine.Engine
	runs  *RunRepository
	crash *crashAtomic
}

// buildE2EStack wires the real repositories, boundary and Budget adapter. wrap, when set, decorates the
// Budget ledger (failure injection); crash, when set, replaces the atomic dispatcher decorator.
func buildE2EStack(t *testing.T, s *Store, owner plan.OwnerScope, f autonomy.DispatchFacts, adapter *e2eAdapter, wrap func(domainrepo.BudgetLedger) domainrepo.BudgetLedger, crash *crashAtomic) *e2eStack {
	t.Helper()
	runs, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	plans, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	boundary, err := s.DispatchBoundaryRepository(DispatchBoundaryConfig{AuditTrust: ctlAuditTrust, Plans: plans, Budgets: s.BudgetRepositories()})
	if err != nil {
		t.Fatal(err)
	}
	var ledger domainrepo.BudgetLedger = s.BudgetRepositories()
	if wrap != nil {
		ledger = wrap(ledger)
	}
	attemptBudget, err := domainrepo.NewAttemptBudget(ledger, e2eCharges{owner: owner})
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return time.Now().UTC() }
	repo, err := domainrepo.New(domainrepo.Config{Runs: runs, Steps: runs, Recovery: runs, Plans: e2ePlans{plans}, Clock: clock, Boundary: boundary, RunTerminal: attemptBudget})
	if err != nil {
		t.Fatal(err)
	}
	runner, err := engine.NewStaticRunner(adapter)
	if err != nil {
		t.Fatal(err)
	}
	if crash == nil {
		crash = &crashAtomic{}
	}
	crash.inner = repo
	eng, err := engine.New(engine.Dependencies{Repository: repo, Atomic: crash, Trust: e2eTrust{facts: f}, Budget: attemptBudget, Plans: e2ePlans{plans},
		Security: e2eGate{}, Catalog: e2eCatalog{}, Runner: runner, Audit: s.CriticalRecorder(), Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	return &e2eStack{repo: repo, eng: eng, runs: runs, crash: crash}
}

func (r *e2eRig) request(worker string, lease time.Duration) engine.Request {
	return engine.Request{Owner: r.owner, RunID: r.runID, WorkerID: worker, LeaseDuration: lease}
}

func (r *e2eRig) step(t *testing.T) engine.Step {
	t.Helper()
	st, err := r.repo.GetStep(context.Background(), r.owner, r.runID, r.stepID)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

func (r *e2eRig) states(t *testing.T) (attempt, slot string) {
	return reservationState(t, r.s, autonomy.BudgetActionAttempts), reservationState(t, r.s, autonomy.BudgetConcurrentRuns)
}

func TestE2ECrashBetweenDispatchCommitAndRunnerNeverRepeatsAndKeepsBudgetConsistent(t *testing.T) {
	ctx := context.Background()
	rig := newE2ERig(t, nil)

	// 1-4. The worker commits the atomic boundary and dies before Runner.Invoke.
	rig.crash.armed.Store(true)
	done := make(chan struct{})
	var executeErr error
	go func() {
		defer close(done)
		_, executeErr = rig.eng.ExecuteNext(ctx, rig.request("worker-crashed", 1500*time.Millisecond))
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("worker did not reach the dispatch boundary")
	}
	rig.crash.armed.Store(false)
	if rig.crash.calls.Load() != 1 || rig.adapter.dispatches.Load() != 0 {
		t.Fatalf("boundary calls=%d dispatches=%d, want 1/0; ExecuteNext error=%v", rig.crash.calls.Load(), rig.adapter.dispatches.Load(), executeErr)
	}
	st := rig.step(t)
	if !st.DispatchStarted || st.State != engine.StepExecuting {
		t.Fatalf("boundary must be durable: %+v", st)
	}
	if attempt, slot := rig.states(t); attempt != "consumed" || slot != "reserved" {
		t.Fatalf("after commit attempt=%s slot=%s, want consumed/reserved", attempt, slot)
	}
	if _, err := rig.s.CriticalRecorder().GetOutcome(ctx, rig.owner.OrganizationID, st.IntentAuditEventID); err == nil {
		t.Fatal("the Critical Audit outcome must not exist before the action result is known")
	}

	// 6. Independent connections replay the same boundary command: none may authorize the Runner.
	other := openSecondStore(t, rig.s)
	other.orgID = rig.s.orgID
	otherPlans, err := other.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	otherBoundary, err := other.DispatchBoundaryRepository(DispatchBoundaryConfig{AuditTrust: ctlAuditTrust, Plans: otherPlans, Budgets: other.BudgetRepositories()})
	if err != nil {
		t.Fatal(err)
	}
	otherRuns, err := other.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	otherRepo, err := domainrepo.New(domainrepo.Config{Runs: otherRuns, Steps: otherRuns, Recovery: otherRuns, Plans: e2ePlans{otherPlans}, Clock: time.Now, Boundary: otherBoundary})
	if err != nil {
		t.Fatal(err)
	}
	rig.crash.mu.Lock()
	replayReq := rig.crash.last
	rig.crash.mu.Unlock()
	var wg sync.WaitGroup
	var fresh atomic.Int32
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := otherRepo.CommitDispatch(ctx, replayReq)
			if err != nil {
				errs <- err
				return
			}
			if res.Kind == engine.AtomicBoundaryFresh {
				fresh.Add(1)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("a replay must be acknowledged, not fail: %v", err)
	}
	if fresh.Load() != 0 || rig.adapter.dispatches.Load() != 0 {
		t.Fatalf("a replay authorized the Runner: fresh=%d dispatches=%d", fresh.Load(), rig.adapter.dispatches.Load())
	}
	// A second worker cannot take the live lease and run the Step again.
	if _, err := rig.eng.ExecuteNext(ctx, rig.request("worker-b", 30*time.Second)); err == nil || rig.adapter.dispatches.Load() != 0 {
		t.Fatalf("a live lease must not be taken over: err=%v dispatches=%d", err, rig.adapter.dispatches.Load())
	}

	// 5/8. Recovery after the lease expired, with an ambiguous provider answer: Unknown, HeldUnknown,
	// nothing released, nothing re-dispatched.
	time.Sleep(time.Until(st.Lease.ExpiresAt) + 200*time.Millisecond)
	rig.adapter.definitive.Store(false)
	step, err := rig.eng.ReconcileStep(ctx, rig.owner, rig.runID, rig.stepID, "worker-recovery-1", 30*time.Second)
	if !errors.Is(err, engine.ErrUnknown) || step.State != engine.StepUnknown {
		t.Fatalf("ambiguous reconciliation must stay Unknown: state=%s err=%v", step.State, err)
	}
	if attempt, slot := rig.states(t); attempt != "consumed" || slot != "held_unknown" {
		t.Fatalf("ambiguous outcome attempt=%s slot=%s, want consumed/held_unknown", attempt, slot)
	}
	if run, err := rig.repo.AdvanceRun(ctx, rig.owner, rig.runID); err != nil || run.State == engine.RunSucceeded || run.State == engine.RunFailed || run.State == engine.RunCancelled || run.State == engine.RunPartiallySucceeded {
		t.Fatalf("a Run with an Unknown Step must not be terminal: %v %v", run.State, err)
	}
	if _, slot := rig.states(t); slot != "held_unknown" {
		t.Fatalf("HeldUnknown was released without a reliable outcome: %s", slot)
	}

	// 9. A reliable reconciliation outcome finalizes the Step; only then the terminal Run releases.
	rig.adapter.definitive.Store(true)
	step, err = rig.eng.ReconcileStep(ctx, rig.owner, rig.runID, rig.stepID, "worker-recovery-2", 30*time.Second)
	if err != nil || step.State != engine.StepSucceeded {
		t.Fatalf("reliable reconciliation: state=%s err=%v", step.State, err)
	}
	run, err := rig.repo.AdvanceRun(ctx, rig.owner, rig.runID)
	if err != nil || run.State != engine.RunSucceeded {
		t.Fatalf("Run state %s err=%v, want succeeded", run.State, err)
	}
	if attempt, slot := rig.states(t); attempt != "consumed" || slot != "released" {
		t.Fatalf("final attempt=%s slot=%s, want consumed (never refunded) / released", attempt, slot)
	}
	// 7. Attempt, Step, Critical Audit and Budget agree; the action was never invoked by recovery.
	final := rig.step(t)
	out, err := rig.s.CriticalRecorder().GetOutcome(ctx, rig.owner.OrganizationID, final.IntentAuditEventID)
	if err != nil || out.Result != audit.CriticalSucceeded {
		t.Fatalf("critical audit outcome: %+v %v", out, err)
	}
	if rig.adapter.dispatches.Load() != 0 {
		t.Fatalf("recovery invoked the Runner: %d", rig.adapter.dispatches.Load())
	}
	// Repeated recovery/settlement is idempotent and changes nothing.
	before := transitionCount(t, rig.s)
	for i := 0; i < 2; i++ {
		if _, err := rig.repo.AdvanceRun(ctx, rig.owner, rig.runID); err != nil {
			t.Fatal(err)
		}
	}
	if transitionCount(t, rig.s) != before {
		t.Fatal("repeated settlement changed the ledger")
	}
}

func TestE2EDefinitiveDenialBeforeDispatchReleasesTheReservationWithoutCharging(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// The trust resolver restates another Action version: the boundary denies before any consume.
	rig := newE2ERig(t, func(f autonomy.DispatchFacts) autonomy.DispatchFacts { f.ActionVersion = 2; return f })
	_, err := rig.eng.ExecuteNext(ctx, rig.request("worker-denied", 30*time.Second))
	if !errors.Is(err, engine.ErrBlocked) {
		t.Fatalf("want blocked, got %v", err)
	}
	if rig.adapter.dispatches.Load() != 0 {
		t.Fatal("a denied dispatch invoked the Runner")
	}
	if st := rig.step(t); st.DispatchStarted {
		t.Fatalf("a denied boundary must leave the Step undispatched: %+v", st)
	}
	attempt, slot := rig.states(t)
	if attempt != "released" || slot != "reserved" {
		t.Fatalf("attempt=%s slot=%s, want released (no charge) / reserved (Run still open)", attempt, slot)
	}
	if consumedAttemptTransitions(t, rig.s, rig.runID) != 0 {
		t.Fatal("a definitive pre-dispatch denial consumed the Action-attempt Budget")
	}
}

func consumedAttemptTransitions(t *testing.T, s *Store, runID string) int {
	t.Helper()
	var count int
	err := s.pool.QueryRow(context.Background(), `
		SELECT count(*)
		FROM autonomy_budget_transitions AS transition
		JOIN autonomy_budget_reservations AS reservation USING (reservation_id)
		WHERE reservation.run_id = $1
		  AND reservation.dimension = $2
		  AND transition.to_state = $3
	`, runID, string(autonomy.BudgetActionAttempts), string(guardrails.ReservationConsumed)).Scan(&count)
	if err != nil {
		t.Fatalf("count consumed Action-attempt transitions: %v", err)
	}
	return count
}
