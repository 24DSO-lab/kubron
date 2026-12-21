// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

const otherDigest = "sha256:1111111111111111111111111111111111111111111111111111111111111111"

// withUserTriggersDisabled lets a test emulate a privileged writer that bypasses the
// immutability triggers of table; it always restores them.
func withUserTriggersDisabled(t *testing.T, s *Store, table string, fn func()) {
	t.Helper()
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `ALTER TABLE `+table+` DISABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := s.pool.Exec(ctx, `ALTER TABLE `+table+` ENABLE TRIGGER USER`); err != nil {
			t.Fatal(err)
		}
	}()
	fn()
}

// resealRun rewrites the persisted Run and Step snapshots and recomputes the Step
// manifest digest, so the tampering is detectable only through the Plan/TargetSnapshot/
// Rollout Binding cross-checks and not through the manifest digest alone.
func resealRun(t *testing.T, s *Store, runID runDomain.RunID, mutateRun func(*runDomain.RunSnapshot), mutateStep func(*runDomain.StepSnapshot)) {
	t.Helper()
	ctx := context.Background()
	var runRaw []byte
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(runID)).Scan(&runRaw); err != nil {
		t.Fatal(err)
	}
	var runSnap runDomain.RunSnapshot
	if err := json.Unmarshal(runRaw, &runSnap); err != nil {
		t.Fatal(err)
	}
	original, err := runDomain.RestoreRun(runSnap)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := s.pool.Query(ctx, `SELECT snapshot FROM durable_steps WHERE run_id=$1 ORDER BY ordinal`, string(runID))
	if err != nil {
		t.Fatal(err)
	}
	var snaps []runDomain.StepSnapshot
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var snap runDomain.StepSnapshot
		if err := json.Unmarshal(raw, &snap); err != nil {
			t.Fatal(err)
		}
		if mutateStep != nil {
			mutateStep(&snap)
		}
		snaps = append(snaps, snap)
	}
	rows.Close()
	steps := make([]runDomain.Step, 0, len(snaps))
	for _, snap := range snaps {
		step, err := runDomain.RestoreStep(snap)
		if err != nil {
			t.Fatal(err)
		}
		steps = append(steps, step)
	}
	if mutateRun != nil {
		mutateRun(&runSnap)
	}
	digest, err := runManifestDigest(original, steps)
	if err != nil {
		t.Fatal(err)
	}
	runSnap.ManifestDigest = digest
	runRaw, err = json.Marshal(runSnap)
	if err != nil {
		t.Fatal(err)
	}
	withUserTriggersDisabled(t, s, "durable_runs", func() {
		if _, err := s.pool.Exec(ctx, `UPDATE durable_runs SET snapshot=$2::jsonb WHERE run_id=$1`, string(runID), string(runRaw)); err != nil {
			t.Fatal(err)
		}
	})
	withUserTriggersDisabled(t, s, "durable_steps", func() {
		for _, snap := range snaps {
			raw, err := json.Marshal(snap)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=$2::jsonb WHERE step_id=$1`, string(snap.ID), string(raw)); err != nil {
				t.Fatal(err)
			}
		}
	})
}

