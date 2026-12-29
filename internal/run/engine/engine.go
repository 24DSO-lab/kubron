// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/plan"
)

type Engine struct{ deps Dependencies }

func New(d Dependencies) (*Engine, error) {
	if d.Repository == nil || d.Plans == nil || d.Security == nil || d.Catalog == nil || d.Runner == nil || d.Audit == nil {
		return nil, fmt.Errorf("%w: missing engine port", ErrIntegrity)
	}
	if (d.Atomic == nil) != (d.Trust == nil) {
		return nil, fmt.Errorf("%w: atomic dispatch boundary and trust resolver must be configured together", ErrIntegrity)
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	return &Engine{deps: d}, nil
}

// ExecuteNext claims and executes at most one Step. The repository serializes claim,
// cancellation and dispatch transitions; local mutexes are intentionally not used.
func (e *Engine) ExecuteNext(ctx context.Context, req Request) (Result, error) {
	if err := validateRequest(req); err != nil {
		return Result{}, err
	}
	if interval := e.deps.HeartbeatInterval; interval > 0 && interval >= req.LeaseDuration-req.LeaseDuration/3 {
		return Result{}, fmt.Errorf("%w: heartbeat interval exceeds safe lease window", ErrIntegrity)
	}
	now := e.deps.Clock().UTC().Round(0)
	claim, err := e.deps.Repository.ClaimNextStep(ctx, ClaimRequest{
		Owner: req.Owner, RunID: req.RunID, WorkerID: req.WorkerID, LeaseUntil: now.Add(req.LeaseDuration),
	})
	if err != nil {
		return Result{}, err
	}
	heartbeat, execCtx := e.startLeaseHeartbeat(ctx, req, claim.Step)
	defer heartbeat.close()
	claim.Step.Lease = heartbeat.current()
	ctx = execCtx
	if err := e.validateClaim(ctx, claim); err != nil {
		blockErr := heartbeat.withLease(func(lease Lease) error {
			_, err := e.deps.Repository.BlockUndispatchedStep(ctx, BlockRequest{
				Owner: req.Owner, RunID: claim.Run.ID, StepID: claim.Step.ID, ExpectedVersion: claim.Step.Version,
				WorkerID: req.WorkerID, FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, ReasonCode: "plan_integrity_invalid",
			})
			return err
		})
		if blockErr != nil {
			return Result{}, blockErr
		}
		return Result{Run: claim.Run, Step: claim.Step}, fmt.Errorf("%w: committed plan or step manifest", ErrIntegrity)
	}
	contract, err := e.deps.Catalog.Resolve(ctx, claim.Step.Action)
	if err != nil {
		return e.block(ctx, heartbeat, claim, req, "action_unavailable", err)
	}
	// The catalog answers "is this a known immutable Action?". The SecurityGate separately
	// answers "may this runtime execute it?". Keep that decision before any adapter call.
	decision, err := e.deps.Security.Revalidate(ctx, SecurityRequest{Run: claim.Run, Step: claim.Step, Plan: claim.Plan, Action: contract})
	if err != nil || !validDecision(decision, e.deps.Clock()) {
		if err == nil {
			err = ErrBlocked
		}
		return e.block(ctx, heartbeat, claim, req, securityBlockReason(err), err)
	}
	scaleCandidate := contract.Action == (plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: KubernetesDeploymentScaleActionVersion}) &&
		!contract.ReadOnly && !contract.SideEffectFree && contract.RequiresPreflight
	readOnlySafe := contract.ReadOnly && contract.SideEffectFree && !contract.RequiresPreflight
	if contract.Action != claim.Step.Action || (!readOnlySafe && !scaleCandidate) ||
		contract.Timeout <= 0 || !validRetryClass(contract.Retry) {
		return e.block(ctx, heartbeat, claim, req, "action_not_phase4_safe", ErrUnsafeAction)
	}
	call, err := makeCall(claim, contract, decision)
	if err != nil {
		return e.block(ctx, heartbeat, claim, req, "plan_integrity_invalid", err)
	}
	requiresPreflight := call.Action == (plan.ActionRef{ID: KubernetesDeploymentScaleActionID, Version: KubernetesDeploymentScaleActionVersion})
	if contract.RequiresPreflight != requiresPreflight {
		return e.block(ctx, heartbeat, claim, req, "action_preflight_contract_mismatch", ErrIntegrity)
	}
	var observation Observation
	var actionCtx context.Context
	var cancel context.CancelFunc
	if requiresPreflight {
		if e.deps.Preflight == nil {
			return e.block(ctx, heartbeat, claim, req, "action_preflight_unavailable", ErrBlocked)
		}
		preflightCtx, preflightCancel := context.WithTimeout(ctx, contract.Timeout)
		preflight, preflightErr := e.deps.Preflight.PreflightDeploymentScale(preflightCtx, call)
		preflightCancel()
		if preflightErr != nil || ValidateDeploymentScalePreflight(call, preflight, e.deps.Clock()) != nil {
			return e.block(ctx, heartbeat, claim, req, "action_preflight_denied", ErrBlocked)
		}
		call.Preflight = &preflight
		// The typed ActionPreflight is the single Engine-level scale preflight API.
		// Do not run Runner.ObservePreconditions as a second competing preflight.
		observation = Observation{
			ObservedAt: preflight.ObservedAt, TargetRevision: preflight.ResourceVersion,
			SnapshotDigest: call.Target.SnapshotDigest, SafeCode: "deployment_scale_preflight",
		}
	} else {
		actionCtx, cancel = context.WithTimeout(ctx, contract.Timeout)
		observation, err = e.deps.Runner.ObservePreconditions(actionCtx, call)
		cancel()
		if err != nil || !freshObservation(observation, e.deps.Clock()) || observation.SnapshotDigest != call.Target.SnapshotDigest {
			if err == nil {
				err = ErrBlocked
			}
			return e.block(ctx, heartbeat, claim, req, "precondition_unavailable", err)
		}
	}

	// Revalidate immediately before dispatch; approval, identity, credential, policy and target
	// facts are intentionally not cached across Steps or across the precondition observation.
	decision, err = e.deps.Security.Revalidate(ctx, SecurityRequest{Run: claim.Run, Step: claim.Step, Plan: claim.Plan, Action: contract, BeforeDispatch: true})
	if err != nil || !validDecision(decision, e.deps.Clock()) {
		if err == nil {
			err = ErrBlocked
		}
		return e.block(ctx, heartbeat, claim, req, securityBlockReason(err), err)
	}
	call.DecisionRef = decision.DecisionRef

	attemptID := stableID("attempt", claim.Run.ID, claim.Step.ID, fmt.Sprint(claim.Step.Attempt+1), fmt.Sprint(claim.Step.Lease.FencingToken))
	auditID := stableID("audit", attemptID)
	var step Step
	var attempt Attempt
	err = heartbeat.withLease(func(lease Lease) error {
		var beginErr error
		step, attempt, beginErr = e.deps.Repository.BeginStepIntent(ctx, IntentRequest{
			Owner: req.Owner, RunID: claim.Run.ID, StepID: claim.Step.ID, ExpectedVersion: claim.Step.Version,
			WorkerID: req.WorkerID, FencingToken: lease.FencingToken, LeaseRevision: lease.Revision,
			AttemptID: attemptID, AuditEventID: auditID, At: e.deps.Clock().UTC(),
		})
		return beginErr
	})
	if err != nil {
		return Result{}, err
	}
	if step.State != StepPreconditionCheck || step.IntentAuditEventID != auditID || attempt.ID != attemptID ||
		attempt.StepID != step.ID || attempt.FencingToken != step.Lease.FencingToken || attempt.IntentAt.IsZero() {
		return Result{}, ErrIntegrity
	}
	intent, err := makeAuditIntent(claim, step, attempt, auditID, decision.DecisionRef)
	if err != nil {
		return Result{}, err
	}
	if err := e.appendIntent(ctx, req.Owner, intent); err != nil {
		var blocked Step
		blockErr := heartbeat.withLease(func(lease Lease) error {
			var blockErr error
			blocked, blockErr = e.deps.Repository.BlockUndispatchedStep(context.WithoutCancel(ctx), BlockRequest{
				Owner: req.Owner, RunID: claim.Run.ID, StepID: step.ID, ExpectedVersion: step.Version, WorkerID: req.WorkerID,
				FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, ReasonCode: "audit_intent_unavailable",
			})
			return blockErr
		})
		if blockErr != nil {
			return Result{}, blockErr
		}
		return Result{Run: claim.Run, Step: blocked}, fmt.Errorf("%w: critical audit intent", ErrBlocked)
	}
	// Revalidate the allowlist and every durable security fact after the durable audit intent,
	// immediately before the dispatch boundary. A denial is still pre-dispatch and is blocked.
	decision, err = e.deps.Security.Revalidate(ctx, SecurityRequest{
		Run: claim.Run, Step: step, Plan: claim.Plan, Action: contract, BeforeDispatch: true,
	})
	if err != nil || !validDecision(decision, e.deps.Clock()) {
		if err == nil {
			err = ErrBlocked
		}
		return e.blockStep(ctx, heartbeat, claim, step, req, securityBlockReason(err), err)
	}
	call.DecisionRef = decision.DecisionRef
	if e.deps.Atomic == nil && claim.Plan.Payload.Provenance.TriggerKind == "autonomous" {
		// An Autonomous Plan may only cross the single atomic PostgreSQL boundary.
		return e.blockStep(ctx, heartbeat, claim, step, req, "autonomous_boundary_unavailable")
	}
	if e.deps.Atomic != nil {
		var res Result
		var done bool
		step, res, done, err = e.atomicBoundary(ctx, heartbeat, claim, contract, step, attempt, auditID, req)
		if done {
			return res, err
		}
	} else {
		// This fenced CAS is the durable dispatch boundary. Cancellation racing this call is
		// linearized by the repository: cancellation first rejects dispatch; dispatch first may proceed.
		err = heartbeat.withLease(func(lease Lease) error {
			var dispatchErr error
			step, dispatchErr = e.deps.Repository.MarkDispatchBoundary(ctx, DispatchRequest{
				Owner: req.Owner, RunID: claim.Run.ID, StepID: step.ID, ExpectedVersion: step.Version, WorkerID: req.WorkerID,
				FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, AttemptID: attempt.ID, At: e.deps.Clock().UTC(),
			})
			return dispatchErr
		})
		if err != nil {
			return Result{Run: claim.Run, Step: step}, err
		}
	}
	if step.State != StepExecuting || !step.DispatchStarted {
		return e.unknown(ctx, heartbeat, claim, step, req, "dispatch_boundary_integrity", ErrIntegrity)
	}
	// Re-check the authoritative fence immediately before handing control to the Runner.
	// If it was lost after the durable boundary, the outcome is conservatively reconciled.
	err = heartbeat.withLease(func(lease Lease) error {
		return e.deps.Repository.ValidateFence(ctx, req.Owner, claim.Run.ID, step.ID, req.WorkerID, lease.FencingToken, lease.Revision)
	})
	if err != nil {
		if errors.Is(err, ErrFenced) {
			return Result{Run: claim.Run, Step: step, Dispatched: true, Unknown: true}, err
		}
		return e.unknown(ctx, heartbeat, claim, step, req, "worker_fenced_at_dispatch", err)
	}
	call.AttemptID, call.FencingToken = attempt.ID, step.Lease.FencingToken
	if err := heartbeat.err(); err != nil {
		return Result{Run: claim.Run, Step: step}, err
	}

	actionCtx, cancel = context.WithTimeout(ctx, contract.Timeout)
	invocation, invokeErr := e.deps.Runner.Invoke(actionCtx, call)
	cancel()
	if err := heartbeat.err(); err != nil {
		return Result{Run: claim.Run, Step: step, Dispatched: true, Unknown: true}, err
	}
	if invokeErr != nil || !invocation.Completed {
		if invocation.DefinitivelyNotDispatched && contract.Retry == RetryOnlyIfNotDispatched {
			return e.recordDefinitiveFailure(ctx, heartbeat, claim, step, attempt, req, auditID, "action_not_dispatched")
		}
		return e.unknown(ctx, heartbeat, claim, step, req, "dispatch_outcome_ambiguous", invokeErr)
	}
	actionCtx, cancel = context.WithTimeout(ctx, contract.Timeout)
	verification, verifyErr := e.deps.Runner.Verify(actionCtx, call, observation, invocation)
	cancel()
	if err := heartbeat.err(); err != nil {
		return Result{Run: claim.Run, Step: step, Dispatched: true, Unknown: true}, err
	}
	if verifyErr != nil || !freshVerification(verification, observation, e.deps.Clock()) {
		return e.unknown(ctx, heartbeat, claim, step, req, "postcondition_unverified", verifyErr)
	}
	outcome := VerifiedOutcome{Result: audit.CriticalFailed, ReasonCode: verification.SafeCode, VerifiedAt: verification.ObservedAt}
	if verification.Verified {
		outcome.Result, outcome.ReasonCode = audit.CriticalSucceeded, ""
	}
	if verification.TargetRevision != "" {
		if n, parseErr := strconv.ParseUint(verification.TargetRevision, 10, 64); parseErr == nil {
			outcome.ResourceRevision = n
		}
	}
	err = heartbeat.withLease(func(lease Lease) error {
		var outcomeErr error
		step, outcomeErr = e.deps.Repository.RecordProvisionalOutcome(ctx, ProvisionalRequest{
			Owner: req.Owner, RunID: claim.Run.ID, StepID: step.ID, ExpectedVersion: step.Version, WorkerID: req.WorkerID,
			FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, AttemptID: attempt.ID, AuditEventID: auditID, Outcome: outcome,
		})
		return outcomeErr
	})
	if err != nil {
		return e.unknown(ctx, heartbeat, claim, step, req, "step_outcome_persistence_unknown", err)
	}
	auditOutcome := audit.CriticalOutcome{EventID: auditID, Result: outcome.Result, ReasonCode: outcome.ReasonCode,
		ResourceRevision: outcome.ResourceRevision, CompletedAt: outcome.VerifiedAt}
	if err := e.deps.Audit.AppendOutcome(ctx, auditOutcome); err != nil {
		// The Action is never invoked again because outcome persistence is uncertain.
		return e.unknown(ctx, heartbeat, claim, step, req, "audit_outcome_pending", err)
	}
	err = heartbeat.withLease(func(lease Lease) error {
		var finalizeErr error
		step, finalizeErr = e.deps.Repository.FinalizeStepOutcome(ctx, FinalizeRequest{
			Owner: req.Owner, RunID: claim.Run.ID, StepID: step.ID, ExpectedVersion: step.Version, WorkerID: req.WorkerID,
			FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, AttemptID: attempt.ID, AuditEventID: auditID,
		})
		return finalizeErr
	})
	if err != nil {
		return e.unknown(ctx, heartbeat, claim, step, req, "step_finalization_pending", err)
	}
	if err := e.settleVerifiedBudget(ctx, claim, step, false); err != nil {
		return Result{}, err
	}
	return Result{Run: claim.Run, Step: step, Dispatched: true}, nil
}

