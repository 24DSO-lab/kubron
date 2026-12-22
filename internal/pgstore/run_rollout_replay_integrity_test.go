// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

func corruptBoundStepForReplay(t *testing.T, f replayFixture) {
	t.Helper()
	withUserTriggersDisabled(t, f.s, "durable_steps", func() {
		if _, err := f.s.pool.Exec(context.Background(), `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(f.stepID)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestPostgresReconcileInterruptedReplayRejectsDamagedRolloutBinding(t *testing.T) {
	t.Parallel()
	f := boundReplayFixture(t)
	repo, err := f.s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	var raw []byte
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(f.stepID)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var step runDomain.StepSnapshot
	if err := json.Unmarshal(raw, &step); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	step.State, step.Version, step.Attempt = runDomain.StepInterrupted, 2, 1
	step.StartedAt, step.UpdatedAt = step.CreatedAt, step.CreatedAt
	step.Lease = runDomain.LeaseSnapshot{Owner: "replay-reconciler", ExpiresAt: now.Add(time.Minute), FencingToken: 2, Revision: 2, Purpose: runDomain.LeaseReconciliation}
	step.IntentAuditEventID, step.OutcomeAuditEventID = "audit-replay-intent", "audit-replay-interrupt"
	step.LastAttemptID, step.VerificationRef, step.DispatchCommitted = "attempt-replay-interrupt", "interrupt-evidence", true
	step.LastFencingToken, step.LastLeaseRevision = 2, 2
	stepRaw, err := json.Marshal(step)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE durable_steps SET state=$2,version=2,attempt=1,updated_at=$3,snapshot=$4::jsonb WHERE step_id=$1`, string(f.stepID), string(step.State), step.UpdatedAt, string(stepRaw)); err != nil {
		t.Fatal(err)
	}

	attempt := runDomain.AttemptSnapshot{ID: runDomain.AttemptID(step.LastAttemptID), StepID: f.stepID, Number: 1, ActionID: step.ActionID,
		ActionVersion: step.ActionVersion, InputDigest: step.InputDigest, WorkerID: "original-worker", FencingToken: 1,
		IntentAt: step.StartedAt, DispatchCommittedAt: step.StartedAt.Add(time.Second)}
	attemptRaw, err := json.Marshal(attempt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, `INSERT INTO durable_attempts(attempt_id,step_id,attempt_number,fencing_token,intent_at,snapshot) VALUES($1,$2,1,1,$3,$4)`, string(attempt.ID), string(f.stepID), attempt.IntentAt, string(attemptRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, `INSERT INTO durable_attempt_reservations(step_id,attempt_number,worker_id,fencing_token,lease_revision,attempt_id,status) VALUES($1,1,'original-worker',1,1,$2,'recorded')`, string(f.stepID), string(attempt.ID)); err != nil {
		t.Fatal(err)
	}

	var runRaw []byte
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(f.runID)).Scan(&runRaw); err != nil {
		t.Fatal(err)
	}
	var run runDomain.RunSnapshot
	if err := json.Unmarshal(runRaw, &run); err != nil {
		t.Fatal(err)
	}
	run.State, run.Version, run.StartedAt, run.UpdatedAt = runDomain.RunRunning, 2, step.StartedAt, step.UpdatedAt
	runRaw, err = json.Marshal(run)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.s.pool.Exec(ctx, `UPDATE durable_runs SET state=$2,version=2,updated_at=$3,snapshot=$4::jsonb WHERE run_id=$1`, string(f.runID), string(run.State), run.UpdatedAt, string(runRaw)); err != nil {
		t.Fatal(err)
	}

	cmd := runDomain.ReconcileCommand{Owner: f.owner, RunID: f.runID, StepID: f.stepID, ExpectedRunVersion: 2, ExpectedStepVersion: 2,
		LeaseRevision: 2, CommandID: "replay-reconcile-binding", WorkerID: "replay-reconciler", FencingToken: 2,
		EvidenceRef: "unknown-evidence", AuditEventID: "audit-reconcile-result", Outcome: runDomain.StepUnknown,
		ReasonCode: "dispatch_unknown", ReconciledAt: now}
	cmd.CommandDigest, err = runDomain.ReconcileCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	first, err := repo.ReconcileInterrupted(ctx, cmd)
	if err != nil || first.Replayed() {
		t.Fatalf("initial ReconcileInterrupted = replay:%v err:%v", first.Replayed(), err)
	}
	second, err := repo.ReconcileInterrupted(ctx, cmd)
	if err != nil || !second.Replayed() {
		t.Fatalf("unchanged ReconcileInterrupted replay = replay:%v err:%v", second.Replayed(), err)
	}

	var beforeRun, beforeStep []byte
	var beforeStepState string
	if err := f.s.pool.QueryRow(ctx, `SELECT concat_ws('|',state,version,attempt,lease_owner,lease_expires_at,fencing_token,lease_revision) FROM durable_steps WHERE step_id=$1`, string(f.stepID)).Scan(&beforeStepState); err != nil {
		t.Fatal(err)
	}
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(f.runID)).Scan(&beforeRun); err != nil {
		t.Fatal(err)
	}
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(f.stepID)).Scan(&beforeStep); err != nil {
		t.Fatal(err)
	}
	var commandsBefore, attemptsBefore, reservationsBefore int
	var outcomesBefore, stopsBefore, auditsBefore string
	for _, q := range []struct {
		sql string
		arg any
		dst any
	}{
		{`SELECT count(*) FROM durable_run_commands WHERE command_id=$1`, string(cmd.CommandID), &commandsBefore},
		{`SELECT count(*) FROM durable_attempts WHERE step_id=$1`, string(f.stepID), &attemptsBefore},
		{`SELECT count(*) FROM durable_attempt_reservations WHERE step_id=$1`, string(f.stepID), &reservationsBefore},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM autonomy_rollout_step_outcomes x WHERE run_id=$1`, string(f.runID), &outcomesBefore},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM autonomy_rollout_stop_state x`, nil, &stopsBefore},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM audit_events x`, nil, &auditsBefore},
	} {
		var err error
		if q.arg == nil {
			err = f.s.pool.QueryRow(ctx, q.sql).Scan(q.dst)
		} else {
			err = f.s.pool.QueryRow(ctx, q.sql, q.arg).Scan(q.dst)
		}
		if err != nil {
			t.Fatal(err)
		}
	}

	corruptBoundStepForReplay(t, f)
	if receipt, err := repo.ReconcileInterrupted(ctx, cmd); err == nil {
		t.Fatalf("damaged replay returned Step %s", receipt.Step().ID())
	}
	var afterRun, afterStep []byte
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(f.runID)).Scan(&afterRun); err != nil {
		t.Fatal(err)
	}
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(f.stepID)).Scan(&afterStep); err != nil {
		t.Fatal(err)
	}
	var afterStepState string
	if err := f.s.pool.QueryRow(ctx, `SELECT concat_ws('|',state,version,attempt,lease_owner,lease_expires_at,fencing_token,lease_revision) FROM durable_steps WHERE step_id=$1`, string(f.stepID)).Scan(&afterStepState); err != nil {
		t.Fatal(err)
	}
	if string(beforeRun) != string(afterRun) || string(beforeStep) == string(afterStep) || beforeStepState != afterStepState {
		t.Fatal("rejected replay unexpectedly changed Run or did not retain the deliberate Step corruption")
	}
	var commandsAfter, attemptsAfter, reservationsAfter int
	var outcomesAfter, stopsAfter, auditsAfter string
	for _, q := range []struct {
		sql string
		arg any
		dst any
	}{
		{`SELECT count(*) FROM durable_run_commands WHERE command_id=$1`, string(cmd.CommandID), &commandsAfter},
		{`SELECT count(*) FROM durable_attempts WHERE step_id=$1`, string(f.stepID), &attemptsAfter},
		{`SELECT count(*) FROM durable_attempt_reservations WHERE step_id=$1`, string(f.stepID), &reservationsAfter},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM autonomy_rollout_step_outcomes x WHERE run_id=$1`, string(f.runID), &outcomesAfter},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM autonomy_rollout_stop_state x`, nil, &stopsAfter},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM audit_events x`, nil, &auditsAfter},
	} {
		var args []any
		if q.arg != nil {
			args = []any{q.arg}
		}
		if err := f.s.pool.QueryRow(ctx, q.sql, args...).Scan(q.dst); err != nil {
			t.Fatal(err)
		}
	}
	if commandsAfter != commandsBefore || attemptsAfter != attemptsBefore || reservationsAfter != reservationsBefore || outcomesAfter != outcomesBefore || stopsAfter != stopsBefore || auditsAfter != auditsBefore {
		t.Fatalf("rejected replay side effects: commands %d->%d attempts %d->%d reservations %d->%d outcomes %s->%s stop %s->%s audit %s->%s", commandsBefore, commandsAfter, attemptsBefore, attemptsAfter, reservationsBefore, reservationsAfter, outcomesBefore, outcomesAfter, stopsBefore, stopsAfter, auditsBefore, auditsAfter)
	}
	if _, err := repo.GetRun(ctx, f.owner, f.runID); err == nil {
		t.Fatal("GetRun served damaged Run after rejected replay")
	}
	if _, err := repo.GetStep(ctx, f.owner, f.stepID); err == nil {
		t.Fatal("GetStep served damaged Step after rejected replay")
	}
}

