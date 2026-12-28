// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"

	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	run "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
)

type testAutonomousRunValidator struct{ name string }

func (testAutonomousRunValidator) ValidateAutonomousRun(context.Context, run.CreateRunRequest) error {
	return nil
}

func TestAutonomousRunValidatorCompositionIsIdempotentAndPreservesFirst(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	s, err := Open(filepath.Join(root, "runs"), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first := testAutonomousRunValidator{name: "first"}
	second := testAutonomousRunValidator{name: "second"}
	if err := s.SetAutonomousRunValidator(first); err != nil {
		t.Fatalf("install first trusted validator: %v", err)
	}
	if err := s.SetAutonomousRunValidator(second); err != nil {
		t.Fatalf("repeat production composition: %v", err)
	}
	if got, ok := s.autonomousRunValidator.(testAutonomousRunValidator); !ok || got != first {
		t.Fatalf("recomposition replaced the original trusted validator: got=%+v", s.autonomousRunValidator)
	}
}

func TestOpenRecoversAndRejectsCorruptState(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := Open(filepath.Join(root, "runs"), coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	if _, err := store.GetRun(context.Background(), run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}, "missing"); !errors.Is(err, run.ErrNotFound) {
		t.Fatalf("missing tenant-scoped Run: got %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "runs", stateFile)); err != nil {
		t.Fatal(err)
	}

	// Reopening the same repository with the same shared coordinator is safe and
	// exercises journal recovery/strict document validation.
	if err := store.Close(); err != nil {
		t.Fatalf("close before restart: %v", err)
	}
	reopened, err := Open(filepath.Join(root, "runs"), coord, Options{})
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, "runs", stateFile), []byte(`{"version":1,"runs":[],"steps":[],"attempts":[],"creates":[],"commands":[],"unexpected":true}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(filepath.Join(root, "runs"), coord, Options{}); !errors.Is(err, run.ErrUnavailable) {
		t.Fatalf("corrupt state must fail closed, got %v", err)
	}
	// Startup failure after lock acquisition must release ownership.
	lock, err := fileprocesslock.Open(filepath.Join(root, "runs"))
	if err != nil {
		t.Fatalf("startup failure leaked process lock: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestProcessOwnershipRejectsIndependentProcess(t *testing.T) {
	if os.Getenv("KUBRON_RUN_FILESTORE_LOCK_CHILD") == "1" {
		root := os.Getenv("KUBRON_RUN_FILESTORE_ROOT")
		coord, err := revisioncoord.OpenFile(filepath.Dir(root))
		if err != nil {
			os.Exit(3)
		}
		if _, err := Open(root, coord, Options{}); errors.Is(err, run.ErrUnavailable) {
			os.Exit(0)
		}
		os.Exit(2)
	}
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	storeRoot := filepath.Join(root, "runs")
	owner, err := Open(storeRoot, coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestProcessOwnershipRejectsIndependentProcess$")
	cmd.Env = append(os.Environ(), "KUBRON_RUN_FILESTORE_LOCK_CHILD=1", "KUBRON_RUN_FILESTORE_ROOT="+storeRoot)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("independent process opened an owned File Run Store: %v: %s", err, output)
	}
}

func TestProcessOwnershipRejectsSecondStoreAndAllowsRestart(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	storeRoot := filepath.Join(root, "runs")
	first, err := Open(storeRoot, coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(storeRoot, coord, Options{}); !errors.Is(err, run.ErrUnavailable) {
		t.Fatalf("second owner must be rejected, got %v", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(storeRoot, coord, Options{})
	if err != nil {
		t.Fatalf("open after orderly shutdown: %v", err)
	}
	if second.coord != first.coord {
		t.Fatal("repositories did not retain the shared coordinator")
	}
	if _, err := second.GetRun(context.Background(), run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}, "missing"); !errors.Is(err, run.ErrNotFound) {
		t.Fatalf("new owner cannot serve repository operations: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

type planReader struct{ value plan.Plan }

func (p planReader) GetPlan(_ context.Context, owner run.OwnerScope, id string) (plan.Plan, error) {
	if p.value.ID != id || !p.value.Owner.Equal(owner) {
		return plan.Plan{}, run.ErrNotFound
	}
	return p.value, nil
}
func (p planReader) ListApprovals(context.Context, run.OwnerScope, string) ([]plan.ApprovalEvent, error) {
	return nil, nil
}

type allowAuthorizer struct{}

type configurableRunAuthorizer struct{ err error }

func (a *configurableRunAuthorizer) AuthorizeCreateRun(context.Context, plan.ActorRef, run.OwnerScope, string) error {
	return a.err
}

func (allowAuthorizer) AuthorizeCreateRun(context.Context, plan.ActorRef, run.OwnerScope, string) error {
	return nil
}

func TestFindCreatedRunRecoversAfterFileReopen(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "runs")
	store, err := Open(path, coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t, owner)
	auth := &configurableRunAuthorizer{}
	clock := func() time.Time { return p.CommittedAt.Add(time.Second) }
	newService := func(repo *Store) *run.CreateRunService {
		t.Helper()
		svc, e := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: planReader{p}, Authorizer: auth, Actions: allowActions{}, Runs: repo, Clock: clock})
		if e != nil {
			t.Fatal(e)
		}
		return svc
	}
	cmd := run.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "find-launch"}
	svc := newService(store)
	if _, err = svc.FindCreatedRun(ctx, cmd); !errors.Is(err, run.ErrNotFound) {
		t.Fatalf("missing run: %v", err)
	}
	created, err := svc.CreateRun(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	if err = store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err = Open(path, coord, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	svc = newService(store)
	recovered, err := svc.FindCreatedRun(ctx, cmd)
	if err != nil || !recovered.Replayed() || recovered.Run().ID() != created.Run().ID() || recovered.Steps()[0].ID() != created.Steps()[0].ID() {
		t.Fatalf("recovery: %v", err)
	}
	changed := cmd
	changed.PlanDigest = run.Digest(plan.Digest([]byte("different")))
	if _, err = svc.FindCreatedRun(ctx, changed); !errors.Is(err, run.ErrIdempotencyConflict) {
		t.Fatalf("digest conflict: %v", err)
	}
	auth.err = run.ErrForbidden
	if _, err = svc.FindCreatedRun(ctx, cmd); !errors.Is(err, run.ErrForbidden) {
		t.Fatalf("unauthorized lookup: %v", err)
	}
	auth.err = errors.New("authorization unavailable")
	if _, err = svc.FindCreatedRun(ctx, cmd); !errors.Is(err, run.ErrUnavailable) {
		t.Fatalf("unavailable authorization: %v", err)
	}
}

type allowActions struct{}

func (allowActions) ValidateAction(context.Context, string, plan.OperationRef, plan.ActionRef) error {
	return nil
}

func committedPlan(t *testing.T, owner run.OwnerScope) plan.Plan {
	t.Helper()
	now := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "operation-1", Version: 1}, Actions: []plan.ActionInput{{
			Action: plan.ActionRef{ID: "action-1", Version: 1}, SchemaVersion: 1,
			CanonicalInputs: []byte(`{"cluster_id":"cluster-1","safe":true}`), InputDigest: plan.Digest([]byte("input")),
		}}},
		CatalogVersion: plan.Digest([]byte("catalog")),
		Target:         plan.TargetBinding{SnapshotRef: "snapshot-1", SnapshotDigest: plan.Digest([]byte("snapshot"))},
		Identities:     []plan.IdentityBinding{{PrincipalRef: "principal-1", PrincipalRevision: 1, CredentialBindingRef: "credential-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}},
		Provenance:     plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "creator"}, TriggerKind: "manual", CreatedAt: now},
		Revisions:      plan.RevisionVector{FenceDomain: "organization", FenceRevision: 1, Items: []plan.Revision{{Domain: "target", Ref: "snapshot-1", Value: 1}}},
		Policy:         plan.PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Expiry:         plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour)},
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{ID: "plan-1", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now.Add(time.Second), AuditEventID: "audit-plan-1"}
	if err := p.Validate(); err != nil {
		t.Fatalf("invalid test Plan: %v", err)
	}
	return p
}

func TestAtomicCreateRunReplayAndTenantIsolation(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	clock := func() time.Time { return time.Date(2026, 12, 6, 0, 0, 2, 0, time.UTC) }
	store, err := Open(filepath.Join(root, "runs"), coord, Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t, owner)
	service, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: planReader{p}, Authorizer: allowAuthorizer{}, Actions: allowActions{}, Runs: store, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	cmd := run.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-1"}
	first, err := service.CreateRun(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if first.Replayed() || len(first.Steps()) != 1 {
		t.Fatalf("unexpected first receipt: replay=%v steps=%d", first.Replayed(), len(first.Steps()))
	}
	got, err := store.GetRun(context.Background(), owner, first.Run().ID())
	if err != nil || got.ID() != first.Run().ID() {
		t.Fatalf("GetRun: %v", err)
	}
	other := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-2"}
	if _, err := store.GetRun(context.Background(), other, first.Run().ID()); !errors.Is(err, run.ErrNotFound) {
		t.Fatalf("cross-tenant read leaked Run: %v", err)
	}
	replay, err := store.ResolveCreateRunIdempotency(context.Background(), owner, "launch-1", first.Run().RequestDigest())
	if err != nil || !replay.Replayed() || replay.Run().ID() != first.Run().ID() || replay.Steps()[0].ID() != first.Steps()[0].ID() {
		t.Fatalf("idempotency replay mismatch: receipt=%+v err=%v", replay, err)
	}
	changed := run.Digest("sha256:0000000000000000000000000000000000000000000000000000000000000000")
	if _, err := store.ResolveCreateRunIdempotency(context.Background(), owner, "launch-1", changed); !errors.Is(err, run.ErrIdempotencyConflict) {
		t.Fatalf("changed digest must conflict: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(filepath.Join(root, "runs"), coord, Options{Clock: clock})
	if err != nil {
		t.Fatalf("restart reopen: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestConcurrentClaimsAreSerializedAndFenceStaleWorker(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	var clockMu sync.Mutex
	now := time.Date(2026, 12, 6, 0, 0, 2, 0, time.UTC)
	clock := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	store, err := Open(filepath.Join(root, "runs"), coord, Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t, owner)
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: planReader{p}, Authorizer: allowAuthorizer{}, Actions: allowActions{}, Runs: store, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-claim"})
	if err != nil {
		t.Fatal(err)
	}
	step := created.Steps()[0]
	const contenders = 16
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < contenders; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			id, e := run.NewID()
			if e != nil {
				t.Error(e)
				return
			}
			cmd := run.ClaimStepCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), WorkerID: run.WorkerID("worker-" + id), ExpectedVersion: step.Version(), CommandID: run.CommandID("claim-" + id), LeaseDuration: time.Minute, Purpose: run.LeaseExecution}
			cmd.CommandDigest, e = run.ClaimStepCommandDigest(cmd)
			if e != nil {
				t.Error(e)
				return
			}
			if _, e = store.ClaimStep(context.Background(), cmd); e == nil {
				mu.Lock()
				wins++
				mu.Unlock()
			} else if !errors.Is(e, run.ErrVersionConflict) && !errors.Is(e, run.ErrNotClaimable) {
				t.Errorf("unexpected competing claim error: %v", e)
			}
		}(i)
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("successful claims=%d, want exactly one", wins)
	}
	startedRun, err := store.GetRun(context.Background(), owner, created.Run().ID())
	if err != nil || startedRun.State() != run.RunRunning || startedRun.Version() != created.Run().Version()+1 {
		t.Fatalf("first claim did not atomically start Run: state=%s version=%d err=%v", startedRun.State(), startedRun.Version(), err)
	}
	claimed, err := store.GetStep(context.Background(), owner, step.ID())
	if err != nil {
		t.Fatal(err)
	}
	oldLease := claimed.Lease()
	clockMu.Lock()
	now = now.Add(10 * time.Second)
	clockMu.Unlock()
	renew := run.RenewLeaseCommand{Owner: owner, StepID: step.ID(), WorkerID: oldLease.Owner(), FencingToken: oldLease.FencingToken(), ExpectedLeaseRevision: oldLease.Revision(), CommandID: "renew-success", LeaseDuration: time.Minute}
	renew.CommandDigest, err = run.RenewLeaseCommandDigest(renew)
	if err != nil {
		t.Fatal(err)
	}
	renewed, err := store.RenewLease(context.Background(), renew)
	if err != nil {
		t.Fatalf("valid lease renewal: %v", err)
	}
	if renewed.Lease().FencingToken() != oldLease.FencingToken() || renewed.Lease().Revision() != oldLease.Revision()+1 || !renewed.Lease().ExpiresAt().After(oldLease.ExpiresAt()) {
		t.Fatalf("renewal changed fencing or failed to advance revision/expiry: before=%+v after=%+v", oldLease, renewed.Lease())
	}
	oldLease = renewed.Lease()
	for _, tc := range []struct {
		name   string
		worker run.WorkerID
		token  uint64
	}{
		{name: "stale-owner", worker: "other-worker", token: oldLease.FencingToken()},
		{name: "wrong-fencing-token", worker: oldLease.Owner(), token: oldLease.FencingToken() + 1},
	} {
		cmd := run.RenewLeaseCommand{Owner: owner, StepID: step.ID(), WorkerID: tc.worker, FencingToken: tc.token, ExpectedLeaseRevision: oldLease.Revision(), CommandID: run.CommandID("renew-negative-" + tc.name), LeaseDuration: time.Minute}
		cmd.CommandDigest, err = run.RenewLeaseCommandDigest(cmd)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.RenewLease(context.Background(), cmd); !errors.Is(err, run.ErrLeaseLost) {
			t.Fatalf("%s renewal was not rejected: %v", tc.name, err)
		}
	}
	clockMu.Lock()
	now = oldLease.ExpiresAt().Add(time.Second)
	clockMu.Unlock()
	pendingTransition, err := run.NewStepTransition(run.StepPending, "lease_expired", clock())
	if err != nil {
		t.Fatal(err)
	}
	pendingCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: claimed.Version(), CommandID: "release-expired-lease", Transition: pendingTransition}
	pendingCmd.CommandDigest, err = run.TransitionStepCommandDigest(pendingCmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionStep(context.Background(), pendingCmd); err != nil {
		t.Fatalf("release expired undispatched claim: %v", err)
	}
	current, err := store.GetStep(context.Background(), owner, step.ID())
	if err != nil {
		t.Fatal(err)
	}
	newClaim := run.ClaimStepCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), WorkerID: "worker-new", ExpectedVersion: current.Version(), CommandID: "claim-new", LeaseDuration: time.Minute, Purpose: run.LeaseExecution}
	newClaim.CommandDigest, err = run.ClaimStepCommandDigest(newClaim)
	if err != nil {
		t.Fatal(err)
	}
	newReceipt, err := store.ClaimStep(context.Background(), newClaim)
	if err != nil {
		t.Fatal(err)
	}
	if newReceipt.Lease().FencingToken() <= oldLease.FencingToken() {
		t.Fatalf("fencing token did not increase: old=%d new=%d", oldLease.FencingToken(), newReceipt.Lease().FencingToken())
	}
	stale := run.RenewLeaseCommand{Owner: owner, StepID: step.ID(), WorkerID: oldLease.Owner(), FencingToken: oldLease.FencingToken(), ExpectedLeaseRevision: oldLease.Revision(), CommandID: "stale-renew", LeaseDuration: time.Minute}
	stale.CommandDigest, err = run.RenewLeaseCommandDigest(stale)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RenewLease(context.Background(), stale); !errors.Is(err, run.ErrLeaseLost) {
		t.Fatalf("stale worker was not fenced: %v", err)
	}
}

func TestCancellationWinsDispatchSerializationBoundary(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 6, 0, 0, 2, 0, time.UTC)
	clock := func() time.Time { return base }
	store, err := Open(filepath.Join(root, "runs"), coord, Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t, owner)
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: planReader{p}, Authorizer: allowAuthorizer{}, Actions: allowActions{}, Runs: store, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-cancel"})
	if err != nil {
		t.Fatal(err)
	}
	step := created.Steps()[0]
	claim := run.ClaimStepCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), WorkerID: "worker-1", ExpectedVersion: step.Version(), CommandID: "claim-cancel", LeaseDuration: time.Minute, Purpose: run.LeaseExecution}
	claim.CommandDigest, err = run.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimStep(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	pre, err := run.NewStepTransition(run.StepPreconditionCheck, "", base.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	preCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: claimed.Step().Version(), CommandID: "precondition", WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: pre}
	preCmd.CommandDigest, err = run.TransitionStepCommandDigest(preCmd)
	if err != nil {
		t.Fatal(err)
	}
	preReceipt, err := store.TransitionStep(context.Background(), preCmd)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := run.NewAttempt(preReceipt.Step(), "attempt-1", "worker-1", claimed.Lease().FencingToken(), base.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	intent := run.RecordStepIntentCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: preReceipt.Step().Version(), CommandID: "intent", WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Attempt: attempt, AuditEventID: "audit-intent", RecordedAt: base.Add(3 * time.Second)}
	intent.CommandDigest, err = run.RecordStepIntentCommandDigest(intent)
	if err != nil {
		t.Fatal(err)
	}
	intentReceipt, err := store.RecordStepIntent(context.Background(), intent)
	if err != nil {
		t.Fatal(err)
	}
	loadedAttempt, err := store.GetAttempt(context.Background(), owner, step.ID(), attempt.ID())
	if err != nil || loadedAttempt.ID() != attempt.ID() || loadedAttempt.FencingToken() != attempt.FencingToken() {
		t.Fatalf("tenant-scoped GetAttempt = %+v, %v", loadedAttempt, err)
	}
	if _, err := store.GetAttempt(context.Background(), run.OwnerScope{Kind: "organization", OrganizationID: "other-org"}, step.ID(), attempt.ID()); !errors.Is(err, run.ErrNotFound) {
		t.Fatalf("cross-tenant GetAttempt must be indistinguishable from missing: %v", err)
	}
	cancel := run.CancelRunCommand{Owner: owner, RunID: created.Run().ID(), ExpectedVersion: created.Run().Version() + 1, CommandID: "cancel-run", ReasonCode: "user_requested", RequestedAt: base.Add(4 * time.Second)}
	cancel.CommandDigest, err = run.CancelRunCommandDigest(cancel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.RequestCancel(context.Background(), cancel); err != nil {
		t.Fatal(err)
	}
	execTransition, err := run.NewStepTransition(run.StepExecuting, "", base.Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	execTransition = execTransition.WithDispatchBoundary(attempt)
	execCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: intentReceipt.Step().Version(), CommandID: "dispatch", WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: execTransition}
	execCmd.CommandDigest, err = run.TransitionStepCommandDigest(execCmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionStep(context.Background(), execCmd); !errors.Is(err, run.ErrRunNotDispatchable) {
		t.Fatalf("dispatch after cancellation was not rejected: %v", err)
	}
}

func TestRestartRecoveryReturnsUndispatchedClaimToPending(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 6, 0, 0, 2, 0, time.UTC)
	clock := func() time.Time { return base }
	store, err := Open(filepath.Join(root, "runs"), coord, Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t, owner)
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: planReader{p}, Authorizer: allowAuthorizer{}, Actions: allowActions{}, Runs: store, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-recovery-pending"})
	if err != nil {
		t.Fatal(err)
	}
	step := created.Steps()[0]
	claim := run.ClaimStepCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), WorkerID: "worker-before-crash", ExpectedVersion: step.Version(), CommandID: "claim-before-crash", LeaseDuration: time.Minute, Purpose: run.LeaseExecution}
	claim.CommandDigest, err = run.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimStep(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	recoveryAt := claimed.Lease().ExpiresAt().Add(time.Second)
	reconcile := run.ReconcileCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), ExpectedRunVersion: created.Run().Version() + 1, ExpectedStepVersion: claimed.Step().Version(), LeaseRevision: claimed.Lease().Revision() + 1, CommandID: "classify-interrupted-pending", WorkerID: "recovery-worker", FencingToken: claimed.Lease().FencingToken() + 1, EvidenceRef: "recovery-evidence", AuditEventID: "recovery-audit", Outcome: run.StepInterrupted, ReasonCode: "process_restarted", ReconciledAt: recoveryAt}
	reconcile.CommandDigest, err = run.ReconcileCommandDigest(reconcile)
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := store.ReconcileInterrupted(context.Background(), reconcile)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted.Step().State() != run.StepInterrupted || interrupted.Step().DispatchCommitted() || interrupted.Step().Lease().Purpose() != run.LeaseReconciliation {
		t.Fatalf("interrupted classification was not durably preserved: %+v", interrupted.Step())
	}
	settle := run.ReconcileCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), ExpectedRunVersion: created.Run().Version() + 1, ExpectedStepVersion: interrupted.Step().Version(), LeaseRevision: interrupted.Step().Lease().Revision(), CommandID: "settle-interrupted-pending", WorkerID: "recovery-worker", FencingToken: interrupted.Step().Lease().FencingToken(), EvidenceRef: "no-dispatch-confirmed", AuditEventID: "audit-no-dispatch", Outcome: run.StepPending, ReconciledAt: recoveryAt.Add(time.Second)}
	settle.CommandDigest, err = run.ReconcileCommandDigest(settle)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := store.ReconcileInterrupted(context.Background(), settle)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Step().State() != run.StepPending || recovered.Step().DispatchCommitted() || !recovered.Step().Lease().Empty() {
		t.Fatalf("undispatched claim was not safely reset: %+v", recovered.Step())
	}
}

func TestRestartRecoveryClassifiesDispatchedClaimAsUnknown(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	var clockMu sync.Mutex
	base := time.Date(2026, 12, 6, 0, 0, 2, 0, time.UTC)
	now := base
	clock := func() time.Time { clockMu.Lock(); defer clockMu.Unlock(); return now }
	store, err := Open(filepath.Join(root, "runs"), coord, Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t, owner)
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: planReader{p}, Authorizer: allowAuthorizer{}, Actions: allowActions{}, Runs: store, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-recovery-unknown"})
	if err != nil {
		t.Fatal(err)
	}
	step := created.Steps()[0]
	claim := run.ClaimStepCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), WorkerID: "worker-before-crash", ExpectedVersion: step.Version(), CommandID: "claim-dispatched", LeaseDuration: time.Minute, Purpose: run.LeaseExecution}
	claim.CommandDigest, err = run.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimStep(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	pre, err := run.NewStepTransition(run.StepPreconditionCheck, "", base.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	preCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: claimed.Step().Version(), CommandID: "precondition-dispatched", WorkerID: "worker-before-crash", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: pre}
	preCmd.CommandDigest, err = run.TransitionStepCommandDigest(preCmd)
	if err != nil {
		t.Fatal(err)
	}
	preReceipt, err := store.TransitionStep(context.Background(), preCmd)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := run.NewAttempt(preReceipt.Step(), "attempt-dispatched", "worker-before-crash", claimed.Lease().FencingToken(), base.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	intent := run.RecordStepIntentCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: preReceipt.Step().Version(), CommandID: "intent-dispatched", WorkerID: "worker-before-crash", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Attempt: attempt, AuditEventID: "audit-intent-dispatched", RecordedAt: base.Add(3 * time.Second)}
	intent.CommandDigest, err = run.RecordStepIntentCommandDigest(intent)
	if err != nil {
		t.Fatal(err)
	}
	intentReceipt, err := store.RecordStepIntent(context.Background(), intent)
	if err != nil {
		t.Fatal(err)
	}
	execTransition, err := run.NewStepTransition(run.StepExecuting, "", base.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	execTransition = execTransition.WithDispatchBoundary(attempt)
	execCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: intentReceipt.Step().Version(), CommandID: "dispatch-before-crash", WorkerID: "worker-before-crash", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: execTransition}
	execCmd.CommandDigest, err = run.TransitionStepCommandDigest(execCmd)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.TransitionStep(context.Background(), execCmd); err != nil {
		t.Fatal(err)
	}
	clockMu.Lock()
	now = claimed.Lease().ExpiresAt().Add(time.Second)
	recoveryAt := now
	clockMu.Unlock()
	current, err := store.GetStep(context.Background(), owner, step.ID())
	if err != nil {
		t.Fatal(err)
	}
	reconcile := run.ReconcileCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), ExpectedRunVersion: created.Run().Version() + 1, ExpectedStepVersion: current.Version(), LeaseRevision: claimed.Lease().Revision() + 1, CommandID: "classify-interrupted-unknown", WorkerID: "recovery-worker", FencingToken: claimed.Lease().FencingToken() + 1, EvidenceRef: "recovery-evidence", AuditEventID: "recovery-audit", Outcome: run.StepInterrupted, ReasonCode: "worker_lost_after_dispatch", LeaseUntil: recoveryAt.Add(time.Second), ReconciledAt: recoveryAt}
	reconcile.CommandDigest, err = run.ReconcileCommandDigest(reconcile)
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := store.ReconcileInterrupted(context.Background(), reconcile)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted.Step().State() != run.StepInterrupted || !interrupted.Step().DispatchCommitted() || interrupted.Step().Lease().Purpose() != run.LeaseReconciliation {
		t.Fatalf("dispatched interruption was not durably preserved: %+v", interrupted.Step())
	}
	settle := run.ReconcileCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), ExpectedRunVersion: created.Run().Version() + 1, ExpectedStepVersion: interrupted.Step().Version(), LeaseRevision: interrupted.Step().LeaseRevision() + 1, CommandID: "settle-interrupted-unknown", WorkerID: "recovery-worker-2", FencingToken: interrupted.Step().LastFencingToken() + 1, EvidenceRef: "outcome-still-unknown", AuditEventID: "audit-unknown", Outcome: run.StepUnknown, ReasonCode: "outcome_unknown", LeaseUntil: recoveryAt.Add(3 * time.Second), ReconciledAt: recoveryAt.Add(2 * time.Second)}
	settle.CommandDigest, err = run.ReconcileCommandDigest(settle)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := store.ReconcileInterrupted(context.Background(), settle)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Step().State() != run.StepUnknown || !recovered.Step().DispatchCommitted() ||
		recovered.Step().UnknownReasonCode() != "outcome_unknown" || recovered.Step().LastFencingToken() != 3 ||
		recovered.Step().LeaseRevision() != 3 {
		t.Fatalf("dispatched work was not taken over with a higher fence: %+v", recovered.Step())
	}
}

func TestUnknownOutcomeCanBeResolvedWithFencedFreshEvidence(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 6, 0, 0, 2, 0, time.UTC)
	clock := func() time.Time { return base }
	store, err := Open(filepath.Join(root, "runs"), coord, Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t, owner)
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: planReader{p}, Authorizer: allowAuthorizer{}, Actions: allowActions{}, Runs: store, Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "launch-resolve-unknown"})
	if err != nil {
		t.Fatal(err)
	}
	step := created.Steps()[0]
	claim := run.ClaimStepCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), WorkerID: "worker-1", ExpectedVersion: step.Version(), CommandID: "claim-resolve-unknown", LeaseDuration: time.Minute, Purpose: run.LeaseExecution}
	claim.CommandDigest, err = run.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := store.ClaimStep(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	pre, err := run.NewStepTransition(run.StepPreconditionCheck, "", base.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	preCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: claimed.Step().Version(), CommandID: "precondition-resolve", WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: pre}
	preCmd.CommandDigest, err = run.TransitionStepCommandDigest(preCmd)
	if err != nil {
		t.Fatal(err)
	}
	preReceipt, err := store.TransitionStep(context.Background(), preCmd)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := run.NewAttempt(preReceipt.Step(), "attempt-resolve", "worker-1", claimed.Lease().FencingToken(), base.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	intent := run.RecordStepIntentCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: preReceipt.Step().Version(), CommandID: "intent-resolve", WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Attempt: attempt, AuditEventID: "audit-intent-resolve", RecordedAt: base.Add(3 * time.Second)}
	intent.CommandDigest, err = run.RecordStepIntentCommandDigest(intent)
	if err != nil {
		t.Fatal(err)
	}
	intentReceipt, err := store.RecordStepIntent(context.Background(), intent)
	if err != nil {
		t.Fatal(err)
	}
	execTransition, err := run.NewStepTransition(run.StepExecuting, "", base.Add(4*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	execTransition = execTransition.WithDispatchBoundary(attempt)
	execCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: intentReceipt.Step().Version(), CommandID: "dispatch-resolve", WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: execTransition}
	execCmd.CommandDigest, err = run.TransitionStepCommandDigest(execCmd)
	if err != nil {
		t.Fatal(err)
	}
	execReceipt, err := store.TransitionStep(context.Background(), execCmd)
	if err != nil {
		t.Fatal(err)
	}
	providerAttempt := attempt
	providerAttempt, err = providerAttempt.MarkDispatchCommitted(base.Add(4 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	verifyPending, err := run.NewStepTransition(run.StepVerificationPending, "", base.Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	verifyPending = verifyPending.WithAttemptProviderOutcome(providerAttempt, "provider-outcome", "observed")
	verifyCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: execReceipt.Step().Version(), CommandID: "provider-outcome", WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: verifyPending}
	verifyCmd.CommandDigest, err = run.TransitionStepCommandDigest(verifyCmd)
	if err != nil {
		t.Fatal(err)
	}
	verifyReceipt, err := store.TransitionStep(context.Background(), verifyCmd)
	if err != nil {
		t.Fatal(err)
	}
	unknownTransition, err := run.NewStepTransition(run.StepUnknown, "audit_outcome_pending", base.Add(6*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	unknownTransition = unknownTransition.WithVerification("verification-pending", "audit-pending")
	unknownCmd := run.TransitionStepCommand{Owner: owner, StepID: step.ID(), ExpectedVersion: verifyReceipt.Step().Version(), CommandID: "mark-unknown", WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: unknownTransition}
	unknownCmd.CommandDigest, err = run.TransitionStepCommandDigest(unknownCmd)
	if err != nil {
		t.Fatal(err)
	}
	unknownReceipt, err := store.TransitionStep(context.Background(), unknownCmd)
	if err != nil {
		t.Fatal(err)
	}
	reconcile := run.ReconcileCommand{Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), ExpectedRunVersion: created.Run().Version() + 1, ExpectedStepVersion: unknownReceipt.Step().Version(), LeaseRevision: claimed.Lease().Revision() + 1, CommandID: "resolve-unknown", WorkerID: "recovery-worker", FencingToken: claimed.Lease().FencingToken() + 1, EvidenceRef: "fresh-verification", AuditEventID: "audit-confirmed", Outcome: run.StepSucceeded, ReconciledAt: base.Add(7 * time.Second)}
	reconcile.CommandDigest, err = run.ReconcileCommandDigest(reconcile)
	if err != nil {
		t.Fatal(err)
	}
	resolved, err := store.ReconcileInterrupted(context.Background(), reconcile)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Step().State() != run.StepSucceeded || resolved.Step().VerificationRef() != "fresh-verification" || resolved.Step().OutcomeAuditEventID() != "audit-confirmed" {
		t.Fatalf("unknown Step was not reconciled: %+v", resolved.Step())
	}
}
