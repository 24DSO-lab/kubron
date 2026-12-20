// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// fakeBudget records every call of the Engine into the Budget lifecycle.
type fakeBudget struct {
	reserveErr error
	settleErr  error
	// mutate lets a test return a reservation that belongs to another Attempt/Action/Plan/tenant.
	mutate   func(*guardrails.ReservationKey)
	reserved []AttemptBudgetRequest
	settled  []AttemptBudgetSettlement
}

func (b *fakeBudget) SettleAttempt(_ context.Context, s AttemptBudgetSettlement) error {
	b.settled = append(b.settled, s)
	return b.settleErr
}

func (b *fakeBudget) ReserveAttempt(_ context.Context, r AttemptBudgetRequest) ([]guardrails.ReservationKey, error) {
	b.reserved = append(b.reserved, r)
	if b.reserveErr != nil {
		return nil, b.reserveErr
	}
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: r.Owner.OrganizationID}
	k := guardrails.ReservationKey{OrganizationID: r.Owner.OrganizationID, Owner: owner, RunOwner: owner,
		Action: autonomy.ActionRef{ID: r.Step.Action.ID, Version: r.Step.Action.Version}, TargetDigest: r.Plan.Digest,
		PlanID: r.Plan.ID, PlanDigest: r.Plan.Digest, RunID: r.Run.ID, StepID: r.Step.ID, AttemptID: r.Attempt.ID,
		BudgetID: "rule-a", BudgetRevision: 1, Dimension: autonomy.BudgetActionAttempts}
	if b.mutate != nil {
		b.mutate(&k)
	}
	return []guardrails.ReservationKey{k}, nil
}



func budgetFixture(t *testing.T, a *fakeAtomic, b *fakeBudget) *fixture {
	t.Helper()
	f := atomicFixture(t, a)
	f.engine.deps.Budget = b
	return f
}

func TestEngineReservesTheExactAttemptBeforeTheBoundary(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	b := &fakeBudget{}
	f := budgetFixture(t, a, b)
	if _, err := f.engine.ExecuteNext(context.Background(), f.request); err != nil {
		t.Fatalf("execute: %v", err)
	}
	if len(b.reserved) != 1 || a.calls != 1 || f.runner.invocations != 1 {
		t.Fatalf("reserved=%d boundary=%d invocations=%d", len(b.reserved), a.calls, f.runner.invocations)
	}
	got, keys := b.reserved[0], a.last.Trust.BudgetKeys
	if got.Attempt.ID == "" || got.Attempt.ID != a.last.AttemptID || got.Step.ID != a.last.StepID || got.Plan.Digest != a.last.PlanDigest {
		t.Fatalf("reservation request is not the dispatching attempt: %+v vs %+v", got, a.last)
	}
	if len(keys) != 1 || keys[0].AttemptID != a.last.AttemptID || keys[0].StepID != a.last.StepID || keys[0].RunID != a.last.RunID {
		t.Fatalf("the boundary must consume exactly the attempt reservation: %+v", keys)
	}
}

func TestEngineBudgetExhaustionBlocksBeforeBoundary(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	b := &fakeBudget{reserveErr: ErrBudgetExhausted}
	f := budgetFixture(t, a, b)
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || a.calls != 0 || f.runner.invocations != 0 || f.repo.step.State != StepBlocked {
		t.Fatalf("exhausted budget: err=%v boundary=%d invocations=%d state=%s", err, a.calls, f.runner.invocations, f.repo.step.State)
	}
	for _, s := range b.settled {
		if s.Kind != guardrails.SettlementPreDispatchBlocked || !s.ProvesNotDispatched {
			t.Fatalf("only a definitive pre-dispatch release is allowed here: %+v", s)
		}
	}
}

func TestEngineRejectsReservationOfAnotherAttempt(t *testing.T) {
	cases := map[string]func(*guardrails.ReservationKey){
		"attempt": func(k *guardrails.ReservationKey) { k.AttemptID = "attempt-other" },
		"step":    func(k *guardrails.ReservationKey) { k.StepID = "step-other" },
		"run":     func(k *guardrails.ReservationKey) { k.RunID = "run-other" },
		"plan":    func(k *guardrails.ReservationKey) { k.PlanID = "plan-other" },
		"digest":  func(k *guardrails.ReservationKey) { k.PlanDigest = "sha256:" + strings.Repeat("0", 64) },
		"tenant": func(k *guardrails.ReservationKey) {
			k.OrganizationID = "org-other"
			k.Owner.OrganizationID, k.RunOwner.OrganizationID = "org-other", "org-other"
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
			b := &fakeBudget{mutate: mutate}
			f := budgetFixture(t, a, b)
			_, err := f.engine.ExecuteNext(context.Background(), f.request)
			if !errors.Is(err, ErrBlocked) || a.calls != 0 || f.runner.invocations != 0 || f.repo.dispatches != 0 {
				t.Fatalf("foreign reservation reached the boundary: err=%v boundary=%d invocations=%d", err, a.calls, f.runner.invocations)
			}
		})
	}
}

