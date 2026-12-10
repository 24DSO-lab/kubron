// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"context"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

// reconcile runs one atomic domain ReconcileInterrupted command. Evidence and recovery audit
// identifiers are derived deterministically so that a retried command replays its receipt.
func (r *Repository) reconcile(ctx context.Context, o plan.OwnerScope, step run.Step, outcome run.StepState, reason, worker string, token, revision uint64, auditEventID, evidenceRef string, leaseUntil time.Time) (run.Step, error) {
	rn, err := r.c.Runs.GetRun(ctx, o, step.RunID())
	if err != nil {
		return run.Step{}, mapErr(err)
	}
	reconciledAt := notBefore(r.now(), step.UpdatedAt())
	if leaseUntil.IsZero() {
		leaseUntil = reconciledAt.Add(30 * time.Second)
	}
	parts := []string{string(step.ID()), fmt.Sprint(step.Version()), string(outcome), worker, fmt.Sprint(token), fmt.Sprint(revision),
		leaseUntil.UTC().Format("2006-01-02T15:04:05.999999999Z07:00")}
	if auditEventID == "" {
		auditEventID = opaque("recovery-audit", parts...)
	}
	if evidenceRef == "" {
		evidenceRef = opaque("evidence", parts...)
	}
	cmd := run.ReconcileCommand{
		Owner: o, RunID: rn.ID(), StepID: step.ID(), ExpectedRunVersion: rn.Version(), ExpectedStepVersion: step.Version(),
		LeaseRevision: revision, CommandID: commandID("reconcile", parts...), WorkerID: run.WorkerID(worker), FencingToken: token,
		EvidenceRef: evidenceRef, AuditEventID: auditEventID, Outcome: outcome, ReasonCode: reason,
		LeaseUntil: leaseUntil, ReconciledAt: reconciledAt,
	}
	if cmd.CommandDigest, err = run.ReconcileCommandDigest(cmd); err != nil {
		return run.Step{}, mapErr(err)
	}
	receipt, err := r.c.Recovery.ReconcileInterrupted(ctx, cmd)
	if err != nil {
		return run.Step{}, mapErr(err)
	}
	return receipt.Step(), nil
}

func ownsReconciliation(s run.Step, worker string, now func() bool) bool {
	l := s.Lease()
	return !l.Empty() && l.Purpose() == run.LeaseReconciliation && string(l.Owner()) == worker && now()
}

// ClaimReconciliation obtains exclusive recovery ownership of one Step.
//
//   - claimed/precondition_check/executing/verification_pending: the repository classifies the
//     Step interrupted under a durable reconciliation lease, but only if the worker's
//     execution lease has expired by the repository clock.
//   - interrupted: the current owner may continue while its reconciliation lease is active;
//     after expiry, a new worker takes over with a higher fencing token and lease revision.
//   - unknown: the domain has no durable claim for unknown Steps. A virtual claim with the next
//     fencing token/revision is returned; the single atomic reconcile command that follows
//     carries that fence, so only one concurrent reconciler can win it.
//   - A Step that was never dispatched is safely returned to pending (ADR-0046).
func (r *Repository) ClaimReconciliation(ctx context.Context, req engine.ReconcileClaimRequest) (engine.Claim, error) {
	if req.Owner.Validate() != nil || req.RunID == "" || req.StepID == "" || req.WorkerID == "" {
		return engine.Claim{}, engine.ErrIntegrity
	}
	step, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return engine.Claim{}, mapErr(err)
	}
	if string(step.RunID()) != req.RunID {
		return engine.Claim{}, engine.ErrNotFound
	}
	virtual := false
	switch step.State() {
	case run.StepClaimed, run.StepPreconditionCheck, run.StepExecuting, run.StepVerificationPending:
		step, err = r.reconcile(ctx, req.Owner, step, run.StepInterrupted, "worker_lease_expired", req.WorkerID, step.LastFencingToken()+1, step.LeaseRevision()+1, "", "", req.LeaseUntil)
		if err != nil {
			return engine.Claim{}, err
		}
	case run.StepInterrupted:
		lease := step.Lease()
		if !ownsReconciliation(step, req.WorkerID, func() bool { return r.now().Before(lease.ExpiresAt()) }) {
			if lease.Empty() || lease.Purpose() != run.LeaseReconciliation || r.now().Before(lease.ExpiresAt()) {
				return engine.Claim{}, engine.ErrFenced
			}
			target, reason := run.StepUnknown, "reconciliation_lease_expired"
			if !step.DispatchCommitted() {
				target, reason = run.StepPending, "recovered_before_dispatch"
			}
			step, err = r.reconcile(ctx, req.Owner, step, target, reason, req.WorkerID,
				step.LastFencingToken()+1, step.LeaseRevision()+1, "", "", req.LeaseUntil)
			if err != nil {
				return engine.Claim{}, err
			}
			virtual = target == run.StepUnknown
		}
	case run.StepUnknown:
		if !step.Lease().Empty() {
			return engine.Claim{}, engine.ErrFenced
		}
		virtual = true
	default:
		return engine.Claim{}, fmt.Errorf("%w: step state %s", engine.ErrConflict, step.State())
	}
	if step.State() == run.StepInterrupted && !step.DispatchCommitted() {
		l := step.Lease()
		step, err = r.reconcile(ctx, req.Owner, step, run.StepPending, "recovered_before_dispatch", req.WorkerID, l.FencingToken(), l.Revision(), "", "", req.LeaseUntil)
		if err != nil {
			return engine.Claim{}, err
		}
	}
	claim, err := r.claimView(ctx, req.Owner, step.RunID(), step)
	if err != nil {
		return engine.Claim{}, err
	}
	if virtual {
		claim.Step.Lease = engine.Lease{Owner: req.WorkerID, ExpiresAt: req.LeaseUntil, FencingToken: step.LastFencingToken() + 1, Revision: step.LeaseRevision() + 1}
	}
	return claim, nil
}

