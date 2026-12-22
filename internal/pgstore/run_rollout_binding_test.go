// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

func bindRunFixtureToRollout(t *testing.T, s *Store, owner runDomain.OwnerScope, runID runDomain.RunID, stepID runDomain.StepID, revision uint64) autonomy.RolloutBinding {
	t.Helper()
	return bindRunToRolloutWithUID(t, s, owner, runID, stepID, revision, "uid-plan-pg-fixture")
}

// bindRunToRolloutWithUID binds a persisted Run/Step to a rollout whose target UID is the
// one recorded in the Plan fixture's TargetSnapshot.
func bindRunToRolloutWithUID(t *testing.T, s *Store, owner runDomain.OwnerScope, runID runDomain.RunID, stepID runDomain.StepID, revision uint64, uid string) autonomy.RolloutBinding {
	t.Helper()
	ctx := context.Background()
	var runRaw, stepRaw []byte
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(runID)).Scan(&runRaw); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(stepID)).Scan(&stepRaw); err != nil {
		t.Fatal(err)
	}
	var runSnap runDomain.RunSnapshot
	var stepSnap runDomain.StepSnapshot
	if json.Unmarshal(runRaw, &runSnap) != nil || json.Unmarshal(stepRaw, &stepSnap) != nil {
		t.Fatal("decode Run/Step fixture")
	}
	scope := autonomy.RolloutScope{DeploymentID: ctlDep, OrganizationID: owner.OrganizationID, ClusterID: "cluster-1"}
	binding := autonomy.RolloutBinding{
		Scope: scope, Revision: revision, PlanDigest: string(runSnap.PlanDigest), StepID: string(stepID),
		Action: autonomy.ActionRef{ID: stepSnap.ActionID, Version: stepSnap.ActionVersion},
		Target: autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
			APIResource: "deployments", Namespace: "default", Name: "workload", UID: uid},
		TargetBindingRef: stepSnap.TargetBindingRef, TargetBindingDigest: string(stepSnap.TargetBindingDigest),
		IdentityBindingRef: stepSnap.IdentityBindingRef, IdentityBindingDigest: string(stepSnap.IdentityBindingDigest),
	}
	if err := binding.Validate(); err != nil {
		t.Fatalf("fixture rollout binding invalid: %v", err)
	}
	runSnap.RolloutScope = &scope
	runSnap.RolloutRevision = revision
	runSnap.RolloutBindingRequired = true
	stepSnap.RolloutBinding = &binding
	stepSnap.RolloutBindingRequired = true
	manifest, err := json.Marshal([]struct {
		ID             string
		Ordinal        uint32
		ActionID       string
		ActionVersion  uint64
		InputDigest    runDomain.Digest
		TargetRef      string
		TargetDigest   runDomain.Digest
		ClusterID      string
		IdentityRef    string
		IdentityDigest runDomain.Digest
		RolloutBinding *autonomy.RolloutBinding
	}{{string(stepSnap.ID), stepSnap.Ordinal, stepSnap.ActionID, stepSnap.ActionVersion, stepSnap.InputDigest,
		stepSnap.TargetBindingRef, stepSnap.TargetBindingDigest, stepSnap.ClusterID, stepSnap.IdentityBindingRef,
		stepSnap.IdentityBindingDigest, &binding}})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(append([]byte("kubron.run.step-manifest.v2\x00"), manifest...))
	runSnap.ManifestDigest = runDomain.Digest("sha256:" + hex.EncodeToString(sum[:]))
	runRaw, err = json.Marshal(runSnap)
	if err != nil {
		t.Fatal(err)
	}
	stepRaw, err = json.Marshal(stepSnap)
	if err != nil {
		t.Fatal(err)
	}
	// This helper retrofits a bound fixture after CreateRun. Production writers must
	// persist the binding in the initial INSERT; bypass the immutable trigger only here.
	withUserTriggersDisabled(t, s, "durable_runs", func() {
		if _, err := s.pool.Exec(ctx, `UPDATE durable_runs SET snapshot=$2::jsonb WHERE run_id=$1`, string(runID), string(runRaw)); err != nil {
			t.Fatal(err)
		}
	})
	withUserTriggersDisabled(t, s, "durable_steps", func() {
		if _, err := s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=$2::jsonb WHERE step_id=$1`, string(stepID), string(stepRaw)); err != nil {
			t.Fatal(err)
		}
	})
	return binding
}

func rolloutFactsForFixture(s *Store) autonomy.DispatchFacts {
	return autonomy.DispatchFacts{DeploymentID: ctlDep, Organization: s.orgID, Cluster: "cluster-1",
		ActionID: "action.test", ActionVersion: 1,
		Target: autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
			APIResource: "deployments", Namespace: "default", Name: "workload", UID: "uid-plan-pg-fixture"}}
}

func TestPostgresGenericTransitionStepUsesDurableRolloutBinding(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	owner, runID, stepID := insertRunFixture(t, s)
	rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
	binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	transition, err := runDomain.NewStepTransition(runDomain.StepBlocked, "policy_blocked", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: 1, CommandID: "generic-rollout-transition", Transition: transition}
	cmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TransitionStep(context.Background(), cmd); err != nil {
		t.Fatalf("generic TransitionStep must discover and enforce durable rollout binding: %v", err)
	}
	var count int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_rollout_step_outcomes WHERE scope_key=$1 AND rollout_revision=$2 AND run_id=$3 AND step_id=$4 AND plan_digest=$5 AND outcome='resolved'`,
		binding.Scope.Key(), int64(binding.Revision), string(runID), string(stepID), binding.PlanDigest).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("generic transition wrote %d rollout outcomes, want 1", count)
	}
}

