// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

func requireRolloutBindingGuard(t *testing.T, err error, scenario string) {
	t.Helper()
	if code := pgCode(err); code != "23514" {
		t.Fatalf("%s: PostgreSQL guard SQLSTATE=%q, err=%v; want 23514", scenario, code, err)
	}
}

func updateStepRolloutRevisionSQL(ctx context.Context, s *Store, stepID runDomain.StepID, revision uint64) error {
	var raw []byte
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(stepID)).Scan(&raw); err != nil {
		return err
	}
	var snapshot runDomain.StepSnapshot
	if err := json.Unmarshal(raw, &snapshot); err != nil {
		return err
	}
	if snapshot.RolloutBinding == nil {
		return runDomain.ErrInvalid
	}
	binding := *snapshot.RolloutBinding
	binding.Revision = revision
	encoded, err := json.Marshal(binding)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=jsonb_set(snapshot,'{rollout_binding}',$2::jsonb) WHERE step_id=$1`, string(stepID), string(encoded))
	return err
}

// The fixture is bound through a privileged test-only helper because production
// binding is written by the initial durable INSERT. Every attempted mutation below
// is ordinary SQL with triggers enabled, bypassing all Go repositories.
func TestPostgresDurableRolloutBindingIsImmutableAgainstDirectSQL(t *testing.T) {
	t.Parallel()
	m := newMultiStepRun(t, "")
	m.bindAll(t)
	ctx := context.Background()
	widened := canaryConfig(rolloutFactsForFixture(m.s))
	widened.Stop.WindowSeconds = 900 // identical config is rejected as a conflict; a real new revision needs a change
	secondRec, err := m.s.AutonomyControls().Rollouts.Apply(ctx, autonomy.RolloutCommand{Config: widened, ExpectedRevision: m.rev,
		Actor: ctlActor, ReasonCode: "canary_window", EventID: ctlEvent()})
	if err != nil {
		t.Fatal(err)
	}
	second := secondRec.Revision
	if second == m.rev {
		t.Fatal("fixture did not create a second existing Rollout revision")
	}

	var raw []byte
	if err := m.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(m.runID)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var runSnap runDomain.RunSnapshot
	if err := json.Unmarshal(raw, &runSnap); err != nil {
		t.Fatal(err)
	}
	changedScope := *runSnap.RolloutScope
	changedScope.DeploymentID += "-substituted"
	changedScopeJSON, _ := json.Marshal(changedScope)

	// Model a fully coordinated attacker who removes all bindings, clears the
	// creation marker and recomputes the legacy manifest. The SQL guard must reject
	// the attempted Run rewrite even though its replacement manifest is self-consistent.
	tamperedRunSnapshot := runSnap
	tamperedRunSnapshot.RolloutScope, tamperedRunSnapshot.RolloutRevision = nil, 0
	tamperedRunSnapshot.RolloutBindingRequired = false
	tamperedRun, err := runDomain.RestoreRun(tamperedRunSnapshot)
	if err != nil {
		t.Fatalf("restore simulated Phase 5 replacement Run: %v", err)
	}
	var tamperedSteps []runDomain.Step
	for _, id := range m.steps {
		var stepBytes []byte
		if err := m.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(id)).Scan(&stepBytes); err != nil {
			t.Fatal(err)
		}
		var snapshot runDomain.StepSnapshot
		if err := json.Unmarshal(stepBytes, &snapshot); err != nil {
			t.Fatal(err)
		}
		snapshot.RolloutBinding, snapshot.RolloutBindingRequired = nil, false
		step, err := runDomain.RestoreStep(snapshot)
		if err != nil {
			t.Fatalf("restore simulated Phase 5 replacement Step: %v", err)
		}
		tamperedSteps = append(tamperedSteps, step)
	}
	resealedManifest, err := runManifestDigest(tamperedRun, tamperedSteps)
	if err != nil {
		t.Fatalf("recompute attacker manifest: %v", err)
	}

	tests := []struct {
		name, query string
		args        []any
	}{
		{"run-scope-only", `UPDATE durable_runs SET snapshot=jsonb_set(snapshot,'{rollout_scope}',$2::jsonb) WHERE run_id=$1`, []any{string(m.runID), string(changedScopeJSON)}},
		{"run-revision-only", `UPDATE durable_runs SET snapshot=jsonb_set(snapshot,'{rollout_revision}',to_jsonb($2::bigint)) WHERE run_id=$1`, []any{string(m.runID), int64(second)}},
		{"run-binding-removed", `UPDATE durable_runs SET snapshot=snapshot-'rollout_scope'-'rollout_revision' WHERE run_id=$1`, []any{string(m.runID)}},
		{"run-creation-marker-removed", `UPDATE durable_runs SET snapshot=snapshot-'rollout_binding_required' WHERE run_id=$1`, []any{string(m.runID)}},
		{"run-binding-removed-and-manifest-resealed", `UPDATE durable_runs SET snapshot=jsonb_set(snapshot-'rollout_scope'-'rollout_revision'-'rollout_binding_required','{manifest_digest}',to_jsonb($2::text)) WHERE run_id=$1`, []any{string(m.runID), string(resealedManifest)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := m.s.pool.Exec(ctx, tc.query, tc.args...)
			requireRolloutBindingGuard(t, err, tc.name)
		})
	}

	stepID := m.steps[0]
	var stepRaw []byte
	if err := m.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(stepID)).Scan(&stepRaw); err != nil {
		t.Fatal(err)
	}
	var stepSnap runDomain.StepSnapshot
	if err := json.Unmarshal(stepRaw, &stepSnap); err != nil {
		t.Fatal(err)
	}
	changedBinding := *stepSnap.RolloutBinding
	changedBinding.Revision = second
	changedBinding.Target.UID = "different-existing-rollout-target"
	changedBindingJSON, _ := json.Marshal(changedBinding)
	_, err = m.s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=jsonb_set(snapshot,'{rollout_binding}',$2::jsonb) WHERE step_id=$1`, string(stepID), string(changedBindingJSON))
	requireRolloutBindingGuard(t, err, "step-binding-content-changed")
	_, err = m.s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(stepID))
	requireRolloutBindingGuard(t, err, "step-binding-removed")
	_, err = m.s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding_required' WHERE step_id=$1`, string(stepID))
	requireRolloutBindingGuard(t, err, "step-creation-marker-removed")

	// A coordinated substitution cannot update the Run and every Step: the first
	// statement is rejected by the database trigger, before a new manifest can commit.
	t.Run("coordinated-run-and-all-steps-to-another-existing-revision", func(t *testing.T) {
		_, err := m.s.pool.Exec(ctx, `UPDATE durable_runs SET snapshot=jsonb_set(snapshot,'{rollout_revision}',to_jsonb($2::bigint)) WHERE run_id=$1`, string(m.runID), int64(second))
		requireRolloutBindingGuard(t, err, "coordinated-run-update")
		for _, id := range m.steps {
			err = updateStepRolloutRevisionSQL(ctx, m.s, id, second)
			requireRolloutBindingGuard(t, err, "coordinated-step-update")
		}
	})

	// A genuinely damaged historical/privileged row must never be reclassified as
	// Phase 5, even if a privileged writer strips every binding and re-seals the manifest.
	withUserTriggersDisabled(t, m.s, "durable_runs", func() {
		if _, err := m.s.pool.Exec(ctx, `UPDATE durable_runs SET snapshot=snapshot-'rollout_scope'-'rollout_revision' WHERE run_id=$1`, string(m.runID)); err != nil {
			t.Fatal(err)
		}
	})
	withUserTriggersDisabled(t, m.s, "durable_steps", func() {
		for _, id := range m.steps {
			if _, err := m.s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(id)); err != nil {
				t.Fatal(err)
			}
		}
	})
	// The independent immutable marker remains true in the deliberately damaged
	// snapshots; RestoreRun therefore rejects the missing binding before Phase 5 fallback.
	repo, err := m.s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := repo.GetRun(ctx, m.owner, m.runID); err == nil {
		t.Fatalf("generic API classified damaged rollout Run as Phase 5: %s", got.ID())
	}
}

