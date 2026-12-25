// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/goal"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/target"
)

func verificationHash(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return plan.Digest(raw)
}

// Use a real committed Plan for the foreign key. Goal documents are synthetic
// persistence fixtures; no Run or Action is invoked.
func readyPGGoal(t *testing.T, s *Store) (*GoalRepository, goal.Record) {
	t.Helper()
	ctx := context.Background()
	p, owner, requestDigest := pgPlanFixture(t, s, "goal-plan", "goal-plan-audit")
	commitPGPlan(t, s, p, owner, requestDigest, "goal-plan-key")
	repo, err := s.GoalRepository()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	post := actioncatalog.ContractRef{ID: goal.ScalePostcondition, Version: 1}
	limits := goal.Limits{goal.Teams: 1, goal.Clusters: 1, goal.Targets: 1, goal.Parents: 0,
		goal.Children: 0, goal.Operations: 1, goal.Actions: 1, goal.Steps: 1, goal.Depth: 1,
		goal.ConcurrentChildren: 0, goal.ConcurrentSteps: 1, goal.PlannerMillis: 30000,
		goal.DeadlineMillis: 30000, goal.Cost: 3}
	input := goal.GoalInput{ID: "goal-verify", Owner: owner, SnapshotRef: p.Payload.Target.SnapshotRef,
		Outcome: goal.DesiredOutcome{Kind: "deployment.replicas", Replicas: 4}, Mode: goal.Assisted,
		Budget: limits, Constraints: goal.Constraints{
			AllowedOperations: []plan.OperationRef{{ID: goal.ScaleAction, Version: 1}},
			AllowedActions:    []plan.ActionRef{{ID: goal.ScaleAction, Version: 1}}, MaxRisk: 40},
		Criteria: []goal.Criterion{{ID: "replicas", Required: true, SnapshotRef: p.Payload.Target.SnapshotRef,
			Postcondition: post, MaxAgeMillis: 30000, TimeoutMillis: 30000}}}
	r := goal.Record{Input: input, InputDigest: verificationHash(t, input), State: goal.Validating,
		Version: 1, Actor: p.Payload.Provenance.Initiator, PrincipalSelector: "selector"}
	if err := repo.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	swap := func(next goal.Record) {
		t.Helper()
		if err := repo.Swap(ctx, r.Version, next); err != nil {
			t.Fatal(err)
		}
		r = next
	}
	next := r
	next.State, next.Version = goal.Planning, 2
	swap(next)
	cat, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	def, err := cat.Action(actioncatalog.Ref{ID: goal.ScaleAction, Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	normalized, inputDigest, err := actioncatalog.NormalizeAndDigest(def.InputSchema, map[string]any{"expectedReplicas": 3, "replicas": 4})
	if err != nil {
		t.Fatal(err)
	}
	canonical, err := json.Marshal(normalized)
	if err != nil {
		t.Fatal(err)
	}
	catalogVersion, err := cat.Version()
	if err != nil {
		t.Fatal(err)
	}
	obs := goal.ScaleObservation{SnapshotRef: input.SnapshotRef, SnapshotDigest: p.Payload.Target.SnapshotDigest,
		Target: target.TargetIdentity{ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment",
			Resource: "deployments", Namespace: "default", Name: "web", UID: "uid-1"},
		ResourceVersion: "1", Replicas: 3, HPAListComplete: true, ObservedAt: now,
		SourceRef: "kubernetes-read", SourceVersion: "1"}
	proposal := goal.Proposal{Candidate: goal.Candidate{CatalogVersion: catalogVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: goal.ScaleAction, Version: 1},
			Actions: []plan.ActionInput{{Action: plan.ActionRef{ID: goal.ScaleAction, Version: 1},
				SchemaVersion: def.InputSchema.Version, CanonicalInputs: canonical, InputDigest: inputDigest}}},
		SnapshotRef: input.SnapshotRef, SnapshotDigest: obs.SnapshotDigest, Wave: 1, CriterionID: "replicas", Postcondition: post},
		PlannerVersion: goal.PlannerVersion, InputDigest: r.InputDigest, Observation: obs,
		ObservationDigest: verificationHash(t, obs), ProfileID: "profile", ProfileVersion: "1",
		ProfileValidationRef: "validation", ProfileDigest: plan.Digest([]byte("profile")),
		EffectiveLimits: limits, CostUnits: 3, SecurityDigest: plan.Digest([]byte("security"))}
	correlation := verificationHash(t, struct {
		Owner           plan.OwnerScope
		ID, InputDigest string
		Actor           plan.ActorRef
		Principal       string
	}{owner, input.ID, r.InputDigest, r.Actor, r.PrincipalSelector})
	next = r
	next.Version++
	next.State, next.Proposal, next.DraftID = goal.Proposed, &proposal, "gdr-"+correlation[len("sha256:"):]
	swap(next)
	next = r
	next.Version++
	next.State, next.PlanID, next.PlanDigest = goal.Ready, p.ID, p.Digest
	swap(next)
	return repo, r
}

