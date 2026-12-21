// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/run/worker"
)

// flakyLedger injects a transient failure into every settlement while armed. Reads and reservations
// always reach the real PostgreSQL Budget ledger.
type flakyLedger struct {
	domainrepo.BudgetLedger
	failSettle  atomic.Bool
	failUnknown atomic.Bool
	failures    atomic.Int32
}

func (l *flakyLedger) SettleAtDatabaseTime(ctx context.Context, cmd guardrails.SettlementCommand) (guardrails.ReservationReceipt, error) {
	if l.failSettle.Load() || (l.failUnknown.Load() && cmd.Kind == guardrails.SettlementUnknown) {
		l.failures.Add(1)
		return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
	}
	return l.BudgetLedger.SettleAtDatabaseTime(ctx, cmd)
}

func newFlakyRig(t *testing.T) (*e2eRig, *flakyLedger) {
	t.Helper()
	flaky := &flakyLedger{}
	rig := newE2ERigWrapped(t, nil, func(l domainrepo.BudgetLedger) domainrepo.BudgetLedger {
		flaky.BudgetLedger = l
		return flaky
	})
	return rig, flaky
}

func runStateOf(t *testing.T, s *Store, runID string) string {
	t.Helper()
	var state string
	if err := s.pool.QueryRow(context.Background(), `SELECT state FROM durable_runs WHERE run_id=$1`, runID).Scan(&state); err != nil {
		t.Fatal(err)
	}
	return state
}

func listsRun(t *testing.T, runs *RunRepository, runID string) bool {
	t.Helper()
	refs, _, err := runs.ListWork(context.Background(), run.WorkCursor{}, 500)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range refs {
		if string(r.RunID) == runID {
			return true
		}
	}
	return false
}

