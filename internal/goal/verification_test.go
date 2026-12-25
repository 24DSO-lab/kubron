// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package goal_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/goal"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

func readyGoal(t *testing.T, f *fixture, input goal.GoalInput) goal.Record {
	t.Helper()
	ctx := context.Background()
	r, err := f.service.PlanGoal(ctx, f.actor, input, f.principal)
	if err != nil {
		t.Fatal(err)
	}
	p, err := f.plans.GetPlan(ctx, f.owner, r.PlanID)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := plan.PolicyDecisionDigest(p.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	event := plan.ApprovalEvent{PlanID: p.ID, PlanDigest: p.Digest, Decision: plan.DecisionApprove,
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyDecisionVersion: plan.PolicyDecisionVersion,
		PolicyDecisionDigest: policy, Risk: p.Payload.Policy.Risk}
	_, err = f.service.Plans.(*plan.Service).AppendApproval(ctx, plan.ActorRef{Kind: "user", ID: "reviewer"}, f.owner, "review-1", event)
	if err != nil {
		t.Fatal(err)
	}
	r, err = f.service.RefreshApproval(ctx, f.actor, f.owner, input.ID)
	if err != nil || r.State != goal.Ready {
		t.Fatalf("approval: %s %v", r.State, err)
	}
	return r
}

type verificationRecords struct {
	run     run.Run
	step    run.Step
	attempt run.Attempt
	changed bool
	reads   int
}

func (v *verificationRecords) GetRun(_ context.Context, owner run.OwnerScope, id run.RunID) (run.Run, error) {
	v.reads++
	if owner != v.run.Owner() || id != v.run.ID() {
		return run.Run{}, run.ErrNotFound
	}
	r := v.run
	if v.changed && v.reads > 1 {
		s := r.Snapshot()
		s.Version++
		var err error
		r, err = run.RestoreRun(s)
		if err != nil {
			return run.Run{}, err
		}
	}
	return r, nil
}
func (v *verificationRecords) GetStep(_ context.Context, owner run.OwnerScope, id run.StepID) (run.Step, error) {
	if owner != v.step.Owner() || id != v.step.ID() {
		return run.Step{}, run.ErrNotFound
	}
	return v.step, nil
}
func (v *verificationRecords) GetAttempt(_ context.Context, _ run.OwnerScope, _ run.StepID, _ run.AttemptID) (run.Attempt, error) {
	return v.attempt, nil
}

func executionEvidence(t *testing.T, f *fixture, r goal.Record) *verificationRecords {
	t.Helper()
	now := f.now
	a := r.Proposal.Candidate.Operation.Actions[0]
	rn, err := run.RestoreRun(run.RunSnapshot{
		ID: "run-1", Owner: f.owner, PlanID: r.PlanID, PlanDigest: run.Digest(r.PlanDigest),
		PlanSchemaVersion: 1, Initiator: f.actor, RequestedBy: f.actor, Trigger: f.facts.Provenance,
		IdempotencyKey: "key", RequestDigest: run.Digest(r.PlanDigest), RequestCanonicalizationVersion: 1,
		RequestDigestAlgorithm: run.DigestAlgorithm, State: run.RunSucceeded, Version: 5,
		CreatedAt: now.Add(-10 * time.Second), UpdatedAt: now.Add(-time.Second), FinishedAt: now.Add(-time.Second),
		ExpiresAt: now.Add(time.Hour), StepIDs: []run.StepID{"step-1"}, ManifestDigest: run.Digest(r.PlanDigest), Succeeded: 1,
	})
	if err != nil {
		t.Fatal(err)
	}
	st, err := run.RestoreStep(run.StepSnapshot{
		ID: "step-1", Owner: f.owner, RunID: "run-1", ActionID: a.Action.ID, ActionVersion: a.Action.Version,
		InputDigest: run.Digest(a.InputDigest), TargetBindingRef: r.Input.SnapshotRef,
		TargetBindingDigest: run.Digest(r.Proposal.Candidate.SnapshotDigest), ClusterID: f.observation.Target.ClusterID,
		State: run.StepSucceeded, Version: 5, Attempt: 1, CreatedAt: now.Add(-10 * time.Second),
		StartedAt: now.Add(-8 * time.Second), UpdatedAt: now.Add(-time.Second), FinishedAt: now.Add(-time.Second),
		DispatchCommitted: true, LastAttemptID: "attempt-1", IntentAuditEventID: "intent-1",
		OutcomeAuditEventID: "outcome-1", VerificationRef: "verify-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	at, err := run.RestoreAttempt(run.AttemptSnapshot{
		ID: "attempt-1", StepID: "step-1", Number: 1, ActionID: a.Action.ID, ActionVersion: a.Action.Version,
		InputDigest: run.Digest(a.InputDigest), WorkerID: "worker", FencingToken: 1,
		IntentAt: now.Add(-8 * time.Second), DispatchCommittedAt: now.Add(-7 * time.Second),
		OutcomeRef: "outcome-1", VerificationRef: "verify-1", ResultCode: "verified",
	})
	if err != nil {
		t.Fatal(err)
	}
	return &verificationRecords{run: rn, step: st, attempt: at}
}

func TestGoalVerificationFreshEvidenceAndRestart(t *testing.T) {
	f, input := setup(t, true)
	ctx := context.Background()
	r := readyGoal(t, f, input)
	var err error
	v := executionEvidence(t, f, r)
	f.service.VerificationRuns = v
	f.observation.Replicas = input.Outcome.Replicas
	f.observation.ObservedAt = f.now.Add(-time.Minute)
	r, err = f.service.VerifyGoal(ctx, f.actor, f.owner, input.ID, "run-1")
	if err != nil || r.State != goal.Verifying || r.Verification[0].Result != goal.ConditionUnknown {
		t.Fatalf("stale evidence: %v %v", r.State, err)
	}
	// A new service instance reads the persisted decision after restart.
	restarted := *f.service
	f.observation.ObservedAt = f.now
	r, err = restarted.VerifyGoal(ctx, f.actor, f.owner, input.ID, "run-1")
	if err != nil || r.State != goal.Succeeded || len(r.Verification) != 2 ||
		r.Verification[1].EvidenceDigest == "" || goal.ValidateRecord(r) != nil {
		t.Fatalf("fresh evidence: %v %v", r.State, err)
	}
	if _, err := restarted.VerifyGoal(ctx, f.actor, f.owner, input.ID, "run-1"); !errors.Is(err, goal.ErrConflict) {
		t.Fatalf("terminal goal changed: %v", err)
	}
}

func TestGoalVerificationRejectsUnprovenResults(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*fixture, *verificationRecords)
		want   goal.State
	}{
		{"unmet", func(f *fixture, _ *verificationRecords) { f.observation.Replicas = 2 }, goal.Failed},
		{"missing target", func(f *fixture, _ *verificationRecords) { f.observation.Target.UID = "" }, goal.Verifying},
		{"recreated target", func(f *fixture, _ *verificationRecords) { f.observation.Target.UID = "new-uid" }, goal.Verifying},
		{"old observation", func(f *fixture, _ *verificationRecords) { f.observation.ObservedAt = f.now.Add(-2 * time.Second) }, goal.Verifying},
		{"unavailable", func(f *fixture, _ *verificationRecords) { f.observeErr = errors.New("unavailable") }, goal.Verifying},
		{"changed run", func(_ *fixture, v *verificationRecords) { v.changed = true }, goal.Verifying},
		{"unknown action", func(_ *fixture, v *verificationRecords) {
			s := v.step.Snapshot()
			s.State, s.UnknownReasonCode = run.StepUnknown, "outcome-unknown"
			var err error
			v.step, err = run.RestoreStep(s)
			if err != nil {
				t.Fatal(err)
			}
		}, goal.Verifying},
		{"partial outcome", func(_ *fixture, v *verificationRecords) {
			rs := v.run.Snapshot()
			rs.State, rs.Succeeded, rs.Failed = run.RunFailed, 0, 1
			ss := v.step.Snapshot()
			ss.State = run.StepFailed
			var err error
			v.run, err = run.RestoreRun(rs)
			if err != nil {
				t.Fatal(err)
			}
			v.step, err = run.RestoreStep(ss)
			if err != nil {
				t.Fatal(err)
			}
		}, goal.PartiallySucceeded},
		{"unknown run", func(_ *fixture, v *verificationRecords) {
			s := v.run.Snapshot()
			s.State, s.FinishedAt, s.Succeeded, s.Unknown = run.RunUnknown, time.Time{}, 0, 1
			var err error
			v.run, err = run.RestoreRun(s)
			if err != nil {
				t.Fatal(err)
			}
		}, goal.Verifying},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, input := setup(t, true)
			r := readyGoal(t, f, input)
			var err error
			v := executionEvidence(t, f, r)
			f.service.VerificationRuns = v
			f.observation.Replicas = input.Outcome.Replicas
			tc.change(f, v)
			r, err = f.service.VerifyGoal(context.Background(), f.actor, f.owner, input.ID, "run-1")
			if err != nil || r.State != tc.want {
				t.Fatalf("got %s, %v", r.State, err)
			}
		})
	}
}

