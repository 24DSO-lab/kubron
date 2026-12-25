// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration_test

import (
	"context"
	"errors"
	"sync"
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

type waveChildren struct {
	mu   sync.Mutex
	runs map[run.RunID]run.Run
	keys map[orchestration.IdempotencyKey]run.RunID
	now  time.Time
}

func (w *waveChildren) FindChildRun(_ context.Context, req orchestration.ChildRunRequest) (run.RunID, bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	id, ok := w.keys[req.IdempotencyKey]
	return id, ok, nil
}

func (w *waveChildren) CreateChildRun(_ context.Context, req orchestration.ChildRunRequest) (run.RunID, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if id, ok := w.keys[req.IdempotencyKey]; ok {
		return id, nil
	}
	id := run.RunID("child-" + string(req.Slot.ID))
	d := run.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	actor := plan.ActorRef{Kind: "user", ID: "user-a"}
	child, err := run.RestoreRun(run.RunSnapshot{ID: id, Owner: req.Slot.Owner, PlanID: "plan-a", PlanDigest: d,
		PlanSchemaVersion: 1, Initiator: actor, Trigger: plan.Provenance{Initiator: actor, TriggerKind: "manual", CreatedAt: w.now},
		RequestedBy: actor, IdempotencyKey: run.IdempotencyKey(req.IdempotencyKey), RequestDigest: d,
		RequestCanonicalizationVersion: 1, RequestDigestAlgorithm: run.DigestAlgorithm, State: run.RunQueued, Version: 1,
		CreatedAt: w.now, UpdatedAt: w.now, ExpiresAt: w.now.Add(time.Hour), StepIDs: []run.StepID{"step"}, ManifestDigest: d})
	if err != nil {
		return "", err
	}
	w.runs[id], w.keys[req.IdempotencyKey] = child, id
	return id, nil
}

func (w *waveChildren) GetRun(_ context.Context, owner run.OwnerScope, id run.RunID) (run.Run, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	r, ok := w.runs[id]
	if !ok || !r.Owner().Equal(owner) {
		return run.Run{}, run.ErrNotFound
	}
	return r, nil
}

func (w *waveChildren) ListRuns(context.Context, run.OwnerScope, run.RunFilter, run.PageCursor, int) ([]run.Run, run.PageCursor, error) {
	return nil, run.PageCursor{}, run.ErrUnavailable
}

func TestCoordinatorWaveBarrierAfterTakeover(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}
	team := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org", TeamID: "team"}
	makeTarget := func(cluster string) *target.TargetIdentity {
		return &target.TargetIdentity{ClusterID: cluster, Group: "apps", Version: "v1", Kind: "Deployment",
			Resource: "deployments", Namespace: "default", Name: "web", UID: "uid"}
	}
	m := orchestration.Manifest{Version: 2, MaxConcurrency: 2, MaxConcurrentPerTeam: 2,
		FailurePolicy: orchestration.ContinueIndependent,
		BlastRadius:   &orchestration.BlastRadiusLimits{MaxClusters: 2, MaxTeams: 1, MaxTargets: 2, MaxTargetsPerTeam: 2},
		Slots: []orchestration.Slot{
			{ID: "a", Owner: team, ClusterID: "cluster-a", Wave: 1, Target: makeTarget("cluster-a")},
			{ID: "b", Owner: team, ClusterID: "cluster-b", Wave: 2, Target: makeTarget("cluster-b"), DependsOn: []orchestration.SlotID{"a"}, Gate: "verified"},
		}}
	p, err := orchestration.NewParent("parent", owner, "key", m, now)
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
	children := &waveChildren{runs: map[run.RunID]run.Run{}, keys: map[orchestration.IdempotencyKey]run.RunID{}, now: now}
	c := orchestration.Coordinator{Parents: store, Children: children, Runs: children, Clock: func() time.Time { return now },
		Worker: "first", LeaseDuration: time.Minute}
	if err = c.Reconcile(ctx, owner, p.ID); err != nil {
		t.Fatal(err)
	}
	if err = c.Reconcile(ctx, owner, p.ID); err != nil || len(children.runs) != 1 {
		t.Fatalf("premature second wave: %v", err)
	}
	// The first coordinator stops. The ordinary Run Engine completes the child.
	snapshot := children.runs["child-a"].Snapshot()
	snapshot.State, snapshot.Succeeded, snapshot.FinishedAt = run.RunSucceeded, 1, now
	children.runs["child-a"], err = run.RestoreRun(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	c.Worker = "second"
	if err = c.Reconcile(ctx, owner, p.ID); err != nil || len(children.runs) != 2 {
		t.Fatalf("takeover did not advance verified wave: %v", err)
	}
	c.Worker = "first"
	if err = c.Reconcile(ctx, owner, p.ID); !errors.Is(err, orchestration.ErrFenced) {
		t.Fatalf("old coordinator regained live lease: %v", err)
	}
	c.Worker = "second"
	if err = c.Reconcile(ctx, owner, p.ID); err != nil || len(children.runs) != 2 {
		t.Fatalf("replay created duplicate: %v", err)
	}
}
