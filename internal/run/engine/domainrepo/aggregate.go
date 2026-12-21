// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"context"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

// maxAdvanceSteps bounds one AdvanceRun call. Every iteration performs at most one durable
// change, and a Run needs a small constant number of them to reach a terminal state.
const maxAdvanceSteps = 4096

func stepInFlight(s run.StepState) bool {
	switch s {
	case run.StepClaimed, run.StepPreconditionCheck, run.StepExecuting, run.StepVerificationPending,
		run.StepCancelRequested, run.StepInterrupted, run.StepRetryWait:
		return true
	}
	return false
}

// AdvanceRun idempotently moves the Run aggregate toward its terminal state from the durable
// Step states. It never executes anything and never touches a Step that is in flight. All rules
// (allowed transitions, outcome projection consistency) are the domain's; this method only
// orders the domain commands:
//
//	pending Steps behind a failed/blocked Step, or in a cancelled Run  -> blocked
//	all Steps accounted for -> outcome summary -> verifying -> succeeded/partially_succeeded/failed
//	cancelled Run           -> cancelled/partially_succeeded/failed
//	an unknown Step         -> Run unknown (resolved by recovery, never guessed)
//
// It is safe to call concurrently from several workers: every write is version-checked, and a
// lost race is reported as engine.ErrConflict, after which the caller can simply call again.
func (r *Repository) AdvanceRun(ctx context.Context, owner plan.OwnerScope, runID string) (engine.Run, error) {
	for i := 0; i < maxAdvanceSteps; i++ {
		rn, err := r.c.Runs.GetRun(ctx, owner, run.RunID(runID))
		if err != nil {
			return engine.Run{}, mapErr(err)
		}
		if rn.State().Terminal() {
			return r.settleTerminal(ctx, toRun(rn))
		}
		steps, err := r.listSteps(ctx, owner, rn.ID())
		if err != nil {
			return engine.Run{}, err
		}
		changed, err := r.advanceOnce(ctx, owner, rn, steps)
		if err != nil {
			return engine.Run{}, err
		}
		if !changed {
			return toRun(rn), nil
		}
		// A change may have made the Run terminal: the next iteration observes it and settles.
	}
	return engine.Run{}, fmt.Errorf("%w: run did not settle", engine.ErrIntegrity)
}

func (r *Repository) advanceOnce(ctx context.Context, o plan.OwnerScope, rn run.Run, steps []run.Step) (bool, error) {
	counts := map[run.StepState]int{}
	for _, s := range steps {
		if stepInFlight(s.State()) {
			return false, nil // a worker or recovery owns progress
		}
		counts[s.State()]++
	}
	cancelled := rn.State() == run.RunCancelRequested
	stopped := cancelled || counts[run.StepFailed] > 0 || counts[run.StepBlocked] > 0

	// Steps that can no longer run are blocked, one durable change per iteration.
	if stopped && counts[run.StepPending] > 0 {
		for _, s := range steps {
			if s.State() != run.StepPending {
				continue
			}
			reason := "dependency_not_succeeded"
			if cancelled {
				reason = "run_cancelled"
			}
			tr, err := run.NewStepTransition(run.StepBlocked, reason, notBefore(r.now(), s.UpdatedAt()))
			if err != nil {
				return false, mapErr(err)
			}
			if _, err := r.transition(ctx, o, s, s.Version(), "", 0, 0, "block-pending", tr, reason); err != nil {
				return false, mapErr(err)
			}
			return true, nil
		}
	}
	if counts[run.StepPending] > 0 {
		return false, nil // runnable work remains
	}

	summary, err := run.NewOutcomeSummary(counts[run.StepSucceeded], counts[run.StepFailed], counts[run.StepBlocked], counts[run.StepUnknown])
	if err != nil {
		return false, mapErr(err)
	}
	if rn.Outcome() != summary {
		return true, r.updateSummary(ctx, o, rn, steps, summary)
	}

	next, reason := r.nextRunState(rn, counts)
	if next == "" {
		return false, nil
	}
	tr, err := run.NewRunTransition(next, reason, notBefore(r.now(), rn.UpdatedAt()))
	if err != nil {
		return false, mapErr(err)
	}
	if rn.State() == run.RunUnknown && next == run.RunVerifying {
		// The domain requires an explicit, audited recovery decision to leave Unknown. It is only
		// ever derived from definitive Step outcomes whose Critical Audit outcome the Step
		// reconciliation already recorded; nothing is guessed.
		var auditEvent string
		outcomes := make([]run.StepOutcome, 0, len(steps))
		for _, s := range steps {
			outcomes = append(outcomes, run.StepOutcome{StepID: s.ID(), ExpectedVersion: s.Version(), State: s.State()})
			if auditEvent == "" && s.IntentAuditEventID() != "" {
				auditEvent = s.IntentAuditEventID()
			}
		}
		if auditEvent == "" {
			return false, nil // no audited outcome to bind: leave the Run Unknown (fail closed)
		}
		tr = tr.WithRecoveryEvidence("reconciled-"+string(rn.ID()), auditEvent, outcomes)
	}
	cmd := run.TransitionRunCommand{
		Owner: o, RunID: rn.ID(), ExpectedVersion: rn.Version(),
		CommandID: commandID("run-transition", string(rn.ID()), fmt.Sprint(rn.Version()), string(next)), Transition: tr,
	}
	if cmd.CommandDigest, err = run.TransitionRunCommandDigest(cmd); err != nil {
		return false, mapErr(err)
	}
	if _, err := r.c.Runs.TransitionRun(ctx, cmd); err != nil {
		return false, mapErr(err)
	}
	return true, nil
}