// planSideTampers corrupt authoritative records or the Run/Step↔Plan association of a
// fully consistent Run (ordinary or rollout-bound).
var planSideTampers = []struct {
	name   string
	tamper func(t *testing.T, s *Store, runID runDomain.RunID, stepID runDomain.StepID, planID string)
}{
	{"committed-plan-digest-corrupted", func(t *testing.T, s *Store, _ runDomain.RunID, _ runDomain.StepID, planID string) {
		withUserTriggersDisabled(t, s, "committed_plans", func() {
			mustExecRead(t, s, `UPDATE committed_plans SET digest=$2, document=convert_to(jsonb_set(convert_from(document,'UTF8')::jsonb,'{digest}',to_jsonb($2::text))::text,'UTF8') WHERE plan_id=$1`, planID, otherDigest)
		})
	}},
	{"committed-plan-deleted", func(t *testing.T, s *Store, _ runDomain.RunID, _ runDomain.StepID, planID string) {
		// Emulates a privileged writer that also bypasses the referential triggers.
		mustExecRead(t, s, `ALTER TABLE committed_plans DISABLE TRIGGER ALL`)
		defer mustExecRead(t, s, `ALTER TABLE committed_plans ENABLE TRIGGER ALL`)
		mustExecRead(t, s, `DELETE FROM committed_plans WHERE plan_id=$1`, planID)
	}},
	{"run-plan-id-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, func(r *runDomain.RunSnapshot) { r.PlanID = "plan-that-was-never-committed" }, nil)
	}},
	{"run-plan-digest-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, func(r *runDomain.RunSnapshot) { r.PlanDigest = otherDigest }, nil)
	}},
	{"run-provenance-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, func(r *runDomain.RunSnapshot) { r.Trigger.TriggerKind = "api" }, nil)
	}},
	{"step-action-id-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, nil, func(st *runDomain.StepSnapshot) {
			st.ActionID = "action.other"
			if st.RolloutBinding != nil {
				st.RolloutBinding.Action.ID = st.ActionID
			}
		})
	}},
	{"step-action-version-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, nil, func(st *runDomain.StepSnapshot) {
			st.ActionVersion += 7
			if st.RolloutBinding != nil {
				st.RolloutBinding.Action.Version = st.ActionVersion
			}
		})
	}},
	{"step-input-digest-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, nil, func(st *runDomain.StepSnapshot) { st.InputDigest = otherDigest })
	}},
	{"step-target-snapshot-ref-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, nil, func(st *runDomain.StepSnapshot) {
			st.TargetBindingRef = "snapshot-other"
			if st.RolloutBinding != nil {
				st.RolloutBinding.TargetBindingRef = st.TargetBindingRef
			}
		})
	}},
	{"step-target-snapshot-digest-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, nil, func(st *runDomain.StepSnapshot) {
			st.TargetBindingDigest = otherDigest
			if st.RolloutBinding != nil {
				st.RolloutBinding.TargetBindingDigest = string(st.TargetBindingDigest)
			}
		})
	}},
	{"step-identity-binding-substituted", func(t *testing.T, s *Store, runID runDomain.RunID, _ runDomain.StepID, _ string) {
		resealRun(t, s, runID, nil, func(st *runDomain.StepSnapshot) {
			st.IdentityBindingRef = "credential-other"
			if st.RolloutBinding != nil {
				st.RolloutBinding.IdentityBindingRef = st.IdentityBindingRef
			}
		})
	}},
	{"target-snapshot-record-tampered", func(t *testing.T, s *Store, _ runDomain.RunID, _ runDomain.StepID, _ string) {
		withUserTriggersDisabled(t, s, "target_snapshots", func() {
			mustExecRead(t, s, `UPDATE target_snapshots SET group_revision=group_revision+5`)
		})
	}},
	{"step-row-removed", func(t *testing.T, s *Store, _ runDomain.RunID, stepID runDomain.StepID, _ string) {
		withUserTriggersDisabled(t, s, "durable_steps", func() {
			mustExecRead(t, s, `DELETE FROM durable_steps WHERE step_id=$1`, string(stepID))
		})
	}},
}

// replayRequest rebuilds the CreateRunRequest that produced an existing Run, from the
// repository's own validated reads of the untampered Run.
func replayRequest(t *testing.T, s *Store, owner plan.OwnerScope, runID runDomain.RunID) runDomain.CreateRunRequest {
	t.Helper()
	ctx := context.Background()
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	run, err := repo.GetRun(ctx, owner, runID)
	if err != nil {
		t.Fatalf("untampered Run must be readable: %v", err)
	}
	steps, _, err := repo.ListSteps(ctx, owner, runID, runDomain.PageCursor{}, 50)
	if err != nil {
		t.Fatalf("untampered Steps must be readable: %v", err)
	}
	plans, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	committed, err := plans.GetPlan(ctx, owner, run.PlanID())
	if err != nil {
		t.Fatal(err)
	}
	return runDomain.CreateRunRequest{Plan: committed, RequestedBy: run.RequestedBy(), IdempotencyKey: run.IdempotencyKey(),
		CorrelationRef: run.CorrelationRef(), RequestDigest: run.RequestDigest(), Run: run, Steps: steps, ManifestDigest: run.ManifestDigest()}
}

func countRunRows(t *testing.T, s *Store, owner plan.OwnerScope) (runs, steps int) {
	t.Helper()
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_runs WHERE owner_scope_key=$1`, runOwnerKey(owner)).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_steps WHERE owner_scope_key=$1`, runOwnerKey(owner)).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	return runs, steps
}

type replayFixture struct {
	s      *Store
	owner  plan.OwnerScope
	runID  runDomain.RunID
	stepID runDomain.StepID
	planID string
	bound  *autonomy.RolloutBinding
	// service is non-nil for ordinary Runs created through the production service.
	service *runDomain.CreateRunService
	command runDomain.CreateRunCommand
}

// ordinaryReplayFixture creates an ordinary Phase 5 Run through the production
// CreateRunService.
func ordinaryReplayFixture(t *testing.T, name string) replayFixture {
	t.Helper()
	s := newTestStore(t, keyString("replay-"+name))
	service, p, owner := createPGRunService(t, s)
	command := runDomain.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: runDomain.Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "replay-launch-key"}
	receipt, err := service.CreateRun(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	return replayFixture{s: s, owner: owner, runID: receipt.Run().ID(), stepID: receipt.Steps()[0].ID(), planID: p.ID, service: service, command: command}
}

// boundReplayFixture is a Run created by the production CreateRunService and then bound
// to a rollout, so its CreateRunRequest is exactly what the service builds.
func boundReplayFixture(t *testing.T) replayFixture {
	t.Helper()
	s := newControlsStore(t)
	service, p, owner := createPGRunService(t, s)
	command := runDomain.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: runDomain.Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "replay-launch-key"}
	receipt, err := service.CreateRun(context.Background(), command)
	if err != nil {
		t.Fatal(err)
	}
	runID, stepID := receipt.Run().ID(), receipt.Steps()[0].ID()
	rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
	binding := bindRunToRolloutWithUID(t, s, owner, runID, stepID, rollout.Revision, "uid-"+p.ID)
	return replayFixture{s: s, owner: owner, runID: runID, stepID: stepID, planID: p.ID, bound: &binding}
}