func TestEngineRejectsTrustKeysThatDifferFromTheAttemptReservation(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	b := &fakeBudget{}
	f := budgetFixture(t, a, b)
	f.engine.deps.Trust = trustWithKeys{key: guardrails.ReservationKey{OrganizationID: "org-1", PlanID: "p", RunID: "r", StepID: "s", AttemptID: "attempt-other"}}
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || a.calls != 0 || f.runner.invocations != 0 {
		t.Fatalf("trust/reservation mismatch must deny: err=%v boundary=%d", err, a.calls)
	}
}

type trustWithKeys struct{ key guardrails.ReservationKey }

func (t trustWithKeys) ResolveDispatchTrust(context.Context, Claim, Step, Attempt) (DispatchTrust, error) {
	return DispatchTrust{Autonomous: true, BudgetKeys: []guardrails.ReservationKey{t.key}}, nil
}

func TestEngineDefinitiveDenialReleasesWithoutConsuming(t *testing.T) {
	for name, boundaryErr := range map[string]error{"denied": ErrBlocked, "cancelled": ErrCancelled} {
		t.Run(name, func(t *testing.T) {
			a := &fakeAtomic{err: boundaryErr}
			b := &fakeBudget{}
			f := budgetFixture(t, a, b)
			_, _ = f.engine.ExecuteNext(context.Background(), f.request)
			if f.runner.invocations != 0 || len(b.settled) != 1 {
				t.Fatalf("invocations=%d settlements=%+v", f.runner.invocations, b.settled)
			}
			s := b.settled[0]
			if s.Kind != guardrails.SettlementPreDispatchBlocked || !s.ProvesNotDispatched || s.EvidenceRef == "" || s.AttemptID == "" {
				t.Fatalf("release must be an attempt-bound definitive pre-dispatch settlement: %+v", s)
			}
		})
	}
}

func TestEngineFencedOrConflictedBoundaryNeverReleasesTheReservation(t *testing.T) {
	for _, boundaryErr := range []error{ErrFenced, ErrConflict} {
		a := &fakeAtomic{err: boundaryErr}
		b := &fakeBudget{}
		f := budgetFixture(t, a, b)
		_, _ = f.engine.ExecuteNext(context.Background(), f.request)
		if len(b.settled) != 0 || f.runner.invocations != 0 {
			t.Fatalf("%v: a lost lease must leave the reservation untouched: %+v", boundaryErr, b.settled)
		}
	}
}

func TestEngineAmbiguousOutcomeHoldsUnknownAndNeverReleases(t *testing.T) {
	for name, a := range map[string]*fakeAtomic{
		"replay":           {commitFirst: true, kind: AtomicBoundaryReplay},
		"lost commit ack":  {commitFirst: true, err: ErrUnknown},
		"runner ambiguous": nil,
	} {
		t.Run(name, func(t *testing.T) {
			b := &fakeBudget{}
			if a == nil {
				a = &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
			}
			f := budgetFixture(t, a, b)
			if name == "runner ambiguous" {
				f.runner.invokeErr = errors.New("connection reset")
			}
			_, err := f.engine.ExecuteNext(context.Background(), f.request)
			if !errors.Is(err, ErrUnknown) {
				t.Fatalf("want Unknown, got %v", err)
			}
			if len(b.settled) != 1 || b.settled[0].Kind != guardrails.SettlementUnknown {
				t.Fatalf("ambiguous outcome must settle as Unknown only: %+v", b.settled)
			}
			for _, s := range b.settled {
				if s.Kind == guardrails.SettlementPreDispatchBlocked || s.Kind == guardrails.SettlementRunTerminal || s.ProvesNotDispatched || s.NoFurtherDispatch {
					t.Fatalf("held capacity must never be released on Unknown: %+v", s)
				}
			}
		})
	}
}

