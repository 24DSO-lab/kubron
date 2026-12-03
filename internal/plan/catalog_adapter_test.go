// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
)

func TestCatalogAdapterInputDigestCompatibleWithLaneA(t *testing.T) {
	schema := actioncatalog.Schema{Version: 1, Type: actioncatalog.TypeObject, Properties: map[string]actioncatalog.Schema{
		"name":  {Version: 1, Type: actioncatalog.TypeString},
		"count": {Version: 1, Type: actioncatalog.TypeInteger, Default: json.Number("3"), HasDefault: true},
	}, Required: []string{"name"}}
	catalog, err := actioncatalog.NewHistorical(
		actioncatalog.Definition{Action: &actioncatalog.ActionDefinition{ID: "action.test", Version: 1, Execution: actioncatalog.ExecutionPlanning, Risk: actioncatalog.Risk{Score: 1, Level: "low", Impact: "low", BlastRadius: "single"}, InputSchema: schema}},
		actioncatalog.Definition{Operation: &actioncatalog.OperationDefinition{ID: "operation.test", Version: 1, ActionRefs: []actioncatalog.Ref{{ID: "action.test", Version: 1}}}},
	)
	if err != nil {
		t.Fatal(err)
	}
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
