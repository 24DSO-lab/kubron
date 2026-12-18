// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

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
