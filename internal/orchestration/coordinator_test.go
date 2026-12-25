// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/orchestration"
	parentfile "github.com/24DSO-lab/kubron/internal/orchestration/filestore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
	"github.com/24DSO-lab/kubron/internal/target"
)

type lostCreate struct {
	child run.RunID
	calls int
}

func (f *lostCreate) FindChildRun(_ context.Context, req orchestration.ChildRunRequest) (run.RunID, bool, error) {
	return f.child, f.child != "", nil
}
func (f *lostCreate) CreateChildRun(_ context.Context, req orchestration.ChildRunRequest) (run.RunID, error) {
	f.calls++
	f.child = "child-a"
	return "", errors.New("response lost after commit")
}

type childReader struct{ child run.Run }

func (r childReader) GetRun(_ context.Context, owner run.OwnerScope, id run.RunID) (run.Run, error) {
	if !r.child.Owner().Equal(owner) || r.child.ID() != id {
		return run.Run{}, run.ErrNotFound
	}
	return r.child, nil
}
func (r childReader) ListRuns(context.Context, run.OwnerScope, run.RunFilter, run.PageCursor, int) ([]run.Run, run.PageCursor, error) {
	return nil, run.PageCursor{}, run.ErrUnavailable
}

func TestCoordinatorRecoversLostChildResponse(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-a"}
	team := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-a", TeamID: "team-a"}
	m := orchestration.Manifest{Version: 2, MaxConcurrency: 1, MaxConcurrentPerTeam: 1, FailurePolicy: orchestration.StopScheduling,
		BlastRadius: &orchestration.BlastRadiusLimits{MaxClusters: 1, MaxTeams: 1, MaxTargets: 1, MaxTargetsPerTeam: 1},
		Slots:       []orchestration.Slot{{ID: "slot-a", Owner: team, ClusterID: "cluster-a", Wave: 1, Target: &target.TargetIdentity{ClusterID: "cluster-a", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid-a"}}}}
	p, err := orchestration.NewParent("parent-a", owner, "key-a", m, now)
	if err != nil {
		t.Fatal(err)
	}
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
	store, err := parentfile.OpenWithLock(root, coord, lock)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.Create(ctx, orchestration.CreateCommand{Parent: p}); err != nil {
		t.Fatal(err)
	}
	d := run.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	actor := plan.ActorRef{Kind: "user", ID: "user-a"}
	provenance := plan.Provenance{Initiator: actor, TriggerKind: "manual", CreatedAt: now}
	key, err := orchestration.ChildIdempotencyKey(owner, p.ID, p.ManifestDigest, "slot-a")
	if err != nil {
		t.Fatal(err)
	}
	child, err := run.RestoreRun(run.RunSnapshot{ID: "child-a", Owner: team, PlanID: "plan-a", PlanDigest: d, PlanSchemaVersion: 1, Initiator: actor, Trigger: provenance, RequestedBy: actor, IdempotencyKey: run.IdempotencyKey(key), RequestDigest: d, RequestCanonicalizationVersion: 1, RequestDigestAlgorithm: run.DigestAlgorithm, State: run.RunQueued, Version: 1, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), StepIDs: []run.StepID{"step-a"}, ManifestDigest: d})
	if err != nil {
		t.Fatal(err)
	}
	creator := &lostCreate{}
	c := orchestration.Coordinator{Parents: store, Children: creator, Runs: childReader{child}, Clock: func() time.Time { return now }, Worker: "worker-a", LeaseDuration: time.Minute}
	if err = c.Reconcile(ctx, owner, p.ID); err == nil {
		t.Fatal("expected lost response")
	}
	if err = c.Reconcile(ctx, owner, p.ID); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ctx, owner, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if creator.calls != 1 || len(got.Links) != 1 || got.Links[0].RunID != child.ID() {
		t.Fatalf("duplicate or missing child: calls=%d links=%v", creator.calls, got.Links)
	}
	if _, err = store.Get(ctx, team, p.ID); !errors.Is(err, run.ErrNotFound) {
		t.Fatalf("cross-scope parent read: %v", err)
	}
}