func (f replayFixture) resolve(t *testing.T) (runDomain.CreateRunReceipt, error) {
	t.Helper()
	repo, err := f.s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	var key string
	var digest runDomain.Digest
	if err := f.s.pool.QueryRow(context.Background(), `SELECT idempotency_key, request_digest FROM durable_runs WHERE run_id=$1`, string(f.runID)).Scan(&key, &digest); err != nil {
		t.Fatal(err)
	}
	return repo.ResolveCreateRunIdempotency(context.Background(), f.owner, runDomain.IdempotencyKey(key), digest)
}

func TestPostgresCreateRunReplayRevalidatesCompleteAuthority(t *testing.T) {
	t.Parallel()
	type variant struct {
		name    string
		fixture func(*testing.T, string) replayFixture
		tampers []struct {
			name   string
			tamper func(*testing.T, replayFixture)
		}
	}
	var ordinary, bound []struct {
		name   string
		tamper func(*testing.T, replayFixture)
	}
	for _, tc := range planSideTampers {
		tc := tc
		wrap := func(t *testing.T, f replayFixture) { tc.tamper(t, f.s, f.runID, f.stepID, f.planID) }
		ordinary = append(ordinary, struct {
			name   string
			tamper func(*testing.T, replayFixture)
		}{tc.name, wrap})
		bound = append(bound, struct {
			name   string
			tamper func(*testing.T, replayFixture)
		}{tc.name, wrap})
	}
	for _, tc := range readConsistencyCorruptions {
		tc := tc
		bound = append(bound, struct {
			name   string
			tamper func(*testing.T, replayFixture)
		}{"binding/" + tc.name, func(t *testing.T, f replayFixture) { tc.corrupt(t, f.s, f.runID, f.stepID, *f.bound) }})
	}
	variants := []variant{
		{"ordinary-phase5", ordinaryReplayFixture, ordinary},
		{"rollout-bound", func(t *testing.T, _ string) replayFixture { return boundReplayFixture(t) }, bound},
	}
	for _, v := range variants {
		v := v
		t.Run(v.name+"/valid-replay", func(t *testing.T) {
			f := v.fixture(t, "valid")
			repo, _ := f.s.RunRepository()
			req := replayRequest(t, f.s, f.owner, f.runID)
			runsBefore, stepsBefore := countRunRows(t, f.s, f.owner)
			before, err := repo.GetRun(context.Background(), f.owner, f.runID)
			if err != nil {
				t.Fatal(err)
			}
			receipt, err := repo.CreateRun(context.Background(), req)
			if err != nil {
				t.Fatalf("valid replay: %v", err)
			}
			if !receipt.Replayed() || receipt.Run().ID() != f.runID || len(receipt.Steps()) != len(req.Steps) {
				t.Fatalf("replay receipt = replayed %v run %v steps %d", receipt.Replayed(), receipt.Run().ID(), len(receipt.Steps()))
			}
			if _, _, bound := receipt.Run().RolloutBinding(); bound != (f.bound != nil) {
				t.Fatalf("replay changed rollout-bound status: %v", bound)
			}
			if f.service != nil {
				if again, err := f.service.CreateRun(context.Background(), f.command); err != nil || !again.Replayed() || again.Run().ID() != f.runID {
					t.Fatalf("service replay = %v, %v", again.Replayed(), err)
				}
			}
			if r, st := countRunRows(t, f.s, f.owner); r != runsBefore || st != stepsBefore {
				t.Fatalf("replay created rows: runs %d->%d steps %d->%d", runsBefore, r, stepsBefore, st)
			}
			after, err := repo.GetRun(context.Background(), f.owner, f.runID)
			if err != nil || after.Version() != before.Version() || after.State() != before.State() {
				t.Fatalf("replay mutated the Run: %v err=%v", after.Version(), err)
			}
		})
		for _, tc := range v.tampers {
			tc := tc
			t.Run(v.name+"/"+tc.name, func(t *testing.T) {
				f := v.fixture(t, "tamper")
				repo, _ := f.s.RunRepository()
				req := replayRequest(t, f.s, f.owner, f.runID)
				if _, err := repo.CreateRun(context.Background(), req); err != nil {
					t.Fatalf("positive control: %v", err)
				}
				tc.tamper(t, f)
				if receipt, err := repo.CreateRun(context.Background(), req); err == nil {
					t.Fatalf("CreateRun replay returned a receipt for tampered state: run=%v steps=%d", receipt.Run().ID(), len(receipt.Steps()))
				}
				if receipt, err := f.resolve(t); err == nil {
					t.Fatalf("ResolveCreateRunIdempotency returned a receipt for tampered state: %v", receipt.Run().ID())
				}
				if f.service != nil {
					if _, err := f.service.CreateRun(context.Background(), f.command); err == nil {
						t.Fatal("CreateRunService replay served a tampered Run")
					}
				}
			})
		}
	}
}

