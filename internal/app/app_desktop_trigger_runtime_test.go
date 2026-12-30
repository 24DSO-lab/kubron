// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

type desktopTriggerIdentityReader struct {
	principal identity.Identity
	err       error
}

func (r desktopTriggerIdentityReader) Resolve(_ context.Context, ref identity.PrincipalRef) (identity.Identity, error) {
	if r.err != nil {
		return identity.Identity{}, r.err
	}
	if r.principal.Ref != ref {
		return identity.Identity{}, identity.ErrNotFound
	}
	return r.principal, nil
}

type desktopTriggerOutcomeReader struct {
	outcome audit.CriticalOutcome
	err     error
}

func (r desktopTriggerOutcomeReader) GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error) {
	return r.outcome, r.err
}

func TestDesktopTriggerProcessorRequiresAuditedOrganizationServicePrincipal(t *testing.T) {
	ctx := context.Background()
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "desktop-processor", OrgID: target.LocalOrgID}
	now := time.Now().UTC()
	principal := identity.Identity{Ref: ref, Owner: identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID},
		DisplayName: "Desktop Trigger processor", State: identity.IdentityActive, Revision: 3,
		CreatedBy: identity.ActorRef{Kind: identity.ActorUser, ID: "desktop-admin"}, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		LastMutationID: "principal-mutation", LastAuditEventID: "principal-event"}
	outcome := audit.CriticalOutcome{EventID: principal.LastAuditEventID, Result: audit.CriticalSucceeded,
		ResourceRevision: principal.Revision, CompletedAt: now}
	identities := desktopTriggerIdentityReader{principal: principal}
	outcomes := desktopTriggerOutcomeReader{outcome: outcome}
	if err := verifyDesktopTriggerProcessorPrincipal(ctx, identities, outcomes, ref.ID); err != nil {
		t.Fatalf("valid audited Organization processor must pass startup validation: %v", err)
	}
	cases := map[string]struct {
		id        string
		principal identity.Identity
		outcomes  desktopTriggerOutcomeReader
	}{
		"absent principal": {id: "missing-processor", principal: principal, outcomes: outcomes},
		"wrong owner": {id: ref.ID, principal: func() identity.Identity {
			copy := principal
			copy.Owner = identity.OwnerScope{Kind: identity.OwnerTeam, OrgID: target.LocalOrgID, TeamID: "team-a"}
			return copy
		}(), outcomes: outcomes},
		"revoked principal": {id: ref.ID, principal: func() identity.Identity {
			copy := principal
			copy.State = identity.IdentityRevoked
			return copy
		}(), outcomes: outcomes},
		"suspended principal": {id: ref.ID, principal: func() identity.Identity {
			copy := principal
			copy.State = identity.IdentitySuspended
			return copy
		}(), outcomes: outcomes},
		"missing audit outcome": {id: ref.ID, principal: principal, outcomes: desktopTriggerOutcomeReader{err: errors.New("audit unavailable")}},
		"stale audit revision": {id: ref.ID, principal: principal, outcomes: desktopTriggerOutcomeReader{outcome: func() audit.CriticalOutcome {
			copy := outcome
			copy.ResourceRevision--
			return copy
		}()}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if err := verifyDesktopTriggerProcessorPrincipal(ctx, desktopTriggerIdentityReader{principal: tc.principal}, tc.outcomes, tc.id); err == nil {
				t.Fatal("processor trust failure must keep Desktop receipt processing disabled")
			}
		})
	}
	failedOutcome := desktopTriggerOutcomeReader{outcome: audit.CriticalOutcome{
		EventID: principal.LastAuditEventID, Result: audit.CriticalFailed, ResourceRevision: principal.Revision,
	}}
	if got := desktopTriggerWorkerReason(verifyDesktopTriggerProcessorPrincipal(ctx, identities, failedOutcome, ref.ID)); got != "processor_identity_audit_unconfirmed" {
		t.Fatalf("failed Processor audit collapsed to reason %q", got)
	}
}