// settleToUnknown moves an interrupted, dispatched Step to unknown while holding its
// reconciliation lease. unknown Steps are returned unchanged.
func (r *Repository) settleToUnknown(ctx context.Context, o plan.OwnerScope, step run.Step, worker string, token uint64, reason, auditEventID string) (run.Step, error) {
	switch step.State() {
	case run.StepUnknown:
		return step, nil
	case run.StepInterrupted:
		l := step.Lease()
		if !ownsReconciliation(step, worker, func() bool { return r.now().Before(l.ExpiresAt()) }) || l.FencingToken() != token {
			return run.Step{}, engine.ErrFenced
		}
		if !step.DispatchCommitted() {
			return run.Step{}, engine.ErrIntegrity
		}
		return r.reconcile(ctx, o, step, run.StepUnknown, reason, worker, l.FencingToken(), l.Revision(), auditEventID, "", time.Time{})
	default:
		return run.Step{}, fmt.Errorf("%w: step state %s", engine.ErrConflict, step.State())
	}
}

func (r *Repository) MarkRecoveredUnknown(ctx context.Context, req engine.UnknownRequest) (engine.Step, error) {
	step, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	next, err := r.settleToUnknown(ctx, req.Owner, step, req.WorkerID, req.FencingToken, req.ReasonCode, step.IntentAuditEventID())
	if err != nil {
		return engine.Step{}, err
	}
	return r.toStep(ctx, next)
}

// FinalizeRecoveredOutcome completes a Step from its durable provisional result after the
// matching Critical Audit outcome is confirmed. It never re-invokes the Action.
func (r *Repository) FinalizeRecoveredOutcome(ctx context.Context, req engine.FinalizeRequest) (engine.Step, error) {
	step, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	if step.IntentAuditEventID() == "" || step.IntentAuditEventID() != req.AuditEventID || string(step.LastAttemptID()) != req.AttemptID {
		return engine.Step{}, engine.ErrIntegrity
	}
	attempt, err := r.c.Steps.GetAttempt(ctx, req.Owner, step.ID(), run.AttemptID(req.AttemptID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	stored, hasStored, err := decodeProvisional(attempt.OutcomeRef())
	if err != nil {
		return engine.Step{}, err
	}
	outcome := stored
	switch {
	case req.Outcome != nil:
		if _, err := encodeProvisional(*req.Outcome); err != nil {
			return engine.Step{}, err
		}
		if hasStored && !sameOutcome(stored, *req.Outcome) {
			return engine.Step{}, engine.ErrIntegrity // never overwrite a different durable result
		}
		outcome = *req.Outcome
	case !hasStored:
		return engine.Step{}, engine.ErrIntegrity
	}
	switch step.State() {
	case run.StepInterrupted:
		if step, err = r.settleToUnknown(ctx, req.Owner, step, req.WorkerID, req.FencingToken, "audit_outcome_confirmed", req.AuditEventID); err != nil {
			return engine.Step{}, err
		}
	case run.StepUnknown:
		if req.FencingToken != step.LastFencingToken()+1 {
			return engine.Step{}, engine.ErrFenced
		}
	default:
		return engine.Step{}, fmt.Errorf("%w: step state %s", engine.ErrConflict, step.State())
	}
	if step.State() != run.StepUnknown {
		return engine.Step{}, engine.ErrIntegrity
	}
	evidence, err := encodeProvisional(outcome)
	if err != nil {
		return engine.Step{}, err
	}
	target, reason := run.StepSucceeded, ""
	if outcome.Result != "succeeded" {
		target, reason = run.StepFailed, outcome.ReasonCode
		if reason == "" {
			reason = "verified_failed"
		}
	}
	final, err := r.reconcile(ctx, req.Owner, step, target, reason, req.WorkerID, step.LastFencingToken()+1, step.LeaseRevision()+1, req.AuditEventID, evidence, time.Time{})
	if err != nil {
		return engine.Step{}, err
	}
	return r.toStep(ctx, final)
}

func sameOutcome(a, b engine.VerifiedOutcome) bool {
	return a.Result == b.Result && a.ReasonCode == b.ReasonCode && a.ResourceRevision == b.ResourceRevision && a.VerifiedAt.Equal(b.VerifiedAt)
}
