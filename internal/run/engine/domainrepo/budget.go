// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"context"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// BudgetLedger is the subset of the existing Lane B Budget repository that the Attempt lifecycle
// needs (implemented by pgstore.BudgetRepositories). It is not a second ledger.
type BudgetLedger interface {
	ReserveAtDatabaseTime(context.Context, guardrails.ReservationCommand) (guardrails.ReservationReceipt, error)
	SettleAtDatabaseTime(context.Context, guardrails.SettlementCommand) (guardrails.ReservationReceipt, error)
	Get(context.Context, []guardrails.ReservationKey) (guardrails.ReservationReceipt, error)
	RunReservationKeys(context.Context, autonomy.OwnerScope, string) ([]guardrails.ReservationKey, error)
}

// AttemptChargeResolver derives the Budget charges of one exact Attempt (rules, effective limits,
// policy revision, TargetIdentity and TargetGroup evidence) from trusted server-side state. Its
// concrete implementation belongs to Lane A/E composition; this package only verifies that what
// it returns is bound to the Attempt that is about to dispatch.
type AttemptChargeResolver interface {
	ResolveAttemptReservation(context.Context, engine.AttemptBudgetRequest) (guardrails.ReservationCommand, error)
}

// AttemptBudget implements engine.BudgetLifecycle on top of the existing Budget API.
type AttemptBudget struct {
	ledger   BudgetLedger
	resolver AttemptChargeResolver
}

var _ engine.BudgetLifecycle = (*AttemptBudget)(nil)

func NewAttemptBudget(l BudgetLedger, r AttemptChargeResolver) (*AttemptBudget, error) {
	if l == nil || r == nil {
		return nil, errors.New("run engine attempt budget: incomplete configuration")
	}
	return &AttemptBudget{ledger: l, resolver: r}, nil
}

func ownerScope(o plan.OwnerScope) autonomy.OwnerScope {
	return autonomy.OwnerScope{Kind: autonomy.OwnerKind(o.Kind), OrganizationID: o.OrganizationID, TeamID: o.TeamID}
}

// ReserveAttempt reserves (or replays) the Budget of exactly this durable Attempt. The command
// returned by the resolver must restate the Attempt identity byte for byte; any difference in
// tenant, Plan, Run, Step, Attempt, Action or Target is rejected before the ledger is touched.
func (b *AttemptBudget) ReserveAttempt(ctx context.Context, req engine.AttemptBudgetRequest) ([]guardrails.ReservationKey, error) {
	cmd, err := b.resolver.ResolveAttemptReservation(ctx, req)
	if err != nil {
		return nil, err
	}
	if err := bindReservationCommand(req, cmd); err != nil {
		return nil, err
	}
	receipt, err := b.ledger.ReserveAtDatabaseTime(ctx, cmd)
	if err != nil {
		if errors.Is(err, guardrails.ErrExhausted) {
			return nil, fmt.Errorf("%w: %w", engine.ErrBudgetExhausted, err)
		}
		return nil, err
	}
	var keys []guardrails.ReservationKey
	for _, r := range receipt.Reservations {
		if r.Key.Dimension == autonomy.BudgetActionAttempts {
			keys = append(keys, r.Key)
		}
	}
	if len(keys) == 0 {
		return nil, fmt.Errorf("%w: no action-attempt reservation", guardrails.ErrInvalid)
	}
	return keys, nil
}

func bindReservationCommand(req engine.AttemptBudgetRequest, cmd guardrails.ReservationCommand) error {
	k := cmd.KeyBase
	if int(req.Step.Ordinal) >= len(req.Plan.Payload.Operation.Actions) {
		return guardrails.ErrInvalid
	}
	planned := req.Plan.Payload.Operation.Actions[req.Step.Ordinal].Action
	if k.OrganizationID != req.Owner.OrganizationID || k.PlanID != req.Plan.ID || k.PlanDigest != req.Plan.Digest ||
		cmd.PlanDigest != req.Plan.Digest || k.RunID != req.Run.ID || k.StepID != req.Step.ID || k.AttemptID != req.Attempt.ID ||
		cmd.Action != (autonomy.ActionRef{ID: planned.ID, Version: planned.Version}) ||
		req.Attempt.StepID != req.Step.ID || req.Step.Action != planned {
		return fmt.Errorf("%w: reservation command is not bound to the attempt", guardrails.ErrInvalid)
	}
	if a := req.Plan.Payload.Autonomous; a != nil {
		t := a.Target
		want := guardrails.TargetIdentity{ClusterID: t.ClusterID, APIGroup: t.APIGroup, APIVersion: t.APIVersion, Kind: t.Kind,
			APIResource: t.APIResource, Namespace: t.Namespace, Name: t.Name, UID: t.UID}
		if cmd.Target != want {
			return fmt.Errorf("%w: reservation target differs from the Plan target", guardrails.ErrInvalid)
		}
	}
	return nil
}

