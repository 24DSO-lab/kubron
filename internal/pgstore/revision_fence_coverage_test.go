// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/24DSO-lab/kubron/internal/plan"
)

// This file extends the Organization Revision Fence concurrency matrix from UPDATE-only
// to INSERT, DELETE, cascade, maintenance and raw-SQL writers. Every scenario runs three
// independent-connection checks against the real PlanRepository.CommitPlan:
//
//	writer-first  the writer holds its transaction open; CommitPlan must wait on the same
//	              fence row, and must conflict once the writer has committed.
//	plan-first    CommitPlan is parked after taking the fence (on a row lock held by a third
//	              connection); the writer must wait for the fence and cannot slip in between
//	              CommitPlan's revision check and its commit.
//	fence-missing the fence row is removed; both the writer and CommitPlan must fail closed.
//
// Waiting is attributed through pg_blocking_pids and a tuple lock on
// organization_revision_fences, so a wait on any other lock cannot satisfy the check.

type fenceExecer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

type fenceWrite func(ctx context.Context, tx pgx.Tx, s *Store, p plan.Plan, sfx string) error
type fencePrepare func(t *testing.T, ctx context.Context, s *Store, p plan.Plan, sfx string)

type fenceScenario struct {
	name    string
	prepare fencePrepare
	write   fenceWrite
}

type fenceEnv struct {
	t      *testing.T
	s      *Store
	p      plan.Plan
	owner  plan.OwnerScope
	digest string
	sfx    string
	oldKey string // key string the store was opened with (keyString is random per call)
}

// newFenceEnv builds the store, runs prepare against a source fixture (whose rows are
// cloned), and only then builds the Plan under test, so its expected fence revision already
// includes everything prepare wrote and CommitPlan reaches the fence-protected section.
func newFenceEnv(t *testing.T, sfx string, prepare fencePrepare) *fenceEnv {
	t.Helper()
	oldKey := keyString("fence")
	s := newTestStore(t, oldKey)
	if prepare != nil {
		_, _, _ = pgPlanFixture(t, s, "fence-src-"+sfx, "audit-fence-src-"+sfx)
		prepare(t, context.Background(), s, plan.Plan{}, sfx)
	}
	id := "fence-cov-" + sfx
	p, owner, digest := pgPlanFixture(t, s, id, "audit-"+id)
	appendPlanIntentForTeam(t, s, owner.TeamID, p.AuditEventID, p.ID, digest, "plan-commit", "plan", p.ID, "initiator", p.CommittedAt)
	return &fenceEnv{t: t, s: s, p: p, owner: owner, digest: digest, sfx: sfx, oldKey: oldKey}
}

func (e *fenceEnv) conn() *pgx.Conn {
	e.t.Helper()
	c, err := pgx.Connect(context.Background(), testDatabaseURL(e.s))
	if err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(func() { _ = c.Close(context.Background()) })
	return c
}

func (e *fenceEnv) commitPlan(ctx context.Context) error {
	repo, err := e.s.PlanRepository()
	if err != nil {
		e.t.Fatal(err)
	}
	_, err = repo.CommitPlan(ctx, plan.CommitRequest{Owner: e.owner, IdempotencyKey: "commit-" + e.sfx,
		RequestDigest: e.digest, ExpectedRevisions: e.p.Payload.Revisions, Plan: e.p, AuditEventID: e.p.AuditEventID})
	return err
}

func (e *fenceEnv) fence() int64 { return readOrganizationFence(e.t, e.s) }

func (e *fenceEnv) committedPlans() int {
	var n int
	if err := e.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM committed_plans WHERE plan_id=$1`, e.p.ID).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

func backendPID(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}) int {
	t.Helper()
	var pid int
	if err := q.QueryRow(context.Background(), `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return pid
}

// waiterOnFenceBehind returns the backend that is waiting for the Organization fence row
// while blocked by holder. A wait on any other relation does not count.
func waiterOnFenceBehind(t *testing.T, obs *pgx.Conn, holder int) (int, bool) {
	t.Helper()
	var pid int
	err := obs.QueryRow(context.Background(), `
		SELECT a.pid FROM pg_stat_activity a
		WHERE a.datname=current_database() AND a.pid<>pg_backend_pid() AND $1::int = ANY(pg_blocking_pids(a.pid))
		  AND EXISTS (SELECT 1 FROM pg_locks l WHERE l.pid=a.pid AND l.locktype='tuple'
		              AND l.relation='organization_revision_fences'::regclass)
		LIMIT 1`, holder).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return pid, true
}

