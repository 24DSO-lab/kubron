// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

type guardrailsKey = guardrails.ReservationKey

type boundaryFixture struct {
	s       *Store
	owner   plan.OwnerScope
	runID   runDomain.RunID
	stepID  runDomain.StepID
	repo    *RunRepository
	boundry *DispatchBoundaryRepository
	cmd     runDomain.DispatchBoundaryCommand
	binding autonomy.RolloutBinding
}

// newBoundaryFixture prepares a rollout-bound Run whose only Step is in precondition_check with a
// durable Attempt intent, exactly the state in which the Engine asks for the dispatch boundary.
func newBoundaryFixture(t *testing.T) boundaryFixture {
	t.Helper()
	s := newControlsStore(t)
	owner, runID, stepID := insertRunFixture(t, s)
	facts := rolloutFactsForFixture(s)
	facts.ProfileID, facts.ProfileRevision = "prof-1", 1
	rollout := setCanary(t, s, facts, 0)
	binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	claim := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "boundary-worker",
		ExpectedVersion: 1, CommandID: "boundary-claim", LeaseDuration: time.Minute, Purpose: runDomain.LeaseExecution}
	if claim.CommandDigest, err = runDomain.ClaimStepCommandDigest(claim); err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.ClaimStep(ctx, claim)
	if err != nil {
		t.Fatal(err)
	}
	pre, err := runDomain.NewStepTransition(runDomain.StepPreconditionCheck, "", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	preCmd := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: claimed.Step().Version(),
		CommandID: "boundary-precondition", WorkerID: claimed.Lease().Owner(), FencingToken: claimed.Lease().FencingToken(),
		LeaseRevision: claimed.Lease().Revision(), Transition: pre}
	if preCmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(preCmd); err != nil {
		t.Fatal(err)
	}
	preReceipt, err := repo.TransitionStep(ctx, preCmd)
	if err != nil {
		t.Fatal(err)
	}
	intentAt := time.Now().UTC()
	attempt, err := runDomain.NewAttempt(preReceipt.Step(), "attempt-boundary", claimed.Lease().Owner(), claimed.Lease().FencingToken(), intentAt)
	if err != nil {
		t.Fatal(err)
	}
	intent := runDomain.RecordStepIntentCommand{Owner: owner, StepID: stepID, ExpectedVersion: preReceipt.Step().Version(),
		CommandID: "boundary-intent", WorkerID: claimed.Lease().Owner(), FencingToken: claimed.Lease().FencingToken(),
		LeaseRevision: claimed.Lease().Revision(), Attempt: attempt, AuditEventID: "audit-boundary-intent", RecordedAt: intentAt.Add(time.Second)}
	if intent.CommandDigest, err = runDomain.RecordStepIntentCommandDigest(intent); err != nil {
		t.Fatal(err)
	}
	intentReceipt, err := repo.RecordStepIntent(ctx, intent)
	if err != nil {
		t.Fatal(err)
	}
	plans, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	boundary, err := s.DispatchBoundaryRepository(DispatchBoundaryConfig{AuditTrust: ctlAuditTrust, Plans: plans})
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := repo.GetRun(ctx, owner, runID)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.DispatchBoundaryCommand{
		Owner: owner, RunID: runID, StepID: stepID, AttemptID: "attempt-boundary", WorkerID: string(claimed.Lease().Owner()),
		FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(),
		ExpectedStepVersion: intentReceipt.Step().Version(), CommandID: "boundary-dispatch",
		PlanID: loaded.PlanID(), PlanDigest: loaded.PlanDigest(), Facts: facts, IntentAuditEventID: "audit-boundary-intent",
	}
	return boundaryFixture{s: s, owner: owner, runID: runID, stepID: stepID, repo: repo, boundry: boundary, cmd: cmd, binding: binding}
}

