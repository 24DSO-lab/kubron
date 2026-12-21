// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

// Rollout Binding is decided over the COMPLETE Step set of a Run (D0 P1). These tests build
// a two-Step Run and corrupt it in every way that used to be invisible when only the
// selected Step was inspected. Every generic mutation (TransitionStep, ReconcileInterrupted)
// must fail closed and leave durable Run/Step/Attempt/command/rollout-outcome state
// byte-for-byte unchanged.

type multiRun struct {
	s     *Store
	owner runDomain.OwnerScope
	runID runDomain.RunID
	steps []runDomain.StepID
	rev   uint64
}

// newMultiStepRun creates an UNBOUND two-Step Run of a Plan with two Actions. kind is the
// committed Plan trigger kind ("" keeps the manual default).
func newMultiStepRun(t *testing.T, kind string) *multiRun {
	t.Helper()
	prevCount, prevKind := pgFixtureActionCount, pgFixtureTriggerKind
	pgFixtureActionCount = 2
	if kind != "" {
		pgFixtureTriggerKind = kind
	}
	defer func() { pgFixtureActionCount, pgFixtureTriggerKind = prevCount, prevKind }()
	s := newControlsStore(t)
	owner, runID, step0 := insertRunFixtureNamed(t, s, "multi")
	ctx := context.Background()
	var raw []byte
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(step0)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var snap runDomain.StepSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	snap.ID, snap.Ordinal = "step-multi-1", 1
	raw, _ = json.Marshal(snap)
	kindArg, org, team, key := runOwnerArgs(owner)
	if _, err := s.pool.Exec(ctx, `INSERT INTO durable_steps(step_id,run_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,ordinal,state,version,attempt,updated_at,snapshot) VALUES($1,$2,$3,$4,NULLIF($5,''),$6,1,$7,1,0,$8,$9)`,
		string(snap.ID), string(runID), kindArg, org, team, key, string(snap.State), snap.UpdatedAt, raw); err != nil {
		t.Fatal(err)
	}
	m := &multiRun{s: s, owner: owner, runID: runID, steps: []runDomain.StepID{step0, snap.ID}}
	m.mutateRun(t, func(r *runDomain.RunSnapshot) { r.StepIDs = m.steps })
	m.rewriteManifest(t)
	return m
}

func (m *multiRun) mutateRun(t *testing.T, f func(*runDomain.RunSnapshot)) {
	t.Helper()
	var raw []byte
	if err := m.s.pool.QueryRow(context.Background(), `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(m.runID)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var snap runDomain.RunSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	f(&snap)
	snap.RolloutBindingRequired = snap.RolloutScope != nil || snap.RolloutRevision != 0
	raw, _ = json.Marshal(snap)
	withUserTriggersDisabled(t, m.s, "durable_runs", func() {
		if _, err := m.s.pool.Exec(context.Background(), `UPDATE durable_runs SET snapshot=$2::jsonb WHERE run_id=$1`, string(m.runID), string(raw)); err != nil {
			t.Fatal(err)
		}
	})
}

func (m *multiRun) mutateStep(t *testing.T, id runDomain.StepID, f func(*runDomain.StepSnapshot)) {
	t.Helper()
	var raw []byte
	if err := m.s.pool.QueryRow(context.Background(), `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(id)).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var snap runDomain.StepSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil {
		t.Fatal(err)
	}
	f(&snap)
	snap.RolloutBindingRequired = snap.RolloutBinding != nil
	raw, _ = json.Marshal(snap)
	withUserTriggersDisabled(t, m.s, "durable_steps", func() {
		if _, err := m.s.pool.Exec(context.Background(), `UPDATE durable_steps SET snapshot=$2::jsonb WHERE step_id=$1`, string(id), string(raw)); err != nil {
			t.Fatal(err)
		}
	})
}

// rewriteManifest recomputes the Run manifest digest from the persisted rows, modelling an
// attacker (or a buggy writer) that keeps the manifest self-consistent.
func (m *multiRun) rewriteManifest(t *testing.T) {
	t.Helper()
	ctx := context.Background()
	var runRaw []byte
	if err := m.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(m.runID)).Scan(&runRaw); err != nil {
		t.Fatal(err)
	}
	var runSnap runDomain.RunSnapshot
	if err := json.Unmarshal(runRaw, &runSnap); err != nil {
		t.Fatal(err)
	}
	run, err := runDomain.RestoreRun(runSnap)
	if err != nil {
		t.Fatalf("restore Run for manifest rewrite: %v", err)
	}
	var steps []runDomain.Step
	for _, id := range m.steps {
		var raw []byte
		if err := m.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(id)).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		step, err := decodeStep(raw)
		if err != nil {
			t.Fatalf("restore Step for manifest rewrite: %v", err)
		}
		steps = append(steps, step)
	}
	digest, err := runManifestDigest(run, steps)
	if err != nil {
		t.Fatal(err)
	}
	m.mutateRun(t, func(r *runDomain.RunSnapshot) { r.ManifestDigest = digest })
}

