// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"strings"
	"testing"
)

func TestEmbeddedMigrationsAreValid(t *testing.T) {
	t.Parallel()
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

func TestPhase6MigrationsAreActiveAndContiguous(t *testing.T) {
	t.Parallel()
	active, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 42 || active[len(active)-1].Version != 42 || active[len(active)-1].Name != "local_permission_grants" {
		t.Fatalf("expected active migrations 0001..0042 ending in local permission grants, got %d", len(active))
	}
	want := map[int]string{35: "trigger_ingress", 36: "budget_ledger", 37: "autonomy_controls", 38: "parent_runs", 39: "goals", 40: "goal_verification", 41: "goal_verification_document", 42: "local_permission_grants"}
	for version, name := range want {
		m := active[version-1]
		if m.Name != name || strings.TrimSpace(m.Up) == "" || strings.TrimSpace(m.Down) == "" {
			t.Fatalf("migration %04d = %+v, want %q with up/down SQL", version, m, name)
		}
	}
}
