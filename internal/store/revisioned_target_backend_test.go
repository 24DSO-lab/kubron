// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"testing"

	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/target"
)

type snapshotOwnerResolverStub struct {
	coord *revisioncoord.Coordinator
	owner map[string]target.ClusterOwner
	err   error
}

func (s snapshotOwnerResolverStub) ResolveClusterOwner(ctx context.Context, clusterID string) (target.ClusterOwner, error) {
	if !s.coord.Held(ctx) {
		return target.ClusterOwner{}, target.ErrUnavailable
	}
	if s.err != nil {
		return target.ClusterOwner{}, s.err
	}
	owner, ok := s.owner[clusterID]
	if !ok {
		return target.ClusterOwner{}, target.ErrNotFound
	}
	return owner, nil
}

type snapshotPublishBackendStub struct {
	target.Backend
	coord      *revisioncoord.Coordinator
	groupOwner target.OwnerScope
	published  bool
	snapshot   target.TargetSnapshot
}

func (s *snapshotPublishBackendStub) PublishSnapshot(ctx context.Context, snapshot target.TargetSnapshot) (target.TargetSnapshot, error) {
	if !s.coord.Held(ctx) {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	s.published = true
	s.snapshot = snapshot
	return snapshot, nil
}

func (s *snapshotPublishBackendStub) GroupOwner(context.Context, string) (target.OwnerScope, error) {
	return s.groupOwner, nil
}

func TestRevisionedTargetBackendPreservesGroupOwnerCapability(t *testing.T) {
	owner := target.OrganizationOwner("org-1")
	delegate := &snapshotPublishBackendStub{groupOwner: owner}
	backend := &revisionedTargetBackend{Backend: delegate}
	got, err := backend.GroupOwner(context.Background(), "group-1")
	if err != nil {
		t.Fatalf("GroupOwner: %v", err)
	}
	if !got.Equal(owner) {
		t.Fatalf("GroupOwner = %+v, want %+v", got, owner)
	}
}

func TestRevisionedTargetBackendRevalidatesOwnershipUnderFence(t *testing.T) {
	coord := revisioncoord.New()
	owner := target.OrganizationOwner("org-1")
	delegate := &snapshotPublishBackendStub{coord: coord}
	backend := &revisionedTargetBackend{
		Backend: delegate,
		coord:   coord,
		owners: snapshotOwnerResolverStub{
			coord: coord,
			owner: map[string]target.ClusterOwner{"cluster-1": {OrgID: "org-1"}},
		},
	}
	snapshot := target.TargetSnapshot{
		ID: "snapshot-1", Owner: owner,
		Owners: []target.OwnerObservation{{ClusterID: "cluster-1", Owner: owner}},
	}

	got, err := backend.PublishSnapshot(context.Background(), snapshot)
	if err != nil {
		t.Fatalf("PublishSnapshot: %v", err)
	}
	if !delegate.published || got.ID != snapshot.ID || delegate.snapshot.ID != snapshot.ID {
		t.Fatal("snapshot was not published through the delegate under the shared fence")
	}
}

func TestRevisionedTargetBackendRejectsOwnershipChangeBeforePublish(t *testing.T) {
	coord := revisioncoord.New()
	owner := target.OrganizationOwner("org-1")
	delegate := &snapshotPublishBackendStub{coord: coord}
	backend := &revisionedTargetBackend{
		Backend: delegate,
		coord:   coord,
		owners: snapshotOwnerResolverStub{
			coord: coord,
			owner: map[string]target.ClusterOwner{"cluster-1": {OrgID: "org-2"}},
		},
	}
	snapshot := target.TargetSnapshot{
		ID: "snapshot-1", Owner: owner,
		Owners: []target.OwnerObservation{{ClusterID: "cluster-1", Owner: owner}},
	}

	if _, err := backend.PublishSnapshot(context.Background(), snapshot); err != target.ErrConflict {
		t.Fatalf("PublishSnapshot error = %v, want target conflict", err)
	}
	if delegate.published {
		t.Fatal("snapshot was published after cluster ownership changed")
	}
}

func TestRevisionedTargetBackendFailsClosedWhenOwnershipIsUnavailable(t *testing.T) {
	coord := revisioncoord.New()
	owner := target.OrganizationOwner("org-1")
	delegate := &snapshotPublishBackendStub{coord: coord}
	backend := &revisionedTargetBackend{
		Backend: delegate,
		coord:   coord,
		owners:  snapshotOwnerResolverStub{coord: coord, err: target.ErrUnavailable},
	}
	snapshot := target.TargetSnapshot{
		ID: "snapshot-1", Owner: owner,
		Owners: []target.OwnerObservation{{ClusterID: "cluster-1", Owner: owner}},
	}

	if _, err := backend.PublishSnapshot(context.Background(), snapshot); err != target.ErrUnavailable {
		t.Fatalf("PublishSnapshot error = %v, want unavailable", err)
	}
	if delegate.published {
		t.Fatal("snapshot was published without trusted ownership")
	}
}