func TestPostgresCreateRunReplayDoesNotCrossTenantsOrChangedRequests(t *testing.T) {
	t.Parallel()
	f := ordinaryReplayFixture(t, "tenant")
	repo, _ := f.s.RunRepository()
	req := replayRequest(t, f.s, f.owner, f.runID)
	other := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-not-the-owner"}
	if _, err := repo.ResolveCreateRunIdempotency(context.Background(), other, req.IdempotencyKey, req.RequestDigest); !errors.Is(err, runDomain.ErrNotFound) {
		t.Fatalf("foreign tenant must not see the Run behind the key: %v", err)
	}
	if _, err := repo.ResolveCreateRunIdempotency(context.Background(), f.owner, req.IdempotencyKey, otherDigest); !errors.Is(err, runDomain.ErrIdempotencyConflict) {
		t.Fatalf("different request digest must conflict: %v", err)
	}
	changed := req
	changed.RequestDigest = otherDigest
	if _, err := repo.CreateRun(context.Background(), changed); err == nil {
		t.Fatal("same key with a different request digest was accepted")
	}
}

func TestPostgresCreateRunReplayConcurrent(t *testing.T) {
	t.Parallel()
	f := ordinaryReplayFixture(t, "concurrent")
	const workers = 12
	var wg sync.WaitGroup
	var fresh, replayed atomic.Int32
	errs := make(chan error, workers)
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			receipt, err := f.service.CreateRun(context.Background(), f.command)
			if err != nil {
				errs <- err
				return
			}
			if receipt.Run().ID() != f.runID {
				errs <- fmt.Errorf("divergent Run %v", receipt.Run().ID())
				return
			}
			if receipt.Replayed() {
				replayed.Add(1)
			} else {
				fresh.Add(1)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if fresh.Load() != 0 || replayed.Load() != workers {
		t.Fatalf("fresh=%d replayed=%d", fresh.Load(), replayed.Load())
	}
	if runs, steps := countRunRows(t, f.s, f.owner); runs != 1 || steps != 1 {
		t.Fatalf("runs=%d steps=%d", runs, steps)
	}
}

// A Run whose committed Plan cannot originate from the manual Phase 5 flow is
// rollout-bound by authoritative evidence: an unbound Run is corruption, even when the
// Run, every Step and the manifest were rewritten consistently to look ordinary.
func TestPostgresRolloutBindingRequiredByPlanProvenance(t *testing.T) {
	t.Parallel()
	previous := pgFixtureTriggerKind
	pgFixtureTriggerKind = "trigger-ingress"
	defer func() { pgFixtureTriggerKind = previous }()
	s := newControlsStore(t)
	owner, runID, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := repo.GetRun(ctx, owner, runID); err == nil {
		t.Fatal("GetRun served an unbound Run of a non-manual Plan")
	}
	if _, err := repo.GetStep(ctx, owner, stepID); err == nil {
		t.Fatal("GetStep served an unbound Step of a non-manual Plan")
	}
	if _, _, err := repo.ListSteps(ctx, owner, runID, runDomain.PageCursor{}, 10); err == nil {
		t.Fatal("ListSteps served unbound Steps of a non-manual Plan")
	}
	claim := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "worker-a", ExpectedVersion: 1, CommandID: "claim-unbound", LeaseDuration: 30 * time.Second, Purpose: runDomain.LeaseExecution}
	claim.CommandDigest, err = runDomain.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimStep(ctx, claim); err == nil {
		t.Fatal("ClaimStep accepted an unbound Run of a non-manual Plan")
	}
	transition, err := runDomain.NewStepTransition(runDomain.StepBlocked, "policy_blocked", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: 1, CommandID: "transition-unbound", Transition: transition}
	cmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TransitionStep(ctx, cmd); err == nil {
		t.Fatal("generic TransitionStep treated a nil binding as an ordinary Run")
	}
	rollout := setCanary(t, s, rolloutFactsForFixture(s), 0)
	bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	if _, err := repo.GetRun(ctx, owner, runID); err != nil {
		t.Fatalf("correctly bound Run of a non-manual Plan must be readable: %v", err)
	}
	if _, err := repo.GetStep(ctx, owner, stepID); err != nil {
		t.Fatalf("correctly bound Step of a non-manual Plan must be readable: %v", err)
	}
}

func claimFixtureStep(t *testing.T, f replayFixture, commandID runDomain.CommandID) (runDomain.ClaimStepCommand, runDomain.ClaimStepReceipt) {
	t.Helper()
	repo, _ := f.s.RunRepository()
	cmd := runDomain.ClaimStepCommand{Owner: f.owner, RunID: f.runID, StepID: f.stepID, WorkerID: "worker-a", ExpectedVersion: 1, CommandID: commandID, LeaseDuration: 30 * time.Second, Purpose: runDomain.LeaseExecution}
	var err error
	cmd.CommandDigest, err = runDomain.ClaimStepCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := repo.ClaimStep(context.Background(), cmd)
	if err != nil {
		t.Fatalf("claim: %v", err)
	}
	return cmd, receipt
}

