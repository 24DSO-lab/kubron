// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	_ "embed"
	"testing"
)

//go:embed proposals/immutable_evidence_truncate.proposal.up.sql
var evidenceTruncateProposalUp string

//go:embed proposals/immutable_evidence_truncate.proposal.down.sql
var evidenceTruncateProposalDown string

var evidenceTables = []string{"committed_plans", "plan_approval_events", "target_snapshots", "critical_intents", "critical_outcomes"}

// Gap G-2 evidence. Active schema: TRUNCATE bypasses the row-level immutability triggers
// (documented, expected to be closed by the proposal once Lane E numbers it). With the
// proposal applied the same TRUNCATE is rejected, and the down script removes it cleanly.
func TestImmutableEvidenceTruncateGapAndProposal(t *testing.T) {
	ctx := context.Background()
	truncated := func(s *Store, table string) (err error) {
		tx, e := s.pool.Begin(ctx)
		if e != nil {
			t.Fatal(e)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		_, err = tx.Exec(ctx, `TRUNCATE `+table+` CASCADE`)
		return err
	}
	s := newTestStore(t, keyString("evidence-truncate"))
	for _, table := range evidenceTables {
		if err := truncated(s, table); err != nil {
			t.Logf("active schema already rejects TRUNCATE %s (%v); the proposal is redundant for it", table, err)
		} else {
			t.Logf("KNOWN GAP G-2: TRUNCATE %s is accepted by the active schema", table)
		}
	}
	if _, err := s.pool.Exec(ctx, evidenceTruncateProposalUp); err != nil {
		t.Fatalf("proposal up: %v", err)
	}
	for _, table := range evidenceTables {
		if err := truncated(s, table); pgCode(err) != "23514" {
			t.Fatalf("TRUNCATE %s with the proposal applied = %v, want 23514", table, err)
		}
	}
	if _, err := s.pool.Exec(ctx, evidenceTruncateProposalDown); err != nil {
		t.Fatalf("proposal down: %v", err)
	}
	var left int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_trigger WHERE tgname IN ('committed_plans_no_truncate','plan_approval_events_no_truncate','target_snapshots_no_truncate','critical_intents_no_truncate','critical_outcomes_no_truncate') AND NOT tgisinternal`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("proposal down left %d triggers (err %v)", left, err)
	}
}

// Migration 0032 is registered with the production loader, installs a TRUNCATE fence on
// every fenced table, and its down migration removes the whole protection (no partial
// state); re-applying it restores the full set.
func TestRevisionFenceTruncateMigration0032LoadsAndRollsBackCompletely(t *testing.T) {
	migrations, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	var up, down, name string
	for _, m := range migrations {
		if m.Version == 32 {
			up, down, name = m.Up, m.Down, m.Name
		}
	}
	if name != "revision_fence_truncate" || up == "" || down == "" {
		t.Fatalf("migration 0032 not loaded by the production loader: name=%q up=%t down=%t", name, up != "", down != "")
	}
	s := newTestStore(t, keyString("truncate-0032"))
	ctx := context.Background()
	count := func() (triggers, functions int) {
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_trigger t JOIN pg_proc p ON p.oid=t.tgfoid WHERE NOT t.tgisinternal AND p.proname IN ('kubron_fence_truncate','kubron_fence_forbid_truncate')`).Scan(&triggers); err != nil {
			t.Fatal(err)
		}
		if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_proc WHERE proname IN ('kubron_fence_truncate','kubron_fence_forbid_truncate')`).Scan(&functions); err != nil {
			t.Fatal(err)
		}
		return triggers, functions
	}
	// One statement-level trigger per fenced table (the test store also applies the Trigger
	// Ingress proposal, so trigger_sources is included) plus the fence-table TRUNCATE guard.
	wantTriggers := len(fencedTruncateTables) + 1
	if tr, fn := count(); tr != wantTriggers || fn != 2 {
		t.Fatalf("after up: %d triggers (want %d), %d functions (want 2)", tr, wantTriggers, fn)
	}
	if _, err := s.pool.Exec(ctx, down); err != nil {
		t.Fatalf("0032 down: %v", err)
	}
	if tr, fn := count(); tr != 0 || fn != 0 {
		t.Fatalf("0032 down left a partial protection: %d triggers, %d functions", tr, fn)
	}
	if _, err := s.pool.Exec(ctx, `TRUNCATE target_groups CASCADE`); err != nil {
		t.Fatalf("after down TRUNCATE must be unfenced again (documents the rollback): %v", err)
	}
	if _, err := s.pool.Exec(ctx, up); err != nil {
		t.Fatalf("0032 re-up: %v", err)
	}
	// 0032 itself owns every trigger except trigger_sources, which belongs to the Trigger
	// Ingress proposal 0033 and depends on this function: 0033 must be rolled back first, and
	// re-applying 0032 does not (and must not) recreate another migration's trigger.
	if tr, fn := count(); tr != wantTriggers-1 || fn != 2 {
		t.Fatalf("after re-up: %d triggers (want %d owned by 0032), %d functions", tr, wantTriggers-1, fn)
	}
}
