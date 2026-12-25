// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/target"
)

func scopedManifest() Manifest {
	m := validManifest()
	m.Version = 2
	m.BlastRadius = &BlastRadiusLimits{MaxClusters: 2, MaxTeams: 1, MaxTargets: 2, MaxTargetsPerTeam: 2}
	for i := range m.Slots {
		m.Slots[i].Target = &target.TargetIdentity{
			ClusterID: m.Slots[i].ClusterID, Group: "apps", Version: "v1",
			Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "web", UID: "uid",
		}
	}
	return m
}

func TestBlastRadiusAndTargetScope(t *testing.T) {
	for name, change := range map[string]func(*Manifest){
		"clusters": func(m *Manifest) { m.BlastRadius.MaxClusters = 1 },
		"teams": func(m *Manifest) {
			m.Slots[1].Owner.TeamID = "team-b"
			m.BlastRadius.MaxTeams = 1
		},
		"targets":          func(m *Manifest) { m.BlastRadius.MaxTargets = 1 },
		"targets per team": func(m *Manifest) { m.BlastRadius.MaxTargetsPerTeam = 1 },
		"missing limits":   func(m *Manifest) { m.BlastRadius = nil },
		"missing target":   func(m *Manifest) { m.Slots[0].Target = nil },
		"wrong cluster":    func(m *Manifest) { m.Slots[0].Target.ClusterID = "other" },
		"missing UID":      func(m *Manifest) { m.Slots[0].Target.UID = "" },
	} {
		t.Run(name, func(t *testing.T) {
			m := scopedManifest()
			if err := m.Validate(parentOwner()); err != nil {
				t.Fatal(err)
			}
			change(&m)
			if !errors.Is(m.Validate(parentOwner()), ErrInvalid) {
				t.Fatal("invalid impact accepted")
			}
		})
	}
}

