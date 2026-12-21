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

func TestTriggerIngressMigrationIsActiveAndContiguous(t *testing.T) {
	active, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 35 || active[len(active)-1].Version != 35 || active[len(active)-1].Name != "trigger_ingress" {
		t.Fatalf("expected active migrations 0001..0035 ending in trigger_ingress, got %d", len(active))
	}
	if strings.TrimSpace(active[34].Up) == "" || strings.TrimSpace(active[34].Down) == "" {
		t.Fatal("Trigger Ingress migration must retain both up and down SQL")
	}
}
