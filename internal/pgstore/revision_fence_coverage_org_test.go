// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/plan"
)

// lockSecondaryFence runs exactly the statement CommitPlan uses to take an Organization
// fence (lockOrganizationRevisionFence, FOR UPDATE). Plans are Organization-scoped, so a
// Plan for the secondary Organization is not buildable from the single-Organization
// fixture; the identical lock statement stands in for CommitPlan on that fence row.
func lockSecondaryFence(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, org string) (int64, error) {
	var revision int64
	err := q.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 FOR UPDATE`, org).Scan(&revision)
	return revision, err
}

func seedSecondaryOrganization(t *testing.T, s *Store) string {
	t.Helper()
	ctx := context.Background()
	var org string
	if err := s.pool.QueryRow(ctx, `INSERT INTO organizations (name) VALUES ('Fence Cascade') RETURNING id`).Scan(&org); err != nil {
		t.Fatal(err)
	}
	mustExecFence(t, s.pool, `INSERT INTO teams(id,org_id,name) VALUES('t-casc',$1,'t-casc')`, org)
	mustExecFence(t, s.pool, `INSERT INTO users(id,org_id,username,password_hash,role,org_role) VALUES('u-casc',$1,'u-casc','hash','user','member')`, org)
	mustExecFence(t, s.pool, `INSERT INTO memberships(user_id,team_id,role) VALUES('u-casc','t-casc','user')`)
	mustExecFence(t, s.pool, `INSERT INTO group_mappings(provider,group_name,team_id,role) VALUES('oidc','g-casc','t-casc','admin')`)
	mustExecFence(t, s.pool, `INSERT INTO helm_repositories(team_id,name,kind,url) VALUES('t-casc','h-casc','http','https://fence.example.test')`)
	return org
}

func fenceOf(t *testing.T, s *Store, org string) int64 { return readOrganizationFenceForOrg(t, s, org) }

func TestOrganizationRevisionFenceOrganizationCascadeDelete(t *testing.T) {
	ctx := context.Background()

	t.Run("writer-first", func(t *testing.T) {
		e := newFenceEnv(t, "orgc1", nil)
		org := seedSecondaryOrganization(t, e.s)
		before := fenceOf(t, e.s, org)
		writer, locker, obs := e.conn(), e.conn(), e.conn()
		tx, err := writer.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `DELETE FROM organizations WHERE id=$1`, org); err != nil {
			t.Fatal(err)
		}
		writerPID := backendPID(t, writer)
		got := make(chan int64, 1)
		go func() {
			rev, err := lockSecondaryFence(ctx, locker, org)
			if err != nil {
				rev = -1
			}
			got <- rev
		}()
		waitUntil(t, "fence locker to wait behind the cascade delete", func() bool {
			_, ok := waiterOnFenceBehind(t, obs, writerPID)
			return ok
		})
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		select {
		case rev := <-got:
			if rev <= before {
				t.Fatalf("locker saw revision %d, want > %d after the cascade delete", rev, before)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("fence locker did not resume")
		}
		var n int
		if err := e.s.pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM organizations WHERE id=$1)+(SELECT count(*) FROM teams WHERE org_id=$1)+(SELECT count(*) FROM users WHERE org_id=$1)`, org).Scan(&n); err != nil || n != 0 {
			t.Fatalf("cascade left %d rows (err=%v)", n, err)
		}
	})

	t.Run("lock-first", func(t *testing.T) {
		e := newFenceEnv(t, "orgc2", nil)
		org := seedSecondaryOrganization(t, e.s)
		before := fenceOf(t, e.s, org)
		holder, writer, obs := e.conn(), e.conn(), e.conn()
		htx, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lockSecondaryFence(ctx, htx, org); err != nil {
			t.Fatal(err)
		}
		holderPID := backendPID(t, holder)
		done := make(chan error, 1)
		go func() {
			_, err := writer.Exec(ctx, `DELETE FROM organizations WHERE id=$1`, org)
			done <- err
		}()
		waitUntil(t, "cascade delete to wait on the fence", func() bool {
			select {
			case err := <-done:
				t.Fatalf("cascade delete passed a held fence: %v", err)
			default:
			}
			_, ok := waiterOnFenceBehind(t, obs, holderPID)
			return ok
		})
		if err := htx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		if after := fenceOf(t, e.s, org); after <= before {
			t.Fatalf("cascade delete did not advance the fence: %d -> %d", before, after)
		}
	})

	t.Run("fence-missing", func(t *testing.T) {
		e := newFenceEnv(t, "orgc3", nil)
		org := seedSecondaryOrganization(t, e.s)
		mustExecFence(t, e.s.pool, `DELETE FROM organization_revision_fences WHERE organization_id=$1`, org)
		_, err := e.conn().Exec(ctx, `DELETE FROM organizations WHERE id=$1`, org)
		if pgCode(err) != "23514" {
			t.Fatalf("cascade delete without a fence = %v, want fail-closed 23514", err)
		}
		var n int
		if err := e.s.pool.QueryRow(ctx, `SELECT count(*) FROM organizations WHERE id=$1`, org).Scan(&n); err != nil || n != 1 {
			t.Fatalf("Organization removed without a fence: n=%d err=%v", n, err)
		}
		if _, err := lockSecondaryFence(ctx, e.s.pool, org); err == nil {
			t.Fatal("a missing fence must not be lockable")
		}
	})
}

