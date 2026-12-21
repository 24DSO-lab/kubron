// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

// readConsistencyCorruptions mutate one persisted snapshot after a valid rollout-bound
// fixture was written. Every public Run/Step reader must refuse the result.
var readConsistencyCorruptions = []struct {
	name    string
	corrupt func(*testing.T, *Store, runDomain.RunID, runDomain.StepID, autonomy.RolloutBinding)
}{
	{"run-revision-differs-from-step-revision", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, b autonomy.RolloutBinding) {
		mustExecReadWithTriggersDisabled(t, s, "durable_runs", `UPDATE durable_runs SET snapshot=jsonb_set(snapshot,'{rollout_revision}',to_jsonb($2::bigint)) WHERE run_id=$1`, string(runID), int64(b.Revision)+1)
	}},
	{"run-deployment-differs-from-step-binding", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, b autonomy.RolloutBinding) {
		scope := b.Scope
		scope.DeploymentID = scope.DeploymentID + "-other"
		encoded, err := json.Marshal(scope)
		if err != nil {
			t.Fatal(err)
		}
		mustExecReadWithTriggersDisabled(t, s, "durable_runs", `UPDATE durable_runs SET snapshot=jsonb_set(snapshot,'{rollout_scope}',$2::jsonb) WHERE run_id=$1`, string(runID), string(encoded))
	}},
	{"run-binding-missing-while-step-bound", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ autonomy.RolloutBinding) {
		mustExecReadWithTriggersDisabled(t, s, "durable_runs", `UPDATE durable_runs SET snapshot=snapshot-'rollout_scope'-'rollout_revision' WHERE run_id=$1`, string(runID))
	}},
	{"step-binding-missing-while-run-bound", func(t *testing.T, s *Store, _ runDomain.RunID, stepID runDomain.StepID, _ autonomy.RolloutBinding) {
		mustExecReadWithTriggersDisabled(t, s, "durable_steps", `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(stepID))
	}},
	{"both-bindings-removed-manifest-digest-stale", func(t *testing.T, s *Store, runID runDomain.RunID, stepID runDomain.StepID, _ autonomy.RolloutBinding) {
		mustExecReadWithTriggersDisabled(t, s, "durable_runs", `UPDATE durable_runs SET snapshot=snapshot-'rollout_scope'-'rollout_revision' WHERE run_id=$1`, string(runID))
		mustExecReadWithTriggersDisabled(t, s, "durable_steps", `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(stepID))
	}},
	{"substituted-plan-digest", func(t *testing.T, s *Store, _ runDomain.RunID, stepID runDomain.StepID, b autonomy.RolloutBinding) {
		b.PlanDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
		encoded, _ := json.Marshal(b)
		mustExecReadWithTriggersDisabled(t, s, "durable_steps", `UPDATE durable_steps SET snapshot=jsonb_set(snapshot,'{rollout_binding}',$2::jsonb) WHERE step_id=$1`, string(stepID), string(encoded))
	}},
	{"damaged-target-ref-uid", func(t *testing.T, s *Store, _ runDomain.RunID, stepID runDomain.StepID, b autonomy.RolloutBinding) {
		b.Target.UID = "other-uid"
		encoded, _ := json.Marshal(b)
		mustExecReadWithTriggersDisabled(t, s, "durable_steps", `UPDATE durable_steps SET snapshot=jsonb_set(snapshot,'{rollout_binding}',$2::jsonb) WHERE step_id=$1`, string(stepID), string(encoded))
	}},
	{"damaged-target-ref-name", func(t *testing.T, s *Store, _ runDomain.RunID, stepID runDomain.StepID, b autonomy.RolloutBinding) {
		b.Target.Name = "other-workload"
		encoded, _ := json.Marshal(b)
		mustExecReadWithTriggersDisabled(t, s, "durable_steps", `UPDATE durable_steps SET snapshot=jsonb_set(snapshot,'{rollout_binding}',$2::jsonb) WHERE step_id=$1`, string(stepID), string(encoded))
	}},
}

func mustExecRead(t *testing.T, s *Store, sql string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func mustExecReadWithTriggersDisabled(t *testing.T, s *Store, table, sql string, args ...any) {
	t.Helper()
	withUserTriggersDisabled(t, s, table, func() { mustExecRead(t, s, sql, args...) })
}

func TestPostgresRunStepReadersRejectInconsistentRolloutBinding(t *testing.T) {
	t.Parallel()
	for _, tc := range readConsistencyCorruptions {
		t.Run(tc.name, func(t *testing.T) {
			s := newControlsStore(t)
			owner, runID, stepID := insertRunFixture(t, s)
			rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
			binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
			repo, err := s.RunRepository()
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			// Positive control: the untouched bound fixture is readable by every path.
			if _, err := repo.GetRun(ctx, owner, runID); err != nil {
				t.Fatalf("valid bound Run unreadable: %v", err)
			}
			if _, err := repo.GetStep(ctx, owner, stepID); err != nil {
				t.Fatalf("valid bound Step unreadable: %v", err)
			}
			tc.corrupt(t, s, runID, stepID, binding)
			if v, err := repo.GetRun(ctx, owner, runID); err == nil {
				t.Fatalf("GetRun returned an object for inconsistent binding: %v", v.ID())
			} else if !errors.Is(err, runDomain.ErrUnavailable) && !errors.Is(err, runDomain.ErrPlanMismatch) {
				t.Fatalf("GetRun error = %v, want fail-closed unavailable/plan mismatch", err)
			}
			if v, err := repo.GetStep(ctx, owner, stepID); err == nil {
				t.Fatalf("GetStep returned an object for inconsistent binding: %v", v.ID())
			}
			if _, _, err := repo.ListRuns(ctx, owner, runDomain.RunFilter{}, runDomain.PageCursor{}, 10); err == nil {
				t.Fatal("ListRuns returned an inconsistent Run")
			}
			if _, _, err := repo.ListSteps(ctx, owner, runID, runDomain.PageCursor{}, 10); err == nil {
				t.Fatal("ListSteps returned Steps of an inconsistent Run")
			}
		})
	}
}

func TestPostgresRunStepReadersKeepOrdinaryPhase5RunReadable(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	owner, runID, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	run, err := repo.GetRun(ctx, owner, runID)
	if err != nil {
		t.Fatalf("ordinary Phase 5 GetRun: %v", err)
	}
	if _, _, bound := run.RolloutBinding(); bound {
		t.Fatal("ordinary Phase 5 Run unexpectedly carries a Rollout Binding")
	}
	step, err := repo.GetStep(ctx, owner, stepID)
	if err != nil {
		t.Fatalf("ordinary Phase 5 GetStep: %v", err)
	}
	if _, bound := step.RolloutBinding(); bound {
		t.Fatal("ordinary Phase 5 Step unexpectedly carries a Rollout Binding")
	}
	if _, _, err := repo.ListRuns(ctx, owner, runDomain.RunFilter{}, runDomain.PageCursor{}, 10); err != nil {
		t.Fatalf("ordinary Phase 5 ListRuns: %v", err)
	}
	if steps, _, err := repo.ListSteps(ctx, owner, runID, runDomain.PageCursor{}, 10); err != nil || len(steps) != 1 {
		t.Fatalf("ordinary Phase 5 ListSteps = %d, %v", len(steps), err)
	}
}