func TestLegacyManifestReadableButCannotLaunch(t *testing.T) {
	now := time.Now().UTC()
	p, err := NewParent("parent", parentOwner(), "key", validManifest(), now)
	if err != nil {
		t.Fatal(err)
	}
	p.Lease, err = ClaimLease(p.Lease, "worker", now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = ReserveIntent(&p, "slot-a", p.Lease, now); !errors.Is(err, ErrFenced) {
		t.Fatalf("legacy launch: %v", err)
	}
}

func TestManifestCopiesAndBindsTargetIdentity(t *testing.T) {
	m := scopedManifest()
	p, err := NewParent("parent", parentOwner(), "key", m, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	m.Slots[0].Target.UID = "replacement"
	if p.Manifest.Slots[0].Target.UID == "replacement" || p.Validate() != nil {
		t.Fatal("caller mutated the persisted target")
	}
	p.Manifest.Slots[0].Target.UID = "replacement"
	if p.Validate() == nil {
		t.Fatal("modified target accepted with original digest")
	}
}

func TestReservationsCountUnlinkedAndBlockedChildren(t *testing.T) {
	now := time.Now().UTC()
	m := scopedManifest()
	m.Slots[1].Wave, m.Slots[1].DependsOn, m.Slots[1].Gate = 1, nil, ""
	p, err := NewParent("parent", parentOwner(), "key", m, now)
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
	if _, err = ReserveIntent(&p, "slot-b", p.Lease, now); !errors.Is(err, ErrFenced) {
		t.Fatalf("unlinked reservation bypassed team limit: %v", err)
	}
	p.Links = []ChildLink{{SlotID: "slot-a", RunID: "child", State: Blocked, UpdatedAt: now}}
	if _, err = ReserveIntent(&p, "slot-b", p.Lease, now); !errors.Is(err, ErrFenced) {
		t.Fatalf("blocked Run can resume and must retain capacity: %v", err)
	}
	p.Links[0].State = Unknown
	if _, err = ReserveIntent(&p, "slot-b", p.Lease, now); !errors.Is(err, ErrFenced) {
		t.Fatalf("unknown outcome bypassed limit: %v", err)
	}
	p.Links[0].State = Succeeded
	if _, err = ReserveIntent(&p, "slot-b", p.Lease, now); err != nil {
		t.Fatalf("completed child should release concurrency: %v", err)
	}
}

type gateRuns struct {
	run.RunReader
	child run.Run
	err   error
}

func (g gateRuns) GetRun(context.Context, run.OwnerScope, run.RunID) (run.Run, error) {
	return g.child, g.err
}

func TestVerifiedGateRequiresAuthoritativeEvidence(t *testing.T) {
	now := time.Now().UTC()
	p, err := NewParent("parent", parentOwner(), "key", scopedManifest(), now)
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ChildIdempotencyKey(p.Owner, p.ID, p.ManifestDigest, "slot-a")
	p.Intents = []ChildIntent{{SlotID: "slot-a", Key: key, ReservedAt: now}}
	p.Links = []ChildLink{{SlotID: "slot-a", RunID: "child", State: Succeeded, UpdatedAt: now}}
	// A stale cached success cannot open a gate when the durable Run is queued.
	child, err := gateChild(p.Manifest.Slots[0].Owner, key, now, run.RunQueued)
	if err != nil {
		t.Fatal(err)
	}
	g := VerifiedGates{Runs: gateRuns{child: child}}
	if allowed, err := g.Allows(context.Background(), p, p.Manifest.Slots[1]); err != nil || allowed {
		t.Fatalf("stale success opened gate: %v, %v", allowed, err)
	}
	child, err = gateChild(p.Manifest.Slots[0].Owner, key, now, run.RunUnknown)
	if err != nil {
		t.Fatal(err)
	}
	g.Runs = gateRuns{child: child}
	if allowed, err := g.Allows(context.Background(), p, p.Manifest.Slots[1]); err != nil || allowed {
		t.Fatalf("unknown outcome opened gate: %v, %v", allowed, err)
	}
	g.Runs = gateRuns{err: run.ErrUnavailable}
	if allowed, err := g.Allows(context.Background(), p, p.Manifest.Slots[1]); allowed || !errors.Is(err, run.ErrUnavailable) {
		t.Fatalf("unavailable evidence: %v, %v", allowed, err)
	}
	slot := p.Manifest.Slots[1]
	slot.Gate = "unrecognized"
	if allowed, err := g.Allows(context.Background(), p, slot); allowed || !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown gate: %v, %v", allowed, err)
	}
	child, err = gateChild(p.Manifest.Slots[0].Owner, key, now, run.RunSucceeded)
	if err != nil {
		t.Fatal(err)
	}
	g.Runs = gateRuns{child: child}
	if allowed, err := g.Allows(context.Background(), p, p.Manifest.Slots[1]); err != nil || !allowed {
		t.Fatalf("verified success: %v, %v", allowed, err)
	}
}

func gateChild(owner run.OwnerScope, key IdempotencyKey, now time.Time, state run.RunState) (run.Run, error) {
	d := run.Digest("sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	actor := plan.ActorRef{Kind: "user", ID: "user-a"}
	s := run.RunSnapshot{ID: "child", Owner: owner, PlanID: "plan-a", PlanDigest: d, PlanSchemaVersion: 1,
		Initiator: actor, Trigger: plan.Provenance{Initiator: actor, TriggerKind: "manual", CreatedAt: now},
		RequestedBy: actor, IdempotencyKey: run.IdempotencyKey(key), RequestDigest: d,
		RequestCanonicalizationVersion: 1, RequestDigestAlgorithm: run.DigestAlgorithm,
		State: state, Version: 1, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour),
		StepIDs: []run.StepID{"step"}, ManifestDigest: d}
	if state == run.RunSucceeded {
		s.FinishedAt, s.Succeeded = now, 1
	}
	return run.RestoreRun(s)
}