// bindAll gives the Run and every Step a complete, valid Rollout Binding.
func (m *multiRun) bindAll(t *testing.T) {
	t.Helper()
	m.rev = setCanary(t, m.s, rolloutFactsForFixture(m.s), 0).Revision
	scope := autonomy.RolloutScope{DeploymentID: ctlDep, OrganizationID: m.owner.OrganizationID, ClusterID: "cluster-1"}
	for _, id := range m.steps {
		m.mutateStep(t, id, func(st *runDomain.StepSnapshot) {
			b := autonomy.RolloutBinding{Scope: scope, Revision: m.rev, StepID: string(st.ID),
				Action:           autonomy.ActionRef{ID: st.ActionID, Version: st.ActionVersion},
				Target:           autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "default", Name: "workload", UID: "uid-plan-multi"},
				TargetBindingRef: st.TargetBindingRef, TargetBindingDigest: string(st.TargetBindingDigest),
				IdentityBindingRef: st.IdentityBindingRef, IdentityBindingDigest: string(st.IdentityBindingDigest)}
			m.mutateRun(t, func(r *runDomain.RunSnapshot) { b.PlanDigest = string(r.PlanDigest) })
			if err := b.Validate(); err != nil {
				t.Fatalf("fixture binding invalid: %v", err)
			}
			st.RolloutBinding = &b
			st.RolloutBindingRequired = true
		})
	}
	m.mutateRun(t, func(r *runDomain.RunSnapshot) {
		r.RolloutScope, r.RolloutRevision, r.RolloutBindingRequired = &scope, m.rev, true
	})
	m.rewriteManifest(t)
}

func (m *multiRun) stripAll(t *testing.T) {
	t.Helper()
	for _, id := range m.steps {
		m.mutateStep(t, id, func(st *runDomain.StepSnapshot) { st.RolloutBinding = nil })
	}
	m.mutateRun(t, func(r *runDomain.RunSnapshot) { r.RolloutScope, r.RolloutRevision = nil, 0 })
}

// fingerprint is a digest of every durable row a generic mutation could touch: Run, Step,
// Attempt, reservation, command-receipt and rollout StopCriteria/outcome evidence.
func (m *multiRun) fingerprint(t *testing.T) string {
	t.Helper()
	var sum string
	err := m.s.pool.QueryRow(context.Background(), `SELECT md5(concat_ws('#',
		(SELECT coalesce(string_agg(x::text,'|' ORDER BY x::text),'') FROM durable_runs x),
		(SELECT coalesce(string_agg(x::text,'|' ORDER BY x::text),'') FROM durable_steps x),
		(SELECT coalesce(string_agg(x::text,'|' ORDER BY x::text),'') FROM durable_attempts x),
		(SELECT coalesce(string_agg(x::text,'|' ORDER BY x::text),'') FROM durable_attempt_reservations x),
		(SELECT coalesce(string_agg(x::text,'|' ORDER BY x::text),'') FROM durable_run_commands x),
		(SELECT coalesce(string_agg(x::text,'|' ORDER BY x::text),'') FROM autonomy_rollout_step_outcomes x),
		(SELECT coalesce(string_agg(x::text,'|' ORDER BY x::text),'') FROM autonomy_rollout_stop_state x)))`).Scan(&sum)
	if err != nil {
		t.Fatal(err)
	}
	return sum
}

