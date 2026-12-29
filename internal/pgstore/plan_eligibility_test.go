// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
)

func productionEligibilityValidator(t *testing.T) PlanActionValidator {
	t.Helper()
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return func(payload plan.OperationPayload, in plan.ActionInput, resolved target.ResolvedTarget,
		approvals plan.ApprovalRequirements, autonomous bool) error {
		if autonomous {
			return plan.ValidateAutonomousCommitAction(catalog, payload, in, resolved, approvals)
		}
		return plan.ValidateCommitAction(catalog, payload, in, resolved, approvals)
	}
}

// The destructive resolver (fixture: always false) can never admit an Action by itself: the
// independent eligibility validator is consulted at ValidateForExecution and its verdict wins.
func TestPostgresPlanValidateForExecutionAppliesActionEligibility(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, digest := pgPlanFixture(t, s, "eligibility-exec", "audit-eligibility-exec")
	repo := commitPGPlan(t, s, p, owner, digest, "eligibility-exec-commit")
	ctx := context.Background()
	if err := repo.ValidateForExecution(ctx, owner, p); err != nil {
		t.Fatalf("baseline Plan must validate: %v", err)
	}

	var calls atomic.Int32
	repo.actionValidator = func(plan.OperationPayload, plan.ActionInput, target.ResolvedTarget, plan.ApprovalRequirements, bool) error {
		calls.Add(1)
		return plan.ErrForbidden
	}
	if err := repo.ValidateForExecution(ctx, owner, p); !errors.Is(err, plan.ErrForbidden) || calls.Load() == 0 {
		t.Fatalf("ineligible Action must block execution via the validator (err=%v calls=%d)", err, calls.Load())
	}

	repo.actionValidator = nil
	if err := repo.ValidateForExecution(ctx, owner, p); err == nil {
		t.Fatal("a missing eligibility validator must fail closed")
	}

	// The real production validator knows only Catalog Actions: an unknown Operation/Action pair
	// (the synthetic fixture one) is unavailable, never eligible.
	repo.actionValidator = productionEligibilityValidator(t)
	if err := repo.ValidateForExecution(ctx, owner, p); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("unknown Action facts must be refused at execution, got %v", err)
	}
}

func TestPostgresPlanCommitAppliesActionEligibility(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	p, owner, digest := pgPlanFixture(t, s, "eligibility-commit", "audit-eligibility-commit")
	if err := s.SetPlanActionValidator(productionEligibilityValidator(t)); err != nil {
		t.Fatal(err)
	}
	if _, err := commitPGPlanExpectError(t, s, p, owner, digest, "eligibility-commit-key"); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("CommitPlan with unknown Action facts = %v, want unavailable", err)
	}
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetPlanByID(context.Background(), p.ID); err == nil {
		t.Fatal("a refused Plan must not be persisted")
	}
}