func TestPostgresGenericReconcileInterruptedEnforcesRolloutStopCriteria(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	owner, runID, stepID := insertRunFixture(t, s)
	rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
	binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	ctx := context.Background()
	var raw []byte
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(stepID)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var snap runDomain.StepSnapshot
	if json.Unmarshal(raw, &snap) != nil {
		t.Fatal("decode Step snapshot")
	}
	// The repository stamps the reconciliation transition with the database clock and rejects
	// a transition that predates the Step's UpdatedAt (ErrInvalid), so every persisted
	// timestamp must stay in the past. Only the active reconciliation lease expires in the future.
	now := time.Now().UTC().Truncate(time.Microsecond)
	snap.State = runDomain.StepInterrupted
	snap.Version = 2
	snap.Attempt = 1
	snap.StartedAt = snap.CreatedAt
	snap.UpdatedAt = snap.CreatedAt
	snap.Lease = runDomain.LeaseSnapshot{Owner: "reconcile-worker", ExpiresAt: now.Add(time.Minute), FencingToken: 2, Revision: 2, Purpose: runDomain.LeaseReconciliation}
	snap.IntentAuditEventID = "audit-intent"
	snap.OutcomeAuditEventID = "audit-interrupt"
	snap.LastAttemptID = "attempt-interrupted"
	snap.VerificationRef = "interrupt-evidence"
	snap.DispatchCommitted = true
	snap.LastFencingToken = 2
	snap.LastLeaseRevision = 2
	stepRaw, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE durable_steps SET state=$2,version=2,attempt=1,updated_at=$3,snapshot=$4::jsonb WHERE step_id=$1`, string(stepID), string(snap.State), snap.UpdatedAt, string(stepRaw)); err != nil {
		t.Fatal(err)
	}
	attemptID := runDomain.AttemptID(snap.LastAttemptID)
	attemptSnap := runDomain.AttemptSnapshot{ID: attemptID, StepID: stepID, Number: 1, ActionID: snap.ActionID,
		ActionVersion: snap.ActionVersion, InputDigest: snap.InputDigest, WorkerID: "original-worker",
		FencingToken: 1, IntentAt: snap.StartedAt, DispatchCommittedAt: snap.StartedAt.Add(time.Second)}
	attemptRaw, err := json.Marshal(attemptSnap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO durable_attempts(attempt_id,step_id,attempt_number,fencing_token,intent_at,snapshot) VALUES($1,$2,1,1,$3,$4)`,
		string(attemptID), string(stepID), attemptSnap.IntentAt, string(attemptRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO durable_attempt_reservations(step_id,attempt_number,worker_id,fencing_token,lease_revision,attempt_id,status) VALUES($1,1,'original-worker',1,1,$2,'recorded')`,
		string(stepID), string(attemptID)); err != nil {
		t.Fatal(err)
	}
	var runRaw []byte
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(runID)).Scan(&runRaw); err != nil {
		t.Fatal(err)
	}
	var runSnap runDomain.RunSnapshot
	if json.Unmarshal(runRaw, &runSnap) != nil {
		t.Fatal("decode Run snapshot")
	}
	runSnap.State = runDomain.RunRunning
	runSnap.Version = 2
	runSnap.StartedAt = snap.StartedAt
	runSnap.UpdatedAt = snap.UpdatedAt
	runRaw, err = json.Marshal(runSnap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE durable_runs SET state=$2,version=2,updated_at=$3,snapshot=$4::jsonb WHERE run_id=$1`, string(runID), string(runSnap.State), runSnap.UpdatedAt, string(runRaw)); err != nil {
		t.Fatal(err)
	}
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.ReconcileCommand{Owner: owner, RunID: runID, StepID: stepID, ExpectedRunVersion: 2, ExpectedStepVersion: 2,
		LeaseRevision: 2, CommandID: "generic-rollout-reconcile", WorkerID: "reconcile-worker", FencingToken: 2,
		EvidenceRef: "unknown-evidence", AuditEventID: "audit-unknown", Outcome: runDomain.StepUnknown,
		ReasonCode: "dispatch_unknown", ReconciledAt: now}
	cmd.CommandDigest, err = runDomain.ReconcileCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ReconcileInterrupted(ctx, cmd); err != nil {
		t.Fatalf("generic ReconcileInterrupted must discover and enforce durable rollout binding: %v", err)
	}
	var outcomes, stopped int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM autonomy_rollout_step_outcomes WHERE scope_key=$1 AND rollout_revision=$2 AND run_id=$3 AND step_id=$4 AND plan_digest=$5 AND outcome='unknown'`,
		binding.Scope.Key(), int64(binding.Revision), string(runID), string(stepID), binding.PlanDigest).Scan(&outcomes); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM autonomy_rollout_stop_state WHERE scope_key=$1 AND rollout_revision=$2 AND stopped=true AND reason_code='max_unknown_outcomes'`,
		binding.Scope.Key(), int64(binding.Revision)).Scan(&stopped); err != nil {
		t.Fatal(err)
	}
	if outcomes != 1 || stopped != 1 {
		t.Fatalf("rollout outcomes=%d stopped=%d, want one outcome and stop latch", outcomes, stopped)
	}
}

