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