func TestDesktopTriggerProcessorAndGrantStartFromFileGraphAfterRestart(t *testing.T) {
	f := newD3Fixture(t)
	t.Setenv(desktopTriggerProcessorPrincipalEnv, "")
	ctx := context.Background()
	processor, err := f.app.CreateDesktopTriggerProcessorPrincipal("startup-processor-create")
	if err != nil {
		t.Fatalf("create Processor through Desktop service: %v", err)
	}
	if processor.State != string(identity.IdentityActive) || processor.Revision != 1 {
		t.Fatalf("unexpected Processor state: %+v", processor)
	}
	grant, err := f.app.CreateDesktopTriggerProcessingGrant(processor.ID, d3ClusterID,
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "startup-processing-grant-create")
	if err != nil {
		t.Fatalf("create exact Processing Grant through Desktop service: %v", err)
	}
	if grant.State != string(authorization.GrantActive) || grant.Revision != 1 {
		t.Fatalf("unexpected Processing Grant state: %+v", grant)
	}
	if err := store.CloseCriticalRecorder(f.app.store); err != nil {
		t.Fatalf("close File Critical Audit before simulated restart: %v", err)
	}
	reopenedAudit, err := store.OpenCriticalRecorder(f.app.store)
	if err != nil {
		t.Fatalf("reopen File Critical Audit after simulated restart: %v", err)
	}
	f.app.criticalAudit = reopenedAudit
	graph := f.app.store.(interface{ Phase3Graph() *phase3file.Store }).Phase3Graph()
	identities, err := f.app.newDesktopIdentityService(graph, reopenedAudit)
	if err != nil {
		t.Fatalf("reopen Processor identity service: %v", err)
	}
	outcomes, ok := reopenedAudit.(authorization.OutcomeReader)
	if !ok {
		t.Fatal("File Critical Audit does not expose authoritative outcomes")
	}
	principalRef := identity.PrincipalRef{Kind: identity.PrincipalService, ID: processor.ID, OrgID: target.LocalOrgID}
	principal, err := identities.Resolve(ctx, principalRef)
	if err != nil {
		t.Fatalf("resolve persisted Processor from File graph: %v", err)
	}
	principalOutcome, err := outcomes.GetOutcome(ctx, target.LocalOrgID, principal.LastAuditEventID)
	if err != nil || principalOutcome.Result != audit.CriticalSucceeded || principalOutcome.ResourceRevision != principal.Revision {
		t.Fatalf("Processor Critical Audit outcome mismatch: identityRevision=%d event=%s outcome=%+v err=%v",
			principal.Revision, principal.LastAuditEventID, principalOutcome, err)
	}
	grantService, _, err := f.app.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		t.Fatalf("open File Processing Grant service: %v", err)
	}
	persistedGrant, err := grantService.GetGrant(ctx, grant.ID)
	if err != nil {
		t.Fatalf("resolve persisted Processing Grant from File graph: %v", err)
	}
	grantOutcome, err := outcomes.GetOutcome(ctx, target.LocalOrgID, persistedGrant.LastAuditEventID)
	if err != nil || grantOutcome.Result != audit.CriticalSucceeded || grantOutcome.ResourceRevision != persistedGrant.Revision {
		t.Fatalf("Processing Grant Critical Audit outcome mismatch: grantRevision=%d event=%s outcome=%+v err=%v",
			persistedGrant.Revision, persistedGrant.LastAuditEventID, grantOutcome, err)
	}
	if err := f.app.SetDesktopTriggerProcessorPrincipal(processor.ID); err != nil {
		t.Fatalf("persist Processor selection: %v", err)
	}
	// Simulate the next process loading the saved selection from the same File graph.
	if err := f.app.loadDesktopTriggerProcessorConfiguration(); err != nil {
		t.Fatalf("load saved Processor selection: %v", err)
	}
	if f.app.triggerProcessorActiveID != processor.ID || f.app.triggerProcessorConfiguredID != processor.ID {
		t.Fatalf("loaded Processor selection differs: active=%q configured=%q want=%q",
			f.app.triggerProcessorActiveID, f.app.triggerProcessorConfiguredID, processor.ID)
	}
	if graph.Triggers == nil {
		if err := graph.OpenTriggers(f.app.criticalAudit); err != nil {
			t.Fatalf("open File Trigger graph: %v", err)
		}
	}
	worker, err := f.app.composeDesktopTriggerWorker(graph, f.app.criticalAudit)
	if err != nil {
		t.Fatalf("valid persisted Processor and Grant failed production Trigger worker composition: reason=%s err=%v",
			desktopTriggerWorkerReason(err), err)
	}
	if err := worker.Validate(); err != nil {
		t.Fatalf("composed production Trigger worker is invalid: %v", err)
	}
	// The app process was relaunched: its lifecycle gate is open and Run Engine is ready.
	f.app.triggerStopping = false
	f.app.triggerProcessorReason = ""
	f.app.runRuntime = &RunRuntime{}
	f.app.startDesktopTriggerTick(func(context.Context) (int, error) { return 0, nil }, worker.WorkerID)
	if f.app.triggerRuntime == nil {
		t.Fatalf("valid Processor and Grant did not start worker lifecycle: reason=%s", f.app.triggerProcessorReason)
	}
	f.app.stopDesktopTriggerRuntime()
}