func pgDecision(t *testing.T, r goal.Record, result goal.CriterionResult, reason string, at time.Time) goal.VerificationDecision {
	t.Helper()
	d := goal.VerificationDecision{RunID: "run-1", RunVersion: 5, RunState: "succeeded",
		StepID: "step-1", StepVersion: 5, AttemptID: "attempt-1", StepFinishedAt: at.Add(-time.Second),
		CriterionID: r.Input.Criteria[0].ID, Postcondition: r.Input.Criteria[0].Postcondition,
		Result: result, ReasonCode: reason, DecidedAt: at}
	if result == goal.ConditionMet {
		obs := r.Proposal.Observation
		obs.Replicas, obs.ResourceVersion, obs.ObservedAt = r.Input.Outcome.Replicas, "2", at
		d.Evidence, d.EvidenceDigest = &obs, verificationHash(t, obs)
	}
	d.Digest = verificationHash(t, d)
	return d
}

func appendPGDecision(r goal.Record, state goal.State, d goal.VerificationDecision) goal.Record {
	r.Version++
	r.State, r.ReasonCode = state, d.ReasonCode
	r.Verification = append(append([]goal.VerificationDecision(nil), r.Verification...), d)
	return r
}

func copyPGGoal(t *testing.T, r goal.Record) goal.Record {
	t.Helper()
	raw, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var out goal.Record
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGoalVerificationPostgresRestartAndAppendOnly(t *testing.T) {
	t.Parallel()
	key := keyString("goal-verification")
	s := newTestStore(t, key)
	ctx := context.Background()
	repo, ready := readyPGGoal(t, s)
	at := time.Now().UTC().Truncate(time.Microsecond)
	first := pgDecision(t, ready, goal.ConditionUnknown, "observation_unproven", at)
	verifying := appendPGDecision(ready, goal.Verifying, first)
	if err := repo.Swap(ctx, ready.Version, verifying); err != nil {
		t.Fatal(err)
	}
	dsn := s.dsn
	s.Close()
	keys, err := secretbox.ParseKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(ctx, dsn, keys)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if err := reopened.Init(ctx); err != nil {
		t.Fatal(err)
	}
	repo, err = reopened.GoalRepository()
	if err != nil {
		t.Fatal(err)
	}
	got, err := repo.Get(ctx, ready.Input.Owner, ready.Input.ID)
	if err != nil || !reflect.DeepEqual(got, verifying) {
		t.Fatalf("restored history differs: %v", err)
	}
	second := pgDecision(t, got, goal.ConditionUnknown, "run_unresolved", at.Add(time.Second))
	two := appendPGDecision(got, goal.Verifying, second)
	if err := repo.Swap(ctx, got.Version, two); err != nil {
		t.Fatal(err)
	}
	third := pgDecision(t, two, goal.ConditionUnknown, "step_unresolved", at.Add(2*time.Second))
	for _, tc := range []struct {
		name   string
		change func(*goal.Record)
	}{
		{"change", func(r *goal.Record) {
			r.Verification[0].ReasonCode = "changed"
			r.Verification[0].Digest = ""
			r.Verification[0].Digest = verificationHash(t, r.Verification[0])
		}},
		{"remove", func(r *goal.Record) { r.Verification = r.Verification[1:] }},
		{"reorder", func(r *goal.Record) { r.Verification[0], r.Verification[1] = r.Verification[1], r.Verification[0] }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bad := copyPGGoal(t, appendPGDecision(two, goal.Verifying, third))
			tc.change(&bad)
			if err := repo.Swap(ctx, two.Version, bad); !errors.Is(err, goal.ErrConflict) {
				t.Fatalf("repository accepted history mutation: %v", err)
			}
			raw, err := json.Marshal(bad)
			if err != nil {
				t.Fatal(err)
			}
			_, err = reopened.pool.Exec(ctx, `UPDATE goal_planning_records SET version=$1,state=$2,document=$3 WHERE organization_id=$4 AND goal_id=$5`,
				bad.Version, string(bad.State), raw, bad.Input.Owner.OrganizationID, bad.Input.ID)
			if pgCode(err) != "23514" {
				t.Fatalf("database accepted history mutation: %v", err)
			}
		})
	}
	invalid := appendPGDecision(two, goal.Succeeded, third)
	if err := repo.Swap(ctx, two.Version, invalid); !errors.Is(err, goal.ErrConflict) {
		t.Fatalf("invalid terminal transition: %v", err)
	}
	raw, err := json.Marshal(invalid)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reopened.pool.Exec(ctx, `UPDATE goal_planning_records SET version=$1,state=$2,document=$3 WHERE organization_id=$4 AND goal_id=$5`,
		invalid.Version, string(invalid.State), raw, invalid.Input.Owner.OrganizationID, invalid.Input.ID)
	if pgCode(err) != "23514" {
		t.Fatalf("database accepted invalid terminal transition: %v", err)
	}
	malformed := copyPGGoal(t, appendPGDecision(two, goal.Verifying, third))
	malformed.Verification[2].Digest = "invalid"
	if err := repo.Swap(ctx, two.Version, malformed); !errors.Is(err, goal.ErrConflict) {
		t.Fatalf("invalid document: %v", err)
	}
	raw, err = json.Marshal(malformed)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reopened.pool.Exec(ctx, `UPDATE goal_planning_records SET version=$1,state=$2,document=$3 WHERE organization_id=$4 AND goal_id=$5`,
		malformed.Version, string(malformed.State), raw, malformed.Input.Owner.OrganizationID, malformed.Input.ID)
	if pgCode(err) != "23514" {
		t.Fatalf("database accepted malformed verification: %v", err)
	}
	final := appendPGDecision(two, goal.Succeeded, pgDecision(t, two, goal.ConditionMet, "replicas_verified", at.Add(3*time.Second)))
	badEvidence := copyPGGoal(t, final)
	last := &badEvidence.Verification[len(badEvidence.Verification)-1]
	last.Evidence.Target.UID = "recreated"
	last.EvidenceDigest = verificationHash(t, last.Evidence)
	last.Digest = ""
	last.Digest = verificationHash(t, *last)
	if err := repo.Swap(ctx, two.Version, badEvidence); !errors.Is(err, goal.ErrConflict) {
		t.Fatalf("repository accepted mismatched evidence: %v", err)
	}
	raw, err = json.Marshal(badEvidence)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reopened.pool.Exec(ctx, `UPDATE goal_planning_records SET version=$1,state=$2,document=$3 WHERE organization_id=$4 AND goal_id=$5`,
		badEvidence.Version, string(badEvidence.State), raw, badEvidence.Input.Owner.OrganizationID, badEvidence.Input.ID)
	if pgCode(err) != "23514" {
		t.Fatalf("database accepted mismatched evidence: %v", err)
	}
	if err := repo.Swap(ctx, two.Version, final); err != nil {
		t.Fatal(err)
	}
	got, err = repo.Get(ctx, ready.Input.Owner, ready.Input.ID)
	if err != nil || !reflect.DeepEqual(got, final) || !reflect.DeepEqual(got.Verification[:2], two.Verification) {
		t.Fatalf("final history differs: %v", err)
	}
	if err := repo.Swap(ctx, got.Version, appendPGDecision(got, goal.Verifying, third)); !errors.Is(err, goal.ErrConflict) {
		t.Fatalf("terminal goal changed: %v", err)
	}
}

