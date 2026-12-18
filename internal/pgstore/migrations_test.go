// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"strings"
	"testing"
)

func TestEmbeddedMigrationsAreValid(t *testing.T) {
	ms, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) == 0 {
		t.Fatal("no migrations")
	}
	for i, m := range ms {
		if m.Version != i+1 {
			t.Errorf("migration sequence is not contiguous at index %d: got version %d", i, m.Version)
		}
		if strings.TrimSpace(m.Up) == "" || strings.TrimSpace(m.Down) == "" {
			t.Errorf("%04d_%s: empty up or down", m.Version, m.Name)
		}
	}
}

func TestTriggerIngressMigrationIsProposedButNotExecutable(t *testing.T) {
	up, err := migrationProposalsFS.ReadFile("migration-proposals/0035_trigger_ingress.up.sql")
	if err != nil {
		t.Fatalf("read proposed up migration: %v", err)
	}
	down, err := migrationProposalsFS.ReadFile("migration-proposals/0035_trigger_ingress.down.sql")
	if err != nil {
		t.Fatalf("read proposed down migration: %v", err)
	}
	if strings.TrimSpace(string(up)) == "" || strings.TrimSpace(string(down)) == "" {
		t.Fatal("proposed Trigger Ingress migration must retain both up and down SQL")
	}
	active, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 34 || active[len(active)-1].Version != 34 || active[len(active)-1].Name != "immutable_rollout_binding" {
		t.Fatalf("expected active migrations 0001..0034 ending in immutable_rollout_binding, got %d", len(active))
	}
	for _, migration := range active {
		if migration.Version == 35 || migration.Name == "trigger_ingress" {
			t.Fatalf("proposed Trigger Ingress migration was loaded as active: %+v", migration)
		}
	}
}