// atomicBoundary crosses the dispatch boundary through the single atomic repository call.
// It returns done=true when the caller must return res/err immediately (denied, replay,
// ambiguous). Only a fresh commit returns done=false with the committed Step.
func (e *Engine) atomicBoundary(ctx context.Context, heartbeat *leaseHeartbeat, claim Claim, contract ActionContract,
	step Step, attempt Attempt, auditID string, req Request) (Step, Result, bool, error) {
	trust, err := e.deps.Trust.ResolveDispatchTrust(ctx, claim, step, attempt)
	if err != nil {
		res, berr := e.blockStep(ctx, heartbeat, claim, step, req, "dispatch_trust_unavailable", err)
		return step, res, true, berr
	}
	_ = contract
	trust, err = e.reserveAttemptBudget(ctx, claim, step, attempt, trust)
	if err != nil {
		// Nothing was committed and nothing was consumed: the reservation (if any) is released.
		if berr := e.releaseUndispatchedBudget(ctx, claim, step, attempt.ID, "budget_reservation_denied"); berr != nil {
			return step, Result{}, true, berr
		}
		reason := "budget_reservation_denied"
		if errors.Is(err, ErrBudgetExhausted) {
			reason = "budget_exhausted"
		}
		res, berr := e.blockStep(ctx, heartbeat, claim, step, req, reason, err)
		return step, res, true, berr
	}
	var out AtomicDispatchResult
	err = heartbeat.withLease(func(lease Lease) error {
		var commitErr error
		out, commitErr = e.deps.Atomic.CommitDispatch(ctx, AtomicDispatchRequest{
			Owner: req.Owner, RunID: claim.Run.ID, StepID: step.ID, AttemptID: attempt.ID, WorkerID: req.WorkerID,
			FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, ExpectedVersion: step.Version,
			CommandID: stableID("dispatch", attempt.ID), PlanID: claim.Plan.ID, PlanDigest: claim.Plan.Digest,
			IntentAuditEventID: auditID, Trust: trust,
		})
		return commitErr
	})
	switch {
	case err == nil && out.Kind == AtomicBoundaryFresh:
		return out.Step, Result{}, false, nil
	case err == nil:
		// Replay or readback is acknowledgement only. The Runner is never invoked again;
		// an unproven side effect stays Unknown for the existing reconciliation path.
		cur := out.Step
		res, uerr := e.unknown(ctx, heartbeat, claim, cur, req, "dispatch_replay_no_reinvoke", ErrUnknown)
		return cur, res, true, uerr
	case errors.Is(err, ErrCancelled):
		if berr := e.releaseUndispatchedBudget(ctx, claim, step, attempt.ID, "dispatch_cancelled"); berr != nil {
			return step, Result{}, true, berr
		}
		return step, Result{Run: claim.Run, Step: step}, true, err
	case errors.Is(err, ErrBlocked):
		// Definitive denial: nothing was committed, the Step is still undispatched.
		if berr := e.releaseUndispatchedBudget(ctx, claim, step, attempt.ID, "dispatch_boundary_denied"); berr != nil {
			return step, Result{}, true, berr
		}
		res, berr := e.blockStep(ctx, heartbeat, claim, step, req, "dispatch_boundary_denied", err)
		return step, res, true, berr
	case errors.Is(err, ErrFenced), errors.Is(err, ErrConflict):
		return step, Result{Run: claim.Run, Step: step}, true, err
	default:
		// Unestablished commit outcome: never invoke, never retry with a new key. If the boundary
		// did commit, the Step is Executing and is retained as Unknown; otherwise lease expiry
		// and the existing recovery path resolve it.
		if cur, gerr := e.deps.Repository.GetStep(context.WithoutCancel(ctx), req.Owner, claim.Run.ID, step.ID); gerr == nil && cur.State == StepExecuting {
			res, uerr := e.unknown(ctx, heartbeat, claim, cur, req, "dispatch_boundary_outcome_unknown", err)
			return cur, res, true, uerr
		}
		return step, Result{Run: claim.Run, Step: step, Unknown: true}, true, fmt.Errorf("%w: dispatch boundary outcome unproven", ErrUnknown)
	}
}