func (r *Repository) updateSummary(ctx context.Context, o plan.OwnerScope, rn run.Run, steps []run.Step, summary run.OutcomeSummary) error {
	outcomes := make([]run.StepOutcome, 0, len(steps))
	for _, s := range steps {
		outcomes = append(outcomes, run.StepOutcome{StepID: s.ID(), ExpectedVersion: s.Version(), State: s.State()})
	}
	cmd := run.UpdateOutcomeSummaryCommand{
		Owner: o, RunID: rn.ID(), ExpectedVersion: rn.Version(),
		CommandID: commandID("run-summary", string(rn.ID()), fmt.Sprint(rn.Version())),
		Summary:   summary, StepOutcomes: outcomes, UpdatedAt: notBefore(r.now(), rn.UpdatedAt()),
	}
	var err error
	if cmd.CommandDigest, err = run.UpdateOutcomeSummaryCommandDigest(cmd); err != nil {
		return mapErr(err)
	}
	_, err = r.c.Runs.UpdateOutcomeSummary(ctx, cmd)
	return mapErr(err)
}

// nextRunState picks the single legal next Run state for fully accounted Steps, or "" if the
// Run must wait.
func (r *Repository) nextRunState(rn run.Run, c map[run.StepState]int) (run.RunState, string) {
	succeeded, failed, blocked, unknown := c[run.StepSucceeded], c[run.StepFailed], c[run.StepBlocked], c[run.StepUnknown]
	if unknown > 0 {
		if rn.State() == run.RunRunning {
			return run.RunUnknown, "step_outcome_unknown"
		}
		return "", "" // already unknown (or cancelling): recovery resolves it
	}
	terminal := func() run.RunState {
		switch {
		case succeeded > 0 && failed+blocked == 0:
			return run.RunSucceeded
		case succeeded > 0:
			return run.RunPartiallySucceeded
		case failed > 0 && blocked == 0:
			return run.RunFailed
		}
		return ""
	}
	switch rn.State() {
	case run.RunRunning:
		// With no successful Step and a blocked Step the domain defines no terminal state;
		// the Run waits blocked for an operator (recovery) instead of being declared failed.
		if succeeded == 0 && blocked > 0 {
			return run.RunBlocked, "step_blocked"
		}
		return run.RunVerifying, ""
	case run.RunVerifying:
		return terminal(), ""
	case run.RunUnknown:
		// Recovery resolved every unknown Step (unknown == 0 here): the Run resumes verification
		// from the now-definitive Step outcomes. It never skips verification.
		return run.RunVerifying, ""
	case run.RunCancelRequested:
		switch {
		case succeeded > 0:
			return run.RunPartiallySucceeded, ""
		case failed > 0:
			return run.RunFailed, ""
		}
		return run.RunCancelled, ""
	}
	return "", ""
}

// settleTerminal releases Run-level Budget capacity of a terminal Run. A failure is returned so
// the caller repeats AdvanceRun (the worker supervisor lists terminal Runs with unreleased
// Run-level reservations, so the repetition survives a restart); it never reverts the Run state.
//
// The release of a HeldUnknown reservation rests on evidence read from the durable Step records,
// not on the Run being terminal. A Run whose Steps do not prove a definitive outcome is not released
// and the failure is loud, never silent.
func (r *Repository) settleTerminal(ctx context.Context, rn engine.Run) (engine.Run, error) {
	if r.c.RunTerminal == nil {
		return rn, nil
	}
	steps, err := r.listSteps(ctx, rn.Owner, run.RunID(rn.ID))
	if err != nil {
		return rn, fmt.Errorf("run budget settlement: %w", err)
	}
	evidence := terminalEvidence(steps)
	if err := r.c.RunTerminal.SettleTerminalRun(ctx, rn, evidence); err != nil {
		return rn, fmt.Errorf("run budget settlement: %w", err)
	}
	if !evidence.Definitive {
		return rn, fmt.Errorf("%w: terminal run %s lacks definitive outcome evidence; held capacity kept", engine.ErrIntegrity, rn.ID)
	}
	return rn, nil
}

// terminalEvidence is Definitive only if every dispatched Step has a final, audited outcome. A Step
// that never dispatched cannot have an unknown external outcome.
func terminalEvidence(steps []run.Step) TerminalEvidence {
	for _, s := range steps {
		if !s.DispatchCommitted() {
			if s.State() == run.StepUnknown {
				return TerminalEvidence{}
			}
			continue
		}
		switch s.State() {
		case run.StepSucceeded, run.StepFailed:
			if s.IntentAuditEventID() == "" {
				return TerminalEvidence{}
			}
		default:
			return TerminalEvidence{}
		}
	}
	return TerminalEvidence{Definitive: true}
}
