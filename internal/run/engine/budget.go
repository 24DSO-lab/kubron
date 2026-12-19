// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// ErrBudgetExhausted is returned by a BudgetLifecycle when a Budget rule has no capacity left.
// It is a definitive pre-dispatch denial.
var ErrBudgetExhausted = errors.New("run engine: budget exhausted")

// AttemptBudgetRequest identifies one exact durable Attempt. Everything in it comes from the
// committed Plan and the server Run/Step/Attempt records, never from a trigger payload.
type AttemptBudgetRequest struct {
	Owner   plan.OwnerScope
	Plan    plan.Plan
	Run     Run
	Step    Step
	Attempt Attempt
}

// AttemptBudgetSettlement is a dimension-specific settlement of the reservations bound to one
// durable Attempt (and, for Run-level held dimensions, to its Run). The adapter maps Kind onto
// the existing Lane B settlement semantics; the Engine never touches a ledger directly.
type AttemptBudgetSettlement struct {
	Owner      plan.OwnerScope
	RunID      string
	StepID     string
	AttemptID  string
	PlanID     string
	PlanDigest string
	Kind       guardrails.SettlementKind
	// EvidenceRef is a stable, secret-free reference to the reason of the settlement.
	EvidenceRef string
	// ProvesNotDispatched is set only for a definitive pre-dispatch denial.
	ProvesNotDispatched bool
	// NoFurtherDispatch is set only when the Run reached a terminal state.
	NoFurtherDispatch bool
	// Reconciled is set only by the reconciliation flow after a reliable (definitive) outcome.
	// Without it a HeldUnknown reservation is never released.
	Reconciled bool
}

// BudgetLifecycle is the Engine's view of the existing Lane B Budget API. It creates the
// reservations of an exact Attempt before dispatch and settles them afterwards. It owns no
// ledger: implementations delegate to the existing Budget repository. Settlement is idempotent.
type BudgetLifecycle interface {
	// ReserveAttempt creates or reads (idempotently) the Action-attempt reservations bound to
	// exactly this Attempt. The returned keys are the only keys the dispatch boundary may consume.
	ReserveAttempt(context.Context, AttemptBudgetRequest) ([]guardrails.ReservationKey, error)
	// SettleAttempt applies one settlement. Replays are no-ops.
	SettleAttempt(context.Context, AttemptBudgetSettlement) error
}

func (e *Engine) isAutonomous(p plan.Plan) bool {
	return p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous
}

// reserveAttemptBudget reserves the Budget of the exact Attempt and binds the result to the
// trusted dispatch inputs. Keys supplied by the trust resolver must be identical to the keys
// returned by the lifecycle: neither side can substitute a reservation of another Attempt.
func (e *Engine) reserveAttemptBudget(ctx context.Context, claim Claim, step Step, attempt Attempt, trust DispatchTrust) (DispatchTrust, error) {
	if e.deps.Budget == nil {
		if e.isAutonomous(claim.Plan) {
			return trust, fmt.Errorf("%w: budget lifecycle unavailable", ErrBlocked)
		}
		return trust, nil
	}
	keys, err := e.deps.Budget.ReserveAttempt(ctx, AttemptBudgetRequest{Owner: claim.Run.Owner, Plan: claim.Plan, Run: claim.Run, Step: step, Attempt: attempt})
	if err != nil {
		if errors.Is(err, ErrBudgetExhausted) || errors.Is(err, guardrails.ErrExhausted) {
			return trust, fmt.Errorf("%w: %w", ErrBlocked, ErrBudgetExhausted)
		}
		return trust, fmt.Errorf("%w: budget reservation: %w", ErrBlocked, err)
	}
	if len(keys) == 0 {
		return trust, fmt.Errorf("%w: budget reservation missing", ErrBlocked)
	}
	for _, k := range keys {
		if k.Validate() != nil || k.OrganizationID != claim.Run.Owner.OrganizationID || k.PlanID != claim.Plan.ID ||
			k.PlanDigest != claim.Plan.Digest || k.RunID != claim.Run.ID || k.StepID != step.ID || k.AttemptID != attempt.ID {
			return trust, fmt.Errorf("%w: budget reservation is not bound to this attempt", ErrBlocked)
		}
	}
	if len(trust.BudgetKeys) > 0 && !sameKeySet(trust.BudgetKeys, keys) {
		return trust, fmt.Errorf("%w: trusted budget keys differ from the attempt reservation", ErrBlocked)
	}
	trust.BudgetKeys = keys
	return trust, nil
}