func (e *Engine) Cancel(ctx context.Context, c CancelCommand) (Run, error) {
	if c.Owner.Validate() != nil || c.RunID == "" || c.ExpectedVersion == 0 || c.Actor.Validate() != nil || c.CommandID == "" || !safeReason(c.ReasonCode) {
		return Run{}, ErrIntegrity
	}
	return e.deps.Repository.RequestCancel(ctx, CancelRequest(c))
}

func (e *Engine) validateClaim(ctx context.Context, c Claim) error {
	if c.Run.Owner.Validate() != nil || !c.Run.Owner.Equal(c.Plan.Owner) || !c.Run.Owner.Equal(c.Step.Owner) ||
		c.Run.ID != c.Step.RunID || c.Run.PlanID != c.Plan.ID || c.Run.PlanDigest != c.Plan.Digest ||
		c.Run.State != RunRunning || c.Step.State != StepClaimed || c.Step.Version == 0 ||
		c.Step.Lease.Owner == "" || c.Step.Lease.FencingToken == 0 || c.Step.Lease.Revision == 0 || !c.Step.Lease.ExpiresAt.After(e.deps.Clock()) {
		return ErrIntegrity
	}
	p, err := e.deps.Plans.GetCommittedPlan(ctx, c.Run.Owner, c.Run.PlanID)
	if err != nil {
		return err
	}
	if err = p.Validate(); err != nil {
		return err
	}
	if c.Plan.Validate() != nil || p.ID != c.Run.PlanID || p.Digest != c.Run.PlanDigest ||
		c.Plan.Digest != p.Digest || !p.Owner.Equal(c.Run.Owner) || !c.Plan.Owner.Equal(p.Owner) ||
		!e.deps.Clock().Before(p.Payload.Expiry.CommitExpiresAt) {
		return ErrIntegrity
	}
	if int(c.Step.Ordinal) >= len(p.Payload.Operation.Actions) {
		return ErrIntegrity
	}
	action := p.Payload.Operation.Actions[c.Step.Ordinal]
	if action.Action != c.Step.Action || action.InputDigest != c.Step.InputDigest ||
		c.Step.TargetBindingRef != p.Payload.Target.SnapshotRef || c.Step.TargetDigest != p.Payload.Target.SnapshotDigest {
		return ErrIntegrity
	}
	found := false
	for _, identity := range p.Payload.Identities {
		digest, err := digestIdentity(identity)
		if err != nil {
			return err
		}
		if c.Step.ClusterID == identity.ClusterID && identityBindingReference(identity) == c.Step.IdentityBindingRef && c.Step.IdentityDigest == digest {
			found = true
			break
		}
	}
	if !found {
		return ErrIntegrity
	}
	return nil
}

