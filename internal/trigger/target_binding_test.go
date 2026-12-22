// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"testing"
	"time"
)

func TestSourceTargetBindingsAreServerOwnedAndValidated(t *testing.T) {
	ingress, _, _, _ := fixture(t, time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
	source := ingress.Registry.(testRegistry).source
	source.TargetBindings = map[string]TargetBinding{"production": {SnapshotRef: "snapshot-1"}}
	if err := source.Validate(); err != nil {
		t.Fatalf("valid server-owned target binding rejected: %v", err)
	}

	cases := map[string]map[string]TargetBinding{
		"empty reference":   {"": {SnapshotRef: "snapshot-1"}},
		"invalid snapshot":  {"production": {SnapshotRef: ""}},
		"control character": {"prod\nunsafe": {SnapshotRef: "snapshot-1"}},
	}
	for name, bindings := range cases {
		t.Run(name, func(t *testing.T) {
			candidate := source
			candidate.TargetBindings = bindings
			if err := candidate.Validate(); err == nil {
				t.Fatal("invalid target binding accepted")
			}
		})
	}
}

func TestSourceMutationDigestIncludesTargetBindings(t *testing.T) {
	ingress, _, _, _ := fixture(t, time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
	source := ingress.Registry.(testRegistry).source
	before, err := MutationDigest(source)
	if err != nil {
		t.Fatal(err)
	}
	source.TargetBindings = map[string]TargetBinding{"production": {SnapshotRef: "snapshot-1"}}
	after, err := MutationDigest(source)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("TargetBinding mutation did not change full Source mutation digest")
	}
}

func TestProcessingContextResolvesOnlyItsSourceTargetBinding(t *testing.T) {
	processing := ProcessingContext{
		trigger:        Trigger{TargetReference: TargetReference{Reference: "production"}},
		targetBindings: map[string]TargetBinding{"production": {SnapshotRef: "snapshot-1"}},
	}
	binding, err := processing.TargetBinding()
	if err != nil || binding.SnapshotRef != "snapshot-1" {
		t.Fatalf("source target binding = %#v, %v", binding, err)
	}
	processing.trigger.TargetReference.Reference = "staging"
	if _, err := processing.TargetBinding(); err != ErrNotFound {
		t.Fatalf("unconfigured reference = %v, want ErrNotFound", err)
	}
	processing.trigger.TargetReference.Reference = "\n"
	if _, err := processing.TargetBinding(); err != ErrInvalid {
		t.Fatalf("invalid reference = %v, want ErrInvalid", err)
	}
}