func TestDesktopTriggerShutdownWaitsForInFlightReceiptBeforeTeardown(t *testing.T) {
	root := t.TempDir()
	lock, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	graph, err := phase3file.OpenRepositoriesWithLock(root, credential.NewSealer(nil), lock)
	if err != nil {
		_ = lock.Close()
		t.Fatal(err)
	}
	st := store.WithPhase3Graph(store.NewFile(root), graph)
	a := NewApp(nil)
	SetStore(a, st)
	t.Cleanup(func() { a.shutdown(context.Background()) })
	recorder, err := store.OpenCriticalRecorder(st)
	if err != nil {
		t.Fatal(err)
	}
	if err := graph.OpenTriggers(recorder); err != nil {
		t.Fatal(err)
	}
	if graph.Triggers == nil {
		t.Fatal("Desktop Trigger graph is not initialized")
	}
	a.criticalAudit = recorder
	SetFileProcessLock(a, lock)
	// This zero-value runtime is only the startup readiness token for the worker lifecycle;
	// it is cleared after the receipt worker starts because the shutdown ordering under test
	// is the Trigger worker's ownership of graph/audit/process-lock dependencies.
	a.runRuntime = &RunRuntime{}
	receiptStarted := make(chan struct{})
	releaseReceipt := make(chan struct{})
	a.startDesktopTriggerTick(func(context.Context) (int, error) {
		close(receiptStarted)
		<-releaseReceipt // deliberately ignore cancellation to model an in-flight storage/read operation
		return 1, nil
	}, "worker-shutdown-test")
	<-receiptStarted
	a.runRuntime = nil

	shutdownDone := make(chan struct{})
	go func() {
		a.shutdown(context.Background())
		close(shutdownDone)
	}()
	select {
	case <-shutdownDone:
		t.Fatal("shutdown tore dependencies down before the in-flight receipt operation ended")
	case <-time.After(desktopTriggerStopTimeout + 150*time.Millisecond):
	}
	if reopened, err := fileprocesslock.Open(root); err == nil {
		_ = reopened.Close()
		t.Fatal("process lock released while the receipt worker was still using dependencies")
	}
	if _, err := graph.Triggers.ListPending(context.Background(), 1); err != nil {
		t.Fatalf("Trigger graph was closed before worker completion: %v", err)
	}
	reused, err := store.OpenCriticalRecorder(st)
	if err != nil || reused != recorder {
		t.Fatalf("Critical Audit recorder was closed before worker completion: same=%v err=%v", reused == recorder, err)
	}

	close(releaseReceipt)
	select {
	case <-shutdownDone:
	case <-time.After(5 * time.Second):
		t.Fatal("shutdown did not continue teardown after the receipt operation completed")
	}
	reopened, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatalf("shutdown did not release process lock after worker completion: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened process lock: %v", err)
	}
	newRecorder, err := store.OpenCriticalRecorder(st)
	if err != nil || newRecorder == recorder {
		t.Fatalf("Critical Audit recorder was not closed during teardown: same=%v err=%v", newRecorder == recorder, err)
	}
}

func TestDesktopTriggerStartupGatesDuplicatesAndPanic(t *testing.T) {
	var calls atomic.Int32
	tick := func(ctx context.Context) (int, error) {
		calls.Add(1)
		<-ctx.Done()
		return 0, ctx.Err()
	}

	web := NewApp(nil)
	web.runRuntime = &RunRuntime{}
	web.webPlan = true
	web.startDesktopTriggerTick(tick, "web-worker")
	if web.triggerRuntime != nil {
		t.Fatal("worker started in Web mode")
	}

	noRun := NewApp(nil)
	noRun.startDesktopTriggerTick(tick, "not-ready")
	if noRun.triggerRuntime != nil {
		t.Fatal("worker started before Run Runtime readiness")
	}

	app := NewApp(nil)
	app.runRuntime = &RunRuntime{}
	app.startDesktopTriggerTick(tick, "desktop-worker")
	app.startDesktopTriggerTick(tick, "desktop-worker-duplicate")
	if app.triggerRuntime == nil {
		t.Fatal("ready Desktop did not start its worker")
	}
	app.stopDesktopTriggerRuntime()
	if got := calls.Load(); got != 1 {
		t.Fatalf("duplicate startup ran %d ticks, want exactly one worker", got)
	}

	panicApp := NewApp(nil)
	panicApp.runRuntime = &RunRuntime{}
	panicApp.startDesktopTriggerTick(func(context.Context) (int, error) { panic("test receipt panic") }, "panic-worker")
	if panicApp.triggerRuntime == nil {
		t.Fatal("panic test worker did not start")
	}
	select {
	case <-panicApp.triggerRuntime.done:
	case <-time.After(time.Second):
		t.Fatal("panic left the worker lifecycle marked as running")
	}
	panicApp.stopDesktopTriggerRuntime()
	if panicApp.triggerRuntime != nil {
		t.Fatal("shutdown retained a completed panicking worker")
	}
}