// restart models a new process: a new connection, new repositories, Engine and Budget adapter with a
// healthy ledger, and a worker Supervisor driven by the existing durable work source.
func (r *e2eRig) restart(t *testing.T) (*e2eStack, *worker.Supervisor) {
	t.Helper()
	second := openSecondStore(t)
	second.orgID = r.s.orgID
	st := buildE2EStack(t, second, r.owner, r.facts, r.adapter, nil, nil)
	sup, err := worker.New(worker.Config{Executor: st.eng, Inspector: st.repo, Source: st.runs, WorkerID: "worker-restarted",
		PollInterval: 50 * time.Millisecond, LeaseDuration: 30 * time.Second, RecoveryLease: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return st, sup
}

func waitSlot(t *testing.T, s *Store, want string) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if reservationState(t, s, autonomy.BudgetConcurrentRuns) == want {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("the concurrent-run slot did not reach %q: %s", want, reservationState(t, s, autonomy.BudgetConcurrentRuns))
}

// slotUsage is the capacity the concurrent-run rule currently accounts for (used + reserved).
func slotUsage(t *testing.T, r *e2eRig) int64 {
	t.Helper()
	var n int64
	if err := r.s.pool.QueryRow(context.Background(), `SELECT COALESCE(sum(used_amount+reserved_amount),0) FROM autonomy_budget_usage WHERE dimension='concurrent_runs'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// P4: a transient settlement failure after the Step outcome is final, followed by a process stop.
func TestE2ESettlementFailureAfterFinalOutcomeIsRepeatedByRestartRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, flaky := newFlakyRig(t)

	// 1-2. The Step reaches its final outcome; every settlement fails transiently.
	flaky.failSettle.Store(true)
	if _, err := rig.eng.ExecuteNext(ctx, rig.request("worker-1", 30*time.Second)); err == nil {
		t.Fatal("a failed settlement must be reported, not swallowed")
	}
	if st := rig.step(t); st.State != engine.StepSucceeded {
		t.Fatalf("the settlement failure must not change the final outcome: %s", st.State)
	}
	if rig.adapter.dispatches.Load() != 1 {
		t.Fatalf("dispatches=%d, want 1", rig.adapter.dispatches.Load())
	}
	// The aggregate follows the durable Step states; the terminal release fails as well.
	if _, err := rig.repo.AdvanceRun(ctx, rig.owner, rig.runID); err == nil {
		t.Fatal("the failed terminal settlement must be reported")
	}
	if got := runStateOf(t, rig.s, rig.runID); got != "succeeded" {
		t.Fatalf("run state %s, want succeeded", got)
	}
	if _, slot := rig.states(t); slot != "reserved" {
		t.Fatalf("a failed settlement must leave the slot held, got %s", slot)
	}
	if flaky.failures.Load() == 0 {
		t.Fatal("no failure was injected")
	}
	if n := slotUsage(t, rig); n != 1 {
		t.Fatalf("capacity must stay held while the settlement is pending: usage=%d", n)
	}
	calls := rig.adapter.runnerCalls()
	consumed := consumedTransitions(t, rig.s)

	// 3-4. The process stops. A terminal Run is only visible to the supervisor through the durable ledger.
	st2, sup := rig.restart(t)
	if !listsRun(t, st2.runs, rig.runID) {
		t.Fatal("a terminal Run with an unreleased slot must be listed as work after a restart")
	}

	// 5-6. The existing supervisor/recovery path repeats the settlement.
	if err := sup.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitSlot(t, rig.s, "released")
	if err := sup.Stop(ctx); err != nil {
		t.Fatal(err)
	}

	attempt, slot := rig.states(t)
	if attempt != "consumed" || slot != "released" {
		t.Fatalf("attempt=%s slot=%s, want consumed (never refunded) / released", attempt, slot)
	}
	if got := runStateOf(t, rig.s, rig.runID); got != "succeeded" {
		t.Fatalf("run state %s, want succeeded", got)
	}
	if st := rig.step(t); st.State != engine.StepSucceeded {
		t.Fatalf("step state %s", st.State)
	}
	if rig.adapter.runnerCalls() != calls || rig.adapter.dispatches.Load() != 1 || rig.crash.calls.Load() != 1 {
		t.Fatalf("recovery touched the Runner or the dispatch boundary: runner=%d (was %d) dispatches=%d boundary=%d",
			rig.adapter.runnerCalls(), calls, rig.adapter.dispatches.Load(), rig.crash.calls.Load())
	}
	if consumedTransitions(t, rig.s) != consumed {
		t.Fatal("recovery charged the Budget again")
	}
	if listsRun(t, st2.runs, rig.runID) {
		t.Fatal("the Run must leave the work list once its reservation is released")
	}
	if n := slotUsage(t, rig); n != 0 {
		t.Fatalf("capacity must be free after the settlement: usage=%d", n)
	}
	// Repeated settlement is idempotent.
	before := transitionCount(t, rig.s)
	for i := 0; i < 3; i++ {
		if _, err := st2.repo.AdvanceRun(ctx, rig.owner, rig.runID); err != nil {
			t.Fatal(err)
		}
	}
	if transitionCount(t, rig.s) != before {
		t.Fatal("repeated settlement changed the ledger")
	}
}

// P3: a HeldUnknown slot whose outcome was reconciled, with a failing first settlement.
func TestE2EHeldUnknownIsReleasedAfterConfirmedReconciliationDespiteSettlementFailure(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, flaky := newFlakyRig(t)

	// The worker dies right after the dispatch boundary: the outcome is unknown.
	rig.crash.armed.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = rig.eng.ExecuteNext(ctx, rig.request("worker-crashed", 1500*time.Millisecond))
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("worker did not reach the dispatch boundary")
	}
	rig.crash.armed.Store(false)
	st := rig.step(t)
	time.Sleep(time.Until(st.Lease.ExpiresAt) + 200*time.Millisecond)

	// An ambiguous provider answer: Step Unknown, slot HeldUnknown.
	rig.adapter.definitive.Store(false)
	if _, err := rig.eng.ReconcileStep(ctx, rig.owner, rig.runID, rig.stepID, "worker-recovery-1", 30*time.Second); !errors.Is(err, engine.ErrUnknown) {
		t.Fatalf("want unknown, got %v", err)
	}
	if attempt, slot := rig.states(t); attempt != "consumed" || slot != "held_unknown" {
		t.Fatalf("attempt=%s slot=%s, want consumed/held_unknown", attempt, slot)
	}

	// Reconciliation establishes the final outcome, but the settlement fails.
	flaky.failSettle.Store(true)
	rig.adapter.definitive.Store(true)
	if _, err := rig.eng.ReconcileStep(ctx, rig.owner, rig.runID, rig.stepID, "worker-recovery-2", 30*time.Second); err == nil {
		t.Fatal("the failed settlement must be reported")
	}
	if got := rig.step(t); got.State != engine.StepSucceeded {
		t.Fatalf("reconciled Step state %s, want succeeded", got.State)
	}
	if _, err := rig.repo.AdvanceRun(ctx, rig.owner, rig.runID); err == nil {
		t.Fatal("the failed terminal settlement must be reported")
	}
	if got := runStateOf(t, rig.s, rig.runID); got != "succeeded" {
		t.Fatalf("run state %s, want succeeded", got)
	}
	// Not released while the settlement keeps failing: capacity is neither lost nor freed early.
	if attempt, slot := rig.states(t); attempt != "consumed" || slot != "held_unknown" {
		t.Fatalf("attempt=%s slot=%s, want consumed/held_unknown", attempt, slot)
	}
	if n := slotUsage(t, rig); n != 1 {
		t.Fatalf("a HeldUnknown slot must keep its capacity: usage=%d", n)
	}
	calls, dispatches := rig.adapter.runnerCalls(), rig.adapter.dispatches.Load()

	// Restart: the existing recovery path finishes the reservation from the durable evidence.
	st2, sup := rig.restart(t)
	if !listsRun(t, st2.runs, rig.runID) {
		t.Fatal("a terminal Run with a HeldUnknown slot must be listed as work")
	}
	if err := sup.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitSlot(t, rig.s, "released")
	if err := sup.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if attempt, slot := rig.states(t); attempt != "consumed" || slot != "released" {
		t.Fatalf("attempt=%s slot=%s, want consumed/released", attempt, slot)
	}
	if rig.adapter.dispatches.Load() != dispatches || dispatches != 0 || rig.adapter.runnerCalls() != calls {
		t.Fatalf("recovery dispatched or invoked the Runner: dispatches=%d runner=%d (was %d)", rig.adapter.dispatches.Load(), rig.adapter.runnerCalls(), calls)
	}
	if n := slotUsage(t, rig); n != 0 {
		t.Fatalf("capacity must be free after the settlement: usage=%d", n)
	}
}

// A Run that is not terminal never releases its slot, whatever the settlement state of its Steps.
func TestE2EUnknownRunIsNeverListedForTerminalSettlementAndKeepsItsSlot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, _ := newFlakyRig(t)
	rig.crash.armed.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = rig.eng.ExecuteNext(ctx, rig.request("worker-crashed", 1500*time.Millisecond))
	}()
	<-done
	rig.crash.armed.Store(false)
	time.Sleep(time.Until(rig.step(t).Lease.ExpiresAt) + 200*time.Millisecond)
	rig.adapter.definitive.Store(false)
	if _, err := rig.eng.ReconcileStep(ctx, rig.owner, rig.runID, rig.stepID, "worker-recovery", 30*time.Second); !errors.Is(err, engine.ErrUnknown) {
		t.Fatalf("want unknown, got %v", err)
	}
	if _, err := rig.repo.AdvanceRun(ctx, rig.owner, rig.runID); err != nil {
		t.Fatal(err)
	}
	if _, slot := rig.states(t); slot != "held_unknown" {
		t.Fatalf("an unresolved outcome must keep the slot HeldUnknown: %s", slot)
	}
}

// P2: failure to persist HeldUnknown must not make a still-Reserved Run slot releasable.
func TestE2EUnknownSettlementFailureKeepsReservedCapacityUntilDefinitiveReconciliation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	rig, flaky := newFlakyRig(t)

	// The worker stops immediately after the durable dispatch boundary.
	rig.crash.armed.Store(true)
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = rig.eng.ExecuteNext(ctx, rig.request("worker-crashed", 1500*time.Millisecond))
	}()
	select {
	case <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("worker did not reach the dispatch boundary")
	}
	rig.crash.armed.Store(false)
	st := rig.step(t)
	time.Sleep(time.Until(st.Lease.ExpiresAt) + 200*time.Millisecond)

	// Reconciliation is ambiguous and the SettlementUnknown write fails. The row stays Reserved.
	flaky.failUnknown.Store(true)
	rig.adapter.definitive.Store(false)
	if _, err := rig.eng.ReconcileStep(ctx, rig.owner, rig.runID, rig.stepID, "worker-recovery-1", 30*time.Second); !errors.Is(err, guardrails.ErrUnavailable) {
		t.Fatalf("want the injected SettlementUnknown failure, got %v", err)
	}
	flaky.failUnknown.Store(false)
	if attempt, slot := rig.states(t); attempt != "consumed" || slot != "reserved" {
		t.Fatalf("attempt=%s slot=%s, want consumed/reserved after failed SettlementUnknown", attempt, slot)
	}

	// Terminal aggregation must not interpret Reserved as proof of no dispatch.
	if _, err := rig.repo.AdvanceRun(ctx, rig.owner, rig.runID); err != nil {
		t.Fatalf("an Unknown terminal Run must remain safely pending without definitive evidence: %v", err)
	}
	if got := runStateOf(t, rig.s, rig.runID); got != "unknown" {
		t.Fatalf("run state %s, want unknown", got)
	}
	if _, slot := rig.states(t); slot != "reserved" {
		t.Fatalf("recovery released a Reserved slot without evidence: %s", slot)
	}
	if n := slotUsage(t, rig); n != 1 {
		t.Fatalf("unknown dispatch must retain capacity: usage=%d", n)
	}
	// The ambiguous reconciliation above already called ReconcileFresh once. The restart must
	// call it once more to obtain definitive evidence, but must never Observe, Dispatch or Verify again.
	observes, dispatches, verifies := rig.adapter.observes.Load(), rig.adapter.dispatches.Load(), rig.adapter.verifies.Load()
	reconciles := rig.adapter.reconciles.Load()

	// Definitive reconciliation resolves the same durable Step; only then may terminal recovery release.
	rig.adapter.definitive.Store(true)
	_, sup := rig.restart(t)
	if err := sup.Start(ctx); err != nil {
		t.Fatal(err)
	}
	waitSlot(t, rig.s, "released")
	if err := sup.Stop(ctx); err != nil {
		t.Fatal(err)
	}
	if attempt, slot := rig.states(t); attempt != "consumed" || slot != "released" {
		t.Fatalf("attempt=%s slot=%s, want consumed/released after reconciliation", attempt, slot)
	}
	if got := rig.step(t); got.State != engine.StepSucceeded {
		t.Fatalf("reconciled Step state %s, want succeeded", got.State)
	}
	if rig.adapter.observes.Load() != observes || rig.adapter.dispatches.Load() != dispatches ||
		dispatches != 0 || rig.adapter.verifies.Load() != verifies || rig.adapter.reconciles.Load() != reconciles+1 {
		t.Fatalf("recovery must reconcile once without re-running execution: observe=%d (was %d) dispatch=%d (was %d) verify=%d (was %d) reconcile=%d (was %d)",
			rig.adapter.observes.Load(), observes, rig.adapter.dispatches.Load(), dispatches,
			rig.adapter.verifies.Load(), verifies, rig.adapter.reconciles.Load(), reconciles)
	}
	if n := slotUsage(t, rig); n != 0 {
		t.Fatalf("capacity must be free after definitive reconciliation: usage=%d", n)
	}
}
