// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// ---- fixtures -------------------------------------------------------------------------

type budgetEnv struct {
	s      *Store
	repo   *BudgetRepositories
	owner  runDomain.OwnerScope
	run    runDomain.RunID
	step   runDomain.StepID
	now    time.Time
	attemp guardrails.ReservationCommand
}

func newBudgetEnv(t *testing.T) *budgetEnv {
	t.Helper()
	s := newTestStore(t, keyString("budget-atomicity"))
	applyBudgetProposal(t, s)
	owner, runID, stepID := insertRunFixture(t, s)
	now := time.Now().UTC().Truncate(time.Microsecond)
	return &budgetEnv{s: s, repo: s.BudgetRepositories(), owner: owner, run: runID, step: stepID, now: now,
		attemp: pgBudgetAttemptCommand(t, owner, runID, stepID, "attempt-1", now)}
}

// attempts returns an Action-attempt command over the named budget with the given limit.
func (e *budgetEnv) attempts(t *testing.T, budgetID string, limit uint64, attemptID string) guardrails.ReservationCommand {
	t.Helper()
	cmd := e.attemp
	cmd.KeyBase.AttemptID = attemptID
	cmd.Charges = []guardrails.BudgetCharge{e.attemptCharge(t, budgetID, limit)}
	return cmd
}

func (e *budgetEnv) attemptCharge(t *testing.T, budgetID string, limit uint64) guardrails.BudgetCharge {
	t.Helper()
	rule := e.attemp.Charges[0].Rule
	rule.ID, rule.Limit = budgetID, limit
	w, err := guardrails.ResolveBudgetWindow(rule, e.now)
	if err != nil {
		t.Fatal(err)
	}
	return guardrails.BudgetCharge{Rule: rule, Amount: 1, Window: w}
}

func (e *budgetEnv) concurrent(t *testing.T, budgetID string, limit uint64) guardrails.ReservationCommand {
	t.Helper()
	cmd := e.attemp
	cmd.KeyBase.StepID, cmd.KeyBase.AttemptID = "", ""
	rule := cmd.Charges[0].Rule
	rule.ID, rule.Dimension, rule.Limit = budgetID, autonomy.BudgetConcurrentRuns, limit
	rule.Window = autonomy.BudgetWindow{Kind: autonomy.BudgetWindowNone}
	cmd.Charges = []guardrails.BudgetCharge{{Rule: rule, Amount: 1}}
	return cmd
}

func keysOf(r guardrails.ReservationReceipt) []guardrails.ReservationKey {
	keys := make([]guardrails.ReservationKey, len(r.Reservations))
	for i, res := range r.Reservations {
		keys[i] = res.Key
	}
	return keys
}

// ---- observation ------------------------------------------------------------------------