func TestDesktopTriggerProcessorPrincipalConfigurationFailsClosed(t *testing.T) {
	for name, value := range map[string]string{"absent": "", "invalid": "not valid"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(desktopTriggerProcessorPrincipalEnv, value)
			if id, err := desktopTriggerProcessorPrincipalID(); err == nil || id != "" {
				t.Fatalf("invalid processor configuration returned id=%q err=%v", id, err)
			}
		})
	}
	t.Setenv(desktopTriggerProcessorPrincipalEnv, "processor-valid-1")
	if id, err := desktopTriggerProcessorPrincipalID(); err != nil || id != "processor-valid-1" {
		t.Fatalf("valid processor configuration returned id=%q err=%v", id, err)
	}
}

func TestDesktopTriggerProcessorEnvironmentCannotSilentlyOverrideSavedSelection(t *testing.T) {
	root := t.TempDir()
	previous := k8s.GetKubronDir()
	k8s.SetKubronDir(root)
	t.Cleanup(func() { k8s.SetKubronDir(previous) })
	if err := writeDesktopTriggerProcessorConfiguration("processor-saved"); err != nil {
		t.Fatalf("write saved Processor selection: %v", err)
	}
	a := NewApp(nil)
	t.Setenv(desktopTriggerProcessorPrincipalEnv, "processor-env")
	if err := a.loadDesktopTriggerProcessorConfiguration(); err == nil {
		t.Fatal("mismatched Processor environment override was silently accepted")
	}
	if a.triggerProcessorActiveID != "" || a.triggerProcessorConfiguredID != "processor-saved" ||
		a.triggerProcessorReason != "processor_configuration_mismatch" {
		t.Fatalf("mismatched Processor configuration did not fail closed with an explicit reason: %+v", a)
	}
	_, processorErr := a.desktopTriggerProcessorPrincipalID()
	if got := desktopTriggerWorkerReason(processorErr); got != "processor_configuration_mismatch" {
		t.Fatalf("mismatched Processor configuration was diagnosed as %q", got)
	}
	t.Setenv(desktopTriggerProcessorPrincipalEnv, "processor-saved")
	if err := a.loadDesktopTriggerProcessorConfiguration(); err != nil || a.triggerProcessorActiveID != "processor-saved" {
		t.Fatalf("matching environment value did not retain the saved selection: active=%q err=%v",
			a.triggerProcessorActiveID, err)
	}
}

func TestDesktopTriggerInitializationFailureDoesNotStartRuntime(t *testing.T) {
	a := NewApp(nil)
	a.runRuntime = &RunRuntime{}
	a.startDesktopTriggerRuntime(nil, nil)
	if a.triggerRuntime != nil {
		t.Fatal("failed worker composition left a partially started runtime")
	}
}

func TestDesktopTriggerShutdownSerializesWithLateStartup(t *testing.T) {
	a := NewApp(nil)
	startupDone := make(chan struct{})
	shutdownDone := make(chan struct{})
	a.triggerLifecycleMu.Lock()
	go func() {
		a.startDesktopTriggerTick(func(context.Context) (int, error) { return 0, nil }, "late-worker")
		close(startupDone)
	}()
	go func() {
		a.shutdown(context.Background())
		close(shutdownDone)
	}()
	a.triggerLifecycleMu.Unlock()
	select {
	case <-startupDone:
	case <-time.After(time.Second):
		t.Fatal("trigger startup remained blocked after lifecycle lock release")
	}
	select {
	case <-shutdownDone:
	case <-time.After(time.Second):
		t.Fatal("shutdown did not complete after startup serialization")
	}
	if a.triggerRuntime != nil || !a.triggerStopping {
		t.Fatalf("late startup escaped shutdown gate: runtime=%v stopping=%v", a.triggerRuntime, a.triggerStopping)
	}
}