func securityBlockReason(err error) string {
	if errors.Is(err, ErrUnsafeAction) {
		return "action_not_executable"
	}
	return "security_revalidation_denied"
}

func (e *Engine) block(ctx context.Context, heartbeat *leaseHeartbeat, c Claim, req Request, reason string, cause error) (Result, error) {
	return e.blockStep(ctx, heartbeat, c, c.Step, req, reason, cause)
}

func (e *Engine) blockStep(ctx context.Context, heartbeat *leaseHeartbeat, c Claim, current Step, req Request, reason string, causes ...error) (Result, error) {
	// If a durable Critical Audit intent already exists, close it as a definitive pre-dispatch
	// failure. The Step is still undispatched, so an audit write error must never trigger Action
	// invocation or convert this known-no-dispatch case into an external-outcome unknown.
	var auditErr error
	if eventID := current.IntentAuditEventID; eventID != "" {
		auditErr = e.deps.Audit.AppendOutcome(context.WithoutCancel(ctx), audit.CriticalOutcome{
			EventID: eventID, Result: audit.CriticalFailed, ReasonCode: reason, CompletedAt: e.deps.Clock().UTC(),
		})
	}
	var blocked Step
	err := heartbeat.withLease(func(lease Lease) error {
		var blockErr error
		blocked, blockErr = e.deps.Repository.BlockUndispatchedStep(context.WithoutCancel(ctx), BlockRequest{
			Owner: req.Owner, RunID: c.Run.ID, StepID: current.ID, ExpectedVersion: current.Version, WorkerID: req.WorkerID,
			FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, ReasonCode: reason,
		})
		return blockErr
	})
	if err != nil {
		return Result{}, err
	}
	var cause error
	for _, candidate := range causes {
		if candidate != nil {
			cause = candidate
			break
		}
	}
	if auditErr != nil {
		if cause != nil {
			return Result{Run: c.Run, Step: blocked}, fmt.Errorf("%w: %s: %w; audit outcome: %w", ErrBlocked, reason, cause, auditErr)
		}
		return Result{Run: c.Run, Step: blocked}, fmt.Errorf("%w: %s: %w", ErrBlocked, reason, auditErr)
	}
	if cause != nil {
		return Result{Run: c.Run, Step: blocked}, fmt.Errorf("%w: %s: %w", ErrBlocked, reason, cause)
	}
	return Result{Run: c.Run, Step: blocked}, fmt.Errorf("%w: %s", ErrBlocked, reason)
}
func (e *Engine) unknown(ctx context.Context, heartbeat *leaseHeartbeat, c Claim, step Step, req Request, reason string, cause error) (Result, error) {
	var unknown Step
	err := heartbeat.withLease(func(lease Lease) error {
		var markErr error
		unknown, markErr = e.deps.Repository.MarkStepUnknown(context.WithoutCancel(ctx), UnknownRequest{
			Owner: req.Owner, RunID: c.Run.ID, StepID: step.ID, ExpectedVersion: step.Version, WorkerID: req.WorkerID,
			FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, ReasonCode: reason,
		})
		return markErr
	})
	if err != nil {
		return Result{}, err
	}
	// The external outcome is not proven: the consumed Action attempt stays consumed and held
	// dimensions become HeldUnknown. Nothing is released until a reliable reconciliation.
	if berr := e.holdUnknownBudget(ctx, c, unknown, reason); berr != nil {
		return Result{}, berr
	}
	return Result{Run: c.Run, Step: unknown, Dispatched: true, Unknown: true}, fmt.Errorf("%w: %s", ErrUnknown, reason)
}
func (e *Engine) appendIntent(ctx context.Context, owner plan.OwnerScope, intent audit.CriticalIntent) error {
	if err := e.deps.Audit.AppendIntent(ctx, intent); err == nil {
		return nil
	}
	reader, ok := e.deps.Audit.(audit.CriticalIntentReader)
	if !ok {
		return ErrUnknown
	}
	stored, readErr := reader.GetIntent(context.WithoutCancel(ctx), owner.OrganizationID, intent.EventID)
	if readErr != nil || !sameIntent(stored, intent) {
		return ErrUnknown
	}
	return nil
}
func (e *Engine) recordDefinitiveFailure(ctx context.Context, heartbeat *leaseHeartbeat, c Claim, step Step, attempt Attempt, req Request, auditID, reason string) (Result, error) {
	out := VerifiedOutcome{Result: audit.CriticalFailed, ReasonCode: reason, VerifiedAt: e.deps.Clock().UTC()}
	err := heartbeat.withLease(func(lease Lease) error {
		var recordErr error
		step, recordErr = e.deps.Repository.RecordProvisionalOutcome(ctx, ProvisionalRequest{Owner: req.Owner, RunID: c.Run.ID, StepID: step.ID,
			ExpectedVersion: step.Version, WorkerID: req.WorkerID, FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, AttemptID: attempt.ID, AuditEventID: auditID, Outcome: out})
		return recordErr
	})
	if err != nil {
		return e.unknown(ctx, heartbeat, c, step, req, "step_outcome_persistence_unknown", err)
	}
	if err = e.deps.Audit.AppendOutcome(ctx, audit.CriticalOutcome{EventID: auditID, Result: audit.CriticalFailed, ReasonCode: reason, CompletedAt: out.VerifiedAt}); err != nil {
		return e.unknown(ctx, heartbeat, c, step, req, "audit_outcome_pending", err)
	}
	err = heartbeat.withLease(func(lease Lease) error {
		var finalizeErr error
		step, finalizeErr = e.deps.Repository.FinalizeStepOutcome(ctx, FinalizeRequest{Owner: req.Owner, RunID: c.Run.ID, StepID: step.ID,
			ExpectedVersion: step.Version, WorkerID: req.WorkerID, FencingToken: lease.FencingToken, LeaseRevision: lease.Revision, AttemptID: attempt.ID, AuditEventID: auditID})
		return finalizeErr
	})
	if err != nil {
		return e.unknown(ctx, heartbeat, c, step, req, "step_finalization_pending", err)
	}
	if err := e.settleVerifiedBudget(ctx, c, step, false); err != nil {
		return Result{}, err
	}
	return Result{Run: c.Run, Step: step, Dispatched: true}, nil
}