func TestEngineVerifiedOutcomeSettlesWithoutRefund(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	b := &fakeBudget{}
	f := budgetFixture(t, a, b)
	if _, err := f.engine.ExecuteNext(context.Background(), f.request); err != nil {
		t.Fatal(err)
	}
	if len(b.settled) == 0 || b.settled[0].Kind != guardrails.SettlementDispatchCommitted || b.settled[0].Reconciled {
		t.Fatalf("a verified outcome settles as dispatch_committed: %+v", b.settled)
	}
	for _, s := range b.settled {
		if s.ProvesNotDispatched || s.Kind == guardrails.SettlementPreDispatchBlocked || s.Kind == guardrails.SettlementReconciledNotDispatched {
			t.Fatalf("a dispatched attempt is never refunded: %+v", s)
		}
	}
}

func TestEngineAutonomousPlanWithoutBudgetLifecycleIsBlocked(t *testing.T) {
	f := atomicFixture(t, &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh})
	p := f.repo.plan
	p.Payload = autonomousPayload(p.Payload)
	digest, err := plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	p.Digest = digest
	_, err = f.engine.reserveAttemptBudget(context.Background(), Claim{Plan: p}, Step{}, Attempt{}, DispatchTrust{})
	if !errors.Is(err, ErrBlocked) {
		t.Fatalf("autonomous without Budget must be blocked: %v", err)
	}
}


// TestEngineSettlementErrorIsPropagatedNotSwallowed verifies that settlement failures
// are returned to the caller instead of being silently ignored. A failed settlement must
// not change the execution outcome, but the error must surface so recovery can retry.
func TestEngineSettlementErrorIsPropagatedNotSwallowed(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	b := &fakeBudget{settleErr: errors.New("budget settlement unavailable")}
	f := budgetFixture(t, a, b)
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if err == nil {
		t.Fatal("settlement error was swallowed, expected error")
	}
	if !strings.Contains(err.Error(), "budget settlement unavailable") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestEngineReleaseUndispatchedBudgetPropagatesSettlementError verifies that a
// SettlementPreDispatchBlocked failure is surfaced to the boundary caller.
func TestEngineReleaseUndispatchedBudgetPropagatesSettlementError(t *testing.T) {
	a := &fakeAtomic{commitFirst: false, kind: AtomicBoundaryFresh}
	b := &fakeBudget{settleErr: errors.New("pre-dispatch release failed")}
	f := budgetFixture(t, a, b)
	claim := Claim{Plan: f.repo.plan, Run: Run{ID: f.request.RunID, Owner: f.request.Owner}, Step: f.repo.step}
	step := f.repo.step
	attempt := Attempt{ID: "attempt-1"}
	err := f.engine.releaseUndispatchedBudget(context.Background(), claim, step, attempt.ID, "test_reason")
	if err == nil {
		t.Fatal("releaseUndispatchedBudget did not propagate settlement error")
	}
}

// TestEngineHoldUnknownBudgetPropagatesSettlementError verifies that a
// SettlementUnknown failure is surfaced to the unknown-path caller.
func TestEngineHoldUnknownBudgetPropagatesSettlementError(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	b := &fakeBudget{settleErr: errors.New("hold unknown failed")}
	f := budgetFixture(t, a, b)
	claim := Claim{Plan: f.repo.plan, Run: Run{ID: f.request.RunID, Owner: f.request.Owner}, Step: f.repo.step}
	step := f.repo.step
	step.LastAttemptID = "attempt-1"
	err := f.engine.holdUnknownBudget(context.Background(), claim, step, "test_reason")
	if err == nil {
		t.Fatal("holdUnknownBudget did not propagate settlement error")
	}
}

// TestEngineSettleVerifiedBudgetPropagatesSettlementError verifies that a verified
// outcome settlement failure is surfaced to the outcome-path caller.
func TestEngineSettleVerifiedBudgetPropagatesSettlementError(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	b := &fakeBudget{settleErr: errors.New("verified settlement failed")}
	f := budgetFixture(t, a, b)
	claim := Claim{Plan: f.repo.plan, Run: Run{ID: f.request.RunID, Owner: f.request.Owner}, Step: f.repo.step}
	step := f.repo.step
	step.LastAttemptID = "attempt-1"
	err := f.engine.settleVerifiedBudget(context.Background(), claim, step, false)
	if err == nil {
		t.Fatal("settleVerifiedBudget did not propagate settlement error")
	}
}