func sameKeySet(a, b []guardrails.ReservationKey) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, k := range a {
		seen[k.Digest()]++
	}
	for _, k := range b {
		seen[k.Digest()]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

func (e *Engine) settleBudget(ctx context.Context, c Claim, stepID, attemptID string, s AttemptBudgetSettlement) {
	if e.deps.Budget == nil || attemptID == "" {
		return
	}
	s.Owner, s.RunID, s.StepID, s.AttemptID, s.PlanID, s.PlanDigest = c.Run.Owner, c.Run.ID, stepID, attemptID, c.Plan.ID, c.Plan.Digest
	// A settlement failure never changes the execution outcome and never triggers a second
	// dispatch. The reservation simply stays in its conservative state (Reserved, Consumed or
	// HeldUnknown) until the idempotent settlement is repeated by recovery.
	_ = e.deps.Budget.SettleAttempt(context.WithoutCancel(ctx), s)
}

// releaseUndispatchedBudget settles a reservation after a definitive pre-dispatch denial. The
// boundary transaction rolled back, so the reservation is still Reserved and is released without
// any consumption.
func (e *Engine) releaseUndispatchedBudget(ctx context.Context, c Claim, step Step, attemptID, reason string) {
	e.settleBudget(ctx, c, step.ID, attemptID, AttemptBudgetSettlement{
		Kind: guardrails.SettlementPreDispatchBlocked, EvidenceRef: "engine:" + reason, ProvesNotDispatched: true})
}

// holdUnknownBudget records an ambiguous external outcome: the consumed Action attempt stays
// consumed and every held dimension of the Attempt becomes HeldUnknown. Never released here.
func (e *Engine) holdUnknownBudget(ctx context.Context, c Claim, step Step, reason string) {
	e.settleBudget(ctx, c, step.ID, step.LastAttemptID, AttemptBudgetSettlement{Kind: guardrails.SettlementUnknown, EvidenceRef: "engine:" + reason})
}

// settleVerifiedBudget settles a definitive, verified outcome (success or failure). The consumed
// Action attempt is never refunded; when the Run is terminal its held dimensions are released.
func (e *Engine) settleVerifiedBudget(ctx context.Context, c Claim, step Step, reconciled bool) {
	e.settleBudget(ctx, c, step.ID, step.LastAttemptID, AttemptBudgetSettlement{
		Kind: kindForOutcome(reconciled), EvidenceRef: "engine:outcome_verified", Reconciled: reconciled})
	e.settleRunTerminalBudget(ctx, c, step, reconciled)
}

func kindForOutcome(reconciled bool) guardrails.SettlementKind {
	if reconciled {
		return guardrails.SettlementReconciledDispatched
	}
	return guardrails.SettlementDispatchCommitted
}

// settleRunTerminalBudget releases Run-level held capacity once the Run is terminal. A Run that
// still has an Unknown step is not terminal, so nothing held is released.
func (e *Engine) settleRunTerminalBudget(ctx context.Context, c Claim, step Step, reconciled bool) {
	if e.deps.Budget == nil {
		return
	}
	run, err := e.deps.Repository.GetRun(context.WithoutCancel(ctx), c.Run.Owner, c.Run.ID)
	if err != nil || !terminalRun(run.State) {
		return
	}
	e.settleBudget(ctx, c, step.ID, step.LastAttemptID, AttemptBudgetSettlement{
		Kind: guardrails.SettlementRunTerminal, EvidenceRef: "engine:run_terminal", NoFurtherDispatch: true, Reconciled: reconciled})
}

func terminalRun(s RunState) bool {
	switch s {
	case RunSucceeded, RunPartiallySucceeded, RunFailed, RunCancelled, RunExpired:
		return true
	}
	return false
}
