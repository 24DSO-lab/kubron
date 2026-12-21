// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import "fmt"

// ActionEvaluation is the complete, action-scoped trusted input to one policy evaluation.
// Inputs are intentionally not shared between actions: applicability, risk, approvals and
// budget facts can differ even when actions belong to the same Operation.
type ActionEvaluation struct {
	Action ActionRef
	Input  Input
}

// ActionDecision is the immutable result for one exact Action version.
type ActionDecision struct {
	Action   ActionRef
	Decision Decision
}

// EvaluateActions evaluates every exact Action independently and preserves operation order.
// It rejects duplicate or mismatched action scopes rather than silently combining facts from
// different actions. Callers must provide a complete trusted Input for each action; missing
// policy/identity/approval/budget sources remain fail-closed through Evaluate.
func EvaluateActions(actions []ActionEvaluation) ([]ActionDecision, error) {
	if len(actions) == 0 || len(actions) > 256 {
		return nil, fmt.Errorf("%w: action evaluations", ErrInvalid)
	}

	seen := make(map[ActionRef]struct{}, len(actions))
	out := make([]ActionDecision, 0, len(actions))
	for _, item := range actions {
		if err := item.Action.Validate(); err != nil {
			return nil, fmt.Errorf("%w: action reference", ErrInvalid)
		}
		if _, exists := seen[item.Action]; exists {
			return nil, fmt.Errorf("%w: duplicate action reference", ErrInvalid)
		}
		seen[item.Action] = struct{}{}

		in := item.Input
		if in.Scope.Kind != ScopeAction ||
			in.Scope.ActionID != item.Action.ID ||
			in.Scope.ActionVersion != item.Action.Version {
			return nil, fmt.Errorf("%w: action scope does not match exact action reference", ErrInvalid)
		}
		if in.Action != nil && !in.Action.Equal(item.Action) {
			return nil, fmt.Errorf("%w: conflicting action input", ErrInvalid)
		}
		ref := item.Action
		in.Action = &ref
		out = append(out, ActionDecision{Action: item.Action, Decision: Evaluate(in)})
	}
	return out, nil
}