func validateRequest(r Request) error {
	if r.Owner.Validate() != nil || r.RunID == "" || r.WorkerID == "" || r.LeaseDuration <= 0 || r.LeaseDuration > 5*time.Minute {
		return ErrIntegrity
	}
	return nil
}
func validRetryClass(c RetryClass) bool {
	return c == RetryNever || c == RetryOnlyIfNotDispatched || c == RetryIdempotentAfterReconciliation
}
func validDecision(d SecurityDecision, now time.Time) bool {
	return d.Allowed && d.DecisionRef != "" && !d.CheckedAt.IsZero() && !d.CheckedAt.After(now.Add(time.Second)) && d.ExpiresAt.After(now)
}
func freshObservation(o Observation, now time.Time) bool {
	return !o.ObservedAt.IsZero() && !o.ObservedAt.After(now.Add(time.Second)) && o.SnapshotDigest != ""
}
func freshVerification(v Verification, o Observation, now time.Time) bool {
	return !v.ObservedAt.IsZero() && !v.ObservedAt.Before(o.ObservedAt) && !v.ObservedAt.After(now.Add(time.Second)) && v.Definitive && safeReason(v.SafeCode)
}
func safeReason(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || strings.ContainsRune("._-", r)) {
			return false
		}
	}
	return true
}
func makeCall(c Claim, contract ActionContract, d SecurityDecision) (ActionCall, error) {
	if int(c.Step.Ordinal) >= len(c.Plan.Payload.Operation.Actions) {
		return ActionCall{}, ErrIntegrity
	}
	input := c.Plan.Payload.Operation.Actions[c.Step.Ordinal]
	var identity *plan.IdentityBinding
	for i := range c.Plan.Payload.Identities {
		if c.Plan.Payload.Identities[i].ClusterID == c.Step.ClusterID && identityBindingReference(c.Plan.Payload.Identities[i]) == c.Step.IdentityBindingRef {
			identity = &c.Plan.Payload.Identities[i]
			break
		}
	}
	if identity == nil {
		return ActionCall{}, ErrIntegrity
	}
	return ActionCall{Owner: c.Plan.Owner, RunID: c.Run.ID, StepID: c.Step.ID, Ordinal: c.Step.Ordinal, Action: contract.Action,
		CanonicalInputs: append([]byte(nil), input.CanonicalInputs...), InputDigest: input.InputDigest, Target: c.Plan.Payload.Target,
		Identity: *identity, DecisionRef: d.DecisionRef, FencingToken: c.Step.Lease.FencingToken}, nil
}
func identityBindingReference(i plan.IdentityBinding) string {
	if i.Kind == plan.IdentityBindingLocalUser {
		return i.LocalUserID
	}
	return i.CredentialBindingRef
}