func (f boundaryFixture) assertUndispatched(t *testing.T, why string) {
	t.Helper()
	step, err := f.repo.GetStep(context.Background(), f.owner, f.stepID)
	if err != nil || step.State() != runDomain.StepPreconditionCheck || step.DispatchCommitted() {
		t.Fatalf("%s: Step must stay undispatched: state=%s committed=%v err=%v", why, step.State(), step.DispatchCommitted(), err)
	}
	var receipts int
	if err := f.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_run_commands WHERE command_id=$1`, string(f.cmd.CommandID)).Scan(&receipts); err != nil || receipts != 0 {
		t.Fatalf("%s: receipt must not exist: %d %v", why, receipts, err)
	}
}

func TestDispatchBoundaryFreshCommitThenReplayNeverAuthorizesRunner(t *testing.T) {
	t.Parallel()
	f := newBoundaryFixture(t)
	ctx := context.Background()
	res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd)
	if err != nil {
		t.Fatalf("fresh boundary: %v", err)
	}
	if !res.AuthorizesRunner() || res.Step.State() != runDomain.StepExecuting || !res.Step.DispatchCommitted() {
		t.Fatalf("fresh result = kind %d state %s committed %v", res.Kind, res.Step.State(), res.Step.DispatchCommitted())
	}
	if res.Evidence.AttemptID != f.cmd.AttemptID || res.Evidence.PlanDigest != f.cmd.PlanDigest || res.Evidence.OrganizationFence == 0 ||
		len(res.Evidence.ControlsProof.Switches) == 0 || res.Evidence.BoundaryAt.IsZero() || res.Evidence.StepVersion != res.Step.Version() {
		t.Fatalf("incomplete dispatch evidence: %+v", res.Evidence)
	}
	attempt, err := f.repo.GetAttempt(ctx, f.owner, f.stepID, f.cmd.AttemptID)
	if err != nil || attempt.DispatchCommittedAt().IsZero() {
		t.Fatalf("Attempt boundary not durable: %v %v", attempt.DispatchCommittedAt(), err)
	}
	replay, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd)
	if err != nil || replay.Kind != runDomain.DispatchBoundaryReplay || replay.AuthorizesRunner() {
		t.Fatalf("replay must be acknowledgement only: kind=%d err=%v", replay.Kind, err)
	}
	read, ok, err := f.boundry.ReadDispatchBoundary(ctx, f.owner, f.cmd.CommandID)
	if err != nil || !ok || read.AuthorizesRunner() || read.Step.Version() != res.Step.Version() {
		t.Fatalf("readback must not authorize: %+v ok=%v err=%v", read.Kind, ok, err)
	}
	changed := f.cmd
	changed.WorkerID = "someone-else"
	if _, err := f.boundry.CommitDispatchBoundary(ctx, changed); !errors.Is(err, runDomain.ErrIdempotencyConflict) {
		t.Fatalf("same key with different content must conflict, got %v", err)
	}
}

func TestDispatchBoundaryConcurrentIdenticalCommandsYieldExactlyOneFresh(t *testing.T) {
	t.Parallel()
	f := newBoundaryFixture(t)
	const callers = 6
	results := make([]runDomain.DispatchBoundaryResult, callers)
	errs := make([]error, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = f.boundry.CommitDispatchBoundary(context.Background(), f.cmd)
		}(i)
	}
	wg.Wait()
	fresh := 0
	for i := range results {
		if errs[i] != nil {
			t.Fatalf("caller %d: %v", i, errs[i])
		}
		if results[i].AuthorizesRunner() {
			fresh++
		}
	}
	if fresh != 1 {
		t.Fatalf("exactly one caller may be authorized to dispatch, got %d", fresh)
	}
}

func TestDispatchBoundaryDeniesAndRollsBackEverything(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name   string
		mutate func(t *testing.T, f *boundaryFixture)
		want   error
	}{
		{"active kill switch", func(t *testing.T, f *boundaryFixture) {
			scopes, err := f.cmd.Facts.KillScopes()
			if err != nil {
				t.Fatal(err)
			}
			setSwitch(t, f.s, scopes[2], true, 0)
		}, autonomy.ErrKillSwitchActive},
		{"stale controls proof", func(t *testing.T, f *boundaryFixture) {
			proof, err := guardTx(ctx, f.s, f.cmd.Facts, nil)
			if err != nil {
				t.Fatal(err)
			}
			scopes, _ := f.cmd.Facts.KillScopes()
			setSwitch(t, f.s, scopes[1], true, 0)
			setSwitch(t, f.s, scopes[1], false, 1)
			f.cmd.ExpectedControls = &proof
		}, autonomy.ErrKillSwitchStale},
		{"wrong plan digest", func(t *testing.T, f *boundaryFixture) {
			f.cmd.PlanDigest = runDomain.Digest("sha256:0000000000000000000000000000000000000000000000000000000000000000")
		}, runDomain.ErrDispatchDenied},
		{"wrong target uid", func(t *testing.T, f *boundaryFixture) { f.cmd.Facts.Target.UID = "uid-other" }, runDomain.ErrDispatchDenied},
		{"wrong action version", func(t *testing.T, f *boundaryFixture) { f.cmd.Facts.ActionVersion = 9 }, runDomain.ErrDispatchDenied},
		{"stale fencing token", func(t *testing.T, f *boundaryFixture) { f.cmd.FencingToken++ }, runDomain.ErrDispatchDenied},
		{"stale step version", func(t *testing.T, f *boundaryFixture) { f.cmd.ExpectedStepVersion++ }, runDomain.ErrVersionConflict},
		{"unknown intent audit", func(t *testing.T, f *boundaryFixture) { f.cmd.IntentAuditEventID = "audit-other" }, runDomain.ErrDispatchDenied},
		{"cancellation requested", func(t *testing.T, f *boundaryFixture) {
			run, err := f.repo.GetRun(ctx, f.owner, f.runID)
			if err != nil {
				t.Fatal(err)
			}
			cancel := runDomain.CancelRunCommand{Owner: f.owner, RunID: f.runID, ExpectedVersion: run.Version(),
				CommandID: "boundary-cancel", ReasonCode: "operator_cancel", RequestedAt: time.Now().UTC()}
			if cancel.CommandDigest, err = runDomain.CancelRunCommandDigest(cancel); err != nil {
				t.Fatal(err)
			}
			if _, err := f.repo.RequestCancel(ctx, cancel); err != nil {
				t.Fatal(err)
			}
		}, runDomain.ErrRunNotDispatchable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newBoundaryFixture(t)
			tc.mutate(t, &f)
			res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd)
			if err == nil || res.AuthorizesRunner() {
				t.Fatalf("boundary must be denied, got err=%v kind=%d", err, res.Kind)
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("error = %v, want %v", err, tc.want)
			}
			f.assertUndispatched(t, tc.name)
		})
	}
}

func TestDispatchBoundaryObserveOnlyAutonomousWithoutDecisionIsDenied(t *testing.T) {
	t.Parallel()
	f := newBoundaryFixture(t)
	f.cmd.Autonomous = true
	if _, err := f.boundry.CommitDispatchBoundary(context.Background(), f.cmd); err == nil {
		t.Fatal("autonomous boundary without budget reservation must be rejected")
	}
	f.assertUndispatched(t, "autonomous without budget")
}

func TestDispatchBoundaryLegacyTransitionStillRefusesRolloutBoundDispatch(t *testing.T) {
	// The generic TransitionStep API must keep refusing rollout-bound dispatch; only the
	// atomic boundary (which runs GuardDispatchTx in the same tx) may cross it.
	TestPostgresRolloutBoundRunCannotCrossDispatchBoundaryWithoutGuard(t)
}

func TestDispatchBoundaryWaitsForRevisionWriterThenDeniesStaleFact(t *testing.T) {
	t.Parallel()
	f := newBoundaryFixture(t)
	ctx := context.Background()
	committed, err := mustPlanRepository(t, f.s).GetPlan(ctx, f.owner, f.cmd.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	// A policy writer takes the Organization fence FOR UPDATE and advances a Plan-vector fact.
	writer, err := f.s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockOrganizationRevisionFenceTx(ctx, writer, f.owner.OrganizationID, RevisionFenceUpdate); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.Exec(ctx, `UPDATE autonomy_heads SET revision=revision+1 WHERE kind='policy' AND owner_org_id=$1 AND id=$2`,
		f.owner.OrganizationID, committed.Payload.Policy.PolicyRef); err != nil {
		t.Fatal(err)
	}
	f.boundry.cfg.LockTimeout = 10 * time.Second
	type outcome struct {
		res runDomain.DispatchBoundaryResult
		err error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd)
		done <- outcome{res, err}
	}()
	select {
	case o := <-done:
		t.Fatalf("dispatch must wait for the revision writer, finished early: %+v %v", o.res.Kind, o.err)
	case <-time.After(400 * time.Millisecond):
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	o := <-done
	if o.err == nil || o.res.AuthorizesRunner() || !errors.Is(o.err, runDomain.ErrDispatchDenied) || !errors.Is(o.err, plan.ErrConflict) {
		t.Fatalf("dispatch after a Plan-vector writer must be denied as stale, got kind=%d err=%v", o.res.Kind, o.err)
	}
	f.assertUndispatched(t, "stale revision")
}

func TestDispatchBoundarySerializesWithEveryRevisionFenceWriter(t *testing.T) {
	t.Parallel()
	for i, writer := range organizationRevisionFenceWriters() {
		t.Run(writer.name, func(t *testing.T) {
			f := newBoundaryFixture(t)
			ctx := context.Background()
			plans, err := f.s.PlanRepository()
			if err != nil {
				t.Fatal(err)
			}
			committed, err := plans.GetPlan(ctx, f.owner, f.cmd.PlanID)
			if err != nil {
				t.Fatal(err)
			}
			writerTx, err := f.s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = writerTx.Rollback(context.WithoutCancel(ctx)) }()
			if err := writer.write(ctx, writerTx, f.s, committed, fmt.Sprintf("dispatch-%02d", i)); err != nil {
				t.Fatalf("revision writer %s: %v", writer.name, err)
			}

			f.boundry.cfg.LockTimeout = 10 * time.Second
			type outcome struct {
				res runDomain.DispatchBoundaryResult
				err error
			}
			done := make(chan outcome, 1)
			go func() {
				res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd)
				done <- outcome{res: res, err: err}
			}()
			waitDeadline := time.Now().Add(5 * time.Second)
			waitingForFence := false
			for time.Now().Before(waitDeadline) {
				select {
				case early := <-done:
					t.Fatalf("dispatch did not wait for %s writer fence: kind=%d err=%v", writer.name, early.res.Kind, early.err)
				default:
				}
				var waiters int
				if err := f.s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
					WHERE datname=current_database() AND wait_event_type='Lock'
					  AND query LIKE '%organization_revision_fences%' AND pid<>pg_backend_pid()`).Scan(&waiters); err == nil && waiters > 0 {
					waitingForFence = true
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !waitingForFence {
				t.Fatal("dispatch never entered a PostgreSQL lock wait on the Organization fence")
			}
			if err := writerTx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case got := <-done:
				if got.err == nil || got.res.AuthorizesRunner() ||
					!errors.Is(got.err, runDomain.ErrDispatchDenied) || !errors.Is(got.err, plan.ErrConflict) {
					t.Fatalf("dispatch after %s mutation must deny stale Plan, got kind=%d err=%v", writer.name, got.res.Kind, got.err)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("dispatch did not resume after %s writer committed", writer.name)
			}
			f.assertUndispatched(t, "revision writer "+writer.name)
		})
	}
}