func TestGoalVerificationPostgresConcurrentSwap(t *testing.T) {
	t.Parallel()
	key := keyString("goal-concurrent")
	s := newTestStore(t, key)
	ctx := context.Background()
	a, ready := readyPGGoal(t, s)
	keys, err := secretbox.ParseKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	other, err := Open(ctx, s.dsn, keys)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err := other.Init(ctx); err != nil {
		t.Fatal(err)
	}
	b, err := other.GoalRepository()
	if err != nil {
		t.Fatal(err)
	}
	at := time.Now().UTC().Truncate(time.Microsecond)
	base := appendPGDecision(ready, goal.Verifying, pgDecision(t, ready, goal.ConditionUnknown, "initial", at))
	if err := a.Swap(ctx, ready.Version, base); err != nil {
		t.Fatal(err)
	}
	candidates := []goal.Record{
		appendPGDecision(base, goal.Verifying, pgDecision(t, base, goal.ConditionUnknown, "reader_a", at.Add(time.Second))),
		appendPGDecision(base, goal.Verifying, pgDecision(t, base, goal.ConditionUnknown, "reader_b", at.Add(time.Second))),
	}
	type result struct {
		index int
		err   error
	}
	start := make(chan struct{})
	results := make(chan result, 2)
	var wg sync.WaitGroup
	for i, repo := range []*GoalRepository{a, b} {
		wg.Add(1)
		go func(i int, repo *GoalRepository) {
			defer wg.Done()
			<-start
			results <- result{i, repo.Swap(ctx, base.Version, candidates[i])}
		}(i, repo)
	}
	close(start)
	wg.Wait()
	close(results)
	winner, conflicts := -1, 0
	for result := range results {
		switch {
		case result.err == nil:
			if winner != -1 {
				t.Fatal("two successful swaps")
			}
			winner = result.index
		case errors.Is(result.err, goal.ErrConflict):
			conflicts++
		default:
			t.Fatal(result.err)
		}
	}
	if winner < 0 || conflicts != 1 {
		t.Fatalf("winner=%d conflicts=%d", winner, conflicts)
	}
	got, err := b.Get(ctx, ready.Input.Owner, ready.Input.ID)
	if err != nil || !reflect.DeepEqual(got, candidates[winner]) || got.Version != base.Version+1 ||
		got.State != goal.Verifying || len(got.Verification) != 2 || !reflect.DeepEqual(got.Verification[0], base.Verification[0]) {
		t.Fatalf("inconsistent winning history: %v", err)
	}
}
