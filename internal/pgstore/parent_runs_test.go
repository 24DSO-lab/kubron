// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/orchestration"
	"github.com/24DSO-lab/kubron/internal/parentfence"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/target"
)

func TestParentObservationListScopedPagination(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("parent-list-key"))
	repo, err := s.ParentRunRepository()
	if err != nil {
		t.Fatal(err)
	}
	team, _, _ := insertRunFixture(t, s)
	base := testParentSnapshot(t, team)
	ctx := context.Background()
	for _, id := range []orchestration.ParentID{"parent-a", "parent-b"} {
		p, err := orchestration.NewParent(id, base.Owner, orchestration.IdempotencyKey(id), base.Manifest, base.CreatedAt)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err = repo.Create(ctx, orchestration.CreateCommand{Parent: p}); err != nil {
			t.Fatal(err)
		}
	}
	page, err := repo.ListParents(ctx, base.Owner, "", 1)
	if err != nil || len(page) != 1 || page[0].ID != "parent-a" {
		t.Fatalf("first: %+v %v", page, err)
	}
	page, err = repo.ListParents(ctx, base.Owner, "parent-a", 2)
	if err != nil || len(page) != 1 || page[0].ID != "parent-b" {
		t.Fatalf("second: %+v %v", page, err)
	}
	other := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: base.Owner.OrganizationID, TeamID: "other-team"}
	if err := other.Validate(); err != nil {
		t.Fatalf("invalid other owner fixture: %v", err)
	}
	page, err = repo.ListParents(ctx, other, "", 2)
	if err != nil || len(page) != 0 {
		t.Fatalf("other owner: %+v %v", page, err)
	}
}

func TestParentWaveConcurrentReservationsAndTakeover(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("parent-wave-key"))
	repo, err := s.ParentRunRepository()
	if err != nil {
		t.Fatal(err)
	}
	team, _, _ := insertRunFixture(t, s)
	base := testParentSnapshot(t, team)
	m := base.Manifest
	m.MaxConcurrency = 1
	m.Slots[1].Wave = 1
	m.Slots[1].DependsOn = nil
	now := time.Now().UTC()
	p, err := orchestration.NewParent("parent-wave", base.Owner, "wave-key", m, now)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, _, err = repo.Create(ctx, orchestration.CreateCommand{Parent: p}); err != nil {
		t.Fatal(err)
	}
	lease, err := repo.Claim(ctx, p.Owner, p.ID, "coordinator-a", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 2)
	start := make(chan struct{})
	for _, slot := range []orchestration.SlotID{"slot-a", "slot-b"} {
		go func(slot orchestration.SlotID) {
			<-start
			_, e := repo.ReserveChild(ctx, p.Owner, p.ID, slot, lease, now.Add(time.Second))
			results <- e
		}(slot)
	}
	close(start)
	a, b := <-results, <-results
	if !((a == nil && errors.Is(b, orchestration.ErrFenced)) || (b == nil && errors.Is(a, orchestration.ErrFenced))) {
		t.Fatalf("concurrent reservations: %v, %v", a, b)
	}
	takeover, err := repo.Claim(ctx, p.Owner, p.ID, "coordinator-b", now.Add(time.Minute), time.Minute)
	if err != nil || takeover.Fencing <= lease.Fencing {
		t.Fatalf("takeover: %#v, %v", takeover, err)
	}
	if _, err = repo.ReserveChild(ctx, p.Owner, p.ID, "slot-a", lease, now.Add(time.Minute)); !errors.Is(err, orchestration.ErrFenced) {
		t.Fatalf("stale coordinator: %v", err)
	}
	got, err := repo.Get(ctx, p.Owner, p.ID)
	if err != nil || len(got.Intents) != 1 {
		t.Fatalf("reservation survived takeover: %#v, %v", got.Intents, err)
	}
}