func TestGoalVerificationRejectsForeignRunAndGraph(t *testing.T) {
	f, input := setup(t, true)
	ctx := context.Background()
	r := readyGoal(t, f, input)
	var err error
	v := executionEvidence(t, f, r)
	f.service.VerificationRuns = v
	if _, err := f.service.VerifyGoal(ctx, f.actor, f.owner, input.ID, "missing-run"); !errors.Is(err, goal.ErrDependency) {
		t.Fatalf("missing run: %v", err)
	}
	s := v.run.Snapshot()
	s.PlanID = "another-plan"
	v.run, err = run.RestoreRun(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.service.VerifyGoal(ctx, f.actor, f.owner, input.ID, "run-1"); !errors.Is(err, goal.ErrRejected) {
		t.Fatalf("foreign plan: %v", err)
	}
	candidate := r.Proposal.Candidate
	candidate.Dependencies = []string{"missing"}
	_, err = f.planner.Propose(ctx, f.actor, input, f.principal, &candidate)
	if !errors.Is(err, goal.ErrRejected) {
		t.Fatalf("invalid dependency: %v", err)
	}
}

func TestGoalExternalChangeBeforeCommit(t *testing.T) {
	f, input := setup(t, true)
	plans := &countedPlans{PlanService: f.service.Plans, afterDraft: func() {
		f.observation.ResourceVersion = "changed"
	}}
	f.service.Plans = plans
	r, err := f.service.PlanGoal(context.Background(), f.actor, input, f.principal)
	if !errors.Is(err, goal.ErrRejected) || r.State != goal.Proposed || plans.commits != 0 {
		t.Fatalf("changed external state reached commit: %s %v", r.State, err)
	}
}

func TestGoalFeasibilityBeforeExecution(t *testing.T) {
	f, input := setup(t, true)
	readyGoal(t, f, input)
	ctx := context.Background()
	if err := f.service.CheckGoalFeasibility(ctx, f.actor, f.owner, input.ID); err != nil {
		t.Fatal(err)
	}
	f.observation.Replicas = input.Outcome.Replicas
	if err := f.service.CheckGoalFeasibility(ctx, f.actor, f.owner, input.ID); !errors.Is(err, goal.ErrUnsupported) {
		t.Fatalf("changed external state: %v", err)
	}
}
