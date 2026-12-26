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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
		return openSecond(t, mustKeyring(t, keyString("k2"), e.oldKey), e.s)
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

// Gap G-1 (closed by migration 0032): TRUNCATE fires no row-level trigger, so a TRUNCATE of
// a fenced table used to remove Plan-vector facts without moving any fence. The
// statement-level kubron_fence_truncate trigger now advances every Organization fence in the
// same transaction, fails closed on a missing fence row, and TRUNCATE of the fence table
// itself is rejected.
var fencedTruncateTables = []string{
	"target_groups", "autonomy_heads", "clusters", "users", "teams", "memberships", "group_mappings",
	"helm_repositories", "cluster_credentials", "argo_tokens", "principal_credentials", "technical_identities",
	"identity_credential_bindings", "authorization_grants", "authorization_delegations", "local_permission_grants", "trigger_sources",
}

func TestOrganizationRevisionFenceTruncateInventory(t *testing.T) {
	t.Parallel()
	e := newFenceEnv(t, "truncinv", nil)
	var missing []string
	for _, table := range fencedTruncateTables {
		var n int
		if err := e.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_trigger WHERE tgrelid=$1::regclass AND NOT tgisinternal AND tgfoid='kubron_fence_truncate'::regproc AND (tgtype & 32)=32 AND (tgtype & 1)=0`, table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 1 {
			missing = append(missing, table)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("fenced tables without a statement-level TRUNCATE fence trigger: %v", missing)
	}
}

// Every fenced table, run as writer-first / plan-first / fence-missing like the row writers.
func TestOrganizationRevisionFenceTruncateMatrix(t *testing.T) {
	t.Parallel()
	for i, table := range fencedTruncateTables {
		table := table
		runFenceScenario(t, 100+i, fenceScenario{
			name: "truncate/" + table,
			// This matrix proves the Revision Fence (G-1, migration 0032) in isolation. The
			// CASCADE of some of these tables reaches immutable evidence, which migration 0033
			// (G-2) rejects on its own; lift only that second protection for this store so the
			// fence trigger is what is exercised. G-2 has its own tests
			// (TestImmutableEvidenceTruncateIsRejectedOnEveryEvidenceTable).
			prepare: func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, _ string) {
				liftEvidenceTruncateGuards(t, s)
			},
			write: func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
				_, err := tx.Exec(ctx, `TRUNCATE `+table+` CASCADE`)
				return err
			},
		}, true)
	}
}

func TestOrganizationRevisionFenceTruncateOfFenceTableIsRejected(t *testing.T) {
	t.Parallel()
	e := newFenceEnv(t, "truncfence", nil)
	for _, stmt := range []string{`TRUNCATE organization_revision_fences`, `TRUNCATE organizations CASCADE`} {
		before := e.fence()
		_, err := e.conn().Exec(context.Background(), stmt)
		if stmt == `TRUNCATE organization_revision_fences` && pgCode(err) != "23514" {
			t.Fatalf("%s = %v, want 23514", stmt, err)
		}
		if after := e.fence(); after < before {
			t.Fatalf("%s reset the fence: %d -> %d", stmt, before, after)
		}
	}
	var n int
	if err := e.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM organization_revision_fences`).Scan(&n); err != nil || n == 0 {
		t.Fatalf("fence rows were destroyed: n=%d err=%v", n, err)
	}
}