// SettleAttempt applies one dimension-specific settlement to the reservations of this Attempt and
// of its Run. HeldUnknown capacity is released only by a settlement flagged Reconciled.
func (b *AttemptBudget) SettleAttempt(ctx context.Context, s engine.AttemptBudgetSettlement) error {
	keys, err := b.ledger.RunReservationKeys(ctx, ownerScope(s.Owner), s.RunID)
	if err != nil {
		return err
	}
	var selected []guardrails.ReservationKey
	for _, k := range keys {
		if k.PlanID != s.PlanID || k.PlanDigest != s.PlanDigest {
			return fmt.Errorf("%w: reservation is bound to another Plan", guardrails.ErrConflict)
		}
		attemptBound := k.StepID == s.StepID && k.AttemptID == s.AttemptID
		runLevel := k.StepID == "" && k.AttemptID == ""
		switch s.Kind {
		case guardrails.SettlementPreDispatchBlocked:
			if attemptBound && k.Dimension == autonomy.BudgetActionAttempts {
				selected = append(selected, k)
			}
		case guardrails.SettlementUnknown:
			// The Action attempt is charged at the dispatch boundary, while a held Run-level
			// capacity reservation must become HeldUnknown until the external result is known.
			if (attemptBound && k.Dimension == autonomy.BudgetActionAttempts) || (runLevel && k.Dimension == autonomy.BudgetConcurrentRuns) {
				selected = append(selected, k)
			}
		case guardrails.SettlementReconciledDispatched:
			// A reliable reconciliation turns the held Run slot into Consumed. It still stays
			// held until the Run is terminal; only then can SettlementRunTerminal release it.
			if (attemptBound && k.Dimension == autonomy.BudgetActionAttempts) ||
				(s.Reconciled && runLevel && k.Dimension == autonomy.BudgetConcurrentRuns) {
				selected = append(selected, k)
			}
		case guardrails.SettlementRunTerminal:
			if runLevel && k.Dimension == autonomy.BudgetConcurrentRuns {
				selected = append(selected, k)
			}
		default:
			// Attempt-level settlements only release attempt-bound reservations.
			// Run-level reservations are settled only for Unknown, reliable reconciliation,
			// or RunTerminal; none of those paths refund them before the Run is terminal.
			if attemptBound && k.Dimension == autonomy.BudgetActionAttempts {
				selected = append(selected, k)
			}
		}
	}
	if len(selected) == 0 {
		return nil
	}
	if s.Kind == guardrails.SettlementRunTerminal && !s.Reconciled {
		// A HeldUnknown reservation is never released without a reliable reconciliation result.
		receipt, err := b.ledger.Get(ctx, selected)
		if err != nil {
			return err
		}
		selected = selected[:0]
		for _, r := range receipt.Reservations {
			if r.State != guardrails.ReservationHeldUnknown {
				selected = append(selected, r.Key)
			}
		}
		if len(selected) == 0 {
			return nil
		}
	}
	_, err = b.ledger.SettleAtDatabaseTime(ctx, guardrails.SettlementCommand{Keys: selected, Kind: s.Kind,
		EvidenceRef: s.EvidenceRef, ProvesNotDispatched: s.ProvesNotDispatched, NoFurtherDispatch: s.NoFurtherDispatch})
	return err
}

var _ RunTerminalSettler = (*AttemptBudget)(nil)

// SettleTerminalRun releases only held concurrent-run capacity. Per-window run counts are
// consumed at creation and are deliberately never refunded when the Run becomes terminal.
// that AdvanceRun observed in a terminal state. A HeldUnknown slot is released only with definitive
// outcome evidence (read from the durable Step records), so a settlement that failed after a
// reliable reconciliation can be repeated at any time, while a reservation whose outcome is still
// unproven is never released. It is idempotent.
func (b *AttemptBudget) SettleTerminalRun(ctx context.Context, rn engine.Run, evidence TerminalEvidence) error {
	keys, err := b.ledger.RunReservationKeys(ctx, ownerScope(rn.Owner), rn.ID)
	if err != nil {
		return err
	}
	var held []guardrails.ReservationKey
	for _, k := range keys {
		if k.PlanID != rn.PlanID || k.PlanDigest != rn.PlanDigest {
			return fmt.Errorf("%w: reservation is bound to another Plan", guardrails.ErrConflict)
		}
		if k.StepID == "" && k.AttemptID == "" && k.Dimension == autonomy.BudgetConcurrentRuns {
			held = append(held, k)
		}
	}
	if len(held) == 0 {
		return nil
	}
	if !evidence.Definitive {
		// A Reserved state does not prove that dispatch never happened: the attempt to
		// persist HeldUnknown may itself have failed. Keep every Run-level reservation
		// until durable reconciliation proves the external outcome.
		return nil
	}
	_, err = b.ledger.SettleAtDatabaseTime(ctx, guardrails.SettlementCommand{Keys: held, Kind: guardrails.SettlementRunTerminal,
		EvidenceRef: "engine:run_terminal:" + string(rn.State), NoFurtherDispatch: true})
	return err
}
