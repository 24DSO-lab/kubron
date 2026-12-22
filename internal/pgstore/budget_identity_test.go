// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

func TestPostgresBudgetReservationRequiresAuthoritativeActionAndTargetIdentity(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("budget-authoritative-identity"))
	applyBudgetProposal(t, s)
	owner, runID, stepID := insertRunFixture(t, s)
	now := time.Now().UTC().Truncate(time.Microsecond)
	cmd := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-authoritative", now)
	repo := s.BudgetRepositories()

	mutations := []struct {
		name   string
		mutate func(*guardrails.ReservationCommand)
	}{
		{"action-id", func(c *guardrails.ReservationCommand) { c.Action.ID = "action.other" }},
		{"action-version", func(c *guardrails.ReservationCommand) { c.Action.Version = 2 }},
		{"target-cluster-id", func(c *guardrails.ReservationCommand) { c.Target.ClusterID = "cluster-other" }},
		{"target-api-group", func(c *guardrails.ReservationCommand) { c.Target.APIGroup = "batch" }},
		{"target-api-version", func(c *guardrails.ReservationCommand) { c.Target.APIVersion = "v2" }},
		{"target-kind", func(c *guardrails.ReservationCommand) { c.Target.Kind = "Job" }},
		{"target-api-resource", func(c *guardrails.ReservationCommand) { c.Target.APIResource = "jobs" }},
		{"target-namespace", func(c *guardrails.ReservationCommand) { c.Target.Namespace = "other" }},
		{"target-name", func(c *guardrails.ReservationCommand) { c.Target.Name = "other" }},
		{"target-uid", func(c *guardrails.ReservationCommand) { c.Target.UID = "uid-other" }},
	}
	for _, tc := range mutations {
		t.Run(tc.name, func(t *testing.T) {
			bad := cmd
			bad.Charges = append([]guardrails.BudgetCharge(nil), cmd.Charges...)
			tc.mutate(&bad)
			if _, err := repo.Reserve(context.Background(), bad); err == nil {
				t.Fatalf("tampered %s was accepted before first reservation", tc.name)
			}
		})
	}
	var reservations int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_budget_reservations WHERE run_id=$1`, string(runID)).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if reservations != 0 {
		t.Fatalf("invalid identity attempts created %d reservations", reservations)
	}
	if _, err := repo.Reserve(context.Background(), cmd); err != nil {
		t.Fatalf("untampered authoritative identity rejected: %v", err)
	}
}

func TestPostgresBudgetReservationRejectsPlanRunStepAttemptAndTenantMismatch(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("budget-authoritative-links"))
	applyBudgetProposal(t, s)
	owner, runID, stepID := insertRunFixture(t, s)
	now := time.Now().UTC().Truncate(time.Microsecond)
	cmd := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-authoritative-links", now)
	repo := s.BudgetRepositories()
	cases := []struct {
		name   string
		mutate func(*guardrails.ReservationCommand)
	}{
		{"plan-id", func(c *guardrails.ReservationCommand) { c.KeyBase.PlanID = "plan-other" }},
		{"plan-digest", func(c *guardrails.ReservationCommand) {
			c.PlanDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
			c.KeyBase.PlanDigest = c.PlanDigest
		}},
		{"run-id", func(c *guardrails.ReservationCommand) { c.KeyBase.RunID = "run-other" }},
		{"step-id", func(c *guardrails.ReservationCommand) { c.KeyBase.StepID = "step-other" }},
		{"attempt-id", func(c *guardrails.ReservationCommand) { c.KeyBase.AttemptID = "attempt-other" }},
		{"tenant", func(c *guardrails.ReservationCommand) {
			c.KeyBase.OrganizationID = "other-org"
			c.KeyBase.Owner.OrganizationID = "other-org"
			c.KeyBase.RunOwner.OrganizationID = "other-org"
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bad := cmd
			bad.Charges = append([]guardrails.BudgetCharge(nil), cmd.Charges...)
			tc.mutate(&bad)
			if _, err := repo.Reserve(context.Background(), bad); err == nil {
				t.Fatalf("mismatched %s was accepted", tc.name)
			}
		})
	}
	var reservations int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_budget_reservations WHERE run_id=$1`, string(runID)).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if reservations != 0 {
		t.Fatalf("mismatched durable links created %d reservations", reservations)
	}
}

func TestPostgresBudgetReservationRejectsTamperedDurableStepAndAttemptSnapshots(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		table  string
		column string
		value  string
	}{
		{"step-action-id", "durable_steps", "action_id", "action.other"},
		{"step-action-version", "durable_steps", "action_version", "2"},
		{"attempt-action-id", "durable_attempts", "action_id", "action.other"},
		{"attempt-action-version", "durable_attempts", "action_version", "2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newTestStore(t, keyString("budget-tampered"))
			applyBudgetProposal(t, s)
			owner, runID, stepID := insertRunFixture(t, s)
			now := time.Now().UTC().Truncate(time.Microsecond)
			cmd := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-tampered-"+tc.name, now)
			if tc.table == "durable_steps" {
				_, err := s.pool.Exec(context.Background(), `UPDATE durable_steps SET snapshot=jsonb_set(snapshot,ARRAY[$2],to_jsonb($3::text),false) WHERE step_id=$1`, string(stepID), tc.column, tc.value)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				_, err := s.pool.Exec(context.Background(), `UPDATE durable_attempts SET snapshot=jsonb_set(snapshot,ARRAY[$2],to_jsonb($3::text),false) WHERE attempt_id=$1`, cmd.KeyBase.AttemptID, tc.column, tc.value)
				if err != nil {
					t.Fatal(err)
				}
			}
			if _, err := s.BudgetRepositories().Reserve(context.Background(), cmd); err == nil {
				t.Fatalf("tampered %s snapshot was accepted", tc.name)
			}
			var count int
			if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_budget_reservations WHERE run_id=$1`, string(runID)).Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("tampered snapshot created %d reservations", count)
			}
		})
	}
}

// A rollout-bound Run whose durable Rollout Binding is damaged must never get its first
// reservation: the identity check runs the full Run validation, not only the manifest.
func TestPostgresBudgetReservationRejectsDamagedRolloutBinding(t *testing.T) {
	t.Parallel()
	for _, tc := range readConsistencyCorruptions {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			s := newControlsStore(t)
			applyBudgetProposal(t, s)
			owner, runID, stepID := insertRunFixture(t, s)
			rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
			binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
			now := time.Now().UTC().Truncate(time.Microsecond)
			cmd := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-bound-"+tc.name, now)
			tc.corrupt(t, s, runID, stepID, binding)
			if _, err := s.BudgetRepositories().Reserve(context.Background(), cmd); err == nil {
				t.Fatalf("reservation accepted for a Run with damaged binding (%s)", tc.name)
			}
			var count int
			if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_budget_reservations WHERE run_id=$1`, string(runID)).Scan(&count); err != nil || count != 0 {
				t.Fatalf("damaged binding created %d reservations (err %v)", count, err)
			}
		})
	}
	t.Run("intact-binding-control", func(t *testing.T) {
		s := newControlsStore(t)
		applyBudgetProposal(t, s)
		owner, runID, stepID := insertRunFixture(t, s)
		rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
		bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
		cmd := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-bound-intact", time.Now().UTC().Truncate(time.Microsecond))
		if _, err := s.BudgetRepositories().Reserve(context.Background(), cmd); err != nil {
			t.Fatalf("intact rollout-bound Run rejected: %v", err)
		}
	})
}
