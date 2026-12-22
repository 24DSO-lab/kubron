// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/target/targettest"
)

func TestTargetBackendGroupOwner(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	b := s.TargetBackend().(interface {
		target.Backend
		GroupOwner(context.Context, string) (target.OwnerScope, error)
	})
	team := target.TeamOwner("org-a", "t1")
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g-org", tgOrgA)); err != nil {
		t.Fatal(err)
	}
	if _, err := b.CreateGroup(ctx, targettest.ValidGroup("g-team", team)); err != nil {
		t.Fatal(err)
	}
	for id, want := range map[string]target.OwnerScope{"g-org": tgOrgA, "g-team": team} {
		if got, err := b.GroupOwner(ctx, id); err != nil || got != want {
			t.Errorf("GroupOwner(%s) = %+v, %v; want %+v", id, got, err, want)
		}
	}
	if _, err := b.GroupOwner(ctx, "ghost"); !errors.Is(err, target.ErrNotFound) {
		t.Fatalf("missing group = %v, want not_found", err)
	}
	s.Close()
	if _, err := b.GroupOwner(ctx, "g-org"); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("closed store = %v, want unavailable", err)
	}
}
