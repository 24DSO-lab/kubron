// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// planAttemptChargeResolver derives Action-attempt charges exclusively from the committed Plan
// and durable Run/Step/Attempt records. It never accepts budget dimensions or target identity
// from trigger payloads or worker-supplied values.
type planAttemptChargeResolver struct{}

func (planAttemptChargeResolver) ResolveAttemptReservation(ctx context.Context, req engine.AttemptBudgetRequest) (guardrails.ReservationCommand, error) {
	if err := ctx.Err(); err != nil {
		return guardrails.ReservationCommand{}, err
	}
	p := req.Plan
	auto := p.Payload.Autonomous
	if auto == nil || p.Payload.Policy.Effective == nil || len(p.Payload.Operation.Actions) != 1 {
		return guardrails.ReservationCommand{}, autonomy.ErrUnavailable
	}
	plannedAction := p.Payload.Operation.Actions[0]
	effective := p.Payload.Policy.Effective
	if p.Payload.Policy.Version == plan.PolicyDecisionVersion {
		matched := false
		for _, actionDecision := range p.Payload.Policy.ActionDecisions {
			if actionDecision.Action == plannedAction.Action {
				effective = actionDecision.Effective
				matched = true
				break
			}
		}
		if !matched || effective == nil {
			return guardrails.ReservationCommand{}, autonomy.ErrUnavailable
		}
	}
	if req.Owner != p.Owner || req.Run.Owner != p.Owner || req.Run.PlanID != p.ID || req.Run.PlanDigest != p.Digest ||
		req.Step.Owner != p.Owner || req.Step.RunID != req.Run.ID || req.Attempt.StepID != req.Step.ID ||
		req.Step.Ordinal != 0 || req.Attempt.ID == "" {
		return guardrails.ReservationCommand{}, autonomy.ErrInvalid
	}
	if req.Step.Action != plannedAction.Action || req.Attempt.Action != plannedAction.Action ||
		req.Step.InputDigest != plannedAction.InputDigest || req.Attempt.InputDigest != req.Step.InputDigest {
		return guardrails.ReservationCommand{}, autonomy.ErrInvalid
	}
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerKind(p.Owner.Kind), OrganizationID: p.Owner.OrganizationID, TeamID: p.Owner.TeamID}
	if owner.Validate() != nil {
		return guardrails.ReservationCommand{}, autonomy.ErrInvalid
	}
	target := guardrails.TargetIdentity{
		ClusterID: auto.Target.ClusterID, APIGroup: auto.Target.APIGroup, APIVersion: auto.Target.APIVersion,
		Kind: auto.Target.Kind, APIResource: auto.Target.APIResource, Namespace: auto.Target.Namespace,
		Name: auto.Target.Name, UID: auto.Target.UID,
	}
	if target.Validate() != nil {
		return guardrails.ReservationCommand{}, autonomy.ErrInvalid
	}
	action := autonomy.ActionRef{ID: plannedAction.Action.ID, Version: plannedAction.Action.Version}
	if action.Validate() != nil {
		return guardrails.ReservationCommand{}, autonomy.ErrInvalid
	}
	var sourceRevision uint64
	charges := make([]guardrails.BudgetCharge, 0)
	for _, rule := range effective.BudgetRules {
		if rule.Dimension != autonomy.BudgetActionAttempts {
			continue
		}
		if rule.Validate() != nil || rule.Scope.Kind == autonomy.ScopeTargetGroup {
			return guardrails.ReservationCommand{}, autonomy.ErrUnavailable
		}
		revision := rule.PolicyRevision
		if revision == 0 {
			revision = rule.ProfileRevision
		}
		if revision == 0 {
			return guardrails.ReservationCommand{}, autonomy.ErrUnavailable
		}
		if sourceRevision == 0 {
			sourceRevision = revision
		} else if sourceRevision != revision {
			// ReservationCommand has one revision field. Until its contract is widened,
			// mixed Policy/Profile revisions are rejected rather than misrepresented.
			return guardrails.ReservationCommand{}, autonomy.ErrUnavailable
		}
		charges = append(charges, guardrails.BudgetCharge{Rule: rule, Amount: 1})
	}
	if len(charges) == 0 {
		return guardrails.ReservationCommand{}, autonomy.ErrUnavailable
	}
	cmd := guardrails.ReservationCommand{
		KeyBase: guardrails.ReservationKey{
			OrganizationID: owner.OrganizationID, Owner: owner, RunOwner: owner,
			PlanID: p.ID, PlanDigest: p.Digest, RunID: req.Run.ID,
			StepID: req.Step.ID, AttemptID: req.Attempt.ID,
		},
		PlanDigest: p.Digest, Action: action, Target: target, PolicyRevision: sourceRevision,
		Charges: charges, AuditRef: req.Attempt.ID,
	}
	// ReserveAtDatabaseTime fills the database timestamp and resolved Budget windows
	// before the repository validates and persists this command.
	return cmd, nil
}
