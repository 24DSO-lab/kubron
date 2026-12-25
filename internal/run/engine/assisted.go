// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import "github.com/24DSO-lab/kubron/internal/plan"

// ValidateAssistedRun proves the persisted Run was created from an explicit user-triggered
// request for this exact committed Plan. CreateRunService authenticates RequestedBy at the
// application boundary before persistence; the worker consumes this immutable provenance and
// does not depend on a live HTTP/browser session.
func ValidateAssistedRun(run Run, p plan.Plan) error {
	if run.ID == "" || run.Owner.Validate() != nil || !run.Owner.Equal(p.Owner) ||
		run.PlanID != p.ID || run.PlanDigest != p.Digest || run.CreatedAt.IsZero() ||
		run.Trigger.Validate() != nil || run.Trigger != p.Payload.Provenance ||
		run.Initiator != p.Payload.Provenance.Initiator || run.RequestedBy.Validate() != nil ||
		(run.RequestedBy != run.Initiator && (run.RequestedBy.Kind != "scheduler" || run.CorrelationRef == "")) ||
		run.Trigger.CreatedAt.After(run.CreatedAt) {
		return ErrBlocked
	}
	switch run.Trigger.TriggerKind {
	case "user", "manual", "api":
		return nil
	default:
		return ErrBlocked
	}
}
