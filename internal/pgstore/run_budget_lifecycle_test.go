// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

var _ domainrepo.BudgetLedger = (*BudgetRepositories)(nil)

func reservationState(t *testing.T, s *Store, dimension autonomy.BudgetDimension) string {
	t.Helper()
	var state string
	if err := s.pool.QueryRow(context.Background(), `SELECT state FROM autonomy_budget_reservations WHERE dimension=$1`, string(dimension)).Scan(&state); err != nil {
		t.Fatalf("read %s reservation: %v", dimension, err)
	}
	return state
}

func transitionCount(t *testing.T, s *Store) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_budget_transitions`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestDispatchBoundaryRejectsBudgetKeysOfAnotherAttemptActionTargetPlanOrTenant(t *testing.T) {
	t.Parallel()
	tamper := map[string]func(*runDomain.DispatchBoundaryCommand){
		"attempt":        func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys[0].AttemptID = "attempt-other" },
		"step":           func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys[0].StepID = "step-other" },
		"run":            func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys[0].RunID = "run-other" },
		"action version": func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys[0].Action.Version++ },
		"action id":      func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys[0].Action.ID = "action.other" },
		"target": func(c *runDomain.DispatchBoundaryCommand) {
			c.BudgetKeys[0].TargetDigest = "sha256:" + strings.Repeat("a", 64)
		},
		"plan": func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys[0].PlanID = "plan-other" },
		"plan digest": func(c *runDomain.DispatchBoundaryCommand) {
			c.BudgetKeys[0].PlanDigest = "sha256:" + strings.Repeat("b", 64)
		},
		"tenant": func(c *runDomain.DispatchBoundaryCommand) {
			c.BudgetKeys[0].OrganizationID = "org-other"
			c.BudgetKeys[0].Owner.OrganizationID, c.BudgetKeys[0].RunOwner.OrganizationID = "org-other", "org-other"
		},
		"run owner": func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys[0].RunOwner = autonomy.OwnerScope{} },
		"duplicate": func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys = append(c.BudgetKeys, c.BudgetKeys[0]) },
		"dimension": func(c *runDomain.DispatchBoundaryCommand) { c.BudgetKeys[0].Dimension = autonomy.BudgetConcurrentRuns },
	}
	for name, mutate := range tamper {
		t.Run(name, func(t *testing.T) {
			f, _ := newBudgetBoundaryFixture(t)
			f.cmd.BudgetKeys = append([]guardrails.ReservationKey(nil), f.cmd.BudgetKeys...)
			f.cmd.BudgetKeys[0].RunOwner = autonomy.OwnerScope{Kind: autonomy.OwnerKind(f.owner.Kind), OrganizationID: f.owner.OrganizationID, TeamID: f.owner.TeamID}
			mutate(&f.cmd)
			res, err := f.boundry.CommitDispatchBoundary(context.Background(), f.cmd)
			if err == nil || res.AuthorizesRunner() {
				t.Fatalf("tampered key opened the boundary: kind=%d err=%v", res.Kind, err)
			}
			if !errors.Is(err, runDomain.ErrDispatchDenied) && !errors.Is(err, runDomain.ErrInvalid) {
				t.Fatalf("want a denial, got %v", err)
			}
			if n := consumedTransitions(t, f.s); n != 0 {
				t.Fatalf("a tampered command consumed Budget: %d", n)
			}
			f.assertUndispatched(t, name)
			if reservationState(t, f.s, autonomy.BudgetActionAttempts) != "reserved" {
				t.Fatal("the real reservation must stay Reserved")
			}
		})
	}
}

func attemptSettlement(f boundaryFixture, kind guardrails.SettlementKind) engine.AttemptBudgetSettlement {
	return engine.AttemptBudgetSettlement{Owner: f.owner, RunID: string(f.runID), StepID: string(f.stepID), AttemptID: string(f.cmd.AttemptID),
		PlanID: f.cmd.PlanID, PlanDigest: string(f.cmd.PlanDigest), Kind: kind, EvidenceRef: "test:" + string(kind)}
}

type noCharges struct{}

func (noCharges) ResolveAttemptReservation(context.Context, engine.AttemptBudgetRequest) (guardrails.ReservationCommand, error) {
	return guardrails.ReservationCommand{}, errors.New("not used")
}

func TestAttemptBudgetPreDispatchDenialReleasesOnceAndNeverConsumes(t *testing.T) {
	t.Parallel()
	f, _ := newBudgetBoundaryFixture(t)
	ab, err := domainrepo.NewAttemptBudget(f.s.BudgetRepositories(), noCharges{})
	if err != nil {
		t.Fatal(err)
	}
	s := attemptSettlement(f, guardrails.SettlementPreDispatchBlocked)
	s.ProvesNotDispatched = true
	ctx := context.Background()
	if err := ab.SettleAttempt(ctx, s); err != nil {
		t.Fatal(err)
	}
	if got := reservationState(t, f.s, autonomy.BudgetActionAttempts); got != "released" {
		t.Fatalf("state=%s, want released", got)
	}
	n := transitionCount(t, f.s)
	if err := ab.SettleAttempt(ctx, s); err != nil || transitionCount(t, f.s) != n {
		t.Fatalf("replayed release must be a no-op: err=%v transitions %d→%d", err, n, transitionCount(t, f.s))
	}
	if consumedTransitions(t, f.s) != 0 {
		t.Fatal("a pre-dispatch denial must not charge the Budget")
	}
	if res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd); err == nil || res.AuthorizesRunner() {
		t.Fatalf("a released reservation must not open the boundary: %v", err)
	}
}

func TestAttemptBudgetNeverRefundsAfterCommittedBoundary(t *testing.T) {
	t.Parallel()
	f, _ := newBudgetBoundaryFixture(t)
	ctx := context.Background()
	if res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd); err != nil || !res.AuthorizesRunner() {
		t.Fatalf("boundary: %v", err)
	}
	ab, _ := domainrepo.NewAttemptBudget(f.s.BudgetRepositories(), noCharges{})
	for _, kind := range []guardrails.SettlementKind{guardrails.SettlementUnknown, guardrails.SettlementDispatchCommitted, guardrails.SettlementReconciledDispatched} {
		s := attemptSettlement(f, kind)
		if err := ab.SettleAttempt(ctx, s); err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		if got := reservationState(t, f.s, autonomy.BudgetActionAttempts); got != "consumed" {
			t.Fatalf("%s: consumed attempt became %s", kind, got)
		}
	}
	// A pre-dispatch release of a consumed attempt is refused by the state machine: no change.
	s := attemptSettlement(f, guardrails.SettlementPreDispatchBlocked)
	s.ProvesNotDispatched = true
	_ = ab.SettleAttempt(ctx, s)
	if got := reservationState(t, f.s, autonomy.BudgetActionAttempts); got != "consumed" {
		t.Fatalf("consumed attempt was refunded: %s", got)
	}
}

func TestAttemptBudgetRejectsSettlementAgainstAnotherPlan(t *testing.T) {
	t.Parallel()
	f, _ := newBudgetBoundaryFixture(t)
	ab, _ := domainrepo.NewAttemptBudget(f.s.BudgetRepositories(), noCharges{})
	s := attemptSettlement(f, guardrails.SettlementPreDispatchBlocked)
	s.ProvesNotDispatched = true
	s.PlanID = "plan-other"
	if err := ab.SettleAttempt(context.Background(), s); err == nil {
		t.Fatal("a settlement bound to another Plan must be rejected")
	}
	if got := reservationState(t, f.s, autonomy.BudgetActionAttempts); got != "reserved" {
		t.Fatalf("state=%s", got)
	}
}

// reserveRunSlot adds a Run-level concurrent-runs reservation (held dimension) for the fixture Run.
func reserveRunSlot(t *testing.T, f boundaryFixture) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	cmd := pgBudgetAttemptCommand(t, f.s, f.owner, f.runID, f.stepID, "attempt-budget", now)
	rule := cmd.Charges[0].Rule
	rule.ID, rule.Dimension, rule.Window = "concurrent-runs", autonomy.BudgetConcurrentRuns, autonomy.BudgetWindow{Kind: autonomy.BudgetWindowNone}
	cmd.KeyBase.StepID, cmd.KeyBase.AttemptID = "", ""
	cmd.Charges = []guardrails.BudgetCharge{{Rule: rule, Amount: 1}}
	if _, err := f.s.BudgetRepositories().Reserve(context.Background(), cmd); err != nil {
		t.Fatalf("reserve run slot: %v", err)
	}
}

func TestAttemptBudgetHeldUnknownIsReleasedOnlyAfterReliableReconciliation(t *testing.T) {
	t.Parallel()
	f, _ := newBudgetBoundaryFixture(t)
	reserveRunSlot(t, f)
	ctx := context.Background()
	ab, _ := domainrepo.NewAttemptBudget(f.s.BudgetRepositories(), noCharges{})
	if res, err := f.boundry.CommitDispatchBoundary(ctx, f.cmd); err != nil || !res.AuthorizesRunner() {
		t.Fatalf("boundary: %v", err)
	}
	// Ambiguous external outcome: the attempt stays consumed, the Run slot becomes HeldUnknown.
	unknown := attemptSettlement(f, guardrails.SettlementUnknown)
	if err := ab.SettleAttempt(ctx, unknown); err != nil {
		t.Fatal(err)
	}
	if a, c := reservationState(t, f.s, autonomy.BudgetActionAttempts), reservationState(t, f.s, autonomy.BudgetConcurrentRuns); a != "consumed" || c != "held_unknown" {
		t.Fatalf("attempt=%s concurrent=%s, want consumed/held_unknown", a, c)
	}
	n := transitionCount(t, f.s)
	if err := ab.SettleAttempt(ctx, unknown); err != nil || transitionCount(t, f.s) != n {
		t.Fatalf("replayed Unknown must be idempotent: %v", err)
	}
	// A terminal Run without a reliable reconciliation never releases HeldUnknown.
	terminal := attemptSettlement(f, guardrails.SettlementRunTerminal)
	terminal.NoFurtherDispatch = true
	if err := ab.SettleAttempt(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "held_unknown" {
		t.Fatalf("HeldUnknown was released without reconciliation: %s", got)
	}
	// A reliable reconciliation outcome first resolves the unknown, then the terminal Run frees the slot.
	reconciled := attemptSettlement(f, guardrails.SettlementReconciledDispatched)
	reconciled.Reconciled = true
	if err := ab.SettleAttempt(ctx, reconciled); err != nil {
		t.Fatal(err)
	}
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "consumed" {
		t.Fatalf("reconciled slot=%s, want consumed (distinct from held_unknown and released)", got)
	}
	terminal.Reconciled = true
	if err := ab.SettleAttempt(ctx, terminal); err != nil {
		t.Fatal(err)
	}
	if got := reservationState(t, f.s, autonomy.BudgetConcurrentRuns); got != "released" {
		t.Fatalf("slot=%s, want released after reconciliation + terminal Run", got)
	}
	n = transitionCount(t, f.s)
	for _, s := range []engine.AttemptBudgetSettlement{reconciled, terminal} {
		if err := ab.SettleAttempt(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if transitionCount(t, f.s) != n {
		t.Fatal("replayed reconciliation/settlement changed the ledger")
	}
}