// The hard-coded list above is only the matrix input. The completeness proof derives the
// set of fenced tables from the database itself: every table that carries a row-level
// Organization-fence trigger (any kubron_fence_* function) must also carry the
// statement-level TRUNCATE fence trigger, and no TRUNCATE trigger may exist on a table
// that is not fenced by rows. Adding a new fenced table without a TRUNCATE trigger, or
// dropping one, fails this test.
func TestOrganizationRevisionFenceTruncateCoversEveryRowFencedTable(t *testing.T) {
	t.Parallel()
	e := newFenceEnv(t, "trunccomplete", nil)
	ctx := context.Background()
	collect := func(query string) map[string]bool {
		rows, err := e.s.pool.Query(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		out := map[string]bool{}
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			out[name] = true
		}
		return out
	}
	rowFenced := collect(`SELECT DISTINCT c.relname FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_proc p ON p.oid=t.tgfoid
		WHERE NOT t.tgisinternal AND c.relnamespace=current_schema()::regnamespace AND p.proname LIKE 'kubron\_fence\_%'
		AND p.proname NOT IN ('kubron_fence_truncate','kubron_fence_forbid_truncate') AND (t.tgtype & 1)=1`)
	truncateFenced := collect(`SELECT DISTINCT c.relname FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_proc p ON p.oid=t.tgfoid
		WHERE NOT t.tgisinternal AND c.relnamespace=current_schema()::regnamespace AND p.proname='kubron_fence_truncate' AND (t.tgtype & 32)=32 AND (t.tgtype & 1)=0 AND (t.tgtype & 2)=2`)
	if len(rowFenced) == 0 {
		t.Fatal("no row-level fence triggers found; the inventory query proved nothing")
	}
	t.Logf("row-fenced tables: %d, TRUNCATE-fenced tables: %d", len(rowFenced), len(truncateFenced))
	// organizations carries the lifecycle fence trigger and is protected by TRUNCATE
	// cascading into the (TRUNCATE-forbidden) fence table; the fence table is itself exempt.
	exempt := map[string]bool{"organizations": true, "organization_revision_fences": true}
	for table := range rowFenced {
		if !exempt[table] && !truncateFenced[table] {
			t.Errorf("row-fenced table %q has no BEFORE TRUNCATE fence trigger", table)
		}
	}
	for table := range truncateFenced {
		if !rowFenced[table] {
			t.Errorf("TRUNCATE fence trigger on %q which is not row-fenced", table)
		}
	}
	for _, table := range fencedTruncateTables {
		if !rowFenced[table] {
			t.Errorf("matrix table %q is not row-fenced", table)
		}
	}
	for table := range rowFenced {
		if exempt[table] {
			continue
		}
		found := false
		for _, listed := range fencedTruncateTables {
			found = found || listed == table
		}
		if !found {
			t.Errorf("row-fenced table %q is missing from the TRUNCATE matrix input fencedTruncateTables", table)
		}
	}
}

// liftEvidenceTruncateGuards disables the migration-0033 / Trigger Ingress TRUNCATE guards on
// the given (disposable) test store.
func liftEvidenceTruncateGuards(t *testing.T, s *Store) {
	t.Helper()
	tables := append(append([]string{}, evidenceTruncateTables...), "trigger_inbox")
	// Budget ledger tables are runtime state, not Organization-fenced facts; CASCADE
	// can reach their guards while this test isolates the Revision Fence behavior.
	tables = append(tables, "autonomy_budget_reservations", "autonomy_budget_usage",
		"autonomy_budget_targets", "autonomy_budget_frequency", "autonomy_budget_transitions")
	for _, table := range tables {
		if _, err := s.pool.Exec(context.Background(), `ALTER TABLE `+table+` DISABLE TRIGGER USER`); err != nil {
			t.Fatal(err)
		}
	}
	// Budget ledger tables are protected by migration 0036, independently of the
	// immutable evidence guards. This matrix isolates the Organization fence (0032),
	// so disable those guards on this disposable database as well.
	for _, trigger := range []struct{ table, name string }{
		{"autonomy_budget_reservations", "autonomy_budget_reservations_no_truncate"},
		{"autonomy_budget_usage", "autonomy_budget_usage_no_truncate"},
		{"autonomy_budget_targets", "autonomy_budget_targets_no_truncate"},
		{"autonomy_budget_frequency", "autonomy_budget_frequency_no_truncate"},
		{"autonomy_budget_transitions", "autonomy_budget_transitions_no_truncate"},
	} {
		if _, err := s.pool.Exec(context.Background(), `ALTER TABLE `+trigger.table+` DISABLE TRIGGER `+trigger.name); err != nil {
			t.Fatal(err)
		}
	}
}
