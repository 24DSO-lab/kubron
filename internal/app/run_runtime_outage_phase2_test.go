// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
<<<<<<< HEAD
=======
	"sync"
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
)

// TestRunWorkerClaimFailsWhenDatabaseLostDuringClaimPhase2 verifies that a connection loss during
// ClaimNextStep does not result in a successful claim.
func TestRunWorkerClaimFailsWhenDatabaseLostDuringClaimPhase2(t *testing.T) {
	o := rrOutageSetup(t)
	claimCh := make(chan struct{})
	o.adapter.beforeClaim = func() {
		close(claimCh)
		o.proxy.Cut()
	}
	rrStart(t, o.rt)
	select {
	case <-claimCh:
	case <-time.After(10 * time.Second):
		t.Fatal("claim hook was not triggered")
	}
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times without a successful claim", n)
	}
	if got := o.state(t); got != run.RunQueued {
		t.Fatalf("the Run must stay queued when claim fails, got %s", got)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerClaimUnconfirmedDoesNotProceed verifies that if the claim appears to succeed
// but the database connection is lost before the result is confirmed, the worker does not
// treat it as a successful claim.
func TestRunWorkerClaimUnconfirmedDoesNotProceed(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	o.adapter.afterClaim = func() {
		o.proxy.Cut()
	}
=======
	o.adapter.afterClaim = func() error { o.proxy.Cut(); return errRRLostAcknowledgement }
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times with an unconfirmed claim", n)
	}
	if got := o.state(t); got == run.RunSucceeded || got.Terminal() {
		t.Fatalf("a Run with unconfirmed claim must not look finished, got %s", got)
	}
	s := o.step(t)
	if s.State() != run.StepPending && s.State() != run.StepClaimed {
		t.Fatalf("step must not have advanced past claim, got %s", s.State())
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerRestartAfterFailedClaimNoDoubleClaim verifies that restarting the worker
// after a failed/unconfirmed claim does not result in double-claim or fencing violations.
func TestRunWorkerRestartAfterFailedClaimNoDoubleClaim(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	o.adapter.afterClaim = func() { o.proxy.Cut() }
=======
	o.adapter.afterClaim = func() error { o.proxy.Cut(); return errRRLostAcknowledgement }
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("first replica dispatched %d times", n)
	}
	rrStop(t, o.rt)
	o.proxy.Restore()
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
	if err != nil {
		t.Fatal(err)
	}
<<<<<<< HEAD
	rt2 := rrReplica(t, o.direct, rrCatalog(t), o.plan, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
=======
	rt2 := rrReplica(t, o.replica, rrCatalog(t), o.plan, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt2.Stop(ctx)
	}()
	rrStart(t, rt2)
	o.finish(t)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("restart caused %d dispatches, want exactly 1", n)
	}
}

// TestRunWorkerLeaseRenewalLossDoesNotContinue verifies that if the database connection
// is lost during lease renewal, the worker stops executing and does not proceed with dispatch.
func TestRunWorkerLeaseRenewalLossDoesNotContinue(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	renewalCh := make(chan struct{})
	o.adapter.afterObserve = func() { time.Sleep(2 * rrOutageLease) }
	o.adapter.afterLeaseRenewal = func() {
=======
	observed := make(chan struct{})
	releaseObserve := make(chan struct{})
	renewalCh := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseObserve) }) }
	defer release()

	// Hold execution after a completed observation until the heartbeat has renewed the lease.
	o.adapter.afterObserve = func() {
		close(observed)
		<-releaseObserve
	}
	o.adapter.afterLeaseRenewal = func() error {
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
		select {
		case renewalCh <- struct{}{}:
		default:
		}
		o.proxy.Cut()
<<<<<<< HEAD
	}
	rrStart(t, o.rt)
	select {
=======
		return errRRLostAcknowledgement
	}
	rrStart(t, o.rt)
	select {
	case <-observed:
	case <-time.After(10 * time.Second):
		t.Fatal("precondition observation was not reached")
	}
	select {
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	case <-renewalCh:
	case <-time.After(10 * time.Second):
		t.Fatal("lease renewal hook was not triggered")
	}
