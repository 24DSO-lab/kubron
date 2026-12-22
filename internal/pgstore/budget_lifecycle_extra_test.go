// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"testing"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// TestAttemptBudgetPreDispatchBlockedReleasesAttemptOnly verifies the defect fix:
// SettlementPreDispatchBlocked releases only attempt-bound reservations
// (BudgetActionAttempts). Run-level reservations (BudgetConcurrentRuns) must stay
// reserved — they are released exclusively by SettlementRunTerminal.
// This prevents a run slot from being leaked when a pre-dispatch denial releases
// the attempt but the run-level held dimension is still held by a later settlement.
func TestAttemptBudgetPreDispatchBlockedReleasesAttemptOnly(t *testing.T) {
	t.Parallel()
	f, _ := newBudgetBoundaryFixture(t)
	reserveRunSlot(t, f)
	ctx := context.Background()

	// Both attempt and run slot start Reserved.
	if got := reservationState(t, f.s, autonomy.BudgetActionAttempts); got != "reserved" {
		t.Fatalf("attempt state=%s, want reserved", got)
	}
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "reserved" {
		t.Fatalf("run slot state=%s, want reserved", got)
	}

	ab, _ := domainrepo.NewAttemptBudget(f.s.BudgetRepositories(), noCharges{})
	s := attemptSettlement(f, guardrails.SettlementPreDispatchBlocked)
	s.ProvesNotDispatched = true
	if err := ab.SettleAttempt(ctx, s); err != nil {
		t.Fatal(err)
	}

	// Attempt reservation is released.
	if got := reservationState(t, f.s, autonomy.BudgetActionAttempts); got != "released" {
		t.Fatalf("attempt state=%s, want released", got)
	}
	// Run-level slot is NOT released by pre-dispatch block — it stays Reserved.
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "reserved" {
		t.Fatalf("run slot state=%s, want reserved (not released by pre-dispatch block)", got)
	}

	// Replaying the release is a no-op.
	n := transitionCount(t, f.s)
	if err := ab.SettleAttempt(ctx, s); err != nil || transitionCount(t, f.s) != n {
		t.Fatalf("replayed release must be a no-op: err=%v transitions %d->%d", err, n, transitionCount(t, f.s))
	}
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "reserved" {
		t.Fatalf("run slot was mutated by replayed pre-dispatch block: %s", got)
	}

	// Only SettlementRunTerminal releases the run-level slot.
	terminal := attemptSettlement(f, guardrails.SettlementRunTerminal)
	terminal.NoFurtherDispatch = true
	if err := ab.SettleAttempt(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "released" {
		t.Fatalf("run slot state=%s, want released after SettlementRunTerminal", got)
	}
}

// TestAttemptBudgetRunTerminalReleasesRunLevelOnly verifies that SettlementRunTerminal
// releases run-level reservations (BudgetConcurrentRuns) without touching attempt-level
// reservations that are already consumed.
func TestAttemptBudgetRunTerminalReleasesRunLevelOnly(t *testing.T) {
	t.Parallel()
	f, _ := newBudgetBoundaryFixture(t)
	reserveRunSlot(t, f)
	ctx := context.Background()

	if res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd); err != nil || res.AuthorizesRunner() == false {
		t.Fatalf("boundary: %v", err)
	}

	ab, _ := domainrepo.NewAttemptBudget(f.s.BudgetRepositories(), noCharges{})

	// Consume the attempt via a verified outcome.
	committed := attemptSettlement(f, guardrails.SettlementDispatchCommitted)
	if err := ab.SettleAttempt(ctx, committed); err != nil {
		t.Fatal(err)
	}
	if got := reservationState(t, f.s, autonomy.BudgetActionAttempts); got != "consumed" {
		t.Fatalf("attempt state=%s, want consumed", got)
	}
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "reserved" {
		t.Fatalf("run slot state=%s, want reserved", got)
	}

	// Terminal Run releases the run slot but leaves the consumed attempt alone.
	terminal := attemptSettlement(f, guardrails.SettlementRunTerminal)
	terminal.NoFurtherDispatch = true
	if err := ab.SettleAttempt(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	if got := reservationState(t, f.s, autonomy.BudgetActionAttempts); got != "consumed" {
		t.Fatalf("attempt was refunded by terminal run: %s", got)
	}
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "released" {
		t.Fatalf("run slot state=%s, want released", got)
	}
}
