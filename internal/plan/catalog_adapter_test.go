// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
)

func currentCatalogForAdapterTest(t *testing.T) (*actioncatalog.Catalog, actioncatalog.Schema) {
	t.Helper()
	schema := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeObject, Properties: map[string]actioncatalog.Schema{
		"name":  {Version: 1, Type: actioncatalog.TypeString},
		"count": {Version: 1, Type: actioncatalog.TypeInteger, Default: json.Number("3"), HasDefault: true},
	}, Required: []string{"name"}}
	action := actioncatalog.ActionDefinition{
		ID: "action.test", Version: 1, ContractVersion: actioncatalog.SupportedActionContractVersion,
		Execution:     actioncatalog.ExecutionPlanning,
		Risk:          actioncatalog.Risk{Score: 1, Level: "low", Impact: "low", BlastRadius: "single"},
		Targets:       &actioncatalog.TargetConstraints{Scope: actioncatalog.ResourceScopeNamespace},
		Authorization: &actioncatalog.AuthorizationRequirements{RequiredLocalPermissions: []string{"read"}},
		Approvals:     &actioncatalog.ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true},
		Budget:        &actioncatalog.ExecutionBudget{TimeoutMillis: 1000, MaxTargets: 1, MaxRequests: 1},
		Audit:         &actioncatalog.AuditRequirements{Events: []string{"action.intent"}},
		InputSchema:   schema,
	}
	op := actioncatalog.OperationDefinition{ID: "operation.test", Version: 1, ActionRefs: []actioncatalog.Ref{{ID: action.ID, Version: action.Version}}}
	catalog, err := actioncatalog.New(
		actioncatalog.Definition{Action: &action},
		actioncatalog.Definition{Operation: &op},
	)
	if err != nil {
		t.Fatal(err)
	}
	return catalog, schema
}

func TestCatalogAdapterResolvesExactActionAuthorizationFacts(t *testing.T) {
	catalog, _ := currentCatalogForAdapterTest(t)
	adapter := CatalogAdapter{Catalog: catalog}
	facts, err := adapter.ActionFacts(
		OperationRef{ID: "operation.test", Version: 1},
		ActionRef{ID: "action.test", Version: 1},
	)
	if err != nil {
		t.Fatalf("resolve exact action facts: %v", err)
	}
	if facts.Operation != (actioncatalog.Ref{ID: "operation.test", Version: 1}) ||
		facts.Action != (actioncatalog.Ref{ID: "action.test", Version: 1}) ||
		facts.Historical || len(facts.RequiredLocalPermissions) != 1 ||
		facts.RequiredLocalPermissions[0] != "read" || facts.Targets == nil ||
		facts.Targets.Scope != actioncatalog.ResourceScopeNamespace || facts.Approvals == nil ||
		facts.Approvals.Quorum != 1 || facts.Budget == nil || facts.Budget.TimeoutMillis != 1000 ||
		facts.Audit == nil || len(facts.Audit.Events) != 1 {
		t.Fatalf("unexpected trusted action facts: %+v", facts)
	}
	if _, err := adapter.ActionFacts(
		OperationRef{ID: "operation.test", Version: 1},
		ActionRef{ID: "action.other", Version: 1},
	); !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrUnavailable) {
		t.Fatalf("non-member action was not rejected: %v", err)
	}
}