func TestPostgresUpdateOutcomeSummaryReplayRejectsDamagedRolloutBinding(t *testing.T) {
	t.Parallel()
	f := boundReplayFixture(t)
	repo, err := f.s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	transition, err := runDomain.NewStepTransition(runDomain.StepBlocked, "policy_blocked", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	stepTransition := runDomain.TransitionStepCommand{Owner: f.owner, StepID: f.stepID, ExpectedVersion: 1, CommandID: "summary-step-blocked", Transition: transition}
	stepTransition.CommandDigest, err = runDomain.TransitionStepCommandDigest(stepTransition)
	if err != nil {
		t.Fatal(err)
	}
	stepReceipt, err := repo.TransitionStep(ctx, stepTransition)
	if err != nil {
		t.Fatal(err)
	}
	// An outcome summary is accepted only for an active Run: move the queued Run to running first.
	runTransition, err := runDomain.NewRunTransition(runDomain.RunRunning, "", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	runCmd := runDomain.TransitionRunCommand{Owner: f.owner, RunID: f.runID, ExpectedVersion: 1, CommandID: "summary-run-running", Transition: runTransition}
	runCmd.CommandDigest, err = runDomain.TransitionRunCommandDigest(runCmd)
	if err != nil {
		t.Fatal(err)
	}
	runReceipt, err := repo.TransitionRun(ctx, runCmd)
	if err != nil {
		t.Fatal(err)
	}
	summary, err := runDomain.NewOutcomeSummary(0, 0, 1, 0)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.UpdateOutcomeSummaryCommand{Owner: f.owner, RunID: f.runID, ExpectedVersion: runReceipt.Run().Version(), CommandID: "summary-binding-replay",
		Summary: summary, StepOutcomes: []runDomain.StepOutcome{{StepID: f.stepID, ExpectedVersion: stepReceipt.Step().Version(), State: runDomain.StepBlocked}}, UpdatedAt: time.Now().UTC()}
	cmd.CommandDigest, err = runDomain.UpdateOutcomeSummaryCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	first, err := repo.UpdateOutcomeSummary(ctx, cmd)
	if err != nil || first.Replayed() {
		t.Fatalf("initial UpdateOutcomeSummary = replay:%v err:%v", first.Replayed(), err)
	}
	second, err := repo.UpdateOutcomeSummary(ctx, cmd)
	if err != nil || !second.Replayed() {
		t.Fatalf("unchanged UpdateOutcomeSummary replay = replay:%v err:%v", second.Replayed(), err)
	}
	if second.Run().Outcome().Blocked() != 1 {
		t.Fatalf("replayed summary blocked=%d", second.Run().Outcome().Blocked())
	}

	var before []byte
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(f.runID)).Scan(&before); err != nil {
		t.Fatal(err)
	}
	var commandCountBefore, attemptsBefore, reservationsBefore int
	var outcomesBefore, stopsBefore, auditsBefore string
	queries := []struct {
		q    string
		args []any
		dst  any
	}{
		{`SELECT count(*) FROM durable_run_commands WHERE command_id=$1`, []any{string(cmd.CommandID)}, &commandCountBefore},
		{`SELECT count(*) FROM durable_attempts WHERE step_id=$1`, []any{string(f.stepID)}, &attemptsBefore},
		{`SELECT count(*) FROM durable_attempt_reservations WHERE step_id=$1`, []any{string(f.stepID)}, &reservationsBefore},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM autonomy_rollout_step_outcomes x WHERE run_id=$1`, []any{string(f.runID)}, &outcomesBefore},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM autonomy_rollout_stop_state x`, nil, &stopsBefore},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM audit_events x`, nil, &auditsBefore},
	}
	for _, q := range queries {
		if err := f.s.pool.QueryRow(ctx, q.q, q.args...).Scan(q.dst); err != nil {
			t.Fatal(err)
		}
	}
	corruptBoundStepForReplay(t, f)
	if receipt, err := repo.UpdateOutcomeSummary(ctx, cmd); err == nil {
		t.Fatalf("damaged replay returned outcome summary: %+v", receipt.Run().Outcome())
	}
	var after []byte
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(f.runID)).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("rejected replay changed durable outcome summary")
	}
	var commandCountAfter, attemptsAfter, reservationsAfter int
	var outcomesAfter, stopsAfter, auditsAfter string
	for _, q := range []struct {
		q    string
		args []any
		dst  any
	}{
		{`SELECT count(*) FROM durable_run_commands WHERE command_id=$1`, []any{string(cmd.CommandID)}, &commandCountAfter},
		{`SELECT count(*) FROM durable_attempts WHERE step_id=$1`, []any{string(f.stepID)}, &attemptsAfter},
		{`SELECT count(*) FROM durable_attempt_reservations WHERE step_id=$1`, []any{string(f.stepID)}, &reservationsAfter},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM autonomy_rollout_step_outcomes x WHERE run_id=$1`, []any{string(f.runID)}, &outcomesAfter},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM autonomy_rollout_stop_state x`, nil, &stopsAfter},
		{`SELECT md5(coalesce(string_agg(x::text,'|' ORDER BY x::text),'')) FROM audit_events x`, nil, &auditsAfter},
	} {
		if err := f.s.pool.QueryRow(ctx, q.q, q.args...).Scan(q.dst); err != nil {
			t.Fatal(err)
		}
	}
	if commandCountAfter != commandCountBefore || attemptsAfter != attemptsBefore || reservationsAfter != reservationsBefore || outcomesAfter != outcomesBefore || stopsAfter != stopsBefore || auditsAfter != auditsBefore {
		t.Fatalf("rejected replay side effects: commands %d->%d attempts %d->%d reservations %d->%d outcomes %s->%s stop %s->%s audit %s->%s", commandCountBefore, commandCountAfter, attemptsBefore, attemptsAfter, reservationsBefore, reservationsAfter, outcomesBefore, outcomesAfter, stopsBefore, stopsAfter, auditsBefore, auditsAfter)
	}
	if _, err := repo.GetRun(ctx, f.owner, f.runID); err == nil {
		t.Fatal("GetRun served damaged Run after rejected outcome replay")
	}
	if _, err := repo.GetStep(ctx, f.owner, f.stepID); err == nil {
		t.Fatal("GetStep served damaged Step after rejected outcome replay")
	}
}