<<<<<<< HEAD
=======
	release()
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	o.waitDownFor(t, 3*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times after lease renewal failure", n)
	}
	if got := o.state(t); got.Terminal() {
		t.Fatalf("Run must not terminate after lease loss, got %s", got)
	}
	s := o.step(t)
	if s.State() == run.StepExecuting || s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("step must not have dispatched after lease loss, got %s", s.State())
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerLeaseValidityCheckLossFailsClosed verifies that if the database connection
// is lost when checking lease validity (fence validation), the worker fails closed.
func TestRunWorkerLeaseValidityCheckLossFailsClosed(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.beforeFenceRecheck = func() { o.proxy.Cut() }
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times despite fence check failure", n)
	}
	s := o.step(t)
	if s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("step must not be terminal after fence check loss, got %s", s.State())
	}
	o.proxy.Restore()
	o.finish(t, 0)
}

// TestRunWorkerStaleWorkerCannotTransitionOrDispatch verifies that a worker whose lease
// has expired (stale) cannot make durable transitions or dispatch.
func TestRunWorkerStaleWorkerCannotTransitionOrDispatch(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	o.adapter.afterDispatchBoundary = func() { o.proxy.Cut() }
=======
	o.adapter.afterDispatchBoundary = func() error { o.proxy.Cut(); return errRRLostAcknowledgement }
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	rrStart(t, o.rt)
	o.waitDownFor(t, 3*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("stale worker dispatched %d times", n)
	}
	s := o.step(t)
	if s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("stale worker step must not be terminal, got %s", s.State())
	}
	o.proxy.Restore()
	o.finish(t, 0)
}

// TestRunWorkerDispatchBoundaryLossFailsClosed verifies that if the database connection
// is lost when saving the dispatch boundary, the dispatch is not considered committed.
func TestRunWorkerDispatchBoundaryLossFailsClosed(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	o.adapter.afterDispatchBoundary = func() { o.proxy.Cut() }
=======
	o.adapter.afterDispatchBoundary = func() error { o.proxy.Cut(); return errRRLostAcknowledgement }
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times without confirmed dispatch boundary", n)
	}
	if got := o.state(t); got.Terminal() {
		t.Fatalf("Run must not be terminal without confirmed dispatch boundary, got %s", got)
	}
	o.proxy.Restore()
	o.finish(t, 0)
}

// TestRunWorkerDispatchBoundaryConfirmedButFenceRecheckLost verifies that if the dispatch
// boundary is saved but the fence re-check before Runner.Invoke loses the database, the
// worker must not invoke the Action.
func TestRunWorkerDispatchBoundaryConfirmedButFenceRecheckLost(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.beforeFenceRecheck = func() { o.proxy.Cut() }
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times despite fence re-check loss", n)
	}
	s := o.step(t)
	if s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("step must not be terminal after fence re-check loss, got %s", s.State())
	}
	o.proxy.Restore()
	o.finish(t, 0)
}