func TestPostgresRolloutBindingCorruptionFailsClosedAndPhase5RemainsCompatible(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		corrupt func(*testing.T, *Store, runDomain.OwnerScope, runDomain.RunID, runDomain.StepID, autonomy.RolloutBinding)
	}{
		{"missing-step-binding", func(t *testing.T, s *Store, _ runDomain.OwnerScope, _ runDomain.RunID, stepID runDomain.StepID, _ autonomy.RolloutBinding) {
			withUserTriggersDisabled(t, s, "durable_steps", func() {
				if _, err := s.pool.Exec(context.Background(), `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(stepID)); err != nil {
					t.Fatal(err)
				}
			})
		}},
		{"missing-run-binding", func(t *testing.T, s *Store, _ runDomain.OwnerScope, runID runDomain.RunID, _ runDomain.StepID, _ autonomy.RolloutBinding) {
			withUserTriggersDisabled(t, s, "durable_runs", func() {
				if _, err := s.pool.Exec(context.Background(), `UPDATE durable_runs SET snapshot=snapshot-'rollout_scope'-'rollout_revision' WHERE run_id=$1`, string(runID)); err != nil {
					t.Fatal(err)
				}
			})
		}},
		{"missing-both-bindings", func(t *testing.T, s *Store, _ runDomain.OwnerScope, runID runDomain.RunID, stepID runDomain.StepID, _ autonomy.RolloutBinding) {
			withUserTriggersDisabled(t, s, "durable_runs", func() {
				if _, err := s.pool.Exec(context.Background(), `UPDATE durable_runs SET snapshot=snapshot-'rollout_scope'-'rollout_revision' WHERE run_id=$1`, string(runID)); err != nil {
					t.Fatal(err)
				}
			})
			withUserTriggersDisabled(t, s, "durable_steps", func() {
				if _, err := s.pool.Exec(context.Background(), `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(stepID)); err != nil {
					t.Fatal(err)
				}
			})
		}},
		{"revision-mismatch", func(t *testing.T, s *Store, _ runDomain.OwnerScope, _ runDomain.RunID, stepID runDomain.StepID, b autonomy.RolloutBinding) {
			b.Revision++
			encoded, _ := json.Marshal(b)
			withUserTriggersDisabled(t, s, "durable_steps", func() {
				if _, err := s.pool.Exec(context.Background(), `UPDATE durable_steps SET snapshot=jsonb_set(snapshot,'{rollout_binding}',$2::jsonb) WHERE step_id=$1`, string(stepID), string(encoded)); err != nil {
					t.Fatal(err)
				}
			})
		}},
		{"damaged-target-identity", func(t *testing.T, s *Store, _ runDomain.OwnerScope, _ runDomain.RunID, stepID runDomain.StepID, b autonomy.RolloutBinding) {
			b.Target.UID = "other-uid"
			encoded, _ := json.Marshal(b)
			withUserTriggersDisabled(t, s, "durable_steps", func() {
				if _, err := s.pool.Exec(context.Background(), `UPDATE durable_steps SET snapshot=jsonb_set(snapshot,'{rollout_binding}',$2::jsonb) WHERE step_id=$1`, string(stepID), string(encoded)); err != nil {
					t.Fatal(err)
				}
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newControlsStore(t)
			owner, runID, stepID := insertRunFixture(t, s)
			rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
			binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
			tc.corrupt(t, s, owner, runID, stepID, binding)
			repo, err := s.RunRepository()
			if err != nil {
				t.Fatal(err)
			}
			tr, err := runDomain.NewStepTransition(runDomain.StepBlocked, "policy_blocked", time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			cmd := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: 1, CommandID: "corrupt-rollout-command", Transition: tr}
			cmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(cmd)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.TransitionStep(context.Background(), cmd); err == nil {
				t.Fatal("corrupt or incomplete durable rollout binding was accepted")
			}
		})
	}
	// Ordinary Phase 5 Run: no Run or Step binding remains on the original fixture.
	s := newControlsStore(t)
	owner, _, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	tr, err := runDomain.NewStepTransition(runDomain.StepBlocked, "policy_blocked", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: 1, CommandID: "phase5-generic-transition", Transition: tr}
	cmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TransitionStep(context.Background(), cmd); err != nil {
		t.Fatalf("ordinary Phase 5 Run should retain generic transition behavior, got %v", err)
	}
}

func TestPostgresRolloutBoundRunCannotCrossDispatchBoundaryWithoutGuard(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	owner, runID, stepID := insertRunFixture(t, s)
	rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
	binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	claim := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "rollout-worker",
		ExpectedVersion: 1, CommandID: "rollout-claim", LeaseDuration: 30 * time.Second, Purpose: runDomain.LeaseExecution}
	claim.CommandDigest, err = runDomain.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.ClaimStep(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	preconditionTransition, err := runDomain.NewStepTransition(runDomain.StepPreconditionCheck, "", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	preconditionCmd := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: claimed.Step().Version(),
		CommandID: "rollout-precondition", WorkerID: claimed.Lease().Owner(), FencingToken: claimed.Lease().FencingToken(),
		LeaseRevision: claimed.Lease().Revision(), Transition: preconditionTransition}
	preconditionCmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(preconditionCmd)
	if err != nil {
		t.Fatal(err)
	}
	preconditionReceipt, err := repo.TransitionStep(context.Background(), preconditionCmd)
	if err != nil {
		t.Fatal(err)
	}
	intentAt := time.Now().UTC()
	attempt, err := runDomain.NewAttempt(preconditionReceipt.Step(), "attempt-rollout-dispatch", claimed.Lease().Owner(), claimed.Lease().FencingToken(), intentAt)
	if err != nil {
		t.Fatal(err)
	}
	intent := runDomain.RecordStepIntentCommand{Owner: owner, StepID: stepID, ExpectedVersion: preconditionReceipt.Step().Version(),
		CommandID: "rollout-record-intent", WorkerID: claimed.Lease().Owner(), FencingToken: claimed.Lease().FencingToken(),
		LeaseRevision: claimed.Lease().Revision(), Attempt: attempt, AuditEventID: "audit-rollout-intent", RecordedAt: intentAt.Add(time.Second)}
	intent.CommandDigest, err = runDomain.RecordStepIntentCommandDigest(intent)
	if err != nil {
		t.Fatal(err)
	}
	intentReceipt, err := repo.RecordStepIntent(context.Background(), intent)
	if err != nil {
		t.Fatal(err)
	}
	tr, err := runDomain.NewStepTransition(runDomain.StepExecuting, "", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	tr = tr.WithDispatchBoundary(attempt)
	cmd := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: intentReceipt.Step().Version(),
		CommandID: "rollout-direct-dispatch", WorkerID: claimed.Lease().Owner(), FencingToken: claimed.Lease().FencingToken(),
		LeaseRevision: claimed.Lease().Revision(), Transition: tr}
	cmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TransitionStep(context.Background(), cmd); !errors.Is(err, runDomain.ErrInvalidTransition) {
		t.Fatalf("rollout dispatch without GuardDispatchTx must fail closed, got %v", err)
	}
	var outcomes int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_rollout_step_outcomes WHERE scope_key=$1 AND rollout_revision=$2 AND run_id=$3 AND step_id=$4 AND outcome_version=$5`,
		binding.Scope.Key(), int64(binding.Revision), string(runID), string(stepID), int64(intentReceipt.Step().Version()+1)).Scan(&outcomes); err != nil {
		t.Fatal(err)
	}
	if outcomes != 0 {
		t.Fatalf("unapproved dispatch wrote %d rollout outcomes for its rejected Step version", outcomes)
	}
	loaded, err := repo.GetStep(context.Background(), owner, stepID)
	if err != nil || loaded.State() != runDomain.StepPreconditionCheck || loaded.Version() != intentReceipt.Step().Version() {
		t.Fatalf("rejected dispatch mutated Step: state=%s version=%d err=%v", loaded.State(), loaded.Version(), err)
	}
}
