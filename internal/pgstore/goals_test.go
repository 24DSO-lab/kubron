// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/24DSO-lab/kubron/internal/goal"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/secretbox"
)

func TestGoalRepositoryConcurrentCASAndImmutableInput(t *testing.T) {
	t.Parallel()
	key := keyString("goal-key")
	s := newTestStore(t, key)
	ctx := context.Background()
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
	a, err := s.GoalRepository()
	if err != nil {
		t.Fatal(err)
	}
	b, err := other.GoalRepository()
	if err != nil {
		t.Fatal(err)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: s.orgID}
	input := goal.GoalInput{ID: "goal-1", Owner: owner}
	raw, _ := json.Marshal(input)
	r := goal.Record{Input: input, InputDigest: plan.Digest(raw), State: goal.Validating, Version: 1,
		Actor: plan.ActorRef{Kind: "user", ID: "alice"}, PrincipalSelector: "selector"}
	if err := a.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := b.Create(ctx, r); !errors.Is(err, goal.ErrConflict) {
		t.Fatal(err)
	}
	next := r
	next.State = goal.Planning
	next.Version++
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, repo := range []*GoalRepository{a, b} {
		wg.Add(1)
		go func(repo *GoalRepository) { defer wg.Done(); results <- repo.Swap(ctx, 1, next) }(repo)
	}
	wg.Wait()
	close(results)
	success, conflict := 0, 0
	for err := range results {
		if err == nil {
			success++
		} else if errors.Is(err, goal.ErrConflict) {
			conflict++
		} else {
			t.Fatal(err)
		}
	}
	if success != 1 || conflict != 1 {
		t.Fatalf("success=%d conflict=%d", success, conflict)
	}
	got, err := b.Get(ctx, owner, input.ID)
	if err != nil || got.Version != 2 {
		t.Fatal(got, err)
	}
	bad := got
	bad.Version++
	bad.State = goal.Rejected
	bad.ReasonCode = "invalid"
	bad.Input.Outcome.Replicas = 7
	raw, _ = json.Marshal(bad.Input)
	bad.InputDigest = plan.Digest(raw)
	if err := a.Swap(ctx, 2, bad); !errors.Is(err, goal.ErrConflict) {
		t.Fatal("input mutation", err)
	}
	doc, _ := json.Marshal(bad)
	if _, err := s.pool.Exec(ctx, `UPDATE goal_planning_records SET version=3,state='rejected',input_digest=$2,document=$3
		WHERE organization_id=$1`, owner.OrganizationID, bad.InputDigest, doc); err == nil {
		t.Fatal("database accepted mutable Goal input")
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM goal_planning_records WHERE organization_id=$1`, owner.OrganizationID); err == nil {
		t.Fatal("database deleted Goal evidence")
	}
	if _, err := s.pool.Exec(ctx, `TRUNCATE goal_planning_records`); pgCode(err) != "23514" {
		t.Fatal("database truncated Goal evidence", err)
	}
	foreign := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "other-org"}
	if _, err := b.Get(ctx, foreign, input.ID); !errors.Is(err, goal.ErrNotFound) {
		t.Fatal(err)
	}
}