func TestDispatchBoundaryLockTimeoutFailsClosedAndLeavesNoState(t *testing.T) {
	t.Parallel()
	f := newBoundaryFixture(t)
	ctx := context.Background()
	writer, err := f.s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockOrganizationRevisionFenceTx(ctx, writer, f.owner.OrganizationID, RevisionFenceUpdate); err != nil {
		t.Fatal(err)
	}
	f.boundry.cfg.LockTimeout = 200 * time.Millisecond
	started := time.Now()
	res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd)
	if err == nil || res.AuthorizesRunner() || !errors.Is(err, runDomain.ErrDispatchDenied) {
		t.Fatalf("lock timeout must deny: kind=%d err=%v", res.Kind, err)
	}
	if time.Since(started) > 5*time.Second {
		t.Fatalf("lock timeout was not bounded: %s", time.Since(started))
	}
	f.assertUndispatched(t, "lock timeout")
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// Nothing is stuck: the very same command now succeeds as a fresh boundary.
	if res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd); err != nil || !res.AuthorizesRunner() {
		t.Fatalf("retry after released lock: kind=%d err=%v", res.Kind, err)
	}
}

func mustPlanRepository(t *testing.T, s *Store) *PlanRepository {
	t.Helper()
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

// newBudgetBoundaryFixture builds a boundary-ready Step whose Attempt has a durable Action-attempt
// reservation (limit 1) that the boundary must consume atomically.
func newBudgetBoundaryFixture(t *testing.T) (boundaryFixture, guardrailsKey) {
	t.Helper()
	s := newControlsStore(t)
	applyBudgetProposal(t, s)
	owner, runID, stepID := insertRunFixture(t, s)
	facts := rolloutFactsForFixture(s)
	facts.ProfileID, facts.ProfileRevision = "prof-1", 1
	rollout := setCanary(t, s, facts, 0)
	binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	now := time.Now().UTC().Truncate(time.Microsecond)
	reservation := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-budget", now)
	reserved, err := s.BudgetRepositories().Reserve(context.Background(), reservation)
	if err != nil || len(reserved.Reservations) != 1 {
		t.Fatalf("reserve: %+v %v", reserved, err)
	}
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	step, err := repo.GetStep(context.Background(), owner, stepID)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := repo.GetRun(context.Background(), owner, runID)
	if err != nil {
		t.Fatal(err)
	}
	boundary, err := s.DispatchBoundaryRepository(DispatchBoundaryConfig{AuditTrust: ctlAuditTrust, Plans: mustPlanRepository(t, s), Budgets: s.BudgetRepositories()})
	if err != nil {
		t.Fatal(err)
	}
	key := reserved.Reservations[0].Key
	cmd := runDomain.DispatchBoundaryCommand{
		Owner: owner, RunID: runID, StepID: stepID, AttemptID: "attempt-budget", WorkerID: string(step.Lease().Owner()),
		FencingToken: step.Lease().FencingToken(), LeaseRevision: step.Lease().Revision(), ExpectedStepVersion: step.Version(),
		CommandID: "budget-boundary-dispatch", PlanID: loaded.PlanID(), PlanDigest: loaded.PlanDigest(), Facts: facts,
		IntentAuditEventID: step.IntentAuditEventID(), BudgetKeys: []guardrailsKey{key}, RequireBudget: true,
	}
	return boundaryFixture{s: s, owner: owner, runID: runID, stepID: stepID, repo: repo, boundry: boundary, cmd: cmd, binding: binding}, key
}

func consumedTransitions(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_budget_transitions WHERE to_state='consumed'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDispatchBoundaryConsumesBudgetInTheSameTransaction(t *testing.T) {
	t.Parallel()
	f, _ := newBudgetBoundaryFixture(t)
	res, err := f.boundry.CommitDispatchBoundary(context.Background(), f.cmd)
	if err != nil || !res.AuthorizesRunner() {
		t.Fatalf("fresh boundary with reservation: kind=%d err=%v", res.Kind, err)
	}
	if len(res.Evidence.BudgetReservations) != 1 || res.Evidence.BudgetOutcome != "consumed" {
		t.Fatalf("budget evidence missing: %+v", res.Evidence)
	}
	if n := consumedTransitions(t, f.s); n != 1 {
		t.Fatalf("consumed transitions = %d, want exactly 1", n)
	}
	if replay, err := f.boundry.CommitDispatchBoundary(context.Background(), f.cmd); err != nil || replay.AuthorizesRunner() {
		t.Fatalf("replay: kind=%d err=%v", replay.Kind, err)
	}
	if n := consumedTransitions(t, f.s); n != 1 {
		t.Fatalf("replay doubled the consume: %d", n)
	}
}

func TestDispatchBoundaryLaterFailureRollsBackBudgetConsume(t *testing.T) {
	t.Parallel()
	f, _ := newBudgetBoundaryFixture(t)
	f.cmd.FencingToken++ // fails at the Run/Step/Attempt stage, after the Budget consume
	if res, err := f.boundry.CommitDispatchBoundary(context.Background(), f.cmd); err == nil || res.AuthorizesRunner() {
		t.Fatalf("stale fencing must deny: %v", err)
	}
	if n := consumedTransitions(t, f.s); n != 0 {
		t.Fatalf("a denied boundary left %d consumed transitions", n)
	}
	f.assertUndispatched(t, "late denial")
	f.cmd.FencingToken--
	if res, err := f.boundry.CommitDispatchBoundary(context.Background(), f.cmd); err != nil || !res.AuthorizesRunner() {
		t.Fatalf("budget unit must still be available after rollback: kind=%d err=%v", res.Kind, err)
	}
}

func TestDispatchBoundaryAlreadyConsumedReservationIsDeniedNotReplayed(t *testing.T) {
	t.Parallel()
	f, key := newBudgetBoundaryFixture(t)
	ctx := context.Background()
	tx, err := f.s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := f.s.BudgetRepositories().ConsumeAttemptInTransaction(ctx, tx, []guardrailsKey{key}, time.Now().UTC(), "someone-else"); err != nil || out != AttemptConsumptionFresh {
		_ = tx.Rollback(ctx)
		t.Fatalf("pre-consume: %v %v", out, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd); err == nil || res.AuthorizesRunner() || !errors.Is(err, runDomain.ErrDispatchDenied) {
		t.Fatalf("a consumed reservation must not open a fresh boundary: kind=%d err=%v", res.Kind, err)
	}
	f.assertUndispatched(t, "consumed reservation")
}

func tripStopCriteria(ctx context.Context, t *testing.T, f boundaryFixture, hold func()) {
	t.Helper()
	tx, err := f.s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := LockRolloutOutcomeTx(ctx, tx, f.binding.Scope); err != nil {
		t.Fatal(err)
	}
	// Another terminal Step of the same rollout failed (the boundary's own Step is untouched).
	if _, err := RecordRolloutStepOutcomeTx(ctx, tx, f.binding.Scope, f.binding.Revision, 1, "run-other", "step-other",
		string(f.cmd.PlanDigest), autonomy.RolloutStepFailed); err != nil {
		t.Fatal(err)
	}
	if hold != nil {
		hold()
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestDispatchBoundaryDeniedByTrippedStopCriteria(t *testing.T) {
	t.Parallel()
	f := newBoundaryFixture(t)
	ctx := context.Background()
	tripStopCriteria(ctx, t, f, nil)
	res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd)
	if err == nil || res.AuthorizesRunner() || !errors.Is(err, autonomy.ErrRolloutDenied) {
		t.Fatalf("threshold reached must deny the next boundary: kind=%d err=%v", res.Kind, err)
	}
	f.assertUndispatched(t, "stop criteria")
}

func TestDispatchBoundarySerializesWithRolloutOutcomeWriter(t *testing.T) {
	t.Parallel()
	f := newBoundaryFixture(t)
	ctx := context.Background()
	f.boundry.cfg.LockTimeout = 10 * time.Second
	type outcome struct {
		res runDomain.DispatchBoundaryResult
		err error
	}
	done := make(chan outcome, 1)
	tripStopCriteria(ctx, t, f, func() {
		go func() {
			res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd)
			done <- outcome{res, err}
		}()
		select {
		case o := <-done:
			t.Errorf("dispatch ran while the outcome writer held the rollout lock: %v", o.err)
		case <-time.After(400 * time.Millisecond):
		}
	})
	o := <-done
	if o.err == nil || o.res.AuthorizesRunner() || !errors.Is(o.err, autonomy.ErrRolloutDenied) {
		t.Fatalf("dispatch queued behind the outcome writer must observe the latch: kind=%d err=%v", o.res.Kind, o.err)
	}
	f.assertUndispatched(t, "outcome writer")
}

func TestDispatchBoundaryKillSwitchRaceIsConsistent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for i := 0; i < 5; i++ {
		f := newBoundaryFixture(t)
		scopes, err := f.cmd.Facts.KillScopes()
		if err != nil {
			t.Fatal(err)
		}
		var wg sync.WaitGroup
		var res runDomain.DispatchBoundaryResult
		var derr error
		wg.Add(2)
		go func() { defer wg.Done(); res, derr = f.boundry.CommitDispatchBoundary(ctx, f.cmd) }()
		go func() { defer wg.Done(); setSwitch(t, f.s, scopes[0], true, 0) }()
		wg.Wait()
		switch {
		case derr == nil && res.AuthorizesRunner():
			// Dispatch won: its proof must predate the activation (revision 0 for that scope).
			if got := res.Evidence.ControlsProof.Switches[0].Revision; got != 0 {
				t.Fatalf("iteration %d: dispatch committed with an active switch proof: %+v", i, res.Evidence.ControlsProof)
			}
		case errors.Is(derr, autonomy.ErrKillSwitchActive):
			f.assertUndispatched(t, "kill switch won")
		default:
			t.Fatalf("iteration %d: unexpected outcome kind=%d err=%v", i, res.Kind, derr)
		}
		// After the switch is durable, no later boundary may ever be fresh.
		next := f.cmd
		next.CommandID = "after-switch"
		if r, err := f.boundry.CommitDispatchBoundary(ctx, next); err == nil && r.AuthorizesRunner() {
			t.Fatalf("iteration %d: boundary opened after the kill switch was durable", i)
		}
	}
}