func countReservations(t *testing.T, s *Store, stepID runDomain.StepID) int {
	t.Helper()
	var n int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_attempt_reservations WHERE step_id=$1`, string(stepID)).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestPostgresClaimStepReplayRevalidatesCurrentState(t *testing.T) {
	t.Parallel()
	type tamperCase struct {
		name   string
		tamper func(*testing.T, replayFixture)
	}
	var ordinary, bound []tamperCase
	for _, tc := range planSideTampers {
		tc := tc
		c := tamperCase{tc.name, func(t *testing.T, f replayFixture) { tc.tamper(t, f.s, f.runID, f.stepID, f.planID) }}
		ordinary, bound = append(ordinary, c), append(bound, c)
	}
	for _, tc := range readConsistencyCorruptions {
		tc := tc
		bound = append(bound, tamperCase{"binding/" + tc.name, func(t *testing.T, f replayFixture) { tc.corrupt(t, f.s, f.runID, f.stepID, *f.bound) }})
	}
	forgeReceipt := func(name string, path []string, value string) tamperCase {
		return tamperCase{"forged-receipt/" + name, func(t *testing.T, f replayFixture) {
			// durable_run_commands is append-only evidence (migration 0033), so a forged
			// receipt can only come from a privileged writer that bypasses the guards.
			withUserTriggersDisabled(t, f.s, "durable_run_commands", func() {
				mustExecRead(t, f.s, `UPDATE durable_run_commands SET receipt=jsonb_set(receipt,$1::text[],$2::jsonb) WHERE command_id='claim-replay'`, path, value)
			})
		}}
	}
	forgeries := []tamperCase{
		forgeReceipt("step-version", []string{"step", "version"}, "99"),
		forgeReceipt("fencing-token", []string{"step", "lease", "fencing_token"}, "7"),
		forgeReceipt("action-id", []string{"step", "action_id"}, `"action.other"`),
		forgeReceipt("step-id", []string{"step", "id"}, `"step-of-another-run"`),
	}
	ordinary, bound = append(ordinary, forgeries...), append(bound, forgeries...)
	variants := []struct {
		name    string
		fixture func(*testing.T) replayFixture
		tampers []tamperCase
	}{
		{"ordinary-phase5", func(t *testing.T) replayFixture { return ordinaryReplayFixture(t, "claim") }, ordinary},
		{"rollout-bound", boundReplayFixture, bound},
	}
	for _, v := range variants {
		v := v
		t.Run(v.name+"/valid-replay-is-not-a-new-claim", func(t *testing.T) {
			f := v.fixture(t)
			repo, _ := f.s.RunRepository()
			cmd, first := claimFixtureStep(t, f, "claim-replay")
			renew := runDomain.RenewLeaseCommand{Owner: f.owner, StepID: f.stepID, WorkerID: first.Lease().Owner(), FencingToken: first.Lease().FencingToken(),
				ExpectedLeaseRevision: first.Lease().Revision(), CommandID: "claim-replay-renew", LeaseDuration: 30 * time.Second}
			var err error
			renew.CommandDigest, err = runDomain.RenewLeaseCommandDigest(renew)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.RenewLease(context.Background(), renew); err != nil {
				t.Fatal(err)
			}
			replay, err := repo.ClaimStep(context.Background(), cmd)
			if err != nil {
				t.Fatalf("valid replay: %v", err)
			}
			if !replay.Replayed() || replay.Step().Version() != first.Step().Version() || replay.Lease().FencingToken() != first.Lease().FencingToken() ||
				replay.AttemptNumber() != first.AttemptNumber() {
				t.Fatalf("replay is not the original claim: first=%+v replay=%+v", first.Step().Version(), replay.Step().Version())
			}
			if n := countReservations(t, f.s, f.stepID); n != 1 {
				t.Fatalf("replay created a reservation: %d", n)
			}
			run, err := repo.GetRun(context.Background(), f.owner, f.runID)
			if err != nil || run.Version() != 2 {
				t.Fatalf("replay changed the Run: version %d err %v", run.Version(), err)
			}
		})
		for _, tc := range v.tampers {
			tc := tc
			t.Run(v.name+"/"+tc.name, func(t *testing.T) {
				f := v.fixture(t)
				repo, _ := f.s.RunRepository()
				cmd, _ := claimFixtureStep(t, f, "claim-replay")
				tc.tamper(t, f)
				if receipt, err := repo.ClaimStep(context.Background(), cmd); err == nil {
					t.Fatalf("ClaimStep replay returned a Step for state that no longer matches: version=%d state=%s", receipt.Step().Version(), receipt.Step().State())
				}
				if n := countReservations(t, f.s, f.stepID); n > 1 {
					t.Fatalf("rejected replay created reservations: %d", n)
				}
			})
		}
		t.Run(v.name+"/step-moved-to-another-state", func(t *testing.T) {
			f := v.fixture(t)
			repo, _ := f.s.RunRepository()
			cmd, first := claimFixtureStep(t, f, "claim-replay")
			transition, err := runDomain.NewStepTransition(runDomain.StepPreconditionCheck, "", time.Now().UTC())
			if err != nil {
				t.Fatal(err)
			}
			tr := runDomain.TransitionStepCommand{Owner: f.owner, StepID: f.stepID, ExpectedVersion: first.Step().Version(), CommandID: "claim-replay-advance",
				WorkerID: first.Lease().Owner(), FencingToken: first.Lease().FencingToken(), LeaseRevision: first.Lease().Revision(), Transition: transition}
			tr.CommandDigest, err = runDomain.TransitionStepCommandDigest(tr)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.TransitionStep(context.Background(), tr); err != nil {
				t.Fatalf("advance: %v", err)
			}
			if receipt, err := repo.ClaimStep(context.Background(), cmd); !errors.Is(err, runDomain.ErrVersionConflict) {
				t.Fatalf("stale claim replay = %v (state %s), want ErrVersionConflict", err, receipt.Step().State())
			}
		})
		t.Run(v.name+"/foreign-organization", func(t *testing.T) {
			f := v.fixture(t)
			repo, _ := f.s.RunRepository()
			cmd, _ := claimFixtureStep(t, f, "claim-replay")
			foreign := cmd
			foreign.Owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-not-the-owner"}
			var err error
			foreign.CommandDigest, err = runDomain.ClaimStepCommandDigest(foreign)
			if err != nil {
				t.Fatal(err)
			}
			if receipt, err := repo.ClaimStep(context.Background(), foreign); err == nil {
				t.Fatalf("foreign Organization obtained a Step through a replayed command ID: %v", receipt.Step().ID())
			}
		})
		t.Run(v.name+"/concurrent-replay", func(t *testing.T) {
			f := v.fixture(t)
			repo, _ := f.s.RunRepository()
			cmd, first := claimFixtureStep(t, f, "claim-replay")
			const workers = 16
			var wg sync.WaitGroup
			errs := make(chan error, workers)
			for i := 0; i < workers; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					r, err := repo.ClaimStep(context.Background(), cmd)
					switch {
					case err != nil:
						errs <- err
					case !r.Replayed() || r.Step().Version() != first.Step().Version() || r.Lease().FencingToken() != first.Lease().FencingToken():
						errs <- fmt.Errorf("concurrent replay diverged: %+v", r.Step().Version())
					}
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				t.Fatal(err)
			}
			if n := countReservations(t, f.s, f.stepID); n != 1 {
				t.Fatalf("concurrent replays produced %d reservations", n)
			}
		})
	}
}

// Every reader must validate and return rows of one snapshot. A writer that flips the
// durable Rollout Binding off and on while readers run must never yield a result that
// was validated in one state and read in another.
func TestPostgresReadersReturnOnlyRowsOfTheValidatedSnapshot(t *testing.T) {
	t.Parallel()
	f := boundReplayFixture(t)
	repo, _ := f.s.RunRepository()
	ctx := context.Background()
	var originalStep []byte
	if err := f.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(f.stepID)).Scan(&originalStep); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	if _, err := f.s.pool.Exec(ctx, `ALTER TABLE durable_steps DISABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	var writer sync.WaitGroup
	writer.Add(1)
	go func() {
		defer writer.Done()
		defer func() { _, _ = f.s.pool.Exec(context.Background(), `ALTER TABLE durable_steps ENABLE TRIGGER USER`) }()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if i%2 == 0 {
				_, _ = f.s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(f.stepID))
			} else {
				_, _ = f.s.pool.Exec(ctx, `UPDATE durable_steps SET snapshot=$2::jsonb WHERE step_id=$1`, string(f.stepID), string(originalStep))
			}
		}
	}()
	var bad atomic.Int32
	var served atomic.Int32
	var readers sync.WaitGroup
	for r := 0; r < 4; r++ {
		readers.Add(1)
		go func() {
			defer readers.Done()
			deadline := time.Now().Add(4 * time.Second)
			for time.Now().Before(deadline) {
				if steps, _, err := repo.ListSteps(ctx, f.owner, f.runID, runDomain.PageCursor{}, 10); err == nil {
					served.Add(1)
					for _, st := range steps {
						if _, ok := st.RolloutBinding(); !ok {
							bad.Add(1)
						}
					}
				}
				if step, err := repo.GetStep(ctx, f.owner, f.stepID); err == nil {
					if _, ok := step.RolloutBinding(); !ok {
						bad.Add(1)
					}
				}
				if runs, _, err := repo.ListRuns(ctx, f.owner, runDomain.RunFilter{}, runDomain.PageCursor{}, 10); err == nil {
					for _, run := range runs {
						if _, _, ok := run.RolloutBinding(); !ok {
							bad.Add(1)
						}
					}
				}
			}
		}()
	}
	readers.Wait()
	close(stop)
	writer.Wait()
	if bad.Load() != 0 {
		t.Fatalf("%d results were returned from rows that differ from the validated state", bad.Load())
	}
	if served.Load() == 0 {
		t.Fatal("no ListSteps call observed the valid state; the test proved nothing")
	}
}

