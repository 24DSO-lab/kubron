// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

func TestLifecycleCancellationAndRecovery(t *testing.T) {
	now := time.Now().UTC()
	p, err := NewParent("parent", parentOwner(), "key", scopedManifest(), now)
	if err != nil {
		t.Fatal(err)
	}
	p.Lease, err = ClaimLease(p.Lease, "worker-a", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ReserveIntent(&p, "slot-a", p.Lease, now); err != nil {
		t.Fatal(err)
	}
	cancel := Cancellation{Actor: plan.ActorRef{Kind: "user", ID: "alice"}, AuditEventID: "audit-1", Reason: "user_requested", RequestedAt: now}
	if _, err = RequestCancellation(&p, cancel, now); err != nil || p.State != CancelRequested {
		t.Fatalf("cancel with unresolved intent: %s %v", p.State, err)
	}
	version := p.Version
	if changed, e := RequestCancellation(&p, cancel, now); e != nil || changed || p.Version != version {
		t.Fatalf("replay: %v %v", changed, e)
	}
	if _, err = ReserveIntent(&p, "slot-b", p.Lease, now); err == nil {
		t.Fatal("scheduled after cancellation")
	}
	old := p.Lease
	p.Lease, err = ClaimLease(p.Lease, "worker-b", now.Add(time.Minute), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = AbandonIntent(&p, "slot-a", old, now.Add(time.Minute)); err != ErrFenced {
		t.Fatalf("stale worker: %v", err)
	}
	if _, err = AbandonIntent(&p, "slot-a", p.Lease, now.Add(time.Minute)); err != nil || p.State != Cancelled {
		t.Fatalf("recovery: %s %v", p.State, err)
	}
	if p.Validate() != nil || !p.Intents[0].Abandoned {
		t.Fatal("invalid recovered snapshot")
	}
}

func TestLifecycleUnknownAndPartialNeverBecomeSuccess(t *testing.T) {
	now := time.Now().UTC()
	p, err := NewParent("parent", parentOwner(), "key", scopedManifest(), now)
	if err != nil {
		t.Fatal(err)
	}
	p.Manifest.Slots[1].DependsOn = nil
	p.ManifestDigest, _ = p.Manifest.Digest()
	p.RequestDigest, _ = parentRequestDigest(p.Owner, p.ManifestDigest)
	p.State = Running
	p.Links = []ChildLink{{SlotID: "slot-a", RunID: "a", State: Succeeded}, {SlotID: "slot-b", RunID: "b", State: Unknown}}
	if err = RecomputeAggregateState(&p); err != nil || p.State != Unknown {
		t.Fatalf("unknown: %s %v", p.State, err)
	}
	p.Cancellation = &Cancellation{Actor: plan.ActorRef{Kind: "user", ID: "alice"}, AuditEventID: "audit", Reason: "user_requested", RequestedAt: now}
	p.State = CancelRequested
	if err = RecomputeAggregateState(&p); err != nil || p.State != CancelRequested {
		t.Fatalf("cancel unknown: %s %v", p.State, err)
	}
	if _, err = SetChildState(&p, "slot-b", run.RunID("b"), Failed, now); err != nil || p.State != PartiallySucceeded {
		t.Fatalf("partial: %s %v", p.State, err)
	}
	if _, err = SetChildState(&p, "slot-b", run.RunID("b"), Succeeded, now); err != ErrFenced {
		t.Fatalf("terminal changed: %v", err)
	}
}

func TestLifecycleFailureGatesAndTransitions(t *testing.T) {
	now := time.Now().UTC()
	p, err := NewParent("parent", parentOwner(), "key", scopedManifest(), now)
	if err != nil {
		t.Fatal(err)
	}
	p.Links = []ChildLink{{SlotID: "slot-a", RunID: "a", State: Failed}}
	if err = RecomputeAggregateState(&p); err != nil || p.State != Failed {
		t.Fatalf("dependent failure: %s %v", p.State, err)
	}
	if CanTransition(Failed, Running) || CanTransition(Succeeded, Unknown) || CanTransition(CancelRequested, Succeeded) {
		t.Fatal("unsafe transition")
	}
	if _, err = RequestCancellation(&p, Cancellation{Actor: plan.ActorRef{Kind: "user", ID: "alice"}, AuditEventID: "a", Reason: "requested", RequestedAt: now}, now); err != ErrFenced {
		t.Fatalf("terminal cancel: %v", err)
	}
}

func TestSnapshotRejectsPrematureTerminalSuccess(t *testing.T) {
	now := time.Now().UTC()
	p, err := NewParent("parent", parentOwner(), "key", scopedManifest(), now)
	if err != nil {
		t.Fatal(err)
	}
	p.Lease, err = ClaimLease(p.Lease, "worker", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ReserveIntent(&p, "slot-a", p.Lease, now); err != nil {
		t.Fatal(err)
	}
	p.Links = []ChildLink{{SlotID: "slot-a", RunID: "child", State: Unknown, UpdatedAt: now}}
	p.State = Succeeded
	if p.Validate() == nil {
		t.Fatal("unknown child accepted as terminal success")
	}
}

func TestCancellationBeforeAndBetweenChildren(t *testing.T) {
	for _, tc := range []struct {
		links []ChildLink
		want  State
	}{
		{nil, Cancelled},
		{[]ChildLink{{SlotID: "slot-a", State: Running}}, CancelRequested},
		{[]ChildLink{{SlotID: "slot-a", State: Succeeded}}, PartiallySucceeded},
		{[]ChildLink{{SlotID: "slot-a", State: Cancelled}}, Cancelled},
		{[]ChildLink{{SlotID: "slot-a", State: Failed}}, Failed},
	} {
		got, err := AggregateState(tc.links, 2, true)
		if err != nil || got != tc.want {
			t.Fatalf("%v: %s %v", tc.links, got, err)
		}
	}
}