func digestIdentity(i plan.IdentityBinding) (string, error) {
	b, err := json.Marshal(i)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
func stableID(parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		_, _ = h.Write([]byte{byte(len(p) >> 8), byte(len(p))})
		_, _ = h.Write([]byte(p))
	}
	return hex.EncodeToString(h.Sum(nil))
}
func makeAuditIntent(c Claim, s Step, a Attempt, eventID, decisionRef string) (audit.CriticalIntent, error) {
	actor := c.Plan.Payload.Provenance.Initiator
	if c.Run.RequestedBy.Kind == "scheduler" && c.Run.CorrelationRef != "" {
		actor = c.Run.RequestedBy
	}
	digest, err := executionRequestDigest(c, s, decisionRef)
	if err != nil {
		return audit.CriticalIntent{}, err
	}
	return audit.CriticalIntent{EventID: eventID, MutationID: a.ID, RequestDigest: digest, ActorKind: actor.Kind, ActorID: actor.ID,
		OrgID: s.Owner.OrganizationID, TeamID: s.Owner.TeamID, ClusterID: s.ClusterID, Action: s.Action.ID,
		ResourceType: "plan-step", ResourceID: s.ID, ExpectedRevision: s.Version, OccurredAt: a.IntentAt.UTC()}, nil
}
func executionRequestDigest(c Claim, s Step, decisionRef string) (string, error) {
	value := struct {
		RunID, PlanID, PlanDigest, StepID, ActionID                                    string
		ActionVersion                                                                  uint64
		Ordinal                                                                        uint32
		InputDigest, TargetRef, TargetDigest, IdentityRef, IdentityDigest, DecisionRef string
	}{
		c.Run.ID, c.Plan.ID, c.Plan.Digest, s.ID, s.Action.ID, s.Action.Version, s.Ordinal, s.InputDigest, s.TargetBindingRef, s.TargetDigest, s.IdentityBindingRef, s.IdentityDigest, decisionRef}
	raw, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return "sha256:" + hex.EncodeToString(sum[:]), nil
}
func sameIntent(a, b audit.CriticalIntent) bool {
	return a.EventID == b.EventID && a.MutationID == b.MutationID && a.RequestDigest == b.RequestDigest &&
		a.ActorKind == b.ActorKind && a.ActorID == b.ActorID && a.OrgID == b.OrgID && a.TeamID == b.TeamID && a.ClusterID == b.ClusterID &&
		a.Action == b.Action && a.ResourceType == b.ResourceType && a.ResourceID == b.ResourceID && a.ExpectedRevision == b.ExpectedRevision && a.OccurredAt.Equal(b.OccurredAt)
}

var _ = errors.Is
