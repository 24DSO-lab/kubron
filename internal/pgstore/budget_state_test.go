// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

func TestUnknownSettlementUsesDimensionSpecificAccounting(t *testing.T) {
	t.Parallel()
	cmd := guardrails.SettlementCommand{Kind: guardrails.SettlementUnknown, At: time.Date(2026, 12, 16, 0, 0, 0, 0, time.UTC)}
	cases := []struct {
		name      string
		dimension autonomy.BudgetDimension
		want      guardrails.ReservationState
		charged   bool
	}{
		{"action attempt is consumed", autonomy.BudgetActionAttempts, guardrails.ReservationConsumed, true},
		{"concurrent run remains held", autonomy.BudgetConcurrentRuns, guardrails.ReservationHeldUnknown, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			row := guardrails.Reservation{State: guardrails.ReservationReserved, Key: guardrails.ReservationKey{Dimension: tc.dimension}}
			got, changed := budgetNextState(row, cmd)
			if !changed || got != tc.want {
				t.Fatalf("budgetNextState() = %q, %v; want %q, true", got, changed, tc.want)
			}
			if gotCharged := nextCharged(row, cmd); gotCharged != tc.charged {
				t.Fatalf("nextCharged() = %v; want %v", gotCharged, tc.charged)
			}
		})
	}
}

func TestReconciliationNeverRefundsCommittedActionAttempt(t *testing.T) {
	t.Parallel()
	row := guardrails.Reservation{State: guardrails.ReservationConsumed, Charged: true, Key: guardrails.ReservationKey{Dimension: autonomy.BudgetActionAttempts}}
	cmd := guardrails.SettlementCommand{Kind: guardrails.SettlementReconciledNotDispatched, At: time.Now().UTC(), ProvesNotDispatched: true, EvidenceRef: "reconcile-1"}
	got, changed := budgetNextState(row, cmd)
	if changed || got != guardrails.ReservationConsumed || !nextCharged(row, cmd) {
		t.Fatalf("reconciliation refunded committed attempt: state=%q changed=%v charged=%v", got, changed, nextCharged(row, cmd))
	}
}