func TestPostgresDurableRolloutBindingGuardAllowsStateMachineUpdates(t *testing.T) {
	t.Parallel()
	m := newMultiStepRun(t, "")
	m.bindAll(t)
	repo, err := m.s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	var createdAt time.Time
	if err := m.s.pool.QueryRow(ctx, `SELECT created_at FROM durable_runs WHERE run_id=$1`, string(m.runID)).Scan(&createdAt); err != nil {
		t.Fatal(err)
	}
	now := createdAt.Add(time.Second)
	transition, err := runDomain.NewRunTransition(runDomain.RunRunning, "", now)
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.TransitionRunCommand{Owner: m.owner, RunID: m.runID, ExpectedVersion: 1, CommandID: "binding-immutable-run-transition", Transition: transition}
	cmd.CommandDigest, err = runDomain.TransitionRunCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TransitionRun(ctx, cmd); err != nil {
		t.Fatalf("Run state/version UPDATE rejected: %v", err)
	}

	// Step claim exercises state, version, lease and fencing columns plus the Step snapshot.
	claim := runDomain.ClaimStepCommand{Owner: m.owner, RunID: m.runID, StepID: m.steps[0], WorkerID: "binding-worker", ExpectedVersion: 1,
		CommandID: "binding-immutable-claim", LeaseDuration: 30 * time.Second, Purpose: runDomain.LeaseExecution}
	claim.CommandDigest, err = runDomain.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.ClaimStep(ctx, claim)
	if err != nil {
		t.Fatalf("Step lease/fencing UPDATE rejected: %v", err)
	}
	renew := runDomain.RenewLeaseCommand{Owner: m.owner, StepID: m.steps[0], WorkerID: claimed.Lease().Owner(),
		FencingToken: claimed.Lease().FencingToken(), ExpectedLeaseRevision: claimed.Lease().Revision(),
		CommandID: "binding-immutable-renew", LeaseDuration: 30 * time.Second}
	renew.CommandDigest, err = runDomain.RenewLeaseCommandDigest(renew)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.RenewLease(ctx, renew); err != nil {
		t.Fatalf("lease renewal UPDATE rejected: %v", err)
	}

	cancel := runDomain.CancelRunCommand{Owner: m.owner, RunID: m.runID, ExpectedVersion: 2, CommandID: "binding-immutable-cancel", ReasonCode: "operator_cancel", RequestedAt: now.Add(time.Second)}
	cancel.CommandDigest, err = runDomain.CancelRunCommandDigest(cancel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.RequestCancel(ctx, cancel); err != nil {
		t.Fatalf("Run cancellation UPDATE rejected: %v", err)
	}
}

func TestMigration0034DownThenUpRestoresRolloutBindingProtection(t *testing.T) {
	t.Parallel()
	m := newMultiStepRun(t, "")
	m.bindAll(t)
	migration := migrationByVersion(t, 34)
	if migration.Name != "immutable_rollout_binding" {
		t.Fatalf("migration 0034 = %q", migration.Name)
	}
	ctx := context.Background()
	if _, err := m.s.pool.Exec(ctx, migration.Down); err != nil {
		t.Fatalf("0034 down: %v", err)
	}
	if _, err := m.s.pool.Exec(ctx, `UPDATE durable_runs SET snapshot=snapshot-'rollout_binding_required' WHERE run_id=$1`, string(m.runID)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding_required' WHERE run_id=$1`, string(m.runID)); err != nil {
		t.Fatal(err)
	}
	if _, err := m.s.pool.Exec(ctx, `UPDATE durable_runs SET snapshot=jsonb_set(snapshot,'{rollout_revision}',to_jsonb(9001::bigint)) WHERE run_id=$1`, string(m.runID)); err != nil {
		t.Fatalf("Run binding update should be possible after rollback: %v", err)
	}
	if err := updateStepRolloutRevisionSQL(ctx, m.s, m.steps[0], 9001); err != nil {
		t.Fatalf("Step binding update should be possible after rollback: %v", err)
	}
	if _, err := m.s.pool.Exec(ctx, migration.Up); err != nil {
		t.Fatalf("0034 up: %v", err)
	}
	var runMarker, stepMarker bool
	if err := m.s.pool.QueryRow(ctx, `SELECT (snapshot->>'rollout_binding_required')::boolean FROM durable_runs WHERE run_id=$1`, string(m.runID)).Scan(&runMarker); err != nil {
		t.Fatal(err)
	}
	if err := m.s.pool.QueryRow(ctx, `SELECT (snapshot->>'rollout_binding_required')::boolean FROM durable_steps WHERE step_id=$1`, string(m.steps[0])).Scan(&stepMarker); err != nil {
		t.Fatal(err)
	}
	if !runMarker || !stepMarker {
		t.Fatalf("0034 backfill markers: Run=%v Step=%v", runMarker, stepMarker)
	}
	_, err := m.s.pool.Exec(ctx, `UPDATE durable_runs SET snapshot=jsonb_set(snapshot,'{rollout_revision}',to_jsonb(9002::bigint)) WHERE run_id=$1`, string(m.runID))
	requireRolloutBindingGuard(t, err, "Run guard after 0034 re-up")
	err = updateStepRolloutRevisionSQL(ctx, m.s, m.steps[0], 9002)
	requireRolloutBindingGuard(t, err, "Step guard after 0034 re-up")
}
