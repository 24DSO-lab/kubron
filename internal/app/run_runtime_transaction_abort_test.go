// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"fmt"
	"reflect"
	"runtime"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
)

const rrTransactionBarrierKey int64 = 7240521601

type rrTransactionBarrier struct {
	conn    *pgx.Conn
	trigger string
	table   string
}

// rrInstallTransactionBarrier installs a test-only trigger that waits on an advisory lock.
// The lock is held by the test's control connection, so PostgreSQL exposes the exact point at
// which the production transaction has performed its writes but has not reached COMMIT.
func rrInstallTransactionBarrier(t *testing.T, o *rrOutage, table, trigger string) *rrTransactionBarrier {
	t.Helper()
	if table != "durable_attempt_reservations" && table != "durable_run_commands" {
		t.Fatalf("unsupported transaction barrier table %q", table)
	}
	if trigger != "kubron_test_abort_claim" && trigger != "kubron_test_abort_recovery" {
		t.Fatalf("unsupported transaction barrier trigger %q", trigger)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, o.dbURL)
	if err != nil {
		t.Fatalf("connect PostgreSQL transaction barrier: %v", err)
	}
	var serverVersion int
	if err := conn.QueryRow(ctx, `SELECT current_setting('server_version_num')::int`).Scan(&serverVersion); err != nil {
		_ = conn.Close(context.Background())
		t.Fatalf("read PostgreSQL server version: %v", err)
	}
	if serverVersion < 160000 || serverVersion >= 170000 {
		_ = conn.Close(context.Background())
		t.Fatalf("transaction-abort tests require PostgreSQL 16, got server_version_num=%d", serverVersion)
	}
	b := &rrTransactionBarrier{conn: conn, trigger: trigger, table: table}
	t.Cleanup(func() {
		// Always cut the worker connection before releasing the lock. This prevents a failed
		// assertion from accidentally allowing the blocked transaction to commit in cleanup.
		o.proxy.Cut()
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, rrTransactionBarrierKey)
		_, _ = conn.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+trigger+` ON `+table)
		_, _ = conn.Exec(context.Background(), `DROP FUNCTION IF EXISTS kubron_test_block_run_write()`)
		_ = conn.Close(context.Background())
	})
	if _, err := conn.Exec(ctx, `CREATE OR REPLACE FUNCTION kubron_test_block_run_write() RETURNS trigger
		LANGUAGE plpgsql AS $$ BEGIN
			PERFORM pg_advisory_xact_lock(`+fmt.Sprint(rrTransactionBarrierKey)+`);
			RETURN NEW;
		END $$`); err != nil {
		t.Fatalf("create transaction barrier trigger function: %v", err)
	}
	if _, err := conn.Exec(ctx, `CREATE TRIGGER `+trigger+` BEFORE INSERT ON `+table+` FOR EACH ROW EXECUTE FUNCTION kubron_test_block_run_write()`); err != nil {
		t.Fatalf("create transaction barrier trigger: %v", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, rrTransactionBarrierKey); err != nil {
		t.Fatalf("acquire transaction barrier lock: %v", err)
	}
	return b
}

// waitForBlockedStatement uses PostgreSQL's own lock-wait view as the barrier. No timing sleep
// or production hook is involved; the returned backend PID identifies the open transaction.
func (b *rrTransactionBarrier) waitForBlockedStatement(t *testing.T, queryFragment string) int32 {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		var pid int32
		err := b.conn.QueryRow(ctx, `SELECT pid FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock' AND wait_event = 'advisory'
			AND query LIKE $1 ORDER BY query_start DESC LIMIT 1`, "%"+queryFragment+"%").Scan(&pid)
		if err == nil {
			return pid
		}
		if err != pgx.ErrNoRows {
			t.Fatalf("observe PostgreSQL lock wait for %q: %v", queryFragment, err)
		}
		if ctx.Err() != nil {
			t.Fatalf("PostgreSQL transaction never reached %q lock barrier", queryFragment)
		}
		runtime.Gosched()
	}
}

