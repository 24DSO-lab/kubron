// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

func toRun(r run.Run) engine.Run {
	ids := make([]string, 0, len(r.StepIDs()))
	for _, id := range r.StepIDs() {
		ids = append(ids, string(id))
	}
	return engine.Run{
		ID: string(r.ID()), Owner: r.Owner(), PlanID: r.PlanID(), PlanDigest: string(r.PlanDigest()),
		Initiator: r.Initiator(), Trigger: r.Trigger(), RequestedBy: r.RequestedBy(), CorrelationRef: r.CorrelationRef(), CreatedAt: r.CreatedAt(),
		State: engine.RunState(r.State()), Version: r.Version(),
		CancelRequested: !r.CancelRequestedAt().IsZero() || r.State() == run.RunCancelRequested, StepIDs: ids,
	}
}

func toLease(l run.Lease) engine.Lease {
	if l.Empty() {
		return engine.Lease{}
	}
	return engine.Lease{Owner: string(l.Owner()), ExpiresAt: l.ExpiresAt(), FencingToken: l.FencingToken(), Revision: l.Revision()}
}

func toAttempt(a run.Attempt) engine.Attempt {
	return engine.Attempt{
		ID: string(a.ID()), StepID: string(a.StepID()), Number: a.Number(),
		Action:      plan.ActionRef{ID: a.ActionID(), Version: a.ActionVersion()},
		InputDigest: string(a.InputDigest()), WorkerID: string(a.WorkerID()), FencingToken: a.FencingToken(),
		IntentAt: a.IntentAt(), DispatchStarted: !a.DispatchCommittedAt().IsZero(), ResultCode: a.ResultCode(),
	}
}

// toStep also resolves the durable provisional result (if any) from the last Attempt so the
// Engine can finish or reconcile an outcome without ever re-invoking the Action.
func (r *Repository) toStep(ctx context.Context, s run.Step) (engine.Step, error) {
	out := engine.Step{
		ID: string(s.ID()), Owner: s.Owner(), RunID: string(s.RunID()), Ordinal: s.Ordinal(),
		Action:      plan.ActionRef{ID: s.ActionID(), Version: s.ActionVersion()},
		InputDigest: string(s.InputDigest()), TargetBindingRef: s.TargetBindingRef(), TargetDigest: string(s.TargetBindingDigest()),
		ClusterID: s.ClusterID(), IdentityBindingRef: s.IdentityBindingRef(), IdentityDigest: string(s.IdentityBindingDigest()),
		State: engine.StepState(s.State()), Version: s.Version(), Attempt: s.Attempt(), Lease: toLease(s.Lease()),
		LastAttemptID: string(s.LastAttemptID()), IntentAuditEventID: s.IntentAuditEventID(), OutcomeAuditEventID: s.OutcomeAuditEventID(),
		DispatchStarted: s.DispatchCommitted(), UnknownReasonCode: s.UnknownReasonCode(),
	}
	if s.DispatchCommitted() && s.LastAttemptID() != "" {
		a, err := r.c.Steps.GetAttempt(ctx, s.Owner(), s.ID(), s.LastAttemptID())
		if err != nil {
			return engine.Step{}, mapErr(err)
		}
		if p, ok, err := decodeProvisional(a.OutcomeRef()); err != nil {
			return engine.Step{}, err
		} else if ok {
			out.Provisional = &p
		}
	}
	return out, nil
}