// Organization INSERT creates its own fence row and cannot alter any existing Plan vector:
// no Plan can reference an Organization that did not exist when the Plan was built.
func TestOrganizationRevisionFenceOrganizationInsertCreatesIndependentFence(t *testing.T) {
	e := newFenceEnv(t, "orgi", nil)
	ctx := context.Background()
	before := e.fence()
	org := seedSecondaryOrganization(t, e.s)
	if after := e.fence(); after != before {
		t.Fatalf("creating another Organization moved this Organization's fence: %d -> %d", before, after)
	}
	if fenceOf(t, e.s, org) < 1 {
		t.Fatal("new Organization has no fence row")
	}
	if err := e.commitPlan(ctx); err != nil {
		t.Fatalf("CommitPlan must be unaffected by an unrelated Organization: %v", err)
	}
}

// Real Store.Rekey (maintenance) writes fenced rows and must wait on the same fence.
func TestOrganizationRevisionFenceMaintenanceRekey(t *testing.T) {
	ctx := context.Background()
	prepare := func(t *testing.T, ctx context.Context, s *Store, _ plan.Plan, sfx string) {
		id := fcCluster(t, s.pool, sfx)
		ct, keyID, err := s.keys.Seal([]byte("apiVersion: v1\n"), kubeconfigAAD(id))
		if err != nil {
			t.Fatal(err)
		}
		mustExecFence(t, s.pool, `UPDATE clusters SET kubeconfig_enc=$2,key_id=$3 WHERE id=$1`, id, ct, keyID)
	}
	rekeyStore := func(t *testing.T, e *fenceEnv) *Store {
		return openSecond(t, mustKeyring(t, keyString("k2"), e.oldKey))
	}

	t.Run("waits-for-fence-and-invalidates-plan", func(t *testing.T) {
		e := newFenceEnv(t, "rk1", prepare)
		n := rekeyStore(t, e)
		holder, obs := e.conn(), e.conn()
		htx, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := lockSecondaryFence(ctx, htx, e.s.orgID); err != nil {
			t.Fatal(err)
		}
		holderPID := backendPID(t, holder)
		before := e.fence()
		type res struct {
			rep RekeyReport
			err error
		}
		done := make(chan res, 1)
		go func() { rep, err := n.Rekey(ctx); done <- res{rep, err} }()
		waitUntil(t, "Rekey to wait on the Organization fence", func() bool {
			select {
			case r := <-done:
				t.Fatalf("Rekey returned while the fence was held: %+v err=%v", r.rep, r.err)
			default:
			}
			_, ok := waiterOnFenceBehind(t, obs, holderPID)
			return ok
		})
		if err := htx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		r := <-done
		if r.err != nil || r.rep.Clusters != 1 {
			t.Fatalf("Rekey = %+v, %v", r.rep, r.err)
		}
		if after := e.fence(); after <= before {
			t.Fatalf("Rekey did not advance the fence: %d -> %d", before, after)
		}
		if err := e.commitPlan(ctx); !errors.Is(err, plan.ErrConflict) {
			t.Fatalf("CommitPlan after Rekey must conflict, got %v", err)
		}
	})

	t.Run("fence-missing", func(t *testing.T) {
		e := newFenceEnv(t, "rk2", prepare)
		n := rekeyStore(t, e)
		mustExecFence(t, e.s.pool, `DELETE FROM organization_revision_fences WHERE organization_id=$1`, e.s.orgID)
		if _, err := n.Rekey(ctx); err == nil {
			t.Fatal("Rekey succeeded without an Organization fence")
		}
		var rekeyed int
		if err := e.s.pool.QueryRow(ctx, `SELECT count(*) FROM clusters WHERE key_id=$1`, keyString("k2")).Scan(&rekeyed); err != nil || rekeyed != 0 {
			t.Fatalf("Rekey changed %d clusters without a fence (err=%v)", rekeyed, err)
		}
	})
}

// KNOWN GAP G-1 (see ADR-0074 fence inventory): the fence is driven by row-level triggers
// only. TRUNCATE fires no row triggers, so a direct TRUNCATE of a fenced table removes
// fenced data without advancing any fence. Closing it needs a statement-level TRUNCATE
// trigger, i.e. a schema migration, which is out of scope here. This test pins the current
// behavior so the inventory stays executable; when the gap is closed, invert it.
func TestOrganizationRevisionFenceTruncateIsKnownUnfencedGap(t *testing.T) {
	e := newFenceEnv(t, "trunc", nil)
	ctx := context.Background()
	mustExecFence(t, e.s.pool, `INSERT INTO helm_repositories(team_id,name,kind,url) VALUES($1,'h-trunc','http','https://fence.example.test')`, e.s.teamID)
	before := e.fence()
	tx, err := e.conn().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `TRUNCATE helm_repositories`); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("TRUNCATE is now rejected (%v): the gap appears closed; update the inventory and invert this test", err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if after := e.fence(); after != before {
		t.Fatalf("TRUNCATE now advances the fence (%d -> %d): the gap appears closed; update the inventory and invert this test", before, after)
	}
}
