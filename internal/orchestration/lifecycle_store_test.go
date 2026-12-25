// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/orchestration"
	parentfile "github.com/24DSO-lab/kubron/internal/orchestration/filestore"
	"github.com/24DSO-lab/kubron/internal/parentfence"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
	"github.com/24DSO-lab/kubron/internal/target"
)

type cancelAccess struct{ denied bool }

func (a cancelAccess) AuthorizeParentCancellation(context.Context, plan.ActorRef, run.OwnerScope, []orchestration.Slot) error {
	if a.denied {
		return run.ErrNotFound
	}
	return nil
}

func TestFileCancellationFenceAndAudit(t *testing.T) {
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
	store, err := parentfile.OpenWithLock(root, coord, lock)
	if err != nil {
		t.Fatal(err)
	}
	aud, err := audit.OpenCriticalFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer aud.Close()
	now := time.Now().UTC()
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}
	childOwner := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org", TeamID: "team"}
	m := orchestration.Manifest{Version: 2, BlastRadius: &orchestration.BlastRadiusLimits{MaxClusters: 1, MaxTeams: 1, MaxTargets: 1, MaxTargetsPerTeam: 1}, MaxConcurrency: 1, MaxConcurrentPerTeam: 1, FailurePolicy: orchestration.StopScheduling, Slots: []orchestration.Slot{{ID: "slot", Owner: childOwner, ClusterID: "cluster", Wave: 1, Target: &target.TargetIdentity{ClusterID: "cluster", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid"}}}}
	p, err := orchestration.NewParent("parent", owner, "key", m, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.Create(ctx, orchestration.CreateCommand{Parent: p}); err != nil {
		t.Fatal(err)
	}
	lease, err := store.Claim(ctx, owner, p.ID, "worker", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = store.ReserveChild(ctx, owner, p.ID, "slot", lease, now); err != nil {
		t.Fatal(err)
	}
	key, _ := orchestration.ChildIdempotencyKey(owner, p.ID, p.ManifestDigest, "slot")
	reserved, err := store.Get(ctx, owner, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(reserved)
	if err != nil {
		t.Fatal(err)
	}
	proof := parentfence.WithLease(ctx, parentfence.Lease{Owner: lease.Owner, ExpiresAt: lease.ExpiresAt, Fencing: lease.Fencing, Revision: lease.Revision})
	if err = parentfence.CheckCreation(proof, raw, childOwner, run.IdempotencyKey(key), now); err != nil {
		t.Fatal(err)
	}
	if err = parentfence.CheckCreation(ctx, raw, childOwner, run.IdempotencyKey(key), now); err == nil {
		t.Fatal("creation without lease")
	}
	if err = parentfence.CheckCreation(proof, raw, childOwner, run.IdempotencyKey(key), lease.ExpiresAt); err == nil {
		t.Fatal("expired lease accepted")
	}
	reserved.Links = []orchestration.ChildLink{{SlotID: "other", State: orchestration.Failed}}
	raw, err = json.Marshal(reserved)
	if err != nil {
		t.Fatal(err)
	}
	if err = parentfence.CheckCreation(proof, raw, childOwner, run.IdempotencyKey(key), now); err == nil {
		t.Fatal("failure gate ignored")
	}
	check := func(o run.OwnerScope) error {
		return coord.WithExclusive(ctx, func(context.Context) error { return parentfence.CheckFile(root, o, run.IdempotencyKey(key)) })
	}
	if err = check(childOwner); err != nil {
		t.Fatal(err)
	}
	if err = check(owner); !errors.Is(err, run.ErrRunNotDispatchable) {
		t.Fatalf("scope substitution: %v", err)
	}
	service := orchestration.ParentService{Parents: store, CancelAuthorization: cancelAccess{denied: true}, Audit: aud, Clock: func() time.Time { return now }}
	actor := plan.ActorRef{Kind: "user", ID: "alice"}
	if _, err = service.Cancel(ctx, actor, owner, p.ID, "cancel-1", "user_requested"); err == nil {
		t.Fatal("unauthorized cancellation")
	}
	service.CancelAuthorization = cancelAccess{}
	got, err := service.Cancel(ctx, actor, owner, p.ID, "cancel-1", "user_requested")
	if err != nil || got.State != orchestration.CancelRequested {
		t.Fatalf("cancel: %s %v", got.State, err)
	}
	if err = check(childOwner); !errors.Is(err, run.ErrRunNotDispatchable) {
		t.Fatalf("dispatch after cancel: %v", err)
	}
	outcome, err := aud.GetOutcome(ctx, owner.OrganizationID, got.Cancellation.AuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("audit: %v", err)
	}
	replay, err := service.Cancel(ctx, actor, owner, p.ID, "cancel-1", "user_requested")
	if err != nil || replay.Version != got.Version {
		t.Fatalf("replay: %v", err)
	}
	if _, err = store.AbandonIntent(ctx, owner, p.ID, "slot", lease, now); err != nil {
		t.Fatal(err)
	}
	got, err = store.Get(ctx, owner, p.ID)
	if err != nil || got.State != orchestration.Cancelled {
		t.Fatalf("abandoned: %s %v", got.State, err)
	}
	work, err := store.ListParentWork(ctx, "", 10)
	if err != nil || len(work) != 0 {
		t.Fatalf("terminal discovery: %v %v", work, err)
	}
}

type failCancelOutcome struct {
	*audit.FileCriticalRecorder
	fail bool
}

func (a *failCancelOutcome) AppendOutcome(ctx context.Context, out audit.CriticalOutcome) error {
	if a.fail {
		a.fail = false
		return errors.New("injected audit failure")
	}
	return a.FileCriticalRecorder.AppendOutcome(ctx, out)
}

func TestCancellationAuditRecoveredAfterRestart(t *testing.T) {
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
	store, err := parentfile.OpenWithLock(root, coord, lock)
	if err != nil {
		t.Fatal(err)
	}
	aud, err := audit.OpenCriticalFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer aud.Close()
	failing := &failCancelOutcome{FileCriticalRecorder: aud, fail: true}
	now := time.Now().UTC()
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}
	m := orchestration.Manifest{Version: 2, BlastRadius: &orchestration.BlastRadiusLimits{MaxClusters: 1, MaxTeams: 1, MaxTargets: 1, MaxTargetsPerTeam: 1}, MaxConcurrency: 1, MaxConcurrentPerTeam: 1, FailurePolicy: orchestration.StopScheduling, Slots: []orchestration.Slot{{ID: "slot", Owner: owner, ClusterID: "cluster", Wave: 1, Target: &target.TargetIdentity{ClusterID: "cluster", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid"}}}}
	p, err := orchestration.NewParent("parent", owner, "key", m, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.Create(ctx, orchestration.CreateCommand{Parent: p}); err != nil {
		t.Fatal(err)
	}
	service := orchestration.ParentService{Parents: store, CancelAuthorization: cancelAccess{}, Audit: failing, Clock: func() time.Time { return now }}
	if _, err = service.Cancel(ctx, plan.ActorRef{Kind: "user", ID: "alice"}, owner, p.ID, "cancel", "requested"); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("audit failure: %v", err)
	}
	got, err := store.Get(ctx, owner, p.ID)
	if err != nil || got.State != orchestration.Cancelled || got.Cancellation.AuditConfirmed {
		t.Fatalf("pending audit: %v %v", got.State, err)
	}
	work, err := store.ListParentWork(ctx, "", 10)
	if err != nil || len(work) != 1 {
		t.Fatalf("missing audit recovery: %v %v", work, err)
	}
	reopened, err := parentfile.OpenWithLock(root, coord, lock)
	if err != nil {
		t.Fatal(err)
	}
	coordinator := orchestration.Coordinator{Parents: reopened, Children: &lostCreate{}, Runs: childReader{}, Audit: aud, Clock: func() time.Time { return now }, Worker: "restart", LeaseDuration: time.Minute}
	if _, err = coordinator.RecoverPage(ctx, reopened, "", 10); err != nil {
		t.Fatal(err)
	}
	got, err = reopened.Get(ctx, owner, p.ID)
	if err != nil || !got.Cancellation.AuditConfirmed {
		t.Fatalf("audit not confirmed: %v", err)
	}
	work, err = reopened.ListParentWork(ctx, "", 10)
	if err != nil || len(work) != 0 {
		t.Fatalf("completed audit still scheduled: %v %v", work, err)
	}
}

type mutableChildReader struct{ child run.Run }

func (r *mutableChildReader) GetRun(_ context.Context, owner run.OwnerScope, id run.RunID) (run.Run, error) {
	if !r.child.Owner().Equal(owner) || r.child.ID() != id {
		return run.Run{}, run.ErrNotFound
	}
	return r.child, nil
}
func (r *mutableChildReader) ListRuns(context.Context, run.OwnerScope, run.RunFilter, run.PageCursor, int) ([]run.Run, run.PageCursor, error) {
	return nil, run.PageCursor{}, run.ErrUnavailable
}

type recordingCanceller struct {
	reader *mutableChildReader
	calls  int
}

func (c *recordingCanceller) CancelChild(_ context.Context, child run.Run, _ orchestration.Cancellation) error {
	c.calls++
	next, err := child.RequestCancel(child.Version(), "parent_cancelled", child.UpdatedAt())
	if err != nil {
		return err
	}
	c.reader.child = next
	return nil
}

func TestCancellationRecoversLostChildBeforePropagating(t *testing.T) {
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
	store, err := parentfile.OpenWithLock(root, coord, lock)
	if err != nil {
		t.Fatal(err)
	}
	aud, err := audit.OpenCriticalFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer aud.Close()
	now := time.Now().UTC()
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}
	team := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org", TeamID: "team"}
	m := orchestration.Manifest{Version: 2, BlastRadius: &orchestration.BlastRadiusLimits{MaxClusters: 1, MaxTeams: 1, MaxTargets: 1, MaxTargetsPerTeam: 1}, MaxConcurrency: 1, MaxConcurrentPerTeam: 1, FailurePolicy: orchestration.StopScheduling, Slots: []orchestration.Slot{{ID: "slot", Owner: team, ClusterID: "cluster", Wave: 1, Target: &target.TargetIdentity{ClusterID: "cluster", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid"}}}}
	p, err := orchestration.NewParent("parent", owner, "key", m, now)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = store.Create(ctx, orchestration.CreateCommand{Parent: p}); err != nil {
		t.Fatal(err)
	}
	key, _ := orchestration.ChildIdempotencyKey(owner, p.ID, p.ManifestDigest, "slot")
	d := run.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	actor := plan.ActorRef{Kind: "user", ID: "alice"}
	child, err := run.RestoreRun(run.RunSnapshot{ID: "child-a", Owner: team, PlanID: "plan-a", PlanDigest: d, PlanSchemaVersion: 1, Initiator: actor, Trigger: plan.Provenance{Initiator: actor, TriggerKind: "manual", CreatedAt: now}, RequestedBy: actor, IdempotencyKey: run.IdempotencyKey(key), RequestDigest: d, RequestCanonicalizationVersion: 1, RequestDigestAlgorithm: run.DigestAlgorithm, State: run.RunQueued, Version: 1, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour), StepIDs: []run.StepID{"step-a"}, ManifestDigest: d})
	if err != nil {
		t.Fatal(err)
	}
	reader := &mutableChildReader{child: child}
	creator := &lostCreate{}
	canceller := &recordingCanceller{reader: reader}
	clock := func() time.Time { return now }
	coordinator := orchestration.Coordinator{Parents: store, Children: creator, Runs: reader, Canceller: canceller, Audit: aud, Clock: clock, Worker: "worker", LeaseDuration: time.Minute}
	if err = coordinator.Reconcile(ctx, owner, p.ID); err == nil {
		t.Fatal("expected lost response")
	}
	service := orchestration.ParentService{Parents: store, CancelAuthorization: cancelAccess{}, Audit: aud, Clock: clock}
	if _, err = service.Cancel(ctx, actor, owner, p.ID, "cancel", "requested"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err = coordinator.Reconcile(ctx, owner, p.ID); err != nil {
			t.Fatal(err)
		}
	}
	got, err := store.Get(ctx, owner, p.ID)
	if err != nil || len(got.Links) != 1 || got.State != orchestration.CancelRequested || creator.calls != 1 || canceller.calls != 1 {
		t.Fatalf("recovery: state=%s links=%v creates=%d cancels=%d err=%v", got.State, got.Links, creator.calls, canceller.calls, err)
	}
}
