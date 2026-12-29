// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"sort"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	budgetfile "github.com/24DSO-lab/kubron/internal/run/guardrails/filestore"
)

// desktopAutonomousBudget is an Engine adapter over the existing shared File Budget ledger.
// It owns no ledger or alternate state machine; reservation keys are reconstructed from the
// immutable Plan and exact Run/Step/Attempt identity for both reserve and settlement.
type desktopAutonomousBudget struct {
	store *budgetfile.Store
	plans interface {
		GetPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error)
	}
	clock func() time.Time
}

func newDesktopAutonomousBudget(store *budgetfile.Store, plans interface {
	GetPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error)
}, clock func() time.Time) (*desktopAutonomousBudget, error) {
	if store == nil || plans == nil {
		return nil, guardrails.ErrUnavailable
	}
	if clock == nil {
		clock = time.Now
	}
	return &desktopAutonomousBudget{store: store, plans: plans, clock: clock}, nil
}

func (b *desktopAutonomousBudget) ReserveAttempt(ctx context.Context, req engine.AttemptBudgetRequest) ([]guardrails.ReservationKey, error) {
	if b == nil || b.store == nil || ctx == nil || ctx.Err() != nil {
		return nil, guardrails.ErrUnavailable
	}
	cmd, err := desktopAttemptReservationCommand(req, b.clock().UTC().Round(0))
	if err != nil {
		return nil, err
	}
	receipt, err := b.store.Reserve(ctx, cmd)
	if err != nil {
		return nil, err
	}
	keys := make([]guardrails.ReservationKey, 0, len(receipt.Reservations))
	for _, reservation := range receipt.Reservations {
		if reservation.Key.Validate() != nil || reservation.Key.AttemptID != req.Attempt.ID ||
			reservation.Key.StepID != req.Step.ID || reservation.Key.RunID != req.Run.ID {
			return nil, guardrails.ErrUnavailable
		}
		keys = append(keys, reservation.Key)
	}
	if len(keys) == 0 {
		return nil, guardrails.ErrUnavailable
	}
	return keys, nil
}

func (b *desktopAutonomousBudget) SettleAttempt(ctx context.Context, req engine.AttemptBudgetSettlement) error {
	if b == nil || b.store == nil || b.plans == nil || ctx == nil || ctx.Err() != nil ||
		req.Owner.Validate() != nil || req.AttemptID == "" || req.StepID == "" || req.RunID == "" ||
		req.PlanID == "" || req.PlanDigest == "" || req.EvidenceRef == "" {
		return guardrails.ErrUnavailable
	}
	p, err := b.plans.GetPlan(ctx, req.Owner, req.PlanID)
	if err != nil || p.Validate() != nil || !p.Owner.Equal(req.Owner) || p.Digest != req.PlanDigest {
		return guardrails.ErrUnavailable
	}
	keys, err := desktopAttemptReservationKeys(p, req.RunID, req.StepID, req.AttemptID)
	if err != nil {
		return err
	}
	_, err = b.store.Settle(ctx, guardrails.SettlementCommand{
		Keys: keys, Kind: req.Kind, At: b.clock().UTC().Round(0), EvidenceRef: req.EvidenceRef,
		ProvesNotDispatched: req.ProvesNotDispatched, NoFurtherDispatch: req.NoFurtherDispatch,
	})
	return err
}