func (m *multiRun) transition(t *testing.T, step runDomain.StepID, id string) error {
	t.Helper()
	repo, err := m.s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	tr, err := runDomain.NewStepTransition(runDomain.StepBlocked, "policy_blocked", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.TransitionStepCommand{Owner: m.owner, StepID: step, ExpectedVersion: 1, CommandID: runDomain.CommandID(id), Transition: tr}
	if cmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(cmd); err != nil {
		t.Fatal(err)
	}
	_, err = repo.TransitionStep(context.Background(), cmd)
	return err
}

func (m *multiRun) reconcile(t *testing.T, step runDomain.StepID, id string) error {
	t.Helper()
	repo, err := m.s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.ReconcileCommand{Owner: m.owner, RunID: m.runID, StepID: step, ExpectedRunVersion: 1, ExpectedStepVersion: 1,
		LeaseRevision: 2, CommandID: runDomain.CommandID(id), WorkerID: "reconcile-worker", FencingToken: 2,
		EvidenceRef: "unknown-evidence", AuditEventID: "audit-unknown", Outcome: runDomain.StepUnknown,
		ReasonCode: "dispatch_unknown", ReconciledAt: time.Now().UTC()}
	if cmd.CommandDigest, err = runDomain.ReconcileCommandDigest(cmd); err != nil {
		t.Fatal(err)
	}
	_, err = repo.ReconcileInterrupted(context.Background(), cmd)
	return err
}

func TestPostgresRolloutBindingIsDecidedOverTheCompleteStepSet(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		kind    string // committed Plan trigger kind; "" = manual
		corrupt func(*testing.T, *multiRun)
	}{
		{"run-binding-stripped-with-one-bound-sibling", "", func(t *testing.T, m *multiRun) {
			m.mutateRun(t, func(r *runDomain.RunSnapshot) { r.RolloutScope, r.RolloutRevision = nil, 0 })
			m.mutateStep(t, m.steps[0], func(st *runDomain.StepSnapshot) { st.RolloutBinding = nil })
			m.rewriteManifest(t)
		}},
		{"run-level-binding-missing", "", func(t *testing.T, m *multiRun) {
			m.mutateRun(t, func(r *runDomain.RunSnapshot) { r.RolloutScope, r.RolloutRevision = nil, 0 })
			m.rewriteManifest(t)
		}},
		{"one-step-binding-removed-manifest-recomputed", "", func(t *testing.T, m *multiRun) {
			m.mutateStep(t, m.steps[1], func(st *runDomain.StepSnapshot) { st.RolloutBinding = nil })
			m.rewriteManifest(t)
		}},
		{"one-step-binding-removed-manifest-stale", "", func(t *testing.T, m *multiRun) {
			m.mutateStep(t, m.steps[1], func(st *runDomain.StepSnapshot) { st.RolloutBinding = nil })
		}},
		{"one-step-binding-corrupted-manifest-recomputed", "", func(t *testing.T, m *multiRun) {
			m.mutateStep(t, m.steps[1], func(st *runDomain.StepSnapshot) { st.RolloutBinding.Revision++ })
			m.rewriteManifest(t)
		}},
		{"one-step-binding-target-identity-corrupted", "", func(t *testing.T, m *multiRun) {
			m.mutateStep(t, m.steps[1], func(st *runDomain.StepSnapshot) { st.RolloutBinding.Target.UID = "other-uid" })
			m.rewriteManifest(t)
		}},
		{"all-bindings-stripped-manifest-recomputed-nonmanual-plan", "trigger-ingress", func(t *testing.T, m *multiRun) {
			m.stripAll(t)
			m.rewriteManifest(t)
		}},
		{"plan-provenance-contradicts-run", "", func(t *testing.T, m *multiRun) {
			m.mutateRun(t, func(r *runDomain.RunSnapshot) { r.Trigger.TriggerKind = "trigger-ingress" })
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			m := newMultiStepRun(t, tc.kind)
			m.bindAll(t)
			// Positive control: before the corruption every read path accepts the Run, so
			// the refusals below are caused by the corruption and nothing else.
			repo, err := m.s.RunRepository()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := repo.GetRun(context.Background(), m.owner, m.runID); err != nil {
				t.Fatalf("intact Run unreadable (fixture is wrong): %v", err)
			}
			for _, step := range m.steps {
				if _, err := repo.GetStep(context.Background(), m.owner, step); err != nil {
					t.Fatalf("intact Step unreadable (fixture is wrong): %v", err)
				}
			}
			tc.corrupt(t, m)
			before := m.fingerprint(t)
			for i, step := range m.steps {
				if err := m.transition(t, step, "corrupt-transition-"+string(rune('a'+i))); err == nil {
					t.Fatalf("TransitionStep(step %d) accepted a corrupted Run", i)
				}
				if err := m.reconcile(t, step, "corrupt-reconcile-"+string(rune('a'+i))); err == nil {
					t.Fatalf("ReconcileInterrupted(step %d) accepted a corrupted Run", i)
				} else if !errors.Is(err, runDomain.ErrUnavailable) && !errors.Is(err, runDomain.ErrPlanMismatch) {
					t.Fatalf("ReconcileInterrupted(step %d) = %v, want an integrity refusal", i, err)
				}
			}
			if after := m.fingerprint(t); after != before {
				t.Fatal("a refused generic mutation changed durable Run/Step/Attempt/command/rollout state")
			}
		})
	}
}