func waiterBehind(t *testing.T, obs *pgx.Conn, holder int) (int, bool) {
	t.Helper()
	var pid int
	err := obs.QueryRow(context.Background(), `
		SELECT a.pid FROM pg_stat_activity a
		WHERE a.datname=current_database() AND a.pid<>pg_backend_pid() AND $1::int = ANY(pg_blocking_pids(a.pid))
		LIMIT 1`, holder).Scan(&pid)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return pid, true
}

func waitUntil(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// cloneRow copies one existing row of table, replacing the columns in overrides and, for
// tables with a document-consistency CHECK, the document keys in doc (nested path -> value,
// e.g. "Ref,ID"). It lets INSERT/DELETE scenarios create valid rows without column lists.
func cloneRow(ctx context.Context, q fenceExecer, table, where string, overrides map[string]any, doc map[string]string, args ...any) error {
	raw, err := json.Marshal(overrides)
	if err != nil {
		return err
	}
	src := "to_jsonb(t)"
	for path, value := range doc {
		args = append(args, value)
		src = fmt.Sprintf("jsonb_set(%s, '{document,%s}', to_jsonb($%d::text))", src, path, len(args))
	}
	args = append(args, string(raw))
	stmt := fmt.Sprintf(`INSERT INTO %[1]s SELECT r.* FROM jsonb_populate_record(NULL::%[1]s,
		(SELECT %[4]s FROM %[1]s t WHERE %[2]s LIMIT 1) || $%[3]d::jsonb) r`, table, where, len(args), src)
	tag, err := q.Exec(ctx, stmt, args...)
	if err != nil {
		return fmt.Errorf("clone %s: %w", table, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("clone %s: source row not found", table)
	}
	return nil
}

func mustCloneRow(t *testing.T, q fenceExecer, table, where string, overrides map[string]any, doc map[string]string) {
	t.Helper()
	if err := cloneRow(context.Background(), q, table, where, overrides, doc); err != nil {
		t.Fatal(err)
	}
}

func mustExecFence(t *testing.T, q fenceExecer, sql string, args ...any) {
	t.Helper()
	if _, err := q.Exec(context.Background(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// runFenceScenario executes the three independent-connection checks for one writer.
//
// tableLockWait: the writer needs ACCESS EXCLUSIVE on a table that CommitPlan's validation
// reads (ACCESS SHARE held until commit), so in plan-first it may queue behind CommitPlan at
// the table lock instead of the fence row. It is still serialized behind the Plan commit.
func runFenceScenario(t *testing.T, i int, sc fenceScenario, tableLockWait bool) {
	sfx := fmt.Sprintf("s%02d", i)
	t.Run(sc.name+"/writer-first", func(t *testing.T) {
		e := newFenceEnv(t, sfx, sc.prepare)
		ctx := context.Background()
		before := e.fence()
		writer, obs := e.conn(), e.conn()
		tx, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := sc.write(ctx, tx, e.s, e.p, sfx); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("writer: %v", err)
		}
		writerPID := backendPID(t, writer)
		result := make(chan error, 1)
		go func() { result <- e.commitPlan(ctx) }()
		waitUntil(t, "CommitPlan to wait on the Organization fence held by the writer", func() bool {
			select {
			case early := <-result:
				_ = tx.Rollback(ctx)
				t.Fatalf("CommitPlan did not wait for the writer fence (returned early: %v)", early)
			default:
			}
			_, ok := waiterOnFenceBehind(t, obs, writerPID)
			return ok
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			if !errors.Is(err, plan.ErrConflict) {
				t.Fatalf("CommitPlan after writer commit must conflict, got %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("CommitPlan did not resume after the writer committed")
		}
		if after := e.fence(); after <= before {
			t.Fatalf("writer did not advance the fence: %d -> %d", before, after)
		}
		if n := e.committedPlans(); n != 0 {
			t.Fatalf("conflicting CommitPlan left %d committed plans", n)
		}
	})

	t.Run(sc.name+"/plan-first", func(t *testing.T) {
		e := newFenceEnv(t, sfx, sc.prepare)
		ctx := context.Background()
		before := e.fence()
		blocker, writer, obs := e.conn(), e.conn(), e.conn()
		// Park CommitPlan after it took the fence: its critical-intent FOR UPDATE waits here.
		btx, err := blocker.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var one int
		if err := btx.QueryRow(ctx, `SELECT 1 FROM critical_intents WHERE event_id=$1 FOR UPDATE`, e.p.AuditEventID).Scan(&one); err != nil {
			t.Fatal(err)
		}
		blockerPID := backendPID(t, blocker)
		result := make(chan error, 1)
		go func() { result <- e.commitPlan(ctx) }()
		var planPID int
		waitUntil(t, "CommitPlan to park after taking the fence", func() bool {
			pid, ok := waiterBehind(t, obs, blockerPID)
			planPID = pid
			return ok
		})
		wtx, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		writerPID := backendPID(t, writer)
		writeDone := make(chan error, 1)
		go func() { writeDone <- sc.write(ctx, wtx, e.s, e.p, sfx) }()
		waitUntil(t, "the writer to wait on the fence held by CommitPlan", func() bool {
			select {
			case early := <-writeDone:
				t.Fatalf("writer passed CommitPlan's fence (returned: %v)", early)
			default:
			}
			wait := waiterOnFenceBehind
			if tableLockWait {
				wait = waiterBehind
			}
			pid, ok := wait(t, obs, planPID)
			return ok && pid == writerPID
		})
		select {
		case err := <-result:
			t.Fatalf("CommitPlan finished while parked: %v", err)
		default:
		}
		if err := btx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-result:
			if err != nil {
				t.Fatalf("CommitPlan holding the fence must commit before the writer, got %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("CommitPlan did not finish after the blocker released")
		}
		if n := e.committedPlans(); n != 1 {
			t.Fatalf("committed plans after CommitPlan = %d, want 1", n)
		}
		select {
		case err := <-writeDone:
			if err != nil {
				_ = wtx.Rollback(ctx)
				t.Fatalf("writer after CommitPlan: %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("writer did not resume after CommitPlan committed")
		}
		if err := wtx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if after := e.fence(); after <= before {
			t.Fatalf("writer did not advance the fence after CommitPlan: %d -> %d", before, after)
		}
	})

	t.Run(sc.name+"/fence-missing", func(t *testing.T) {
		e := newFenceEnv(t, sfx, sc.prepare)
		ctx := context.Background()
		mustExecFence(t, e.s.pool, `DELETE FROM organization_revision_fences WHERE organization_id=$1`, e.s.orgID)
		writer := e.conn()
		tx, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		werr := sc.write(ctx, tx, e.s, e.p, sfx)
		_ = tx.Rollback(ctx)
		if werr == nil {
			t.Fatal("writer committed work without an Organization fence")
		}
		if code := pgCode(werr); code != "23514" {
			t.Fatalf("writer failed with %q (%v), want fail-closed 23514", code, werr)
		}
		if err := e.commitPlan(ctx); err == nil {
			t.Fatal("CommitPlan accepted a missing Organization fence")
		}
		var rows int
		if err := e.s.pool.QueryRow(ctx, `SELECT count(*) FROM organization_revision_fences WHERE organization_id=$1`, e.s.orgID).Scan(&rows); err != nil || rows != 0 {
			t.Fatalf("a writer recreated the fence row: rows=%d err=%v", rows, err)
		}
		if n := e.committedPlans(); n != 0 {
			t.Fatalf("CommitPlan committed %d plans without a fence", n)
		}
	})
}

func TestOrganizationRevisionFenceInsertDeleteCascadeMatrix(t *testing.T) {
	t.Parallel()
	for i, sc := range fenceCoverageScenarios() {
		runFenceScenario(t, i, sc, false)
	}
}

func TestOrganizationRevisionFenceUnavailableFailsClosed(t *testing.T) {
	t.Parallel()
	e := newFenceEnv(t, "unavail", nil)
	ctx := context.Background()
	holder, writer := e.conn(), e.conn()
	htx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var rev int64
	if err := htx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 FOR UPDATE`, e.s.orgID).Scan(&rev); err != nil {
		t.Fatal(err)
	}
	timeoutCtx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
	defer cancel()
	if err := e.commitPlan(timeoutCtx); err == nil {
		t.Fatal("CommitPlan proceeded although the fence row was unavailable")
	}
	wtx, err := writer.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := wtx.Exec(ctx, `SET LOCAL lock_timeout='300ms'`); err != nil {
		t.Fatal(err)
	}
	_, werr := wtx.Exec(ctx, `INSERT INTO teams(id,org_id,name) VALUES('team-unavail',$1,'team-unavail')`, e.s.orgID)
	_ = wtx.Rollback(ctx)
	if pgCode(werr) != "55P03" {
		t.Fatalf("writer on an unavailable fence must fail with lock_not_available, got %v", werr)
	}
	if n := e.committedPlans(); n != 0 {
		t.Fatalf("CommitPlan committed %d plans while the fence was unavailable", n)
	}
	if err := htx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := e.commitPlan(ctx); err != nil {
		t.Fatalf("CommitPlan must succeed once the fence is available again: %v", err)
	}
}