func desktopAttemptReservationCommand(req engine.AttemptBudgetRequest, at time.Time) (guardrails.ReservationCommand, error) {
	p := req.Plan
	if p.Validate() != nil || p.Payload.Autonomous == nil || p.Payload.Policy.Effective == nil ||
		len(p.Payload.Operation.Actions) != 1 || at.IsZero() || req.Owner.Validate() != nil {
		return guardrails.ReservationCommand{}, guardrails.ErrUnavailable
	}
	if !req.Owner.Equal(p.Owner) || !req.Run.Owner.Equal(p.Owner) || req.Run.PlanID != p.ID ||
		req.Run.PlanDigest != p.Digest || !req.Step.Owner.Equal(p.Owner) || req.Step.RunID != req.Run.ID ||
		req.Step.Ordinal != 0 || req.Attempt.StepID != req.Step.ID || req.Attempt.ID == "" {
		return guardrails.ReservationCommand{}, guardrails.ErrInvalid
	}
	planned := p.Payload.Operation.Actions[0]
	if req.Step.Action != planned.Action || req.Attempt.Action != planned.Action ||
		req.Step.InputDigest != planned.InputDigest || req.Attempt.InputDigest != req.Step.InputDigest {
		return guardrails.ReservationCommand{}, guardrails.ErrInvalid
	}
	effective, owner, policyRevision, err := desktopAttemptBudgetPolicy(p)
	if err != nil {
		return guardrails.ReservationCommand{}, err
	}
	target := guardrails.TargetIdentity{
		ClusterID: p.Payload.Autonomous.Target.ClusterID, APIGroup: p.Payload.Autonomous.Target.APIGroup,
		APIVersion: p.Payload.Autonomous.Target.APIVersion, Kind: p.Payload.Autonomous.Target.Kind,
		APIResource: p.Payload.Autonomous.Target.APIResource, Namespace: p.Payload.Autonomous.Target.Namespace,
		Name: p.Payload.Autonomous.Target.Name, UID: p.Payload.Autonomous.Target.UID,
	}
	if target.Validate() != nil {
		return guardrails.ReservationCommand{}, guardrails.ErrInvalid
	}
	action := autonomy.ActionRef{ID: planned.Action.ID, Version: planned.Action.Version}
	if action.Validate() != nil {
		return guardrails.ReservationCommand{}, guardrails.ErrInvalid
	}
	var charges []guardrails.BudgetCharge
	for _, rule := range effective.BudgetRules {
		if rule.Dimension != autonomy.BudgetActionAttempts {
			continue
		}
		window, err := guardrails.ResolveBudgetWindow(rule, at)
		if err != nil {
			return guardrails.ReservationCommand{}, guardrails.ErrUnavailable
		}
		charges = append(charges, guardrails.BudgetCharge{Rule: rule, Amount: 1, Window: window})
	}
	if len(charges) == 0 {
		return guardrails.ReservationCommand{}, guardrails.ErrUnavailable
	}
	return guardrails.ReservationCommand{
		KeyBase: guardrails.ReservationKey{OrganizationID: owner.OrganizationID, Owner: owner, RunOwner: owner,
			PlanID: p.ID, PlanDigest: p.Digest, RunID: req.Run.ID, StepID: req.Step.ID, AttemptID: req.Attempt.ID},
		PlanDigest: p.Digest, Action: action, Target: target, PolicyRevision: policyRevision,
		At: at, Charges: charges, AuditRef: req.Attempt.ID,
	}, nil
}