func TestCatalogAdapterKeepsTechnicalCapabilityOnlyFactsResolvable(t *testing.T) {
	catalog, _ := currentCatalogForAdapterTest(t)
	action, err := catalog.Action(actioncatalog.Ref{ID: "action.test", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	action.Authorization.RequiredLocalPermissions = nil
	action.Authorization.RequiredCapabilities = []actioncatalog.CapabilityRequirement{{ID: "kubernetes.read"}}
	op, err := catalog.Operation(actioncatalog.Ref{ID: "operation.test", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	technicalCatalog, err := actioncatalog.New(
		actioncatalog.Definition{Action: &action},
		actioncatalog.Definition{Operation: &op},
	)
	if err != nil {
		t.Fatal(err)
	}
	facts, err := (CatalogAdapter{Catalog: technicalCatalog}).ActionFacts(
		OperationRef{ID: "operation.test", Version: 1},
		ActionRef{ID: "action.test", Version: 1},
	)
	if err != nil {
		t.Fatalf("resolve technical-only Action facts: %v", err)
	}
	if len(facts.RequiredLocalPermissions) != 0 {
		t.Fatalf("technical-only Action acquired local permissions: %+v", facts.RequiredLocalPermissions)
	}
	if len(facts.RequiredCapabilities) != 1 || facts.RequiredCapabilities[0].ID != "kubernetes.read" {
		t.Fatalf("technical capability facts were lost: %+v", facts.RequiredCapabilities)
	}
}

func TestCatalogAdapterInputDigestCompatibleWithLaneA(t *testing.T) {
	catalog, schema := currentCatalogForAdapterTest(t)
	raw, _ := json.Marshal(map[string]any{"name": "demo"})
	values, expected, err := actioncatalog.NormalizeAndDigest(schema, map[string]any{"name": "demo"})
	if err != nil {
		t.Fatal(err)
	}
	canonical, _ := json.Marshal(values)
	got, version, err := (CatalogAdapter{Catalog: catalog}).NormalizeOperation(context.Background(), OperationRef{ID: "operation.test", Version: 1},
		[]ActionInput{{Action: ActionRef{ID: "action.test", Version: 1}, SchemaVersion: 1, CanonicalInputs: raw, InputDigest: expected}})
	if err != nil {
		t.Fatal(err)
	}
	if version == "" || got.Actions[0].InputDigest != expected || string(got.Actions[0].CanonicalInputs) != string(canonical) {
		t.Fatalf("Lane A/B mismatch: %q %q %q", version, got.Actions[0].InputDigest, canonical)
	}
	if err := got.Actions[0].Validate(); err != nil {
		t.Fatal(err)
	}
	var normalized map[string]any
	decoder := json.NewDecoder(strings.NewReader(string(got.Actions[0].CanonicalInputs)))
	decoder.UseNumber()
	if err := decoder.Decode(&normalized); err != nil {
		t.Fatal(err)
	}
	_, reverseDigest, err := actioncatalog.NormalizeAndDigest(schema, normalized)
	if err != nil {
		t.Fatal(err)
	}
	if reverseDigest != got.Actions[0].InputDigest {
		t.Fatalf("B-to-A digest mismatch: %s != %s", reverseDigest, got.Actions[0].InputDigest)
	}
}

func TestCatalogAdapterRejectsHistoricalCatalogButKeepsReferencesResolvable(t *testing.T) {
	schema := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeObject, Properties: map[string]actioncatalog.Schema{
		"name": {Version: 1, Type: actioncatalog.TypeString},
	}, Required: []string{"name"}}
	action := actioncatalog.ActionDefinition{
		ID: "action.test", Version: 1, Execution: actioncatalog.ExecutionPlanning,
		Risk:        actioncatalog.Risk{Score: 1, Level: "low", Impact: "low", BlastRadius: "single"},
		InputSchema: schema,
	}
	op := actioncatalog.OperationDefinition{ID: "operation.test", Version: 1, ActionRefs: []actioncatalog.Ref{{ID: action.ID, Version: action.Version}}}
	catalog, err := actioncatalog.NewHistorical(
		actioncatalog.Definition{Action: &action},
		actioncatalog.Definition{Operation: &op},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Action(actioncatalog.Ref{ID: "action.test", Version: 1}); err != nil {
		t.Fatalf("historical Action reference is no longer resolvable: %v", err)
	}
	_, _, err = (CatalogAdapter{Catalog: catalog}).NormalizeOperation(
		context.Background(),
		OperationRef{ID: "operation.test", Version: 1},
		[]ActionInput{{Action: ActionRef{ID: "action.test", Version: 1}, SchemaVersion: 1, CanonicalInputs: []byte(`{"name":"demo"}`)}},
	)
	if !errors.Is(err, actioncatalog.ErrHistoricalCatalog) {
		t.Fatalf("ordinary CatalogAdapter bypassed historical catalog restriction: %v", err)
	}
}
