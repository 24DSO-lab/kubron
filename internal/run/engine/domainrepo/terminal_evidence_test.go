// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"context"
	"testing"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

type evidenceLedger struct {
	keys    []guardrails.ReservationKey
	states  map[string]guardrails.ReservationState
	settled []guardrails.SettlementCommand
}

func (l *evidenceLedger) ReserveAtDatabaseTime(context.Context, guardrails.ReservationCommand) (guardrails.ReservationReceipt, error) {
	return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
}
func (l *evidenceLedger) SettleAtDatabaseTime(_ context.Context, c guardrails.SettlementCommand) (guardrails.ReservationReceipt, error) {
	l.settled = append(l.settled, c)
	return guardrails.ReservationReceipt{}, nil
}
func (l *evidenceLedger) Get(_ context.Context, keys []guardrails.ReservationKey) (guardrails.ReservationReceipt, error) {
	var out guardrails.ReservationReceipt
	for _, k := range keys {
		out.Reservations = append(out.Reservations, guardrails.Reservation{Key: k, State: l.states[k.Digest()]})
	}
	return out, nil
}
func (l *evidenceLedger) RunReservationKeys(context.Context, autonomy.OwnerScope, string) ([]guardrails.ReservationKey, error) {
	return l.keys, nil
}

type noResolver struct{}

func (noResolver) ResolveAttemptReservation(context.Context, engine.AttemptBudgetRequest) (guardrails.ReservationCommand, error) {
	return guardrails.ReservationCommand{}, guardrails.ErrInvalid
}

func TestSettleTerminalRunReleasesHeldUnknownOnlyWithDefinitiveEvidence(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	key := func(dim autonomy.BudgetDimension, id string) guardrails.ReservationKey {
		return guardrails.ReservationKey{OrganizationID: "org-1", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"},
			PlanID: "plan-1", PlanDigest: plan.Digest([]byte("plan")), RunID: "run-1", Dimension: dim, BudgetID: id, BudgetRevision: 1}
	}
	held, reserved := key(autonomy.BudgetConcurrentRuns, "slot-held"), key(autonomy.BudgetConcurrentRuns, "slot-reserved")
	rn := engine.Run{ID: "run-1", Owner: owner, PlanID: "plan-1", PlanDigest: plan.Digest([]byte("plan")), State: engine.RunSucceeded}

	for _, tc := range []struct {
		name     string
		evidence TerminalEvidence
		want     int
	}{
		{"without evidence the held-unknown reservation is kept", TerminalEvidence{}, 1},
		{"with definitive evidence everything is released", TerminalEvidence{Definitive: true}, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &evidenceLedger{keys: []guardrails.ReservationKey{held, reserved}, states: map[string]guardrails.ReservationState{
				held.Digest(): guardrails.ReservationHeldUnknown, reserved.Digest(): guardrails.ReservationReserved}}
			b, err := NewAttemptBudget(l, noResolver{})
			if err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ { // idempotent: the ledger decides, the adapter repeats the same command
				if err := b.SettleTerminalRun(context.Background(), rn, tc.evidence); err != nil {
					t.Fatal(err)
				}
			}
			for _, c := range l.settled {
				if len(c.Keys) != tc.want || c.Kind != guardrails.SettlementRunTerminal || !c.NoFurtherDispatch {
					t.Fatalf("settled %d keys kind=%s, want %d run_terminal", len(c.Keys), c.Kind, tc.want)
				}
				if tc.want == 1 && c.Keys[0].Digest() == held.Digest() {
					t.Fatal("a HeldUnknown reservation was released without evidence")
				}
			}
		})
	}
}