func desktopAttemptReservationKeys(p plan.Plan, runID, stepID, attemptID string) ([]guardrails.ReservationKey, error) {
	if p.Validate() != nil || p.Payload.Autonomous == nil || p.Payload.Policy.Effective == nil ||
		runID == "" || stepID == "" || attemptID == "" || len(p.Payload.Operation.Actions) != 1 {
		return nil, guardrails.ErrUnavailable
	}
	effective, owner, _, err := desktopAttemptBudgetPolicy(p)
	if err != nil {
		return nil, err
	}
	planned := p.Payload.Operation.Actions[0]
	action := autonomy.ActionRef{ID: planned.Action.ID, Version: planned.Action.Version}
	if action.Validate() != nil {
		return nil, guardrails.ErrInvalid
	}
	target := guardrails.TargetIdentity{
		ClusterID: p.Payload.Autonomous.Target.ClusterID, APIGroup: p.Payload.Autonomous.Target.APIGroup,
		APIVersion: p.Payload.Autonomous.Target.APIVersion, Kind: p.Payload.Autonomous.Target.Kind,
		APIResource: p.Payload.Autonomous.Target.APIResource, Namespace: p.Payload.Autonomous.Target.Namespace,
		Name: p.Payload.Autonomous.Target.Name, UID: p.Payload.Autonomous.Target.UID,
	}
	if target.Validate() != nil {
		return nil, guardrails.ErrInvalid
	}
	targetDigest, err := target.Digest()
	if err != nil {
		return nil, guardrails.ErrInvalid
	}
	base := guardrails.ReservationKey{OrganizationID: owner.OrganizationID, Owner: owner, RunOwner: owner,
		PlanID: p.ID, PlanDigest: p.Digest, RunID: runID, StepID: stepID, AttemptID: attemptID,
		Action: action, TargetDigest: targetDigest}
	var keys []guardrails.ReservationKey
	for _, rule := range effective.BudgetRules {
		if rule.Dimension != autonomy.BudgetActionAttempts {
			continue
		}
		key := base
		key.Owner, key.BudgetID, key.BudgetRevision, key.Dimension = rule.Owner, rule.ID, rule.Revision, rule.Dimension
		if key.Validate() != nil {
			return nil, guardrails.ErrUnavailable
		}
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Canonical() < keys[j].Canonical() })
	if len(keys) == 0 {
		return nil, guardrails.ErrUnavailable
	}
	return keys, nil
}

// desktopAttemptBudgetPolicy is the shared provenance validator for reservation and settlement.
// A reservation cannot be created under rules that settlement would later interpret differently.
func desktopAttemptBudgetPolicy(p plan.Plan) (*autonomy.EffectiveConstraints, autonomy.OwnerScope, uint64, error) {
	if p.Validate() != nil || p.Payload.Autonomous == nil || p.Payload.Policy.Effective == nil ||
		len(p.Payload.Operation.Actions) != 1 {
		return nil, autonomy.OwnerScope{}, 0, guardrails.ErrUnavailable
	}
	planned := p.Payload.Operation.Actions[0]
	effective := p.Payload.Policy.Effective
	if p.Payload.Policy.Version == plan.PolicyDecisionVersion {
		matched := false
		for _, decision := range p.Payload.Policy.ActionDecisions {
			if decision.Action != planned.Action {
				continue
			}
			if decision.Effective == nil {
				return nil, autonomy.OwnerScope{}, 0, guardrails.ErrUnavailable
			}
			effective, matched = decision.Effective, true
			break
		}
		if !matched {
			return nil, autonomy.OwnerScope{}, 0, guardrails.ErrUnavailable
		}
	}
	owner := autonomy.OwnerScope{
		Kind: autonomy.OwnerKind(p.Owner.Kind), OrganizationID: p.Owner.OrganizationID, TeamID: p.Owner.TeamID,
	}
	if owner.Validate() != nil {
		return nil, autonomy.OwnerScope{}, 0, guardrails.ErrInvalid
	}
	var policyRevision uint64
	rules := 0
	for _, rule := range effective.BudgetRules {
		if rule.Dimension != autonomy.BudgetActionAttempts {
			continue
		}
		rules++
		if rule.Validate() != nil || rule.Scope.Kind == autonomy.ScopeTargetGroup ||
			rule.Owner.Kind == autonomy.OwnerTeam && owner.Kind != autonomy.OwnerTeam {
			return nil, autonomy.OwnerScope{}, 0, guardrails.ErrUnavailable
		}
		revision := rule.PolicyRevision
		if revision == 0 {
			revision = rule.ProfileRevision
		}
		if revision == 0 || policyRevision != 0 && policyRevision != revision {
			return nil, autonomy.OwnerScope{}, 0, guardrails.ErrUnavailable
		}
		policyRevision = revision
	}
	if rules == 0 {
		return nil, autonomy.OwnerScope{}, 0, guardrails.ErrUnavailable
	}
	return effective, owner, policyRevision, nil
}
