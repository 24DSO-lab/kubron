// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

func pgUniqueTargetCommand(t *testing.T, base guardrails.ReservationCommand, planID string, limit uint64, target guardrails.TargetIdentity) guardrails.ReservationCommand {
	t.Helper()
	rule := base.Charges[0].Rule
	rule.ID, rule.Dimension, rule.Limit = "unique-targets", autonomy.BudgetUniqueTargets, limit
	window, err := guardrails.ResolveBudgetWindow(rule, base.At)
	if err != nil {
		t.Fatal(err)
	}
	digest, err := target.Digest()
	if err != nil {
		t.Fatal(err)
	}
	cmd := base
	cmd.KeyBase.PlanID, cmd.KeyBase.StepID, cmd.KeyBase.AttemptID = planID, "", ""
	cmd.Target = target
	cmd.Charges = []guardrails.BudgetCharge{{Rule: rule, Amount: 1, Window: window, TargetDigest: digest}}
	return cmd
}

func TestPostgresUniqueTargetsDistinguishAPIVersionKindAndUID(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("budget-target-test"))
	applyBudgetProposal(t, s)
	owner, runID, stepID := insertRunFixture(t, s)
	now := time.Now().UTC().Truncate(time.Microsecond)
	base := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-x", now)
	repo := s.BudgetRepositories()
	original := base.Target

	version, kind, uid := original, original, original
	version.APIVersion = "v1beta1"
	kind.Kind = "ReplicaSet"
	uid.UID = "target-uid-2"
	for i, step := range []struct {
		target guardrails.TargetIdentity
		want   error
	}{
		{original, nil},
		{version, nil}, // same everything except API Version: a distinct target
		{kind, nil},    // same everything except Kind: a distinct target
		{uid, guardrails.ErrExhausted},
		{original, nil}, // exact repeat is not counted again
	} {
		cmd := pgUniqueTargetCommand(t, base, "plan-target-"+string(rune('a'+i)), 3, step.target)
		if _, err := repo.Reserve(context.Background(), cmd); !errors.Is(err, step.want) && !(err == nil && step.want == nil) {
			t.Fatalf("step %d: got %v, want %v", i, err, step.want)
		}
	}
	var admitted, used int
	if err := s.pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM autonomy_budget_targets), (SELECT used_amount FROM autonomy_budget_usage WHERE dimension='unique_targets_per_window')`).Scan(&admitted, &used); err != nil {
		t.Fatal(err)
	}
	if admitted != 3 || used != 3 {
		t.Fatalf("admitted targets=%d used=%d, want 3 and 3 (the rejected UID attempt must leave no trace)", admitted, used)
	}
}

func TestPostgresReserveRejectsTargetWithoutUID(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("budget-uid-test"))
	applyBudgetProposal(t, s)
	owner, runID, stepID := insertRunFixture(t, s)
	cmd := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-x", time.Now().UTC().Truncate(time.Microsecond))
	cmd.Target.UID = ""
	if _, err := s.BudgetRepositories().Reserve(context.Background(), cmd); !errors.Is(err, guardrails.ErrInvalid) {
		t.Fatalf("target without UID was accepted: %v", err)
	}
}

func TestPostgresTargetGroupBudgetRequiresTrustedEvidence(t *testing.T) {
	t.Parallel()
	e := newBudgetEnv(t)
	attemptSequence := 0
	group := func(mutate func(*guardrails.ReservationCommand)) guardrails.ReservationCommand {
		attemptSequence++
		cmd := e.attempts(t, "group-attempts", 3, fmt.Sprintf("attempt-%d", attemptSequence))
		cmd.Charges[0].Rule.Scope = autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: cmd.KeyBase.OrganizationID, TargetGroupID: "group-1"}
		ev, err := guardrails.NewTargetGroupEvidence(cmd.KeyBase.OrganizationID, "group-1", 4, cmd.Target, cmd.KeyBase.PlanID, cmd.PlanDigest)
		if err != nil {
			t.Fatal(err)
		}
		cmd.PlanTargetGroup = guardrails.TargetGroupPin{ID: "group-1", Revision: 4}
		cmd.TargetGroupEvidence = &ev
		if mutate != nil {
			mutate(&cmd)
		}
		return cmd
	}
	before := e.ledgerState(t)
	for name, mutate := range map[string]func(*guardrails.ReservationCommand){
		"missing evidence": func(c *guardrails.ReservationCommand) { c.TargetGroupEvidence = nil },
		"stale revision":   func(c *guardrails.ReservationCommand) { c.PlanTargetGroup.Revision = 5 },
		"other plan": func(c *guardrails.ReservationCommand) {
			ev, _ := guardrails.NewTargetGroupEvidence(c.KeyBase.OrganizationID, "group-1", 4, c.Target, "other-plan", c.PlanDigest)
			c.TargetGroupEvidence = &ev
		},
		"other target": func(c *guardrails.ReservationCommand) {
			other := c.Target
			other.UID = "another-uid"
			ev, _ := guardrails.NewTargetGroupEvidence(c.KeyBase.OrganizationID, "group-1", 4, other, c.KeyBase.PlanID, c.PlanDigest)
			c.TargetGroupEvidence = &ev
		},
	} {
		if _, err := e.repo.Reserve(context.Background(), group(mutate)); !errors.Is(err, guardrails.ErrInvalid) {
			t.Fatalf("%s: got %v, want ErrInvalid", name, err)
		}
		if got := e.ledgerState(t); got != before {
			t.Fatalf("%s: denied command left state behind:\n%s", name, got)
		}
	}
	if _, err := e.repo.Reserve(context.Background(), group(nil)); err != nil {
		t.Fatalf("valid evidence: %v", err)
	}
	if used, reserved := e.counters(t, "group-attempts"); used != 0 || reserved != 1 {
		t.Fatalf("counters used=%d reserved=%d, want 0/1", used, reserved)
	}
}
