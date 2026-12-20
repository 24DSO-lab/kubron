// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/plan"
)

// ReconcileStep settles a previously dispatched attempt. It never calls Invoke and therefore
// cannot repeat an external Action. It may perform a fresh action-specific read/reconciliation.
func (e *Engine) ReconcileStep(ctx context.Context, owner plan.OwnerScope, runID, stepID, workerID string, lease time.Duration) (Step, error) {
	if owner.Validate() != nil || runID == "" || stepID == "" || workerID == "" || lease <= 0 || lease > 5*time.Minute {
		return Step{}, ErrIntegrity
	}
	claim, err := e.deps.Repository.ClaimReconciliation(ctx, ReconcileClaimRequest{Owner: owner, RunID: runID, StepID: stepID,
		WorkerID: workerID, LeaseUntil: e.deps.Clock().UTC().Add(lease)})
	if err != nil {
		return Step{}, err
	}
	step := claim.Step
	// An expired reconciliation lease on a never-dispatched Step is safely reset to pending.
	// The supervisor will inspect it again and run the normal fenced execution path.
	if step.State == StepPending {
		return step, nil
	}
	if step.State != StepUnknown && step.State != StepInterrupted && step.State != StepVerificationPending {
		return Step{}, ErrConflict
	}
	if step.IntentAuditEventID == "" || step.LastAttemptID == "" || !step.DispatchStarted {
		return Step{}, ErrIntegrity
	}
	reader, ok := e.deps.Audit.(audit.CriticalIntentReader)
	if !ok {
		return Step{}, ErrUnknown
	}
	intent, err := reader.GetIntent(ctx, owner.OrganizationID, step.IntentAuditEventID)
	if err != nil {
		return Step{}, ErrUnknown
	}
	if intent.EventID != step.IntentAuditEventID || intent.MutationID != step.LastAttemptID ||
		intent.OrgID != owner.OrganizationID || intent.TeamID != owner.TeamID || intent.ResourceType != "plan-step" ||
		intent.ResourceID != step.ID || intent.Action != step.Action.ID || intent.ClusterID != step.ClusterID {
		return Step{}, ErrIntegrity
	}

	outcome, err := e.deps.Audit.GetOutcome(ctx, owner.OrganizationID, step.IntentAuditEventID)
	if err == nil {
		if outcome.Validate() != nil || outcome.EventID != step.IntentAuditEventID {
			return Step{}, ErrIntegrity
		}
		finalize := FinalizeRequest{Owner: owner, RunID: runID, StepID: step.ID,
			ExpectedVersion: step.Version, WorkerID: workerID, FencingToken: step.Lease.FencingToken,
			AttemptID: step.LastAttemptID, AuditEventID: step.IntentAuditEventID}
		if step.Provisional != nil {
			// A durable provisional result must equal the Critical Audit outcome exactly.
			if !matchesOutcome(outcome, *step.Provisional) {
				return Step{}, ErrIntegrity
			}
		} else {
			// The outcome was appended but the Step was not finalized (crash in between). The
			// immutable Critical Audit outcome is the durable verified result; no Action is invoked.
			finalize.Outcome = &VerifiedOutcome{Result: outcome.Result, ReasonCode: outcome.ReasonCode,
				ResourceRevision: outcome.ResourceRevision, VerifiedAt: outcome.CompletedAt}
		}
		finalized, ferr := e.deps.Repository.FinalizeRecoveredOutcome(ctx, finalize)
		if ferr == nil {
			if berr := e.settleVerifiedBudget(ctx, claim, finalized, true); berr != nil {
				return finalized, berr
			}
		}
		return finalized, ferr
	}
	if !errors.Is(err, audit.ErrCriticalNotFound) {
		return Step{}, ErrUnknown
	}

	provisional := step.Provisional
	var carried *VerifiedOutcome
	if provisional == nil {
		if claim.Run.ID != runID || claim.Run.PlanID != claim.Plan.ID || claim.Run.PlanDigest != claim.Plan.Digest ||
			!claim.Run.Owner.Equal(owner) || !claim.Step.Owner.Equal(owner) || claim.Plan.Validate() != nil ||
			!e.deps.Clock().Before(claim.Plan.Payload.Expiry.CommitExpiresAt) ||
			int(step.Ordinal) >= len(claim.Plan.Payload.Operation.Actions) {
			return Step{}, ErrIntegrity
		}
		input := claim.Plan.Payload.Operation.Actions[step.Ordinal]
		if input.Action != step.Action || input.InputDigest != step.InputDigest ||
			claim.Plan.Payload.Target.SnapshotRef != step.TargetBindingRef || claim.Plan.Payload.Target.SnapshotDigest != step.TargetDigest {
			return Step{}, ErrIntegrity
		}
		identityFound := false
		for _, identity := range claim.Plan.Payload.Identities {
			digest, digestErr := digestIdentity(identity)
			if digestErr == nil && identity.ClusterID == step.ClusterID && identityBindingReference(identity) == step.IdentityBindingRef && digest == step.IdentityDigest {
				identityFound = true
				break
			}
		}
		if !identityFound {
			return Step{}, ErrIntegrity
		}
		contract, err := e.deps.Catalog.Resolve(ctx, step.Action)
		if err != nil || contract.Action != step.Action || !contract.ReadOnly || !contract.SideEffectFree || contract.Timeout <= 0 {
			return Step{}, ErrUnsafeAction
		}
		decision, err := e.deps.Security.Revalidate(ctx, SecurityRequest{Run: claim.Run, Step: step, Plan: claim.Plan, Action: contract, BeforeDispatch: true})
		if err != nil || !validDecision(decision, e.deps.Clock()) {
			return Step{}, ErrBlocked
		}
		call, err := makeCall(claim, contract, decision)
		if err != nil {
			return Step{}, err
		}
		call.AttemptID, call.FencingToken = step.LastAttemptID, step.Lease.FencingToken
		if err := e.deps.Repository.ValidateFence(ctx, owner, runID, step.ID, workerID, step.Lease.FencingToken, step.Lease.Revision); err != nil {
			return e.reconcileUnknown(ctx, claim, workerID, "worker_fenced_during_reconciliation")
		}
		actionCtx, cancel := context.WithTimeout(ctx, contract.Timeout)
		verification, err := e.deps.Runner.Reconcile(actionCtx, call)
		cancel()
		if err != nil || !verification.Definitive || !freshReconciliation(verification, e.deps.Clock()) {
			return e.reconcileUnknown(ctx, claim, workerID, "external_outcome_unknown")
		}
		result, reason := audit.CriticalFailed, verification.SafeCode
		if verification.Verified {
			result, reason = audit.CriticalSucceeded, ""
		}
		var revision uint64
		if verification.TargetRevision != "" {
			revision, _ = strconv.ParseUint(verification.TargetRevision, 10, 64)
		}
		value := VerifiedOutcome{Result: result, ReasonCode: reason, ResourceRevision: revision, VerifiedAt: verification.ObservedAt}
		// An unknown/interrupted Step has no verification_pending stage (ADR-0046 §5): the result
		// is carried by the reconciliation command that follows the idempotent audit append.
		provisional = &value
		carried = &value
	}
	// Append only the outcome already durably recorded provisionally. A failed/ambiguous
	// audit write is recoverable; it must never cause another Runner.Invoke.
	auditOut := audit.CriticalOutcome{EventID: intent.EventID, Result: provisional.Result, ReasonCode: provisional.ReasonCode,
		ResourceRevision: provisional.ResourceRevision, CompletedAt: provisional.VerifiedAt}
	if err := e.deps.Audit.AppendOutcome(ctx, auditOut); err != nil {
		return e.reconcileUnknown(ctx, claim, workerID, "audit_outcome_pending")
	}
	finalized, ferr := e.deps.Repository.FinalizeRecoveredOutcome(ctx, FinalizeRequest{Owner: owner, RunID: runID, StepID: step.ID,
		ExpectedVersion: step.Version, WorkerID: workerID, FencingToken: step.Lease.FencingToken,
		AttemptID: step.LastAttemptID, AuditEventID: step.IntentAuditEventID, Outcome: carried})
	if ferr == nil {
		// A definitive outcome from the existing reconciliation flow: only now may held
		// capacity be settled and, if the Run is terminal, released.
		if berr := e.settleVerifiedBudget(ctx, claim, finalized, true); berr != nil {
			return finalized, berr
		}
	}
	return finalized, ferr
}

func (e *Engine) reconcileUnknown(ctx context.Context, c Claim, worker, reason string) (Step, error) {
	step, err := e.deps.Repository.MarkRecoveredUnknown(ctx, UnknownRequest{Owner: c.Run.Owner, RunID: c.Run.ID, StepID: c.Step.ID,
		ExpectedVersion: c.Step.Version, WorkerID: worker, FencingToken: c.Step.Lease.FencingToken, ReasonCode: reason})
	if err != nil {
		return Step{}, err
	}
	if berr := e.holdUnknownBudget(ctx, c, step, reason); berr != nil {
		return Step{}, berr
	}
	return step, fmt.Errorf("%w: %s", ErrUnknown, reason)
}
func matchesOutcome(o audit.CriticalOutcome, p VerifiedOutcome) bool {
	return o.Result == p.Result && o.ReasonCode == p.ReasonCode && o.ResourceRevision == p.ResourceRevision && o.CompletedAt.Equal(p.VerifiedAt)
}
func freshReconciliation(v Verification, now time.Time) bool {
	return !v.ObservedAt.IsZero() && !v.ObservedAt.After(now.Add(time.Second)) && v.Definitive && safeReason(v.SafeCode)
}
