// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"errors"
	"testing"
)

func TestEvaluateActionsPreservesExactActionOrderAndFailsClosed(t *testing.T) {
	first := ActionRef{ID: "read-pods", Version: 2}
	second := ActionRef{ID: "list-nodes", Version: 1}
	base := func(action ActionRef) Input {
		return Input{
			Scope: ScopeRef{
				Kind: ScopeAction, OrganizationID: "org-local", ClusterID: "cluster-a",
				ObjectUID: "uid-a", ActionID: action.ID, ActionVersion: action.Version,
			},
			TargetOwner:     OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-local"},
			ScopeFactsKnown: true,
			PolicySource:    SourceUnavailable,
		}
	}

	got, err := EvaluateActions([]ActionEvaluation{
		{Action: first, Input: base(first)},
		{Action: second, Input: base(second)},
	})
	if err != nil {
		t.Fatalf("EvaluateActions() error = %v", err)
	}
	if len(got) != 2 || got[0].Action != first || got[1].Action != second {
		t.Fatalf("action results lost exact order/references: %#v", got)
	}
	for i, result := range got {
		if result.Decision.Allowed || result.Decision.MutatingAllowed {
			t.Fatalf("result %d unexpectedly allowed without policy source: %#v", i, result.Decision)
		}
	}
}

func TestEvaluateActionsRejectsDuplicateAction(t *testing.T) {
	action := ActionRef{ID: "read-pods", Version: 1}
	input := Input{Scope: ScopeRef{Kind: ScopeAction, ActionID: action.ID, ActionVersion: action.Version}}
	_, err := EvaluateActions([]ActionEvaluation{{Action: action, Input: input}, {Action: action, Input: input}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestEvaluateActionsRejectsMismatchedActionScope(t *testing.T) {
	action := ActionRef{ID: "read-pods", Version: 1}
	input := Input{Scope: ScopeRef{Kind: ScopeAction, ActionID: "list-nodes", ActionVersion: 1}}
	_, err := EvaluateActions([]ActionEvaluation{{Action: action, Input: input}})
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("expected ErrInvalid, got %v", err)
	}
}

func TestEvaluateActionsRejectsMissingAndOversizedSets(t *testing.T) {
	if _, err := EvaluateActions(nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("empty set: expected ErrInvalid, got %v", err)
	}
	actions := make([]ActionEvaluation, 257)
	for i := range actions {
		ref := ActionRef{ID: "action", Version: uint64(i + 1)}
		actions[i] = ActionEvaluation{Action: ref, Input: Input{
			Scope: ScopeRef{Kind: ScopeAction, ActionID: ref.ID, ActionVersion: ref.Version},
		}}
	}
	if _, err := EvaluateActions(actions); !errors.Is(err, ErrInvalid) {
		t.Fatalf("oversized set: expected ErrInvalid, got %v", err)
	}
}