// ledgerState is a deterministic dump of every ledger table. Two equal dumps mean no
// counter, reservation, transition, target or frequency row differs.
func (e *budgetEnv) ledgerState(t *testing.T) string {
	t.Helper()
	rows, err := e.s.pool.Query(context.Background(), `
SELECT 'usage|'||owner_scope_key||'|'||budget_id||'|'||dimension||'|used='||used_amount||'|reserved='||reserved_amount FROM autonomy_budget_usage
UNION ALL SELECT 'reservation|'||reservation_key||'|'||state||'|charged='||charged FROM autonomy_budget_reservations
UNION ALL SELECT 'transition|'||reservation_id||'|'||from_state||'>'||to_state||'|'||reason_code FROM autonomy_budget_transitions
UNION ALL SELECT 'target|'||budget_id||'|'||target_digest FROM autonomy_budget_targets
UNION ALL SELECT 'frequency|'||budget_id||'|'||frequency_key FROM autonomy_budget_frequency
ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var l string
		if err := rows.Scan(&l); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, l)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

func (e *budgetEnv) counters(t *testing.T, budgetID string) (used, reserved int64) {
	t.Helper()
	err := e.s.pool.QueryRow(context.Background(), `SELECT used_amount,reserved_amount FROM autonomy_budget_usage WHERE budget_id=$1`, budgetID).Scan(&used, &reserved)
	if err != nil {
		t.Fatalf("usage row for %s: %v", budgetID, err)
	}
	return used, reserved
}

func (e *budgetEnv) count(t *testing.T, table string) int {
	t.Helper()
	var n int
	if err := e.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (e *budgetEnv) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := e.s.pool.Exec(context.Background(), sql); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// ---- fault injection (real PostgreSQL triggers) ------------------------------------------------

// faultOnUsageUpdate installs a BEFORE UPDATE trigger on autonomy_budget_usage. mode "skip"
// returns NULL, which makes PostgreSQL silently skip the row: the UPDATE succeeds with
// zero rows affected, the exact shape a bare error check cannot see. mode "error" raises.
// An empty budgetID matches every budget.
func (e *budgetEnv) faultOnUsageUpdate(t *testing.T, budgetID, mode string) {
	t.Helper()
	e.exec(t, `CREATE OR REPLACE FUNCTION test_usage_fault() RETURNS trigger AS $$
BEGIN
  IF TG_ARGV[0] = '' OR NEW.budget_id = TG_ARGV[0] THEN
    IF TG_ARGV[1] = 'skip' THEN RETURN NULL; END IF;
    RAISE EXCEPTION 'injected usage fault';
  END IF;
  RETURN NEW;
END $$ LANGUAGE plpgsql;
DROP TRIGGER IF EXISTS test_usage_fault ON autonomy_budget_usage;
CREATE TRIGGER test_usage_fault BEFORE UPDATE ON autonomy_budget_usage FOR EACH ROW EXECUTE FUNCTION test_usage_fault('`+budgetID+`','`+mode+`')`)
}

func (e *budgetEnv) clearUsageFault(t *testing.T) {
	t.Helper()
	e.exec(t, `DROP TRIGGER IF EXISTS test_usage_fault ON autonomy_budget_usage`)
}

// ---- RowsAffected helper contract (no database) ---------------------------------------------

func TestExactlyOneRowHelpers(t *testing.T) {
	boom := errors.New("boom")
	for _, tc := range []struct {
		name string
		tag  string
		err  error
		fn   func(pgconn.CommandTag, error) error
		ok   bool
	}{
		{"update 1", "UPDATE 1", nil, exactlyOneUpdate, true},
		{"update 0", "UPDATE 0", nil, exactlyOneUpdate, false},
		{"update 2", "UPDATE 2", nil, exactlyOneUpdate, false},
		{"update error", "UPDATE 1", boom, exactlyOneUpdate, false},
		{"update wrong command", "INSERT 0 1", nil, exactlyOneUpdate, false},
		{"update select tag", "SELECT 1", nil, exactlyOneUpdate, false},
		{"insert 1", "INSERT 0 1", nil, exactlyOneInsert, true},
		{"insert 0", "INSERT 0 0", nil, exactlyOneInsert, false},
		{"insert 2", "INSERT 0 2", nil, exactlyOneInsert, false},
		{"insert error", "INSERT 0 1", boom, exactlyOneInsert, false},
		{"insert wrong command", "UPDATE 1", nil, exactlyOneInsert, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.fn(pgconn.NewCommandTag(tc.tag), tc.err)
			if tc.ok && err != nil {
				t.Fatalf("unexpected error %v", err)
			}
			if !tc.ok && !errors.Is(err, guardrails.ErrUnavailable) {
				t.Fatalf("got %v, want ErrUnavailable (fail closed)", err)
			}
		})
	}
}

// ---- missing usage row ---------------------------------------------------------------------

func TestPostgresReserveFailsClosedWhenUsageRowIsMissing(t *testing.T) {
	e := newBudgetEnv(t)
	// Suppress the window-row INSERT so the locked SELECT that follows finds no row.
	e.exec(t, `CREATE FUNCTION test_skip_insert() RETURNS trigger AS $$ BEGIN RETURN NULL; END $$ LANGUAGE plpgsql;
CREATE TRIGGER test_skip_insert BEFORE INSERT ON autonomy_budget_usage FOR EACH ROW EXECUTE FUNCTION test_skip_insert()`)
	before := e.ledgerState(t)
	cmd := e.attempts(t, "action-attempts", 3, "attempt-1")

	if _, err := e.repo.Reserve(context.Background(), cmd); !errors.Is(err, guardrails.ErrUnavailable) {
		t.Fatalf("Reserve with no usage row: got %v, want ErrUnavailable", err)
	}
	if got := e.ledgerState(t); got != before {
		t.Fatalf("failed Reserve left state behind:\n%s", got)
	}

	// A caller that logs the error and still commits must not persist the half-written
	// reservation row and transition that were inserted before the counter step.
	tx, err := e.s.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.repo.ReserveInTransaction(context.Background(), tx, cmd); !errors.Is(err, guardrails.ErrUnavailable) {
		t.Fatalf("ReserveInTransaction: got %v, want ErrUnavailable", err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatalf("the caller's transaction must stay usable after a failed call: %v", err)
	}
	if got := e.ledgerState(t); got != before {
		t.Fatalf("committed caller transaction persisted partial state:\n%s", got)
	}

	e.exec(t, `DROP TRIGGER test_skip_insert ON autonomy_budget_usage`)
	if _, err := e.repo.Reserve(context.Background(), cmd); err != nil {
		t.Fatalf("Reserve after the fault was removed: %v", err)
	}
	if used, reserved := e.counters(t, "action-attempts"); used != 0 || reserved != 1 {
		t.Fatalf("counters used=%d reserved=%d, want 0/1", used, reserved)
	}
}

func TestPostgresSettleFailsClosedWhenUsageRowIsMissingOrUnderflows(t *testing.T) {
	for name, tamper := range map[string]string{
		"usage row deleted":               `DELETE FROM autonomy_budget_usage`,
		"reserved counter too low":        `UPDATE autonomy_budget_usage SET reserved_amount=0`,
		"usage row is for another window": `UPDATE autonomy_budget_usage SET window_end=window_end+interval '1 second', window_start=window_start-interval '1 second'`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newBudgetEnv(t)
			receipt, err := e.repo.Reserve(context.Background(), e.attempts(t, "action-attempts", 3, "attempt-1"))
			if err != nil {
				t.Fatal(err)
			}
			e.exec(t, tamper)
			before := e.ledgerState(t)
			for _, kind := range []guardrails.SettlementCommand{
				{Keys: keysOf(receipt), Kind: guardrails.SettlementDispatchCommitted, At: e.now.Add(time.Second), EvidenceRef: "boundary"},
				{Keys: keysOf(receipt), Kind: guardrails.SettlementPreDispatchBlocked, At: e.now.Add(time.Second), EvidenceRef: "proof", ProvesNotDispatched: true},
			} {
				if _, err := e.repo.Settle(context.Background(), kind); !errors.Is(err, guardrails.ErrUnavailable) {
					t.Fatalf("%s: got %v, want ErrUnavailable", kind.Kind, err)
				}
				if got := e.ledgerState(t); got != before {
					t.Fatalf("%s: failed settlement changed the ledger:\n%s\n--- before ---\n%s", kind.Kind, got, before)
				}
			}
		})
	}
}

// ---- conditional UPDATE that touches no row ----------------------------------------------------

func TestPostgresReserveRejectsCounterUpdateThatChangesNoRow(t *testing.T) {
	e := newBudgetEnv(t)
	e.faultOnUsageUpdate(t, "", "skip")
	before := e.ledgerState(t)
	cmd := e.attempts(t, "action-attempts", 3, "attempt-1")

	// Without a RowsAffected check this succeeded: the reservation row was written
	// while the usage counter silently stayed at zero, so the budget was never charged.
	if _, err := e.repo.Reserve(context.Background(), cmd); !errors.Is(err, guardrails.ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
	if got := e.ledgerState(t); got != before {
		t.Fatalf("zero-row counter update left state behind:\n%s", got)
	}

	e.clearUsageFault(t)
	if _, err := e.repo.Reserve(context.Background(), cmd); err != nil {
		t.Fatal(err)
	}
	if used, reserved := e.counters(t, "action-attempts"); used != 0 || reserved != 1 {
		t.Fatalf("counters used=%d reserved=%d, want 0/1", used, reserved)
	}
}

func TestPostgresSettleRejectsCounterUpdateThatChangesNoRow(t *testing.T) {
	e := newBudgetEnv(t)
	receipt, err := e.repo.Reserve(context.Background(), e.attempts(t, "action-attempts", 3, "attempt-1"))
	if err != nil {
		t.Fatal(err)
	}
	before := e.ledgerState(t)
	e.faultOnUsageUpdate(t, "", "skip")
	settle := guardrails.SettlementCommand{Keys: keysOf(receipt), Kind: guardrails.SettlementDispatchCommitted, At: e.now.Add(time.Second), EvidenceRef: "boundary"}
	if _, err := e.repo.Settle(context.Background(), settle); !errors.Is(err, guardrails.ErrUnavailable) {
		t.Fatalf("got %v, want ErrUnavailable", err)
	}
	if got := e.ledgerState(t); got != before {
		t.Fatalf("reservation moved to consumed while the counter did not:\n%s", got)
	}
	e.clearUsageFault(t)
	if _, err := e.repo.Settle(context.Background(), settle); err != nil {
		t.Fatal(err)
	}
	if used, reserved := e.counters(t, "action-attempts"); used != 1 || reserved != 0 {
		t.Fatalf("counters used=%d reserved=%d, want 1/0", used, reserved)
	}
}

// ---- failure after an earlier successful UPDATE -------------------------------------------------

func TestPostgresMultiChargeFailureRollsBackEarlierSuccessfulUpdates(t *testing.T) {
	for _, mode := range []string{"skip", "error"} { // zero rows affected, and a SQL error
		t.Run("reserve/"+mode, func(t *testing.T) {
			e := newBudgetEnv(t)
			cmd := e.attempts(t, "budget-a", 3, "attempt-1")
			cmd.Charges = append(cmd.Charges, e.attemptCharge(t, "budget-b", 3))
			// budget-a sorts first and its counter UPDATE succeeds; budget-b's then fails.
			e.faultOnUsageUpdate(t, "budget-b", mode)
			before := e.ledgerState(t)
			if _, err := e.repo.Reserve(context.Background(), cmd); !errors.Is(err, guardrails.ErrUnavailable) {
				t.Fatalf("got %v, want ErrUnavailable", err)
			}
			if got := e.ledgerState(t); got != before {
				t.Fatalf("budget-a kept its charge although budget-b failed:\n%s", got)
			}
			if e.count(t, "autonomy_budget_reservations") != 0 || e.count(t, "autonomy_budget_transitions") != 0 {
				t.Fatal("reservation or transition rows survived the rollback")
			}
			e.clearUsageFault(t)
			if _, err := e.repo.Reserve(context.Background(), cmd); err != nil {
				t.Fatal(err)
			}
			for _, b := range []string{"budget-a", "budget-b"} {
				if used, reserved := e.counters(t, b); used != 0 || reserved != 1 {
					t.Fatalf("%s used=%d reserved=%d, want 0/1", b, used, reserved)
				}
			}
		})
		t.Run("settle/"+mode, func(t *testing.T) {
			e := newBudgetEnv(t)
			cmd := e.attempts(t, "budget-a", 3, "attempt-1")
			cmd.Charges = append(cmd.Charges, e.attemptCharge(t, "budget-b", 3))
			receipt, err := e.repo.Reserve(context.Background(), cmd)
			if err != nil {
				t.Fatal(err)
			}
			before := e.ledgerState(t)
			e.faultOnUsageUpdate(t, "budget-b", mode)
			settle := guardrails.SettlementCommand{Keys: keysOf(receipt), Kind: guardrails.SettlementDispatchCommitted, At: e.now.Add(time.Second), EvidenceRef: "boundary"}
			if _, err := e.repo.Settle(context.Background(), settle); !errors.Is(err, guardrails.ErrUnavailable) {
				t.Fatalf("got %v, want ErrUnavailable", err)
			}
			if got := e.ledgerState(t); got != before {
				t.Fatalf("budget-a was consumed although budget-b failed:\n%s", got)
			}
			e.clearUsageFault(t)
			if _, err := e.repo.Settle(context.Background(), settle); err != nil {
				t.Fatal(err)
			}
			for _, b := range []string{"budget-a", "budget-b"} {
				if used, reserved := e.counters(t, b); used != 1 || reserved != 0 {
					t.Fatalf("%s used=%d reserved=%d, want 1/0", b, used, reserved)
				}
			}
		})
	}
}

// ---- idempotency -----------------------------------------------------------------------

func TestPostgresIdempotentReserveDoesNotChargeTwice(t *testing.T) {
	e := newBudgetEnv(t)
	cmd := e.attempts(t, "action-attempts", 3, "attempt-1")
	first, err := e.repo.Reserve(context.Background(), cmd)
	if err != nil || first.Replayed {
		t.Fatalf("first reserve: %+v %v", first, err)
	}
	after := e.ledgerState(t)
	for i := 0; i < 3; i++ {
		replay, err := e.repo.Reserve(context.Background(), cmd)
		if err != nil || !replay.Replayed || len(replay.Reservations) != 1 || replay.Reservations[0].ID != first.Reservations[0].ID {
			t.Fatalf("replay %d: %+v %v", i, replay, err)
		}
	}
	if got := e.ledgerState(t); got != after {
		t.Fatalf("replays changed the ledger:\n%s", got)
	}
	if used, reserved := e.counters(t, "action-attempts"); used != 0 || reserved != 1 {
		t.Fatalf("counters used=%d reserved=%d, want 0/1", used, reserved)
	}
	// Same idempotency key with a different amount, action or target is a conflict, never a second charge.
	conflict := cmd
	conflict.Action.Version++
	if _, err := e.repo.Reserve(context.Background(), conflict); !errors.Is(err, guardrails.ErrConflict) {
		t.Fatalf("same key, different action: got %v, want ErrConflict", err)
	}
	if got := e.ledgerState(t); got != after {
		t.Fatal("conflicting replay changed the ledger")
	}
}

func TestPostgresSettlementTransitionsAreIdempotentAndNeverRefundAfterBoundary(t *testing.T) {
	type step = guardrails.SettlementKind
	const (
		blocked  = guardrails.SettlementPreDispatchBlocked
		commit   = guardrails.SettlementDispatchCommitted
		unknown  = guardrails.SettlementUnknown
		recDisp  = guardrails.SettlementReconciledDispatched
		recNot   = guardrails.SettlementReconciledNotDispatched
		terminal = guardrails.SettlementRunTerminal
	)
	for _, tc := range []struct {
		name                   string
		concurrent             bool
		steps                  []step
		state                  guardrails.ReservationState
		wantUsed, wantReserved int64
	}{
		{"blocked twice", false, []step{blocked, blocked}, guardrails.ReservationReleased, 0, 0},
		{"released stays released after commit", false, []step{blocked, commit}, guardrails.ReservationReleased, 0, 0},
		{"released stays released after unknown", false, []step{blocked, unknown}, guardrails.ReservationReleased, 0, 0},
		{"commit twice", false, []step{commit, commit}, guardrails.ReservationConsumed, 1, 0},
		{"no refund after commit", false, []step{commit, blocked}, guardrails.ReservationConsumed, 1, 0},
 		{"unknown after committed boundary remains consumed", false, []step{unknown, recDisp}, guardrails.ReservationConsumed, 1, 0},
		{"unknown attempt is never refunded by reconciliation", false, []step{unknown, recNot}, guardrails.ReservationConsumed, 1, 0},
		{"unknown twice", false, []step{unknown, unknown}, guardrails.ReservationConsumed, 1, 0},
		{"consumed ignores later reconciliation", false, []step{unknown, recDisp, recNot}, guardrails.ReservationConsumed, 1, 0},
		{"run terminal releases once", true, []step{terminal, terminal}, guardrails.ReservationReleased, 0, 0},
		{"run terminal after unknown", true, []step{unknown, terminal}, guardrails.ReservationReleased, 0, 0},
		{"run terminal after reconciliation", true, []step{unknown, recDisp, terminal, terminal}, guardrails.ReservationReleased, 0, 0},
		{"concurrent run is not refunded as not-dispatched", true, []step{unknown, recNot}, guardrails.ReservationHeldUnknown, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newBudgetEnv(t)
			budget, cmd := "action-attempts", e.attempts(t, "action-attempts", 3, "attempt-1")
			if tc.concurrent {
				budget, cmd = "runs-now", e.concurrent(t, "runs-now", 3)
			}
			receipt, err := e.repo.Reserve(context.Background(), cmd)
			if err != nil {
				t.Fatal(err)
			}
			at := e.now
			for _, kind := range tc.steps {
				at = at.Add(time.Second)
				sc := guardrails.SettlementCommand{Keys: keysOf(receipt), Kind: kind, At: at, EvidenceRef: "evidence"}
				sc.ProvesNotDispatched = kind == blocked || kind == recNot
				sc.NoFurtherDispatch = kind == terminal
				if _, err := e.repo.Settle(context.Background(), sc); err != nil {
					t.Fatalf("settle %s: %v", kind, err)
				}
			}
			got, err := e.repo.Get(context.Background(), keysOf(receipt))
			if err != nil || got.Reservations[0].State != tc.state {
				t.Fatalf("state = %+v (%v), want %s", got.Reservations, err, tc.state)
			}
			if used, reserved := e.counters(t, budget); used != tc.wantUsed || reserved != tc.wantReserved {
				t.Fatalf("counters used=%d reserved=%d, want %d/%d", used, reserved, tc.wantUsed, tc.wantReserved)
			}
		})
	}
}

// ---- concurrency -----------------------------------------------------------------------

func TestPostgresConcurrentReservationsNeverOvershootTheLimit(t *testing.T) {
	e := newBudgetEnv(t)
	const limit, racers = 5, 24
	var wg sync.WaitGroup
	var mu sync.Mutex
	success, exhausted := 0, 0
	for i := 0; i < racers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, err := e.repo.Reserve(context.Background(), e.attempts(t, "action-attempts", limit, fmt.Sprintf("attempt-%02d", i)))
			mu.Lock()
			defer mu.Unlock()
			switch {
			case err == nil:
				success++
			case errors.Is(err, guardrails.ErrExhausted):
				exhausted++
			default:
				t.Errorf("racer %d: %v", i, err)
			}
		}(i)
	}
	wg.Wait()
	if success != limit || exhausted != racers-limit {
		t.Fatalf("success=%d exhausted=%d, want %d/%d", success, exhausted, limit, racers-limit)
	}
	if used, reserved := e.counters(t, "action-attempts"); used != 0 || reserved != limit {
		t.Fatalf("counters used=%d reserved=%d, want 0/%d", used, reserved, limit)
	}
	if n, m := e.count(t, "autonomy_budget_reservations"), e.count(t, "autonomy_budget_transitions"); n != limit || m != limit {
		t.Fatalf("reservations=%d transitions=%d, want %d each (refused racers must leave nothing)", n, m, limit)
	}
}

func TestPostgresConcurrentIdempotentReplayChargesOnce(t *testing.T) {
	e := newBudgetEnv(t)
	cmd := e.attempts(t, "action-attempts", 3, "attempt-1")
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for i := 0; i < cap(errs); i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := e.repo.Reserve(context.Background(), cmd)
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("identical concurrent command failed: %v", err)
		}
	}
	if used, reserved := e.counters(t, "action-attempts"); used != 0 || reserved != 1 {
		t.Fatalf("counters used=%d reserved=%d, want 0/1", used, reserved)
	}
	if e.count(t, "autonomy_budget_reservations") != 1 || e.count(t, "autonomy_budget_transitions") != 1 {
		t.Fatal("idempotent replays created extra rows")
	}
}