func TestParentRunRepositoryIdempotencyAndLeaseFencing(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("parent-key"))
	repo, err := s.ParentRunRepository()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	childOwner, childID, _ := insertRunFixture(t, s)
	parent := testParentSnapshot(t, childOwner)
	created, replay, err := repo.Create(ctx, orchestration.CreateCommand{Parent: parent})
	if err != nil || replay {
		t.Fatalf("create replay=%v err=%v", replay, err)
	}
	again, replay, err := repo.Create(ctx, orchestration.CreateCommand{Parent: parent})
	if err != nil || !replay || again.ID != created.ID {
		t.Fatalf("idempotent create replay=%v err=%v", replay, err)
	}
	now := time.Now().UTC()
	lease, err := repo.Claim(ctx, parent.Owner, parent.ID, "worker-a", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.Claim(ctx, parent.Owner, parent.ID, "worker-b", now.Add(time.Second), time.Minute); err != orchestration.ErrFenced {
		t.Fatalf("concurrent live claim was not fenced: %v", err)
	}
	if _, err = repo.ReserveChild(ctx, parent.Owner, parent.ID, "slot-a", lease, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.BindChild(ctx, parent.Owner, parent.ID, "slot-a", lease, childID, orchestration.Ready, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.BindChild(ctx, parent.Owner, parent.ID, "slot-a", lease, "child-b", orchestration.Ready, now.Add(3*time.Second)); err != orchestration.ErrConflict {
		t.Fatalf("duplicate slot accepted: %v", err)
	}
	got, err := repo.Get(ctx, parent.Owner, parent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Links) != 1 || got.Links[0].RunID != childID {
		t.Fatalf("unexpected persisted links: %#v", got.Links)
	}
	if _, err = s.pool.Exec(ctx, `TRUNCATE durable_parent_runs CASCADE`); pgCode(err) != "23514" {
		t.Fatalf("parent evidence must survive truncate: %v", err)
	}
	// Independent transactions contend on the expired lease row.
	results := make(chan error, 2)
	for _, worker := range []string{"worker-b", "worker-c"} {
		go func(w string) {
			_, e := repo.Claim(ctx, parent.Owner, parent.ID, w, now.Add(time.Minute), time.Minute)
			results <- e
		}(worker)
	}
	first, second := <-results, <-results
	if !((first == nil && second == orchestration.ErrFenced) || (second == nil && first == orchestration.ErrFenced)) {
		t.Fatalf("claims did not serialize: %v, %v", first, second)
	}
}

func testParentSnapshot(t *testing.T, team run.OwnerScope) orchestration.ParentSnapshot {
	t.Helper()
	owner := run.OwnerScope{Kind: "organization", OrganizationID: team.OrganizationID}
	m := orchestration.Manifest{Version: 2, MaxConcurrency: 2, MaxConcurrentPerTeam: 1, FailurePolicy: orchestration.ContinueIndependent,
		BlastRadius: &orchestration.BlastRadiusLimits{MaxClusters: 2, MaxTeams: 1, MaxTargets: 2, MaxTargetsPerTeam: 2},
		Slots: []orchestration.Slot{
			{ID: "slot-a", Owner: team, ClusterID: "cluster-a", Wave: 1, Target: &target.TargetIdentity{ClusterID: "cluster-a", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid-a"}},
			{ID: "slot-b", Owner: team, ClusterID: "cluster-b", Wave: 2, DependsOn: []orchestration.SlotID{"slot-a"}, Target: &target.TargetIdentity{ClusterID: "cluster-b", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid-b"}},
		}}
	p, err := orchestration.NewParent("parent-test", owner, "parent-test-key", m, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestParentCancellationSerializesWithChildFence(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("parent-fence-key"))
	repo, err := s.ParentRunRepository()
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	team, _, _ := insertRunFixture(t, s)
	p := testParentSnapshot(t, team)
	if _, _, err = repo.Create(ctx, orchestration.CreateCommand{Parent: p}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	lease, err := repo.Claim(ctx, p.Owner, p.ID, "worker", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = repo.ReserveChild(ctx, p.Owner, p.ID, "slot-a", lease, now); err != nil {
		t.Fatal(err)
	}
	key, err := orchestration.ChildIdempotencyKey(p.Owner, p.ID, p.ManifestDigest, "slot-a")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = lockParentChildFence(ctx, tx, team, run.IdempotencyKey(key)); err != nil {
		t.Fatal(err)
	}
	proof := parentfence.WithLease(ctx, parentfence.Lease{Owner: lease.Owner, ExpiresAt: lease.ExpiresAt, Fencing: lease.Fencing, Revision: lease.Revision})
	if err = lockParentChildCreationFence(proof, tx, team, run.IdempotencyKey(key)); err != nil {
		t.Fatal(err)
	}
	if err = lockParentChildCreationFence(ctx, tx, team, run.IdempotencyKey(key)); err == nil {
		t.Fatal("creation without lease")
	}
	cancel := orchestration.Cancellation{Actor: plan.ActorRef{Kind: "user", ID: "alice"}, AuditEventID: "audit-1", Reason: "user_requested", RequestedAt: now}
	blocked, stop := context.WithTimeout(ctx, 150*time.Millisecond)
	_, err = repo.RequestCancellation(blocked, p.Owner, p.ID, cancel, now)
	stop()
	if err == nil {
		t.Fatal("cancellation crossed a held dispatch fence")
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := repo.RequestCancellation(ctx, p.Owner, p.ID, cancel, now)
	if err != nil || got.State != orchestration.CancelRequested {
		t.Fatalf("cancel: %s %v", got.State, err)
	}
	tx, err = s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err = lockParentChildFence(ctx, tx, team, run.IdempotencyKey(key)); err == nil {
		t.Fatal("dispatch after cancellation")
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.AbandonIntent(ctx, p.Owner, p.ID, "slot-a", lease, now); err == nil {
		got, err = repo.Get(ctx, p.Owner, p.ID)
		if err != nil || got.State != orchestration.Cancelled {
			t.Fatalf("recovery: %s %v", got.State, err)
		}
	} else {
		t.Fatal(err)
	}
}
