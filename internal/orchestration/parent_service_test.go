// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

type denySlot struct{ checked int }

func (a *denySlot) AuthorizeParent(context.Context, plan.ActorRef, run.OwnerScope) error { return nil }
func (a *denySlot) AuthorizeSlotReference(context.Context, plan.ActorRef, Slot) error {
	a.checked++
	return run.ErrForbidden
}

type createSpy struct {
	Repository
	called bool
}

func (s *createSpy) Create(_ context.Context, c CreateCommand) (ParentSnapshot, bool, error) {
	s.called = true
	return c.Parent, false, nil
}

func TestParentServiceRequiresIndependentSlotVisibility(t *testing.T) {
	auth := &denySlot{}
	repo := &createSpy{}
	s := ParentService{Parents: repo, Authorization: auth, Clock: time.Now, NewID: func() (string, error) { return "parent-a", nil }}
	_, _, err := s.Create(context.Background(), plan.ActorRef{Kind: "user", ID: "user-a"}, parentOwner(), "key-a", scopedManifest())
	if !errors.Is(err, run.ErrForbidden) || auth.checked != 1 || repo.called {
		t.Fatalf("authorization bypass: err=%v checks=%d persisted=%v", err, auth.checked, repo.called)
	}
}
