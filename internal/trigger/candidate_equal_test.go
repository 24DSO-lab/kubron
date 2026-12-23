// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"encoding/json"
	"testing"
)

func TestProcessingContextMatchesMapping(t *testing.T) {
	base := ActionCandidate{CatalogID: "restart", Version: 1, OperationID: "rollout", OperationVersion: 2,
		InputTemplate: json.RawMessage(`{"replicas":1}`)}
	processing := ProcessingContext{mapping: []ActionCandidate{base}}

	same := base
	same.InputTemplate = json.RawMessage(`{"replicas":1}`)
	if !processing.MatchesMapping([]ActionCandidate{same}) {
		t.Fatal("equal mapping with a separate template buffer was rejected")
	}

	for name, change := range map[string]func(*ActionCandidate){
		"catalog":           func(c *ActionCandidate) { c.CatalogID = "other" },
		"version":           func(c *ActionCandidate) { c.Version++ },
		"operation":         func(c *ActionCandidate) { c.OperationID = "other" },
		"operation version": func(c *ActionCandidate) { c.OperationVersion++ },
		"input template":    func(c *ActionCandidate) { c.InputTemplate = json.RawMessage(`{"replicas":2}`) },
	} {
		changed := base
		change(&changed)
		if processing.MatchesMapping([]ActionCandidate{changed}) {
			t.Errorf("changed %s was accepted", name)
		}
	}
	if processing.MatchesMapping(nil) || processing.MatchesMapping([]ActionCandidate{base, base}) {
		t.Error("mapping of a different length was accepted")
	}
}
