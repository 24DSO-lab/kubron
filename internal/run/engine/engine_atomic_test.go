// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/plan"
)

// fakeAtomic models the single atomic boundary on top of memoryRepository.
type fakeAtomic struct {
	repo        *memoryRepository
	calls       int
	commitFirst bool // the boundary commits, whatever is returned
	kind        AtomicBoundaryKind
	err         error
	last        AtomicDispatchRequest
}

func (f *fakeAtomic) CommitDispatch(_ context.Context, r AtomicDispatchRequest) (AtomicDispatchResult, error) {
	f.calls++
	f.last = r
	if f.commitFirst {
		f.repo.step.State = StepExecuting
		f.repo.step.Version++
		f.repo.step.DispatchStarted = true
		f.repo.dispatches++
	}
	if f.err != nil {
		return AtomicDispatchResult{}, f.err
	}
	return AtomicDispatchResult{Kind: f.kind, Step: f.repo.step}, nil
}

type fakeTrust struct {
	err   error
	calls int
}

func (f *fakeTrust) ResolveDispatchTrust(context.Context, Claim, Step, Attempt) (DispatchTrust, error) {
	f.calls++
	return DispatchTrust{Autonomous: true}, f.err
}

func atomicFixture(t *testing.T, a *fakeAtomic) *fixture {
	t.Helper()
	f := newFixture(t)
	a.repo = f.repo
	f.engine.deps.Atomic = a
	f.engine.deps.Trust = &fakeTrust{}
	return f
}

func TestEngineAtomicFreshBoundaryInvokesRunnerExactlyOnce(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	f := atomicFixture(t, a)
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if err != nil || !result.Dispatched {
		t.Fatalf("fresh boundary must dispatch: %+v %v", result, err)
	}
	if f.runner.invocations != 1 || a.calls != 1 {
		t.Fatalf("invocations=%d boundary calls=%d", f.runner.invocations, a.calls)
	}
	if a.last.CommandID == "" || a.last.AttemptID == "" || a.last.IntentAuditEventID == "" || a.last.PlanDigest != f.committed.Digest {
		t.Fatalf("boundary request lacks stable identifiers: %+v", a.last)
	}
}

func TestEngineAtomicReplayNeverInvokesRunner(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryReplay}
	f := atomicFixture(t, a)
	result, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrUnknown) || !result.Unknown {
		t.Fatalf("replay must retain Unknown: %+v %v", result, err)
	}
	if f.runner.invocations != 0 || f.repo.step.State != StepUnknown {
		t.Fatalf("replayed boundary re-invoked the Runner or lost Unknown: invocations=%d state=%s", f.runner.invocations, f.repo.step.State)
	}
}

func TestEngineAtomicDenialBlocksWithoutInvocation(t *testing.T) {
	a := &fakeAtomic{err: ErrBlocked}
	f := atomicFixture(t, a)
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || f.runner.invocations != 0 || f.repo.step.State != StepBlocked || f.repo.dispatches != 0 {
		t.Fatalf("denied boundary: err=%v invocations=%d state=%s", err, f.runner.invocations, f.repo.step.State)
	}
}

func TestEngineAtomicTrustFailureBlocksBeforeBoundary(t *testing.T) {
	a := &fakeAtomic{commitFirst: true, kind: AtomicBoundaryFresh}
	f := atomicFixture(t, a)
	f.engine.deps.Trust = &fakeTrust{err: errors.New("facts unavailable")}
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || a.calls != 0 || f.runner.invocations != 0 {
		t.Fatalf("trust failure must deny before the boundary: err=%v calls=%d invocations=%d", err, a.calls, f.runner.invocations)
	}
}

func TestEngineAtomicAmbiguousCommitNeverInvokesOrRetries(t *testing.T) {
	for _, committed := range []bool{false, true} {
		a := &fakeAtomic{commitFirst: committed, err: ErrUnknown}
		f := atomicFixture(t, a)
		result, err := f.engine.ExecuteNext(context.Background(), f.request)
		if !errors.Is(err, ErrUnknown) || !result.Unknown {
			t.Fatalf("committed=%v: ambiguous commit must be Unknown: %+v %v", committed, result, err)
		}
		if f.runner.invocations != 0 || a.calls != 1 {
			t.Fatalf("committed=%v: invocations=%d boundary calls=%d (no blind retry)", committed, f.runner.invocations, a.calls)
		}
		if committed && f.repo.step.State != StepUnknown {
			t.Fatalf("committed boundary with lost response must be retained Unknown, got %s", f.repo.step.State)
		}
	}
}

func TestEngineAtomicCancellationWinsWithoutInvocation(t *testing.T) {
	a := &fakeAtomic{err: ErrCancelled}
	f := atomicFixture(t, a)
	_, err := f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrCancelled) || f.runner.invocations != 0 {
		t.Fatalf("cancel: err=%v invocations=%d", err, f.runner.invocations)
	}
}

func TestEngineRequiresAtomicBoundaryAndTrustTogether(t *testing.T) {
	f := newFixture(t)
	d := f.engine.deps
	d.Atomic = &fakeAtomic{repo: f.repo}
	d.Trust = nil
	if _, err := New(d); !errors.Is(err, ErrIntegrity) {
		t.Fatalf("Atomic without Trust must be rejected: %v", err)
	}
}

func TestEngineAutonomousPlanWithoutAtomicBoundaryIsBlocked(t *testing.T) {
	f := newFixture(t)
	p := f.repo.plan
	p.Payload.Provenance.TriggerKind = "autonomous"
	digest, err := plan.PayloadDigest(p.Payload)
	if err != nil {
		t.Fatal(err)
	}
	p.Digest = digest
	if err := p.Validate(); err != nil {
		t.Skipf("autonomous provenance is not yet a valid Plan shape (slice 3): %v", err)
	}
	f.repo.plan, f.repo.run.PlanDigest = p, digest
	f.engine.deps.Plans = memoryPlans{plan: p}
	_, err = f.engine.ExecuteNext(context.Background(), f.request)
	if !errors.Is(err, ErrBlocked) || f.runner.invocations != 0 || f.repo.dispatches != 0 || f.repo.step.State != StepBlocked {
		t.Fatalf("autonomous Plan crossed the legacy boundary: err=%v invocations=%d state=%s", err, f.runner.invocations, f.repo.step.State)
	}
}
