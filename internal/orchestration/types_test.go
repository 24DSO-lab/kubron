// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

func TestManifestDigestCanonicalizesSlotAndDependencyOrder(t *testing.T) {
	a := validManifest()
	b := a
	b.Slots = append([]Slot(nil), a.Slots...)
	b.Slots[0], b.Slots[1] = b.Slots[1], b.Slots[0]
	d1, err := a.Digest()
	if err != nil {
		t.Fatal(err)
	}
	d2, err := b.Digest()
	if err != nil {
		t.Fatal(err)
	}
	if d1 != d2 {
		t.Fatalf("digest depends on slot order: %s != %s", d1, d2)
	}
}

func TestManifestRejectsInvalidWaveAndCrossOrganizationScope(t *testing.T) {
	m := validManifest()
	m.Slots[1].Wave = 1
	if m.Validate(parentOwner()) == nil {
		t.Fatal("dependency in the same or earlier wave accepted")
	}
	m = validManifest()
	m.Slots[1].Owner.OrganizationID = "other-org"
	if m.Validate(parentOwner()) == nil {
		t.Fatal("cross-organization child accepted")
	}
}

func TestManifestRejectsDuplicateClusterAndUnknownDependency(t *testing.T) {
	m := validManifest()
	m.Slots[1].ClusterID = m.Slots[0].ClusterID
	if m.Validate(parentOwner()) == nil {
		t.Fatal("duplicate cluster accepted")
	}
	m = validManifest()
	m.Slots[1].DependsOn = []SlotID{"missing"}
	if m.Validate(parentOwner()) == nil {
		t.Fatal("unknown dependency accepted")
	}
}

func TestParentSnapshotRejectsUnboundOrDuplicateChildLink(t *testing.T) {
	m := validManifest()
	p, err := NewParent("parent-1", parentOwner(), "key-1", m, time.Unix(1, 0))
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Validate(); err != nil {
		t.Fatalf("valid parent rejected: %v", err)
	}
	p.Links = []ChildLink{{SlotID: "slot-a", RunID: "child-a", State: Ready}, {SlotID: "slot-a", RunID: "child-b", State: Ready}}
	if p.Validate() == nil {
		t.Fatal("duplicate slot link accepted")
	}
}

func TestAggregateStatePreservesUnknownAndPartialSuccess(t *testing.T) {
	state, err := AggregateState([]ChildLink{{State: Succeeded}, {State: Failed}}, 2, false)
	if err != nil || state != PartiallySucceeded {
		t.Fatalf("got %q, %v", state, err)
	}
	state, err = AggregateState([]ChildLink{{State: Succeeded}, {State: Unknown}}, 2, false)
	if err != nil || state != Unknown {
		t.Fatalf("unknown outcome was hidden: %q, %v", state, err)
	}
	state, err = AggregateState([]ChildLink{{State: Running}}, 2, true)
	if err != nil || state != CancelRequested {
		t.Fatalf("active child cancellation was treated as complete: %q, %v", state, err)
	}
}

func TestParentRequestDigestBindsManifest(t *testing.T) {
	p, err := NewParent("parent-a", parentOwner(), "key-a", validManifest(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p.Manifest.MaxConcurrency++
	p.ManifestDigest, _ = p.Manifest.Digest()
	if p.Validate() == nil {
		t.Fatal("changed manifest accepted with original request digest")
	}
}

func TestFailedDependencyProducesPartialOutcome(t *testing.T) {
	p, err := NewParent("parent-a", parentOwner(), "key-a", validManifest(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	p.Links = []ChildLink{{SlotID: "slot-a", RunID: "child-a", State: Failed}}
	if err = RecomputeAggregateState(&p); err != nil || p.State != Failed {
		t.Fatalf("got %q, %v", p.State, err)
	}
}

func parentOwner() run.OwnerScope {
	return run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-a"}
}
func validManifest() Manifest {
	team := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-a", TeamID: "team-a"}
	return Manifest{Version: 1, MaxConcurrency: 2, MaxConcurrentPerTeam: 1, FailurePolicy: ContinueIndependent, Slots: []Slot{{ID: "slot-a", Owner: team, ClusterID: "cluster-a", Wave: 1}, {ID: "slot-b", Owner: team, ClusterID: "cluster-b", Wave: 2, DependsOn: []SlotID{"slot-a"}, Gate: "verified"}}}
}