func TestPostgresListStepsAndListRunsValidateEveryReturnedRow(t *testing.T) {
	t.Parallel()
	for _, bound := range []bool{false, true} {
		name := "ordinary-phase5"
		if bound {
			name = "rollout-bound"
		}
		t.Run(name, func(t *testing.T) {
			var f replayFixture
			if bound {
				f = boundReplayFixture(t)
			} else {
				f = ordinaryReplayFixture(t, "list")
			}
			repo, _ := f.s.RunRepository()
			ctx := context.Background()
			steps, next, err := repo.ListSteps(ctx, f.owner, f.runID, runDomain.PageCursor{}, 10)
			if err != nil || len(steps) != 1 || next != (runDomain.PageCursor{}) {
				t.Fatalf("ListSteps = %d, %+v, %v", len(steps), next, err)
			}
			if _, _, err := repo.ListSteps(ctx, f.owner, "run-that-does-not-exist", runDomain.PageCursor{}, 10); !errors.Is(err, runDomain.ErrNotFound) {
				t.Fatalf("missing Run = %v, want ErrNotFound", err)
			}
			foreign := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-not-the-owner"}
			if _, _, err := repo.ListSteps(ctx, foreign, f.runID, runDomain.PageCursor{}, 10); !errors.Is(err, runDomain.ErrNotFound) {
				t.Fatalf("foreign tenant = %v, want ErrNotFound", err)
			}
		})
	}
	for _, tc := range planSideTampers {
		tc := tc
		t.Run("tampered/"+tc.name, func(t *testing.T) {
			for _, bound := range []bool{false, true} {
				var f replayFixture
				if bound {
					f = boundReplayFixture(t)
				} else {
					f = ordinaryReplayFixture(t, "list-tamper")
				}
				repo, _ := f.s.RunRepository()
				tc.tamper(t, f.s, f.runID, f.stepID, f.planID)
				ctx := context.Background()
				if steps, _, err := repo.ListSteps(ctx, f.owner, f.runID, runDomain.PageCursor{}, 10); err == nil {
					t.Fatalf("bound=%v: ListSteps returned %d Steps of a tampered Run", bound, len(steps))
				}
				if runs, _, err := repo.ListRuns(ctx, f.owner, runDomain.RunFilter{}, runDomain.PageCursor{}, 10); err == nil {
					t.Fatalf("bound=%v: ListRuns returned %d tampered Runs", bound, len(runs))
				}
				if _, err := repo.GetRun(ctx, f.owner, f.runID); err == nil {
					t.Fatalf("bound=%v: GetRun returned a tampered Run", bound)
				}
				if _, err := repo.GetStep(ctx, f.owner, f.stepID); err == nil {
					t.Fatalf("bound=%v: GetStep returned a tampered Step", bound)
				}
			}
		})
	}
}

