// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/orchestration"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
	"github.com/24DSO-lab/kubron/internal/target"
)

func TestDurableCreateIdempotencyAndFencedChildBind(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	lock, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenWithLock(root, coord, lock)
	if err != nil {
		t.Fatal(err)
	}
	p := parent(t)
	created, replay, err := s.Create(ctx, orchestration.CreateCommand{Parent: p})
	if err != nil || replay {
		t.Fatalf("create: replay=%v err=%v", replay, err)
	}
	createdAgain, replay, err := s.Create(ctx, orchestration.CreateCommand{Parent: p})
	if err != nil || !replay || createdAgain.ID != created.ID {
		t.Fatalf("idempotent create: replay=%v err=%v", replay, err)
	}
	changed := p.Manifest
	changed.MaxConcurrency++
	conflict, err := orchestration.NewParent("parent-other", p.Owner, p.IdempotencyKey, changed, p.CreatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.Create(ctx, orchestration.CreateCommand{Parent: conflict}); err != orchestration.ErrConflict {
		t.Fatalf("changed request reused key: %v", err)
	}
	now := time.Unix(100, 0).UTC()
	lease, err := s.Claim(ctx, p.Owner, p.ID, "coord-a", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.ReserveChild(ctx, p.Owner, p.ID, "slot-a", lease, now); err != nil {
		t.Fatal(err)
	}
	if _, err = s.BindChild(ctx, p.Owner, p.ID, "slot-a", lease, "child-a", orchestration.Ready, now); err != nil {
		t.Fatal(err)
	}
	takeover, err := s.Claim(ctx, p.Owner, p.ID, "coord-b", now.Add(time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if takeover.Fencing <= lease.Fencing {
		t.Fatal("takeover did not advance fencing")
	}
	if _, err = s.BindChild(ctx, p.Owner, p.ID, "slot-b", lease, "child-b", orchestration.Ready, now.Add(time.Minute)); err != orchestration.ErrFenced {
		t.Fatalf("stale coordinator was not fenced: %v", err)
	}
	loaded, err := s.Get(ctx, p.Owner, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Links) != 1 || loaded.Links[0].RunID != "child-a" {
		t.Fatalf("unexpected durable links: %#v", loaded.Links)
	}
	reopened, err := OpenWithLock(root, coord, lock)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err = reopened.Get(ctx, p.Owner, p.ID)
	if err != nil || len(loaded.Links) != 1 || loaded.Lease != takeover {
		t.Fatalf("reopen: %#v, %v", loaded, err)
	}
	if err = os.WriteFile(filepath.Join(root, filename), []byte(`{"version":1,"parents":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = reopened.Get(ctx, p.Owner, p.ID); err != run.ErrUnavailable {
		t.Fatalf("corrupt file did not fail closed: %v", err)
	}
}

func TestListParentsIsOwnerScopedAndPaginated(t *testing.T) {
	root := t.TempDir()
	lock, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := OpenWithLock(root, coord, lock)
	if err != nil {
		t.Fatal(err)
	}
	base := parent(t)
	ctx := context.Background()
	other := base.Owner
	other.TeamID = "other-team"
	// The fixture uses an organization scope. A second organization remains isolated.
	if other.Validate() != nil {
		other = base.Owner
		other.OrganizationID = "other-org"
	}
	for _, item := range []struct {
		id    orchestration.ParentID
		owner run.OwnerScope
	}{
		{"parent-a", base.Owner}, {"parent-b", base.Owner}, {"parent-secret", other},
	} {
		manifest := base.Manifest
		manifest.Slots = append([]orchestration.Slot(nil), manifest.Slots...)
		for i := range manifest.Slots {
			manifest.Slots[i].Owner = item.owner
		}
		p, err := orchestration.NewParent(item.id, item.owner, orchestration.IdempotencyKey(item.id), manifest, base.CreatedAt)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err = s.Create(ctx, orchestration.CreateCommand{Parent: p}); err != nil {
			t.Fatal(err)
		}
	}
	first, err := s.ListParents(ctx, base.Owner, "", 1)
	if err != nil || len(first) != 1 || first[0].ID != "parent-a" {
		t.Fatalf("first: %+v %v", first, err)
	}
	second, err := s.ListParents(ctx, base.Owner, first[0].ID, 2)
	if err != nil || len(second) != 1 || second[0].ID != "parent-b" {
		t.Fatalf("second: %+v %v", second, err)
	}
}

func parent(t *testing.T) orchestration.ParentSnapshot {
	t.Helper()
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-a"}
	team := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-a", TeamID: "team-a"}
	m := orchestration.Manifest{Version: 2, MaxConcurrency: 2, MaxConcurrentPerTeam: 1, FailurePolicy: orchestration.ContinueIndependent,
		BlastRadius: &orchestration.BlastRadiusLimits{MaxClusters: 2, MaxTeams: 1, MaxTargets: 2, MaxTargetsPerTeam: 2},
		Slots: []orchestration.Slot{
			{ID: "slot-a", Owner: team, ClusterID: "cluster-a", Wave: 1, Target: &target.TargetIdentity{ClusterID: "cluster-a", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid-a"}},
			{ID: "slot-b", Owner: team, ClusterID: "cluster-b", Wave: 2, DependsOn: []orchestration.SlotID{"slot-a"}, Target: &target.TargetIdentity{ClusterID: "cluster-b", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid-b"}},
		}}
	p, err := orchestration.NewParent("parent-1", owner, "key-1", m, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	return p
}
