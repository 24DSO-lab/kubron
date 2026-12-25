// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"sync"
	"testing"

	"github.com/24DSO-lab/kubron/internal/goal"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
)

func TestStoreCASRecoveryAndCorruption(t *testing.T) {
	root := t.TempDir()
	lock, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	coord := revisioncoord.New()
	s, err := Open(root, lock, coord)
	if err != nil {
		t.Fatal(err)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}
	input := goal.GoalInput{ID: "goal-1", Owner: owner}
	raw, _ := json.Marshal(input)
	r := goal.Record{Input: input, InputDigest: plan.Digest(raw), State: goal.Validating, Version: 1,
		Actor: plan.ActorRef{Kind: "user", ID: "alice"}, PrincipalSelector: "selector"}
	ctx := context.Background()
	if err := s.Create(ctx, r); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, r); !errors.Is(err, goal.ErrConflict) {
		t.Fatal(err)
	}
	next := r
	next.State = goal.Planning
	next.Version++
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for range 2 {
		wg.Add(1)
		go func() { defer wg.Done(); results <- s.Swap(ctx, 1, next) }()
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
	reopened, err := Open(root, lock, coord)
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.Get(ctx, owner, input.ID)
	if err != nil || got.State != goal.Planning || got.Version != 2 {
		t.Fatal(got, err)
	}
	bad := got
	bad.Version++
	bad.State = goal.Rejected
	bad.ReasonCode = "invalid"
	bad.Input.Outcome.Replicas = 7
	if err := reopened.Swap(ctx, 2, bad); !errors.Is(err, goal.ErrConflict) {
		t.Fatal("mutable input accepted", err)
	}
	if err := os.WriteFile(s.path(owner, input.ID), []byte(`{"Format":1,"Record":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := reopened.Get(ctx, owner, input.ID); !errors.Is(err, goal.ErrDependency) {
		t.Fatal("corrupt record accepted", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(ctx, owner, input.ID); !errors.Is(err, goal.ErrDependency) {
		t.Fatal("closed lock accepted", err)
	}
}