// The former bypass: a Run whose Run-level binding and the selected Step's binding were
// both removed (manifest recomputed) while a sibling Step stays bound must NOT be served
// as an ordinary Phase 5 Run. The exact refusal class is an integrity failure.
func TestPostgresPartialBindingIsNotClassifiedAsPhase5(t *testing.T) {
	t.Parallel()
	m := newMultiStepRun(t, "")
	m.bindAll(t)
	m.mutateRun(t, func(r *runDomain.RunSnapshot) { r.RolloutScope, r.RolloutRevision = nil, 0 })
	m.mutateStep(t, m.steps[0], func(st *runDomain.StepSnapshot) { st.RolloutBinding = nil })
	m.rewriteManifest(t)
	if err := m.transition(t, m.steps[0], "bypass-attempt"); !errors.Is(err, runDomain.ErrUnavailable) {
		t.Fatalf("TransitionStep on the unbound Step of a partially bound Run = %v, want ErrUnavailable", err)
	}
	repo, _ := m.s.RunRepository()
	if _, err := repo.GetStep(context.Background(), m.owner, m.steps[0]); err == nil {
		t.Fatal("GetStep served a Step of a partially bound Run")
	}
}

// Positive controls: a complete bound Run and an ordinary multi-Step Phase 5 Run keep working.
func TestPostgresCompleteBindingAndOrdinaryPhase5RunsStillTransition(t *testing.T) {
	t.Parallel()
	t.Run("rollout-bound", func(t *testing.T) {
		m := newMultiStepRun(t, "")
		m.bindAll(t)
		if err := m.transition(t, m.steps[0], "bound-ok"); err != nil {
			t.Fatalf("valid rollout-bound Run refused: %v", err)
		}
		if err := m.reconcile(t, m.steps[1], "bound-reconcile"); errors.Is(err, runDomain.ErrUnavailable) {
			t.Fatalf("valid rollout-bound Run failed integrity validation: %v", err)
		}
	})
	t.Run("ordinary-phase5", func(t *testing.T) {
		m := newMultiStepRun(t, "")
		if err := m.transition(t, m.steps[0], "phase5-ok"); err != nil {
			t.Fatalf("ordinary Phase 5 Run refused: %v", err)
		}
		if err := m.transition(t, m.steps[1], "phase5-ok-2"); err != nil {
			t.Fatalf("ordinary Phase 5 Run (second Step) refused: %v", err)
		}
	})
}

// Authoritative data is re-read under the Run → Steps row locks. A sibling Step whose
// binding is stripped AFTER the unlocked pre-read but BEFORE the locks are granted must be
// seen by the locked revalidation: the mutation fails closed and writes nothing.
func TestPostgresBindingIsRevalidatedUnderLocksAfterConcurrentChange(t *testing.T) {
	t.Parallel()
	m := newMultiStepRun(t, "")
	m.bindAll(t)
	ctx := context.Background()
	// This test models a privileged corruption writer. Disable user triggers before
	// opening the row-lock race, then restore them after the concurrent validation.
	if _, err := m.s.pool.Exec(ctx, `ALTER TABLE durable_steps DISABLE TRIGGER USER`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = m.s.pool.Exec(context.Background(), `ALTER TABLE durable_steps ENABLE TRIGGER USER`) }()
	blocker, err := m.s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback(ctx) }()
	if _, err := blocker.Exec(ctx, `SELECT 1 FROM durable_steps WHERE step_id=$1 FOR UPDATE`, string(m.steps[1])); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var transitionErr error
	wg.Add(1)
	go func() {
		defer wg.Done()
		transitionErr = m.transition(t, m.steps[0], "concurrent-change")
	}()
	// Wait until the writer is blocked on the Step lock: its unlocked pre-read is done.
	deadline := time.Now().Add(20 * time.Second)
	for {
		var waiting int
		if err := m.s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE wait_event_type='Lock' AND query ILIKE '%durable_steps%FOR UPDATE%'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("writer never blocked on the Step row lock")
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := blocker.Exec(ctx, `UPDATE durable_steps SET snapshot=snapshot-'rollout_binding' WHERE step_id=$1`, string(m.steps[1])); err != nil {
		t.Fatal(err)
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	if transitionErr == nil {
		t.Fatal("TransitionStep committed although a sibling binding was removed after the pre-read")
	}
	if strings.Contains(transitionErr.Error(), "dial") {
		t.Fatalf("unexpected infrastructure error: %v", transitionErr)
	}
	var state string
	if err := m.s.pool.QueryRow(ctx, `SELECT state FROM durable_steps WHERE step_id=$1`, string(m.steps[0])).Scan(&state); err != nil || state != string(runDomain.StepPending) {
		t.Fatalf("refused mutation changed the Step: state=%q err=%v", state, err)
	}
	var outcomes int
	if err := m.s.pool.QueryRow(ctx, `SELECT count(*) FROM autonomy_rollout_step_outcomes`).Scan(&outcomes); err != nil || outcomes != 0 {
		t.Fatalf("refused mutation recorded %d rollout outcomes (err %v)", outcomes, err)
	}
}
