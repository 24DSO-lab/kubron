// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"errors"
	"testing"
	"time"
)

func TestActionCandidatesAreServerOwnedAndBounded(t *testing.T) {
	ingress, _, _, _ := fixture(t, time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC))
	source := ingress.Registry.(testRegistry).source
	got, err := ActionCandidates(source, "deployment.changed", "1")
	if err != nil || len(got) != 1 || got[0].CatalogID != "observe" {
		t.Fatalf("mapping: %#v %v", got, err)
	}
	if _, err := ActionCandidates(source, "deployment.changed", "2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unsupported event version: %v", err)
	}
	source.Mappings["deployment.changed@1"] = []ActionCandidate{{CatalogID: "arbitrary", Version: 0}}
	if _, err := ActionCandidates(source, "deployment.changed", "1"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid server mapping: %v", err)
	}
}

func TestExactTargetRequiresUID(t *testing.T) {
	target := ExactTarget{SnapshotRef: "snapshot-1", ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
		Resource: "deployments", Namespace: "default", Name: "api", UID: "uid-123"}
	if err := target.Validate(); err != nil {
		t.Fatal(err)
	}
	target.UID = ""
	if !errors.Is(target.Validate(), ErrInvalid) {
		t.Fatal("target without UID was accepted")
	}
	target.UID = "uid-123"
	target.ClusterID = ""
	if !errors.Is(target.Validate(), ErrInvalid) {
		t.Fatal("target without cluster ownership was accepted")
	}
}


func TestActionCandidateRequiresExactStaticPlanMapping(t *testing.T) {
	legacy := ActionCandidate{CatalogID: "scale", Version: 1}
	if legacy.HasStaticPlanMapping() {
		t.Fatal("legacy action candidate unexpectedly executable")
	}
	candidate := ActionCandidate{
		CatalogID: "scale", Version: 2,
		OperationID: "deployment-scale", OperationVersion: 3,
		InputTemplate: []byte(`{"replicas":3}`),
	}
	if !candidate.HasStaticPlanMapping() {
		t.Fatal("valid static mapping was rejected")
	}
	inputs, err := candidate.StaticInputs()
	if err != nil || string(inputs) != `{"replicas":3}` {
		t.Fatalf("static inputs: %s, %v", inputs, err)
	}
	inputs[0] = '['
	if string(candidate.InputTemplate) != `{"replicas":3}` {
		t.Fatal("StaticInputs returned mutable Source configuration")
	}
	for _, invalid := range []ActionCandidate{
		{CatalogID: "scale", Version: 2, OperationID: "deployment-scale", OperationVersion: 3},
		{CatalogID: "scale", Version: 2, OperationID: "deployment-scale", OperationVersion: 3, InputTemplate: []byte(`[]`)},
		{CatalogID: "scale", Version: 2, OperationID: "deployment-scale", OperationVersion: 3, InputTemplate: []byte(`{"replicas":3} false`)},
		{CatalogID: "scale", Version: 2, OperationID: "deployment-scale", InputTemplate: []byte(`{"replicas":3}`)},
	} {
		if invalid.HasStaticPlanMapping() {
			t.Fatalf("invalid mapping accepted: %#v", invalid)
		}
	}
}


func TestProcessingContextStaticActionMappingRequiresOneExactCandidate(t *testing.T) {
	candidate := ActionCandidate{
		CatalogID: "scale", Version: 2,
		OperationID: "deployment-scale", OperationVersion: 3,
		InputTemplate: []byte(`{"replicas":3}`),
	}
	processing := ProcessingContext{mapping: []ActionCandidate{candidate}}
	got, err := processing.StaticActionMapping()
	if err != nil || got.OperationID != candidate.OperationID || string(got.InputTemplate) != string(candidate.InputTemplate) {
		t.Fatalf("static mapping: %#v, %v", got, err)
	}
	got.InputTemplate[0] = '['
	again, err := processing.StaticActionMapping()
	if err != nil || string(again.InputTemplate) != `{"replicas":3}` {
		t.Fatal("mapping template was not isolated from caller mutation")
	}
	for _, candidates := range [][]ActionCandidate{
		nil,
		{{CatalogID: "legacy", Version: 1}},
		{candidate, candidate},
	} {
		if _, err := (ProcessingContext{mapping: candidates}).StaticActionMapping(); !errors.Is(err, ErrNotFound) {
			t.Fatalf("ambiguous or legacy mapping accepted: %#v, %v", candidates, err)
		}
	}
}