func TestPostgresListStepsPagesFromOneValidatedSet(t *testing.T) {
	t.Parallel()
	f := ordinaryReplayFixture(t, "paging")
	repo, _ := f.s.RunRepository()
	steps, next, err := repo.ListSteps(context.Background(), f.owner, f.runID, runDomain.PageCursor{ID: "unknown-cursor"}, 1)
	if err != nil || len(steps) != 1 || next != (runDomain.PageCursor{}) {
		t.Fatalf("single-Step page with unknown cursor = %d %+v %v", len(steps), next, err)
	}
	after, _, err := repo.ListSteps(context.Background(), f.owner, f.runID, runDomain.PageCursor{ID: string(f.stepID)}, 5)
	if err != nil || len(after) != 0 {
		t.Fatalf("page after the last Step = %d, %v", len(after), err)
	}
}

// Replay paths of the remaining Run/Step commands and GetAttempt/RenewLease must also
// revalidate the whole Run; a rollout-bound replay must additionally match exactly.
func TestPostgresCommandReplayPathsRevalidateRollout(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	damage := func(t *testing.T, f replayFixture) {
		readConsistencyCorruptions[6].corrupt(t, f.s, f.runID, f.stepID, *f.bound) // damaged-target-ref-name
	}
	t.Run("transition-step", func(t *testing.T) {
		f := boundReplayFixture(t)
		repo, _ := f.s.RunRepository()
		transition, err := runDomain.NewStepTransition(runDomain.StepBlocked, "policy_blocked", time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		cmd := runDomain.TransitionStepCommand{Owner: f.owner, StepID: f.stepID, ExpectedVersion: 1, CommandID: "replay-transition", Transition: transition}
		cmd.CommandDigest, _ = runDomain.TransitionStepCommandDigest(cmd)
		if _, err := repo.TransitionStep(ctx, cmd); err != nil {
			t.Fatal(err)
		}
		if r, err := repo.TransitionStep(ctx, cmd); err != nil || !r.Replayed() {
			t.Fatalf("valid replay = %v, %v", r.Replayed(), err)
		}
		damage(t, f)
		if r, err := repo.TransitionStep(ctx, cmd); err == nil {
			t.Fatalf("TransitionStep replay returned a Step of a damaged rollout binding: %v", r.Step().ID())
		}
	})
	t.Run("transition-run-and-cancel", func(t *testing.T) {
		for _, kind := range []string{"transition", "cancel"} {
			f := boundReplayFixture(t)
			repo, _ := f.s.RunRepository()
			var replay func() error
			switch kind {
			case "transition":
				tr, err := runDomain.NewRunTransition(runDomain.RunRunning, "", time.Now().UTC())
				if err != nil {
					t.Fatal(err)
				}
				cmd := runDomain.TransitionRunCommand{Owner: f.owner, RunID: f.runID, ExpectedVersion: 1, CommandID: "replay-run-transition", Transition: tr}
				cmd.CommandDigest, _ = runDomain.TransitionRunCommandDigest(cmd)
				if _, err := repo.TransitionRun(ctx, cmd); err != nil {
					t.Fatal(err)
				}
				replay = func() error { _, err := repo.TransitionRun(ctx, cmd); return err }
			default:
				cmd := runDomain.CancelRunCommand{Owner: f.owner, RunID: f.runID, ExpectedVersion: 1, CommandID: "replay-cancel", ReasonCode: "operator_cancel", RequestedAt: time.Now().UTC()}
				cmd.CommandDigest, _ = runDomain.CancelRunCommandDigest(cmd)
				if _, err := repo.RequestCancel(ctx, cmd); err != nil {
					t.Fatal(err)
				}
				replay = func() error { _, err := repo.RequestCancel(ctx, cmd); return err }
			}
			if err := replay(); err != nil {
				t.Fatalf("%s: valid replay: %v", kind, err)
			}
			damage(t, f)
			if err := replay(); err == nil {
				t.Fatalf("%s replay returned a Run of a damaged rollout binding", kind)
			}
		}
	})
	t.Run("renew-lease-and-get-attempt", func(t *testing.T) {
		f := boundReplayFixture(t)
		repo, _ := f.s.RunRepository()
		_, first := claimFixtureStep(t, f, "claim-lease")
		renew := runDomain.RenewLeaseCommand{Owner: f.owner, StepID: f.stepID, WorkerID: first.Lease().Owner(), FencingToken: first.Lease().FencingToken(),
			ExpectedLeaseRevision: first.Lease().Revision(), CommandID: "replay-renew", LeaseDuration: 30 * time.Second}
		renew.CommandDigest, _ = runDomain.RenewLeaseCommandDigest(renew)
		if _, err := repo.RenewLease(ctx, renew); err != nil {
			t.Fatal(err)
		}
		if r, err := repo.RenewLease(ctx, renew); err != nil || !r.Replayed() {
			t.Fatalf("valid renew replay = %v, %v", r.Replayed(), err)
		}
		// Intent for the reserved Attempt so GetAttempt has a row to serve.
		pre, err := runDomain.NewStepTransition(runDomain.StepPreconditionCheck, "", time.Now().UTC())
		if err != nil {
			t.Fatal(err)
		}
		curr, err := repo.GetStep(ctx, f.owner, f.stepID)
		if err != nil {
			t.Fatal(err)
		}
		tr := runDomain.TransitionStepCommand{Owner: f.owner, StepID: f.stepID, ExpectedVersion: curr.Version(), CommandID: "attempt-precondition",
			WorkerID: curr.Lease().Owner(), FencingToken: curr.Lease().FencingToken(), LeaseRevision: curr.Lease().Revision(), Transition: pre}
		tr.CommandDigest, _ = runDomain.TransitionStepCommandDigest(tr)
		pc, err := repo.TransitionStep(ctx, tr)
		if err != nil {
			t.Fatal(err)
		}
		at := time.Now().UTC()
		attempt, err := runDomain.NewAttempt(pc.Step(), "attempt-replay-fixture", curr.Lease().Owner(), curr.Lease().FencingToken(), at)
		if err != nil {
			t.Fatal(err)
		}
		intent := runDomain.RecordStepIntentCommand{Owner: f.owner, StepID: f.stepID, ExpectedVersion: pc.Step().Version(), CommandID: "attempt-intent",
			WorkerID: curr.Lease().Owner(), FencingToken: curr.Lease().FencingToken(), LeaseRevision: curr.Lease().Revision(), Attempt: attempt, AuditEventID: "audit-step-fixture", RecordedAt: at.Add(time.Second)}
		intent.CommandDigest, _ = runDomain.RecordStepIntentCommandDigest(intent)
		if _, err := repo.RecordStepIntent(ctx, intent); err != nil {
			t.Fatal(err)
		}
		if r, err := repo.RecordStepIntent(ctx, intent); err != nil || !r.Replayed() {
			t.Fatalf("valid intent replay = %v, %v", r.Replayed(), err)
		}
		if _, err := repo.GetAttempt(ctx, f.owner, f.stepID, attempt.ID()); err != nil {
			t.Fatalf("valid GetAttempt: %v", err)
		}
		damage(t, f)
		if _, err := repo.GetAttempt(ctx, f.owner, f.stepID, attempt.ID()); err == nil {
			t.Fatal("GetAttempt returned an Attempt of a Run with a damaged rollout binding")
		}
		if _, err := repo.RenewLease(ctx, renew); err == nil {
			t.Fatal("RenewLease replay served a lease of a damaged rollout binding")
		}
		if _, err := repo.RecordStepIntent(ctx, intent); err == nil {
			t.Fatal("RecordStepIntent replay served a Step of a damaged rollout binding")
		}
	})
}