// TestRunWorkerNoUndefinedDispatchPermission verifies that no undefined write result
// is treated as permission to dispatch.
func TestRunWorkerNoUndefinedDispatchPermission(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.afterObserve = func() { o.proxy.Cut() }
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times with undefined dispatch boundary state", n)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerProvisionalOutcomeLossRemainsUnknown verifies that if the database connection
// is lost when saving the provisional result, the Step remains in unknown state.
func TestRunWorkerProvisionalOutcomeLossRemainsUnknown(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	o.adapter.afterProvisionalOutcome = func() { o.proxy.Cut() }
=======
	o.adapter.afterProvisionalOutcome = func() error { o.proxy.Cut(); return errRRLostAcknowledgement }
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("the Action was dispatched %d times, want exactly 1", n)
	}
	if got := o.state(t); got.Terminal() {
		t.Fatalf("Run must not be terminal without provisional outcome, got %s", got)
	}
	s := o.step(t)
	if s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("step must not be terminal without provisional outcome, got %s", s.State())
	}
	if _, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, s.IntentAuditEventID()); !errors.Is(err, audit.ErrCriticalNotFound) {
		t.Fatalf("no audit outcome may exist while provisional outcome was not stored, got %v", err)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerAuditOutcomeCommittedBeforeDatabaseLossCanFinalize verifies that a durable
// Critical Audit outcome is recovered and finalized after the connection returns.
func TestRunWorkerAuditOutcomeCommittedBeforeDatabaseLossCanFinalize(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	o.adapter.afterAuditOutcome = func() { o.proxy.Cut() }
=======
	o.adapter.afterAuditOutcome = func() error { o.proxy.Cut(); return errRRLostAcknowledgement }
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("the Action was dispatched %d times, want exactly 1", n)
	}
	if got := o.state(t); got.Terminal() {
		t.Fatalf("Run must not be terminal without audit outcome, got %s", got)
	}
	s := o.step(t)
	if s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("step must not be terminal without audit outcome, got %s", s.State())
	}
	if outcome, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, s.IntentAuditEventID()); err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("the committed audit outcome must remain succeeded, got %+v %v", outcome, err)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerFinalizeStepCommittedBeforeDatabaseLossCanCompleteRun verifies that a
// successful finalization remains durable even when the connection is lost before the worker
// can advance the Run aggregate.
func TestRunWorkerFinalizeStepCommittedBeforeDatabaseLossCanCompleteRun(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	o.adapter.afterFinalizeStep = func() { o.proxy.Cut() }
=======
	o.adapter.afterFinalizeStep = func() error { o.proxy.Cut(); return errRRLostAcknowledgement }
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("the Action was dispatched %d times, want exactly 1", n)
	}
	if got := o.state(t); got.Terminal() {
		t.Fatalf("Run must not be terminal without finalization, got %s", got)
	}
	s := o.step(t)
	if s.State() != run.StepSucceeded {
		t.Fatalf("the committed finalization must remain succeeded, got %s", s.State())
	}
	if outcome, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, s.IntentAuditEventID()); err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("audit outcome must exist and be succeeded: %+v %v", outcome, err)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerUnknownAuditOutcomeNeverBecomesSuccessOrFailure verifies that an ambiguous
