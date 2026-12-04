// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import "testing"

func TestNewDesktopCatalogIsPlanningOnlyAndBounded(t *testing.T) {
	catalog, err := NewDesktopCatalog()
	if err != nil {
		t.Fatalf("NewDesktopCatalog() error = %v", err)
	}
	version, err := catalog.Version()
	if err != nil || version == "" {
		t.Fatalf("Version() = %q, %v", version, err)
	}

	op, err := catalog.Operation(Ref{ID: "plan.review-targets", Version: 1})
	if err != nil {
		t.Fatalf("Operation() error = %v", err)
	}
	if len(op.ActionRefs) != 1 || op.ActionRefs[0] != (Ref{ID: "plan.review-target-snapshot", Version: 1}) {
		t.Fatalf("unexpected operation actions: %#v", op.ActionRefs)
	}
	facts, err := catalog.ActionFacts(Ref{ID: op.ID, Version: op.Version}, op.ActionRefs[0])
	if err != nil {
		t.Fatalf("ActionFacts() error = %v", err)
	}
	if facts.Execution != ExecutionPlanning || facts.Risk.Score != 0 ||
		facts.Targets == nil || facts.Targets.Scope != ResourceScopeCluster ||
		len(facts.RequiredLocalPermissions) != 1 || facts.RequiredLocalPermissions[0] != "read" ||
		len(facts.RequiredCapabilities) != 0 {
		t.Fatalf("unexpected planning action facts: %#v", facts)
	}
	if _, err := catalog.ExecutionAdapter(op.ActionRefs[0]); err != ErrExecutionUnavailable {
		t.Fatalf("ExecutionAdapter() error = %v, want ErrExecutionUnavailable", err)
	}
}
