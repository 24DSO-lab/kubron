// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"errors"
	"testing"
)

func TestBuiltinCatalogContainsOnlySupportedDiagnosticAction(t *testing.T) {
	catalog, err := NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	operation, err := catalog.Operation(Ref{ID: "incident.investigate", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(operation.ActionRefs) != 1 || operation.ActionRefs[0] != (Ref{ID: "incident.open", Version: 1}) {
		t.Fatalf("unexpected operation action set: %#v", operation.ActionRefs)
	}
	facts, err := catalog.ActionFacts(
		Ref{ID: "incident.investigate", Version: 1},
		Ref{ID: "incident.open", Version: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Execution != ExecutionPlanning || facts.Risk.Level != "low" ||
		len(facts.RequiredLocalPermissions) != 1 || facts.RequiredLocalPermissions[0] != "read" ||
		len(facts.RequiredCapabilities) != 0 || facts.Targets == nil ||
		facts.Targets.Scope != ResourceScopeObject || !facts.Targets.RequireUID ||
		facts.Targets.AllowedKinds[0].Resource != "pods" {
		t.Fatalf("unexpected trusted diagnostic facts: %#v", facts)
	}
	if _, err := catalog.ExecutionAdapter(Ref{ID: "incident.open", Version: 1}); !errors.Is(err, ErrExecutionUnavailable) {
		t.Fatalf("diagnostic catalog unexpectedly supplied an execution adapter: %v", err)
	}
}

func TestBuiltinCatalogRejectsUnsupportedActionsAndInputs(t *testing.T) {
	catalog, err := NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Action(Ref{ID: "deployment.scale", Version: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unsupported mutating action was registered: %v", err)
	}
	if _, err := catalog.ValidateInput(Ref{ID: "incident.open", Version: 1}, map[string]any{
		"kind": "Secret", "namespace": "default", "name": "credentials",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsupported resource kind was accepted: %v", err)
	}
	values, err := catalog.ValidateInput(Ref{ID: "incident.open", Version: 1}, map[string]any{
		"kind": "Pod", "namespace": "default", "name": "api",
	})
	if err != nil {
		t.Fatal(err)
	}
	if values["disableLogs"] != true {
		t.Fatalf("sensitive log capture must default to disabled: %#v", values)
	}
}

 
func TestCurrentActionContractRequiresExactTargetResourceName(t *testing.T) {
	action := sampleAction("deployment.scale", 1)
	action.Targets.AllowedKinds[0].Resource = ""
	if _, err := New(Definition{Action: &action}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("current action without exact API resource accepted: %v", err)
	}
}