// audit outcome never becomes Succeeded or Failed without a confirmed result.
func TestRunWorkerUnknownAuditOutcomeNeverBecomesSuccessOrFailure(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.afterDispatch = func() { o.proxy.Cut() }
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("the Action was dispatched %d times, want exactly 1", n)
	}
	s := o.step(t)
	if s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("ambiguous outcome step must not be terminal, got %s", s.State())
	}
	if _, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, s.IntentAuditEventID()); !errors.Is(err, audit.ErrCriticalNotFound) {
		t.Fatalf("no audit outcome may exist for ambiguous dispatch, got %v", err)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerRecoveryDuringOutageFailsClosed verifies that if PostgreSQL is unavailable
// during recovery, the recovery fails closed and does not invoke the Action.
func TestRunWorkerRecoveryDuringOutageFailsClosed(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.afterDispatch = func() { o.proxy.Cut() }
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("initial dispatch count: %d, want 1", n)
	}
	rrStop(t, o.rt)
<<<<<<< HEAD
	o.adapter.afterReconcileStep = func() { o.proxy.Cut() }
=======
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
	if err != nil {
		t.Fatal(err)
	}
<<<<<<< HEAD
	rt2 := rrReplica(t, o.direct, rrCatalog(t), o.plan, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
=======
	rt2 := rrReplica(t, o.replica, rrCatalog(t), o.plan, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt2.Stop(ctx)
	}()
	rrStart(t, rt2)
<<<<<<< HEAD
	time.Sleep(3 * rrOutageLease)
=======
	o.waitDownFor(t, 3*rrOutageLease)
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("recovery dispatched %d additional times during outage", n-1)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerRecoveryInterruptedThenRestored verifies that if recovery starts but is
// interrupted by database loss, and then the database is restored, repeated recovery
// correctly completes the valid transition without re-invoking the Action.
func TestRunWorkerRecoveryInterruptedThenRestored(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.afterDispatch = func() { o.proxy.Cut() }
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("initial dispatch count: %d, want 1", n)
	}
	rrStop(t, o.rt)
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
	if err != nil {
		t.Fatal(err)
	}
<<<<<<< HEAD
	rt2 := rrReplica(t, o.direct, rrCatalog(t), o.plan, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
=======
	rt2 := rrReplica(t, o.replica, rrCatalog(t), o.plan, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt2.Stop(ctx)
	}()
	rrStart(t, rt2)
<<<<<<< HEAD
	time.Sleep(2 * rrOutageLease)
=======
	o.waitDownFor(t, 2*rrOutageLease)
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("recovery dispatched during outage: %d total", n)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerRepeatedRecoveryNoRedispatch verifies that repeated recovery attempts
// do not cause the Action to be invoked again if dispatch might have already occurred.
func TestRunWorkerRepeatedRecoveryNoRedispatch(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.afterDispatch = func() { o.proxy.Cut() }
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("initial dispatch: %d", n)
	}
	rrStop(t, o.rt)
	for i := 0; i < 3; i++ {
		registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
		if err != nil {
			t.Fatal(err)
		}
<<<<<<< HEAD
		rt := rrReplica(t, o.direct, rrCatalog(t), o.plan, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
=======
		rt := rrReplica(t, o.replica, rrCatalog(t), o.plan, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
		rrStart(t, rt)
		rrEventually(t, "recovery cycle to finish", func() bool {
			return o.state(t) == run.RunSucceeded
		})
		rrStop(t, rt)
		if n := o.adapter.dispatches.Load(); n != 1 {
			t.Fatalf("after recovery cycle %d: %d dispatches, want 1", i+1, n)
		}
	}
}

// TestRunWorkerUnknownOutcomeRemainsUnknownUntilResolved verifies that an unknown outcome
// remains unknown until a definitive reconciliation occurs.
func TestRunWorkerUnknownOutcomeRemainsUnknownUntilResolved(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.afterDispatch = func() { o.proxy.Cut() }
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	s := o.step(t)
	if s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("step must be unknown/interrupted, got %s", s.State())
	}
	if _, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, s.IntentAuditEventID()); !errors.Is(err, audit.ErrCriticalNotFound) {
		t.Fatal("no audit outcome for ambiguous dispatch")
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerInabilityToConfirmStateNotOptimisticCompletion verifies that if the worker
// cannot confirm the state of a Step, it does not optimistically complete the Run as succeeded.
func TestRunWorkerInabilityToConfirmStateNotOptimisticCompletion(t *testing.T) {
	o := rrOutageSetup(t)
<<<<<<< HEAD
	o.adapter.afterProvisionalOutcome = func() { o.proxy.Cut() }
=======
	o.adapter.afterProvisionalOutcome = func() error { o.proxy.Cut(); return errRRLostAcknowledgement }
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("dispatch count: %d", n)
	}
	if got := o.state(t); got.Terminal() {
		t.Fatalf("Run must not be terminal when state cannot be confirmed, got %s", got)
	}
	s := o.step(t)
	if s.State() == run.StepSucceeded || s.State() == run.StepFailed {
		t.Fatalf("step must not be terminal when state cannot be confirmed, got %s", s.State())
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerHAReplicasSingleArbitration verifies that two Web replicas sharing the
// same PostgreSQL maintain a single arbitration even under connection loss.
func TestRunWorkerHAReplicasSingleArbitration(t *testing.T) {
	o := rrOutageSetup(t)
	registry2, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
	if err != nil {
		t.Fatal(err)
	}
<<<<<<< HEAD
	rt2 := rrReplica(t, o.direct, rrCatalog(t), o.plan, registry2, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
=======
	rt2 := rrReplica(t, o.replica, rrCatalog(t), o.plan, registry2, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = rt2.Stop(ctx)
	}()

	// Hold both replicas immediately before ClaimNextStep so their claims race against the
	// same durable Run. The database must arbitrate one winner; only that worker may dispatch.
	arrived := make(chan struct{}, 2)
	releaseClaims := make(chan struct{})
<<<<<<< HEAD
=======
	var releaseClaimsOnce sync.Once
	release := func() { releaseClaimsOnce.Do(func() { close(releaseClaims) }) }
	defer release()
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	o.adapter.beforeClaim = func() {
		arrived <- struct{}{}
		<-releaseClaims
	}
	o.adapter.afterDispatch = o.proxy.Cut
	rrStart(t, o.rt)
	rrStart(t, rt2)
	for i := 0; i < 2; i++ {
		select {
		case <-arrived:
		case <-time.After(10 * time.Second):
			t.Fatal("both replicas did not reach the claim boundary")
		}
	}
<<<<<<< HEAD
	close(releaseClaims)
=======
	release()
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
	o.waitDownFor(t, 3*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("HA replicas dispatched %d times before/during outage, want exactly 1", n)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerFailClosedOnDatabaseUnavailability verifies that database unavailability
// always results in fail-closed behavior.
func TestRunWorkerFailClosedOnDatabaseUnavailability(t *testing.T) {
	type scenario struct {
		name               string
		setup              func(*rrOutage)
		check              func(*testing.T, *rrOutage)
		expectedDispatches int
	}
	scenarios := []scenario{
		{
			name: "claim", expectedDispatches: 1,
			setup: func(o *rrOutage) { o.adapter.beforeClaim = func() { o.proxy.Cut() } },
			check: func(t *testing.T, o *rrOutage) {
				if n := o.adapter.dispatches.Load(); n != 0 {
					t.Fatalf("claim: dispatched %d times", n)
				}
				if got := o.state(t); got != run.RunQueued {
					t.Fatalf("claim: Run state %s, want Queued", got)
				}
			},
		},
		{
			name: "observe", expectedDispatches: 1,
			setup: func(o *rrOutage) { o.adapter.afterObserve = func() { o.proxy.Cut() } },
			check: func(t *testing.T, o *rrOutage) {
				if n := o.adapter.dispatches.Load(); n != 0 {
					t.Fatalf("observe: dispatched %d times", n)
				}
				if got := o.state(t); got.Terminal() {
					t.Fatalf("observe: Run terminal %s", got)
				}
			},
		},
		{
			name: "dispatch_boundary", expectedDispatches: 0,
<<<<<<< HEAD
			setup: func(o *rrOutage) { o.adapter.afterDispatchBoundary = func() { o.proxy.Cut() } },
=======
			setup: func(o *rrOutage) { o.adapter.afterDispatchBoundary = func() error { o.proxy.Cut(); return errRRLostAcknowledgement } },
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
			check: func(t *testing.T, o *rrOutage) {
				if n := o.adapter.dispatches.Load(); n != 0 {
					t.Fatalf("dispatch_boundary: dispatched %d times", n)
				}
				if got := o.state(t); got.Terminal() {
					t.Fatalf("dispatch_boundary: Run terminal %s", got)
				}
			},
		},
		{
			name: "fence_recheck", expectedDispatches: 0,
			setup: func(o *rrOutage) { o.adapter.beforeFenceRecheck = func() { o.proxy.Cut() } },
			check: func(t *testing.T, o *rrOutage) {
				if n := o.adapter.dispatches.Load(); n != 0 {
					t.Fatalf("fence_recheck: dispatched %d times", n)
				}
				if got := o.state(t); got.Terminal() {
					t.Fatalf("fence_recheck: Run terminal %s", got)
				}
			},
		},
		{
			name: "provisional_outcome", expectedDispatches: 1,
<<<<<<< HEAD
			setup: func(o *rrOutage) { o.adapter.afterProvisionalOutcome = func() { o.proxy.Cut() } },
=======
			setup: func(o *rrOutage) { o.adapter.afterProvisionalOutcome = func() error { o.proxy.Cut(); return errRRLostAcknowledgement } },
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
			check: func(t *testing.T, o *rrOutage) {
				if n := o.adapter.dispatches.Load(); n != 1 {
					t.Fatalf("provisional_outcome: dispatched %d times, want 1", n)
				}
				if got := o.state(t); got.Terminal() {
					t.Fatalf("provisional_outcome: Run terminal %s", got)
				}
				step := o.step(t)
				if step.State() == run.StepSucceeded || step.State() == run.StepFailed {
					t.Fatalf("provisional_outcome: step terminal %s", step.State())
				}
			},
		},
		{
			name: "audit_outcome", expectedDispatches: 1,
<<<<<<< HEAD
			setup: func(o *rrOutage) { o.adapter.afterAuditOutcome = func() { o.proxy.Cut() } },
=======
			setup: func(o *rrOutage) { o.adapter.afterAuditOutcome = func() error { o.proxy.Cut(); return errRRLostAcknowledgement } },
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
			check: func(t *testing.T, o *rrOutage) {
				if n := o.adapter.dispatches.Load(); n != 1 {
					t.Fatalf("audit_outcome: dispatched %d times, want 1", n)
				}
				if got := o.state(t); got.Terminal() {
					t.Fatalf("audit_outcome: Run terminal %s", got)
				}
				step := o.step(t)
				if step.State() == run.StepSucceeded || step.State() == run.StepFailed {
					t.Fatalf("audit_outcome: step terminal %s", step.State())
				}
			},
		},
		{
			name: "finalize_step", expectedDispatches: 1,
<<<<<<< HEAD
			setup: func(o *rrOutage) { o.adapter.afterFinalizeStep = func() { o.proxy.Cut() } },
=======
			setup: func(o *rrOutage) { o.adapter.afterFinalizeStep = func() error { o.proxy.Cut(); return errRRLostAcknowledgement } },
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
			check: func(t *testing.T, o *rrOutage) {
				if n := o.adapter.dispatches.Load(); n != 1 {
					t.Fatalf("finalize_step: dispatched %d times, want 1", n)
				}
				if got := o.state(t); got.Terminal() {
					t.Fatalf("finalize_step: Run terminal %s", got)
				}
				step := o.step(t)
				if step.State() != run.StepSucceeded {
					t.Fatalf("finalize_step: expected committed success, got %s", step.State())
				}
				if outcome, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, step.IntentAuditEventID()); err != nil || outcome.Result != audit.CriticalSucceeded {
					t.Fatalf("finalize_step: audit outcome missing or not succeeded: %+v %v", outcome, err)
				}
			},
		},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			o := rrOutageSetup(t)
			sc.setup(o)
			rrStart(t, o.rt)
			o.waitDownFor(t, 2*rrOutageLease)
			sc.check(t, o)
			o.proxy.Restore()
			o.finish(t, sc.expectedDispatches)
		})
	}
}
<<<<<<< HEAD
=======


// TestRunWorkerClaimReconciliationLostAcknowledgementRecovers verifies that a committed
// reconciliation claim whose acknowledgement is lost remains fenced and can be retried by
// the same worker without repeating the Action.
func TestRunWorkerClaimReconciliationLostAcknowledgementRecovers(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.afterDispatch = o.proxy.Cut
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("initial dispatch count: %d, want 1", n)
	}
	rrStop(t, o.rt)
	o.proxy.Restore()

	o.adapter.afterReconcileClaim = func() error {
		o.proxy.Cut()
		return errRRLostAcknowledgement
	}
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
	if err != nil {
		t.Fatal(err)
	}
	rt := rrReplica(t, o.replica, rrCatalog(t), o.plan, registry,
		RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
	o.rt = rt
	rrStart(t, rt)
	o.waitDownFor(t, 300*time.Millisecond)

	step := o.step(t)
	if step.State() != run.StepInterrupted {
		t.Fatalf("lost reconciliation acknowledgement must leave an interrupted Step, got %s", step.State())
	}
	lease := step.Lease()
	if lease.Purpose() != run.LeaseReconciliation || lease.Owner() != run.WorkerID(rt.WorkerID()) ||
		lease.FencingToken() == 0 || lease.Revision() == 0 {
		t.Fatalf("reconciliation lease was not durably fenced: %+v", lease)
	}
	if got := o.state(t); got.Terminal() {
		t.Fatalf("Run must not become terminal while reconciliation acknowledgement is lost, got %s", got)
	}
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("reconciliation repeated the Action: %d dispatches", n)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerRecoveredOutcomeFinalizationLostAcknowledgementRecovers verifies that the
// recovered finalization commit is durable even when its acknowledgement is lost.
func TestRunWorkerRecoveredOutcomeFinalizationLostAcknowledgementRecovers(t *testing.T) {
	o := rrOutageSetup(t)
	o.adapter.afterAuditOutcome = func() error {
		o.proxy.Cut()
		return errRRLostAcknowledgement
	}
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("initial dispatch count: %d, want 1", n)
	}
	step := o.step(t)
	if outcome, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, step.IntentAuditEventID()); err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("the Critical Audit outcome must be committed before recovery: %+v %v", outcome, err)
	}
	rrStop(t, o.rt)
	o.proxy.Restore()

	o.adapter.afterRecoveredFinalize = func() error {
		o.proxy.Cut()
		return errRRLostAcknowledgement
	}
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
	if err != nil {
		t.Fatal(err)
	}
	rt := rrReplica(t, o.replica, rrCatalog(t), o.plan, registry,
		RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
	o.rt = rt
	rrStart(t, rt)
	o.waitDownFor(t, 300*time.Millisecond)

	step = o.step(t)
	if step.State() != run.StepSucceeded || step.LastFencingToken() == 0 {
		t.Fatalf("recovered finalization commit was not durable: state=%s fencing=%d", step.State(), step.LastFencingToken())
	}
	if got := o.state(t); got.Terminal() {
		t.Fatalf("Run aggregate must remain unfinished after recovered Step finalization, got %s", got)
	}
	if outcome, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, step.IntentAuditEventID()); err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("Critical Audit outcome was not preserved: %+v %v", outcome, err)
	}
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("recovered finalization repeated the Action: %d dispatches", n)
	}
	o.proxy.Restore()
	o.finish(t)
}

// TestRunWorkerAggregateFinalizationLostAcknowledgementRecovers verifies that a committed
// Run aggregate transition is not rolled back or optimistically re-applied after a lost ack.
func TestRunWorkerAggregateFinalizationLostAcknowledgementRecovers(t *testing.T) {
	o := rrOutageSetup(t)
	aggregateCommitted := make(chan struct{})
	o.adapter.afterAdvanceRun = func() error {
		o.proxy.Cut()
		close(aggregateCommitted)
		return errRRLostAcknowledgement
	}
	rrStart(t, o.rt)
	select {
	case <-aggregateCommitted:
	case <-time.After(10 * time.Second):
		t.Fatal("Run aggregate finalization hook was not reached")
	}
	o.assertDurableSnapshot(t, "during outage")

	if got := o.state(t); got != run.RunSucceeded {
		t.Fatalf("Run aggregate commit must remain succeeded after lost acknowledgement, got %s", got)
	}
	step := o.step(t)
	if step.State() != run.StepSucceeded || step.LastFencingToken() == 0 {
		t.Fatalf("Step finalization must remain durable: state=%s fencing=%d", step.State(), step.LastFencingToken())
	}
	if outcome, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, step.IntentAuditEventID()); err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("Critical Audit outcome missing after aggregate commit: %+v %v", outcome, err)
	}
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("aggregate recovery caused %d dispatches, want exactly 1", n)
	}
	o.proxy.Restore()
	o.finish(t)
}
>>>>>>> 6327aa1575b2a97b977ccbc7b6c22a320fc3830a
