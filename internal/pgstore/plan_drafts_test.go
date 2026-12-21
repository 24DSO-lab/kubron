// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/secretbox"
)

func TestPlanDraftRepositoryOwnerScopedCASAcrossStoreInstances(t *testing.T) {
	t.Parallel()
	key := keyString("draft-key")
	s := newTestStore(t, key)
	ctx := context.Background()
	committed, owner, _ := pgPlanFixture(t, s, "draft-repo-fixture", "audit-draft-repo")
	now := time.Now().UTC().Truncate(time.Microsecond)
	draft := plan.Draft{ID: "draft-repo-1", Owner: owner, Revision: 1, Payload: committed.Payload, UpdatedAt: now}
	repo1, err := s.PlanDraftRepository()
	if err != nil {
		t.Fatal(err)
	}
	if err := repo1.CreateDraft(ctx, draft); err != nil {
		t.Fatal(err)
	}

	keys, err := secretbox.ParseKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	s2, err := Open(ctx, os.Getenv("KUBRON_TEST_DATABASE_URL"), keys)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if err := s2.Init(ctx); err != nil {
		t.Fatal(err)
	}
	repo2, err := s2.PlanDraftRepository()
	if err != nil {
		t.Fatal(err)
	}
	got, err := repo2.GetDraft(ctx, owner, draft.ID)
	if err != nil || got.Revision != 1 || got.ID != draft.ID {
		t.Fatalf("second Store instance did not read persisted Draft: %#v, %v", got, err)
	}

	next := got
	next.Revision = 2
	next.UpdatedAt = now.Add(time.Second)
	updated, err := repo2.UpdateDraft(ctx, owner, draft.ID, 1, next)
	if err != nil || updated.Revision != 2 {
		t.Fatalf("CAS update failed: %#v, %v", updated, err)
	}
	stale := next
	stale.Revision = 2
	stale.UpdatedAt = now.Add(2 * time.Second)
	if _, err := repo1.UpdateDraft(ctx, owner, draft.ID, 1, stale); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("stale revision must conflict, got %v", err)
	}

	foreign := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-b"}
	if _, err := repo1.GetDraft(ctx, foreign, draft.ID); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("foreign owner must be indistinguishable from missing Draft, got %v", err)
	}
}