func (b *rrTransactionBarrier) releaseAndWaitForRollback(t *testing.T, pid int32) {
	t.Helper()
	if _, err := b.conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, rrTransactionBarrierKey); err != nil {
		t.Fatalf("release PostgreSQL transaction barrier: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	for {
		var alive bool
		if err := b.conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE pid=$1)`, pid).Scan(&alive); err != nil {
			t.Fatalf("observe aborted PostgreSQL backend %d: %v", pid, err)
		}
		if !alive {
			return
		}
		if ctx.Err() != nil {
			t.Fatalf("PostgreSQL backend %d did not exit after its client connection was cut", pid)
		}
		runtime.Gosched()
	}
}

func (b *rrTransactionBarrier) removeTrigger(t *testing.T) {
	t.Helper()
	if _, err := b.conn.Exec(context.Background(), `DROP TRIGGER IF EXISTS `+b.trigger+` ON `+b.table); err != nil {
		t.Fatalf("drop PostgreSQL transaction barrier trigger: %v", err)
	}
	if _, err := b.conn.Exec(context.Background(), `DROP FUNCTION IF EXISTS kubron_test_block_run_write()`); err != nil {
		t.Fatalf("drop PostgreSQL transaction barrier function: %v", err)
	}
}

// TestRunWorkerClaimTransactionRollback proves that a connection loss while ClaimStep is still
// open rolls back the Run start, Step lease/fence, attempt reservation and command receipt. Once
// PostgreSQL is reachable again, the same Run is claimed and dispatched exactly once.
func TestRunWorkerClaimTransactionRollback(t *testing.T) {
	t.Parallel()
	o := rrOutageSetup(t)
	barrier := rrInstallTransactionBarrier(t, o, "durable_attempt_reservations", "kubron_test_abort_claim")
	rrStart(t, o.rt)
	pid := barrier.waitForBlockedStatement(t, "INSERT INTO durable_attempt_reservations")
	o.proxy.Cut()
	barrier.releaseAndWaitForRollback(t, pid)

	rn, err := o.runs.GetRun(context.Background(), o.owner, run.RunID(o.runID))
	if err != nil {
		t.Fatal(err)
	}
	step := o.step(t)
	if rn.State() != run.RunQueued || rn.Version() != 1 {
		t.Fatalf("partial Claim changed Run: state=%s version=%d", rn.State(), rn.Version())
	}
	if step.State() != run.StepPending || step.Version() != 1 || !step.Lease().Empty() ||
		step.LastFencingToken() != 0 || step.Attempt() != 0 || step.DispatchCommitted() {
		t.Fatalf("partial Claim changed Step/lease/fencing: state=%s version=%d lease=%+v lastFence=%d attempt=%d dispatched=%t",
			step.State(), step.Version(), step.Lease(), step.LastFencingToken(), step.Attempt(), step.DispatchCommitted())
	}
	var reservations, claims int
	if err := barrier.conn.QueryRow(context.Background(), `SELECT count(*) FROM durable_attempt_reservations WHERE step_id=(SELECT step_id FROM durable_steps WHERE run_id=$1)`, o.runID).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if err := barrier.conn.QueryRow(context.Background(), `SELECT count(*) FROM durable_run_commands WHERE command_kind='claim_step'`).Scan(&claims); err != nil {
		t.Fatal(err)
	}
	if reservations != 0 || claims != 0 {
		t.Fatalf("aborted Claim left partial records: reservations=%d command receipts=%d", reservations, claims)
	}
	if o.adapter.dispatches.Load() != 0 {
		t.Fatalf("Action dispatched before Claim committed: %d dispatches", o.adapter.dispatches.Load())
	}
	barrier.removeTrigger(t)
	o.proxy.Restore()
	o.finish(t, 1)
}

// TestRunWorkerRecoveryTransactionRollback proves that connection loss during an open
// ReconcileInterrupted transaction leaves the dispatched Step's original durable state and fence
// untouched. After restoring PostgreSQL, recovery completes without dispatching the Action again.
func TestRunWorkerRecoveryTransactionRollback(t *testing.T) {
	t.Parallel()
	o := rrOutageSetup(t)
	o.adapter.afterDispatch = o.proxy.Cut
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if got := o.adapter.dispatches.Load(); got != 1 {
		t.Fatalf("initial dispatch count: %d, want 1", got)
	}
	rrStop(t, o.rt)
	before := o.step(t)
	if before.State() != run.StepExecuting || !before.DispatchCommitted() || before.Lease().Empty() {
		t.Fatalf("expected a dispatched Step with its original execution lease before recovery: state=%s lease=%+v dispatched=%t",
			before.State(), before.Lease(), before.DispatchCommitted())
	}

	runBefore, err := o.runs.GetRun(context.Background(), o.owner, run.RunID(o.runID))
	if err != nil {
		t.Fatal(err)
	}
	barrier := rrInstallTransactionBarrier(t, o, "durable_run_commands", "kubron_test_abort_recovery")
	o.proxy.Restore()
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
	if err != nil {
		t.Fatal(err)
	}
	rt2 := rrReplica(t, o.replica, rrCatalog(t), o.plan, registry,
		RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
	o.rt = rt2
	rrStart(t, rt2)
	pid := barrier.waitForBlockedStatement(t, "INSERT INTO durable_run_commands")
	o.proxy.Cut()
	barrier.releaseAndWaitForRollback(t, pid)

	after := o.step(t)
	runAfter, err := o.runs.GetRun(context.Background(), o.owner, run.RunID(o.runID))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(runBefore.Snapshot(), runAfter.Snapshot()) {
		t.Fatalf("aborted Recovery partially changed Run: before=%+v after=%+v", runBefore.Snapshot(), runAfter.Snapshot())
	}
	if !reflect.DeepEqual(before.Snapshot(), after.Snapshot()) || !after.DispatchCommitted() {
		t.Fatalf("aborted Recovery partially changed Step: before=%+v after=%+v", before.Snapshot(), after.Snapshot())
	}
	var recoveryCommands int
	if err := barrier.conn.QueryRow(context.Background(), `SELECT count(*) FROM durable_run_commands WHERE command_kind='reconcile_interrupted'`).Scan(&recoveryCommands); err != nil {
		t.Fatal(err)
	}
	if recoveryCommands != 0 {
		t.Fatalf("aborted Recovery left %d reconciliation command receipts", recoveryCommands)
	}
	if got := o.adapter.dispatches.Load(); got != 1 {
		t.Fatalf("Action dispatch count changed during aborted Recovery: %d, want 1", got)
	}
	barrier.removeTrigger(t)
	o.proxy.Restore()
	o.finish(t, 1)
}
