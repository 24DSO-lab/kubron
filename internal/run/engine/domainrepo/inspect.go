// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

// WorkPlan says what a worker should do for one Run. It is advisory: every action it names is
// re-checked and fenced by the Engine and the repositories, so a stale plan can only cause a
// harmless conflict, never a wrong side effect.
type WorkPlan struct {
	// Recover lists Steps whose owner lost its lease, or that are interrupted/unknown, and
	// must go through Engine reconciliation.
	Recover []string
	// Execute is true when the next Step is runnable now and its Action is allowlisted.
	Execute bool
}

// Inspect reads the Run and its Steps and decides what is worth attempting. allowed must
// report whether an Action may be executed in this runtime; a nil function allows nothing, so
// a worker built without an allowlist stays idle (fail closed).
func (r *Repository) Inspect(ctx context.Context, owner plan.OwnerScope, runID string, allowed func(plan.ActionRef) bool) (WorkPlan, error) {
	rn, err := r.c.Runs.GetRun(ctx, owner, run.RunID(runID))
	if err != nil {
		return WorkPlan{}, mapErr(err)
	}
	if rn.State().Terminal() {
		return WorkPlan{}, nil
	}
	steps, err := r.listSteps(ctx, owner, rn.ID())
	if err != nil {
		return WorkPlan{}, err
	}
	now := r.now()
	var out WorkPlan
	blockedForExecution := rn.State() == run.RunCancelRequested
	for _, s := range steps {
		l := s.Lease()
		expired := l.Empty() || !now.Before(l.ExpiresAt())
		switch s.State() {
		case run.StepClaimed, run.StepPreconditionCheck, run.StepExecuting, run.StepVerificationPending, run.StepCancelRequested:
			blockedForExecution = true
			if expired {
				out.Recover = append(out.Recover, string(s.ID()))
			}
		case run.StepInterrupted:
			blockedForExecution = true
			if expired {
				out.Recover = append(out.Recover, string(s.ID()))
			}
		case run.StepUnknown:
			blockedForExecution = true
			out.Recover = append(out.Recover, string(s.ID()))
		case run.StepFailed, run.StepBlocked:
			blockedForExecution = true
		}
	}
	if blockedForExecution || len(out.Recover) > 0 {
		return out, nil
	}
	for _, s := range steps {
		if s.State() == run.StepSucceeded {
			continue
		}
		switch s.State() {
		case run.StepPending:
		case run.StepRetryWait:
			if s.NextAttemptAt().After(now) {
				return out, nil
			}
		default:
			return out, nil
		}
		ref := plan.ActionRef{ID: s.ActionID(), Version: s.ActionVersion()}
		out.Execute = allowed != nil && allowed(ref)
		return out, nil
	}
	return out, nil
}
