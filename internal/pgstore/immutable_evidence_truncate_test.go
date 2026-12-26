// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/migrate"
)

// Gap G-2 (closed by migration 0033_immutable_evidence_truncate, ADR-0074).
//
// evidenceTruncateTables is the audited inventory of immutable and durable evidence: a
// TRUNCATE (plain or CASCADE) of any of them must be rejected with 23514 and delete nothing.
var evidenceTruncateTables = []string{
	"committed_plans", "plan_approval_events", "plan_approval_idempotency", "plan_idempotency",
	"target_snapshots", "critical_intents", "critical_outcomes", "autonomy_revisions", "audit_events",
	"durable_runs", "durable_steps", "durable_attempts", "durable_attempt_reservations", "durable_run_commands",
}

func migrationByVersion(t *testing.T, version int) migrate.Migration {
	t.Helper()
	all, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range all {
		if m.Version == version {
			return m
		}
	}
	t.Fatalf("migration %04d is not loaded by the production loader", version)
	return migrate.Migration{}
}

// resetEvidenceTables empties evidence tables between fixtures of the shared-store contract
// suites. It emulates a privileged maintenance writer: the guard triggers of the listed tables
// are disabled inside one transaction and restored before it commits, so the protection is
// never left off. Production code has no equivalent path.
func resetEvidenceTables(t *testing.T, s *Store, tables string) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	list := strings.Split(tables, ",")
	for _, table := range list {
		if _, err := tx.Exec(ctx, `ALTER TABLE `+strings.TrimSpace(table)+` DISABLE TRIGGER USER`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, `TRUNCATE `+tables); err != nil {
		t.Fatal(err)
	}
	for _, table := range list {
		if _, err := tx.Exec(ctx, `ALTER TABLE `+strings.TrimSpace(table)+` ENABLE TRIGGER USER`); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func countTable(t *testing.T, s *Store, table string) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM `+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// The migration is part of the ACTIVE loader (not a proposal), carries up and down SQL, and
// every audited table rejects TRUNCATE and TRUNCATE ... CASCADE without deleting a row.
func TestImmutableEvidenceTruncateIsRejectedOnEveryEvidenceTable(t *testing.T) {
	t.Parallel()
	m := migrationByVersion(t, 33)
	if m.Name != "immutable_evidence_truncate" || strings.TrimSpace(m.Up) == "" || strings.TrimSpace(m.Down) == "" {
		t.Fatalf("0033 is not the active immutable_evidence_truncate migration: %q", m.Name)
	}
	s := newTestStore(t, keyString("evidence-truncate"))
	ctx := context.Background()
	insertRunFixture(t, s) // populates Plan, Snapshot, Critical Audit, idempotency and Run evidence
	if _, err := s.pool.Exec(ctx, `INSERT INTO audit_events(action,result) VALUES('evidence.test','ok')`); err != nil {
		t.Fatal(err)
	}
	before := map[string]int{}
	for _, table := range evidenceTruncateTables {
		before[table] = countTable(t, s, table)
	}
	for _, table := range []string{"committed_plans", "critical_intents", "durable_runs", "durable_steps", "plan_idempotency", "audit_events"} {
		if before[table] == 0 {
			t.Fatalf("fixture left %s empty: the test would not prove that rows survive", table)
		}
	}
	for _, table := range evidenceTruncateTables {
		// A plain TRUNCATE of a table that other tables reference is refused by PostgreSQL's own
		// foreign-key check (0A000) before any trigger; every other form reaches the trigger.
		if _, err := s.pool.Exec(ctx, `TRUNCATE `+table); err == nil {
			t.Fatalf("TRUNCATE %s succeeded", table)
		}
		for _, stmt := range []string{`TRUNCATE ` + table + ` CASCADE`, `TRUNCATE ` + table + ` RESTART IDENTITY CASCADE`} {
			if _, err := s.pool.Exec(ctx, stmt); pgCode(err) != "23514" {
				t.Fatalf("%s = %v, want 23514", stmt, err)
			}
		}
	}
	// A TRUNCATE of a parent that cascades into evidence is rejected too, even though the
	// parent itself is not an evidence table.
	for _, parent := range []string{"organizations", "teams", "target_groups", "autonomy_heads"} {
		if _, err := s.pool.Exec(ctx, `TRUNCATE `+parent+` CASCADE`); err == nil {
			t.Fatalf("TRUNCATE %s CASCADE succeeded and could erase evidence", parent)
		}
	}
	for _, table := range evidenceTruncateTables {
		if after := countTable(t, s, table); after != before[table] {
			t.Fatalf("%s lost rows: %d -> %d", table, before[table], after)
		}
	}
}

// Row-level guards: append-only evidence rejects UPDATE/DELETE, Run-engine tables keep their
// compare-and-swap writers but freeze identity and refuse client DELETE; a referential
// cascade is the only way a Run-engine row disappears.
func TestImmutableEvidenceRowGuards(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("evidence-rows"))
	ctx := context.Background()
	_, runID, stepID := insertRunFixture(t, s)
	if _, err := s.pool.Exec(ctx, `INSERT INTO durable_run_commands(owner_kind,owner_org_id,owner_scope_key,command_id,command_kind,command_digest,receipt)
		VALUES('organization',$1,'organization|'||$1,'cmd-1','transition_step','sha256:`+strings.Repeat("a", 64)+`','{}')`, s.orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO autonomy_revisions(kind,owner_org_id,owner_team_id,id,revision,doc)
		SELECT kind,owner_org_id,owner_team_id,id,1,'{}'::jsonb FROM autonomy_heads LIMIT 1`); err != nil {
		t.Fatal(err)
	}
	mustReject := func(stmt string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, stmt, args...); pgCode(err) != "23514" {
			t.Fatalf("%s = %v, want 23514", stmt, err)
		}
	}
	mustReject(`UPDATE autonomy_revisions SET doc='{"x":1}'`)
	mustReject(`DELETE FROM autonomy_revisions`)
	mustReject(`UPDATE plan_idempotency SET request_digest=request_digest`)
	mustReject(`DELETE FROM plan_idempotency`)
	mustReject(`UPDATE durable_run_commands SET receipt='{"x":1}'`)
	mustReject(`DELETE FROM durable_run_commands`)
	mustReject(`DELETE FROM durable_runs`)
	mustReject(`DELETE FROM durable_steps`)
	mustReject(`UPDATE durable_runs SET plan_id='other' WHERE run_id=$1`, string(runID))
	mustReject(`UPDATE durable_runs SET run_id='other' WHERE run_id=$1`, string(runID))
	mustReject(`UPDATE durable_steps SET ordinal=5 WHERE step_id=$1`, string(stepID))
	mustReject(`UPDATE durable_steps SET run_id='other' WHERE step_id=$1`, string(stepID))
	// The compare-and-swap writers keep working: mutable columns are not frozen.
	if _, err := s.pool.Exec(ctx, `UPDATE durable_runs SET version=version+1, updated_at=clock_timestamp() WHERE run_id=$1`, string(runID)); err != nil {
		t.Fatalf("CAS-style UPDATE of mutable Run columns was rejected: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE durable_steps SET version=version+1 WHERE step_id=$1`, string(stepID)); err != nil {
		t.Fatalf("CAS-style UPDATE of mutable Step columns was rejected: %v", err)
	}
	// Referential cascade is allowed: lift only the parent's guard and delete the Run; the
	// Step (guarded child) disappears through the FK action.
	if _, err := s.pool.Exec(ctx, `ALTER TABLE durable_runs DISABLE TRIGGER durable_runs_durable_guard`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM durable_runs WHERE run_id=$1`, string(runID)); err != nil {
		t.Fatalf("referential cascade into guarded Run-engine table was rejected: %v", err)
	}
	if n := countTable(t, s, "durable_steps"); n != 0 {
		t.Fatalf("cascade left %d Steps", n)
	}
}

// Inventory straight from the catalog: every audited table has a statement-level TRUNCATE
// guard, and every other table is explicitly classified as unguarded operational state.
func TestImmutableEvidenceTruncateInventoryFromCatalog(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("evidence-inventory"))
	guarded := func(table string) bool {
		var n int
		if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM pg_trigger WHERE tgrelid=('public.'||$1)::regclass AND NOT tgisinternal AND (tgtype & 32)=32 AND (tgtype & 1)=0 AND (tgtype & 2)=2`, table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n > 0
	}
	var missing []string
	for _, table := range append(append([]string{}, evidenceTruncateTables...), "trigger_inbox", "trigger_sources") {
		if !guarded(table) {
			missing = append(missing, table)
		}
	}
	if len(missing) > 0 {
		t.Fatalf("evidence tables without a BEFORE TRUNCATE statement trigger: %v", missing)
	}
	// Tables deliberately without a TRUNCATE guard (mutable operational state, caches, rate
	// counters). A new table must be classified: add it here or guard it.
	allowed := map[string]bool{}
	for _, table := range []string{
		"baseline_exceptions", "baseline_results", "baseline_versions", "baselines", "cluster_health", "credential_attempt_limits",
		"credential_challenges", "helm_operations", "incident_fragments", "incident_problems", "incident_settings", "incidents",
		"login_failures", "organizations", "plan_drafts", "readiness_reports", "sessions", "settings", "trigger_source_rate_limits",
		"web_sessions", "schema_migrations",
	} {
		allowed[table] = true
	}
	rows, err := s.pool.Query(context.Background(), `SELECT c.relname FROM pg_class c JOIN pg_namespace n ON n.oid=c.relnamespace WHERE n.nspname='public' AND c.relkind='r' ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var unclassified []string
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			t.Fatal(err)
		}
		if !guarded(table) && !allowed[table] {
			unclassified = append(unclassified, table)
		}
	}
	sort.Strings(unclassified)
	if len(unclassified) > 0 {
		t.Fatalf("tables with no TRUNCATE guard and no explicit classification: %v", unclassified)
	}
}

// ----- migration ownership (0032–0037) -----

var (
	fenceFunctions    = []string{"kubron_fence_forbid_truncate", "kubron_fence_truncate"}
	evidenceFunctions = []string{"kubron_durable_guard", "kubron_forbid_evidence_mutation", "kubron_forbid_truncate_evidence"}
	controlsFunctions = []string{"autonomy_controls_forbid", "autonomy_rollout_stop_monotonic", "autonomy_controls_head_step", "autonomy_kill_switch_history_check", "autonomy_rollout_history_check"}
)

func fenceTriggerNames() []string {
	var names []string
	for _, table := range fencedTruncateTables {
		if table != "trigger_sources" && table != "local_permission_grants" { // owned by active migrations 0035 and 0042
			names = append(names, table+"_revision_fence_truncate")
		}
	}
	return append(names, "organization_revision_fences_no_truncate")
}

func evidenceTriggerNames() []string {
	var names []string
	for _, table := range evidenceTruncateTables {
		names = append(names, table+"_no_truncate")
	}
	for _, table := range []string{"autonomy_revisions", "plan_idempotency", "plan_approval_idempotency", "durable_run_commands"} {
		names = append(names, table+"_evidence_append_only")
	}
	for _, table := range []string{"durable_runs", "durable_steps", "durable_attempts", "durable_attempt_reservations"} {
		names = append(names, table+"_durable_guard")
	}
	return names
}

var ingressTriggerNames = []string{"trigger_sources_revision_fence_truncate", "trigger_inbox_no_truncate"}
var budgetTriggerNames = []string{"autonomy_budget_reservations_no_truncate", "autonomy_budget_usage_no_truncate", "autonomy_budget_targets_no_truncate", "autonomy_budget_frequency_no_truncate", "autonomy_budget_transitions_no_truncate"}
var controlsTriggerNames = []string{"autonomy_rollout_stop_state_no_truncate", "autonomy_rollout_step_outcomes_no_truncate", "autonomy_kill_switch_history_no_truncate", "autonomy_rollout_history_no_truncate", "autonomy_kill_switches_no_truncate", "autonomy_rollouts_no_truncate"}

// protectionObjects lists the TRUNCATE/evidence guard triggers and functions that exist.
func protectionObjects(t *testing.T, s *Store) (triggers, functions []string) {
	t.Helper()
	ctx := context.Background()
	rows, err := s.pool.Query(ctx, `SELECT t.tgname FROM pg_trigger t JOIN pg_class c ON c.oid=t.tgrelid JOIN pg_namespace n ON n.oid=c.relnamespace
		WHERE NOT t.tgisinternal AND n.nspname='public' AND (t.tgname LIKE '%\_no\_truncate' OR t.tgname LIKE '%\_revision\_fence\_truncate'
		OR t.tgname LIKE '%\_evidence\_append\_only' OR t.tgname LIKE '%\_durable\_guard' OR t.tgname LIKE '%\_rollout\_binding\_immutable') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		triggers = append(triggers, n)
	}
	rows.Close()
	frows, err := s.pool.Query(ctx, `SELECT proname FROM pg_proc p JOIN pg_namespace n ON n.oid=p.pronamespace WHERE n.nspname='public' AND proname IN ('kubron_fence_truncate','kubron_fence_forbid_truncate','kubron_forbid_truncate_evidence','kubron_forbid_evidence_mutation','kubron_durable_guard','kubron_durable_rollout_binding_guard','autonomy_controls_forbid','autonomy_rollout_stop_monotonic','autonomy_controls_head_step','autonomy_kill_switch_history_check','autonomy_rollout_history_check') ORDER BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	for frows.Next() {
		var n string
		if err := frows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		functions = append(functions, n)
	}
	frows.Close()
	return triggers, functions
}

func sortedUnion(lists ...[]string) []string {
	var out []string
	for _, l := range lists {
		out = append(out, l...)
	}
	sort.Strings(out)
	return out
}

func assertObjects(t *testing.T, s *Store, stage string, triggers, functions []string) {
	t.Helper()
	gotT, gotF := protectionObjects(t, s)
	wantT, wantF := sortedUnion(triggers), sortedUnion(functions)
	if fmt.Sprint(gotT) != fmt.Sprint(wantT) {
		t.Fatalf("%s: triggers\n got  %v\n want %v", stage, gotT, wantT)
	}
	if fmt.Sprint(gotF) != fmt.Sprint(wantF) {
		t.Fatalf("%s: functions got %v want %v", stage, gotF, wantF)
	}
}

// Every guard object is owned by exactly one migration; rollback removes only its own
// objects and the rollback order is enforced by the database (a dependent object blocks the
// rollback of the migration that owns the function it uses, atomically).
func TestMigrationOwnershipOf0032Through0037(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("ownership"))
	ctx := context.Background()
	m32, m33, m34, m35, m36, m37 := migrationByVersion(t, 32), migrationByVersion(t, 33), migrationByVersion(t, 34), migrationByVersion(t, 35), migrationByVersion(t, 36), migrationByVersion(t, 37)
	m38 := migrationByVersion(t, 38)
	m39 := migrationByVersion(t, 39)
	m40 := migrationByVersion(t, 40)
	m41 := migrationByVersion(t, 41)
	m42 := migrationByVersion(t, 42)
	if m34.Name != "immutable_rollout_binding" {
		t.Fatalf("0034 = %q", m34.Name)
	}
	if m32.Name != "revision_fence_truncate" {
		t.Fatalf("0032 = %q", m32.Name)
	}
	exec := func(stage, sql string) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	// newTestStore applied everything; peel it back in reverse dependency order.
	exec("down local permission grants", m42.Down)
	exec("down goal verification document", m41.Down)
	exec("down goal verification", m40.Down)
	exec("down goals", m39.Down)
	exec("down parent runs", m38.Down)
	exec("down controls", m37.Down)
	exec("down budget", m36.Down)
	exec("down ingress", m35.Down)
	exec("down 0034", m34.Down)
	exec("down 0033", m33.Down)
	exec("down 0032", m32.Down)
	assertObjects(t, s, "0032..0037 rolled back", nil, nil)

	exec("up 0032", m32.Up)
	assertObjects(t, s, "after 0032", fenceTriggerNames(), fenceFunctions) // only 0032 objects
	exec("up 0033", m33.Up)
	exec("up 0034", m34.Up)
	rolloutTriggers := []string{"durable_runs_rollout_binding_immutable", "durable_steps_rollout_binding_immutable"}
	rolloutFunctions := []string{"kubron_durable_rollout_binding_guard"}
	exec("up ingress", m35.Up)
	exec("up budget", m36.Up)
	exec("up controls", m37.Up)
	all := sortedUnion(fenceTriggerNames(), evidenceTriggerNames(), ingressTriggerNames, budgetTriggerNames, controlsTriggerNames, rolloutTriggers)
	allFunctions := sortedUnion(fenceFunctions, evidenceFunctions, rolloutFunctions, controlsFunctions)
	assertObjects(t, s, "after 0032..0037 applied", all, allFunctions)

	// Out-of-order rollbacks are refused by PostgreSQL and change nothing (single implicit tx).
	if _, err := s.pool.Exec(ctx, m32.Down); err == nil {
		t.Fatal("0032 down succeeded while the Trigger Ingress trigger still uses kubron_fence_truncate()")
	}
	assertObjects(t, s, "after refused 0032 down", all, allFunctions)
	if _, err := s.pool.Exec(ctx, m33.Down); err == nil {
		t.Fatal("0033 down succeeded while Trigger Ingress and Budget Ledger still use kubron_forbid_truncate_evidence()")
	}
	assertObjects(t, s, "after refused 0033 down", all, allFunctions)

	exec("down controls", m37.Down)
	exec("down budget", m36.Down)
	exec("down ingress", m35.Down) // 0035 rollback keeps 0032–0034 intact
	exec("down 0034", m34.Down)
	assertObjects(t, s, "after 0034 rollback", sortedUnion(fenceTriggerNames(), evidenceTriggerNames()), sortedUnion(fenceFunctions, evidenceFunctions))
	if _, err := s.pool.Exec(ctx, `TRUNCATE committed_plans CASCADE`); pgCode(err) != "23514" {
		t.Fatalf("0033 protection lost after 0035–0037 rollback: %v", err)
	}
	exec("down 0033", m33.Down) // 0033 first, then 0032
	assertObjects(t, s, "after 0033 rollback", fenceTriggerNames(), fenceFunctions)
	exec("down 0032", m32.Down)
	assertObjects(t, s, "after 0032 rollback", nil, nil)

	// Full cycle restores the complete protection.
	exec("re-up 0032", m32.Up)
	exec("re-up 0033", m33.Up)
	exec("re-up 0034", m34.Up)
	exec("re-up ingress", m35.Up)
	exec("re-up budget", m36.Up)
	exec("re-up controls", m37.Up)
	assertObjects(t, s, "after re-apply", all, allFunctions)
	exec("re-up parent runs", m38.Up)
	exec("re-up goals", m39.Up)
	exec("re-up goal verification", m40.Up)
	exec("re-up goal verification document", m41.Up)
	exec("re-up local permission grants", m42.Up)
	assertObjects(t, s, "after re-apply goals", sortedUnion(all, []string{
		"durable_parent_run_no_truncate", "durable_parent_link_no_truncate", "goal_planning_records_no_truncate",
		"local_permission_grants_revision_fence_truncate",
	}), allFunctions)
}

// 0033 rolls back to an unprotected state (documented) and re-applies cleanly.
func TestMigration0033DownThenUpRestoresProtection(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("migrator-0033"))
	ctx := context.Background()
	m33, m34 := migrationByVersion(t, 33), migrationByVersion(t, 34)
	m35, m36, m37 := migrationByVersion(t, 35), migrationByVersion(t, 36), migrationByVersion(t, 37)
	if _, err := s.pool.Exec(ctx, m37.Down); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, m36.Down); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, m35.Down); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, m34.Down); err != nil {
		t.Fatalf("0034 down: %v", err)
	}
	if _, err := s.pool.Exec(ctx, m33.Down); err != nil {
		t.Fatalf("0033 down: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `TRUNCATE plan_approval_events CASCADE`); err != nil {
		t.Fatalf("after 0033 down TRUNCATE is unprotected again (documents the rollback): %v", err)
	}
	if _, err := s.pool.Exec(ctx, m33.Up); err != nil {
		t.Fatalf("0033 re-up: %v", err)
	}
	if _, err := s.pool.Exec(ctx, m34.Up); err != nil {
		t.Fatalf("0034 re-up: %v", err)
	}
	if _, err := s.pool.Exec(ctx, m35.Up); err != nil {
		t.Fatalf("0035 re-up: %v", err)
	}
	if _, err := s.pool.Exec(ctx, m36.Up); err != nil {
		t.Fatalf("0036 re-up: %v", err)
	}
	if _, err := s.pool.Exec(ctx, m37.Up); err != nil {
		t.Fatalf("0037 re-up: %v", err)
	}
	if _, err := s.pool.Exec(ctx, `TRUNCATE plan_approval_events CASCADE`); pgCode(err) != "23514" {
		t.Fatalf("after 0033 re-up TRUNCATE must be rejected: %v", err)
	}
}
