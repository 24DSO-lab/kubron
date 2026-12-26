// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

func TestPlanAttemptChargeResolverUsesOnlyCommittedActionAttemptRules(t *testing.T) {
	rule := testAttemptBudgetRule("attempt-budget", autonomy.BudgetActionAttempts, 1)
	runRule := testAttemptBudgetRule("run-budget", autonomy.BudgetRunsPerWindow, 1)
	req := testAttemptBudgetRequest(rule, runRule)

	cmd, err := (planAttemptChargeResolver{}).ResolveAttemptReservation(context.Background(), req)
	if err != nil {
		t.Fatalf("ResolveAttemptReservation: %v", err)
	}
	if len(cmd.Charges) != 1 || cmd.Charges[0].Rule.ID != rule.ID || cmd.Charges[0].Rule.Dimension != autonomy.BudgetActionAttempts {
		t.Fatalf("unexpected charges: %+v", cmd.Charges)
	}
	if cmd.KeyBase.RunID != req.Run.ID || cmd.KeyBase.StepID != req.Step.ID || cmd.KeyBase.AttemptID != req.Attempt.ID ||
		cmd.PlanDigest != req.Plan.Digest || cmd.Action.ID != req.Step.Action.ID || cmd.Target.UID != req.Plan.Payload.Autonomous.Target.UID {
		t.Fatalf("reservation is not bound to the committed Attempt: %+v", cmd)
	}
}

func TestPlanAttemptChargeResolverUsesExactActionDecisionRules(t *testing.T) {
	rule := testAttemptBudgetRule("attempt-budget", autonomy.BudgetActionAttempts, 1)
	req := testAttemptBudgetRequest(rule)
	req.Plan.Payload.Policy.Version = plan.PolicyDecisionVersion
	req.Plan.Payload.Policy.Effective = &autonomy.EffectiveConstraints{Mode: autonomy.Autonomous}
	req.Plan.Payload.Policy.ActionDecisions = []plan.ActionPolicyDecision{{
		Action: req.Step.Action, Decision: string(autonomy.Autonomous),
		Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Autonomous, BudgetRules: []autonomy.BudgetRule{rule}},
	}}

	cmd, err := (planAttemptChargeResolver{}).ResolveAttemptReservation(context.Background(), req)
	if err != nil {
		t.Fatalf("ResolveAttemptReservation: %v", err)
	}
	if len(cmd.Charges) != 1 || cmd.Charges[0].Rule.ID != rule.ID {
		t.Fatalf("resolver did not charge the exact Step Action's committed rule: %+v", cmd.Charges)
	}
}

func TestPlanAttemptChargeResolverFailsClosedForMixedSourceRevisions(t *testing.T) {
	policyRule := testAttemptBudgetRule("attempt-policy", autonomy.BudgetActionAttempts, 1)
	profileRule := testAttemptBudgetRule("attempt-profile", autonomy.BudgetActionAttempts, 2)
	profileRule.PolicyRef, profileRule.PolicyRevision = "", 0
	profileRule.ProfileRef, profileRule.ProfileRevision = "profile-1", 2
	req := testAttemptBudgetRequest(policyRule, profileRule)

	if _, err := (planAttemptChargeResolver{}).ResolveAttemptReservation(context.Background(), req); err != autonomy.ErrUnavailable {
		t.Fatalf("mixed source revisions must fail closed, got %v", err)
	}
}

func TestPlanAttemptChargeResolverFailsClosedWithoutActionAttemptRule(t *testing.T) {
	req := testAttemptBudgetRequest(testAttemptBudgetRule("run-budget", autonomy.BudgetRunsPerWindow, 1))
	if _, err := (planAttemptChargeResolver{}).ResolveAttemptReservation(context.Background(), req); err != autonomy.ErrUnavailable {
		t.Fatalf("missing Action-attempt Budget must fail closed, got %v", err)
	}
}

func TestPlanAttemptChargeResolverRejectsMismatchedAttempt(t *testing.T) {
	req := testAttemptBudgetRequest(testAttemptBudgetRule("attempt-budget", autonomy.BudgetActionAttempts, 1))
	req.Attempt.StepID = "another-step"
	if _, err := (planAttemptChargeResolver{}).ResolveAttemptReservation(context.Background(), req); err != autonomy.ErrInvalid {
		t.Fatalf("mismatched Attempt must be rejected, got %v", err)
	}
}

func testAttemptBudgetRequest(rules ...autonomy.BudgetRule) engine.AttemptBudgetRequest {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	action := plan.ActionRef{ID: "action-1", Version: 1}
	target := autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
		APIResource: "deployments", Namespace: "default", Name: "app", UID: "uid-1"}
	inputDigest := plan.Digest([]byte("canonical-input"))
	p := plan.Plan{
		ID: "plan-1", Owner: owner, Digest: plan.Digest([]byte("committed-plan")),
		Payload: plan.Payload{
			Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "operation-1", Version: 1},
				Actions: []plan.ActionInput{{Action: action, SchemaVersion: 1, CanonicalInputs: json.RawMessage("{}"), InputDigest: inputDigest}}},
			Policy:     plan.PolicyDecision{Effective: &autonomy.EffectiveConstraints{BudgetRules: rules}},
			Autonomous: &plan.AutonomousProvenance{Target: target},
		},
	}
	run := engine.Run{ID: "run-1", Owner: owner, PlanID: p.ID, PlanDigest: p.Digest}
	step := engine.Step{ID: "step-1", Owner: owner, RunID: run.ID, Ordinal: 0, Action: action, InputDigest: inputDigest}
	attempt := engine.Attempt{ID: "attempt-1", StepID: step.ID, Action: action, InputDigest: inputDigest}
	return engine.AttemptBudgetRequest{Owner: owner, Plan: p, Run: run, Step: step, Attempt: attempt}
}

func testAttemptBudgetRule(id string, dimension autonomy.BudgetDimension, revision uint64) autonomy.BudgetRule {
	now := time.Now().UTC()
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	return autonomy.BudgetRule{
		SchemaVersion: 1, ID: id, Owner: owner,
		Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
		Dimension: dimension, Limit: 10, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour},
		Revision: 1, PolicyRef: "policy-1", PolicyRevision: revision, Lifecycle: autonomy.Active,
		Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "user-1", UpdatedByKind: "user",
			UpdatedByID: "user-1", CreatedAt: now, UpdatedAt: now},
	}
}
