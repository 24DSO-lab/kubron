// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

// RevisionedClusterStore adapts the legacy cluster catalog to a shared revision fence.
type RevisionedClusterStore struct {
	delegate k8s.ClusterStore
	coord    *revisioncoord.Coordinator
}

var _ k8s.ClusterStore = (*RevisionedClusterStore)(nil)

// NewRevisionedClusterStore creates a revision-fenced cluster catalog. It returns nil for missing dependencies.
func NewRevisionedClusterStore(delegate k8s.ClusterStore, coord *revisioncoord.Coordinator) *RevisionedClusterStore {
	if delegate == nil || coord == nil {
		return nil
	}
	return &RevisionedClusterStore{delegate: delegate, coord: coord}
}

func (s *RevisionedClusterStore) List() ([]k8s.ClusterMeta, error) {
	return s.delegate.List()
}

func (s *RevisionedClusterStore) Get(id string) (*k8s.ClusterMeta, error) {
	return s.delegate.Get(id)
}

func (s *RevisionedClusterStore) Kubeconfig(id string) ([]byte, error) {
	return s.delegate.Kubeconfig(id)
}

func (s *RevisionedClusterStore) KubeconfigPath(id string) string {
	if pather, ok := s.delegate.(interface{ KubeconfigPath(string) string }); ok {
		return pather.KubeconfigPath(id)
	}
	return ""
}

// GetWithRevision reads cluster metadata and its shared catalog fence under the same held coordinator.
func (s *RevisionedClusterStore) GetWithRevision(ctx context.Context, id string) (*k8s.ClusterMeta, error) {
	meta, _, err := s.GetWithFence(ctx, id)
	return meta, err
}

// GetWithFence returns the current metadata and exact shared catalog fence while the caller holds the
// per-store coordinator. Every writer must use this adapter for Save/Delete.
func (s *RevisionedClusterStore) GetWithFence(ctx context.Context, id string) (*k8s.ClusterMeta, uint64, error) {
	if s == nil || s.coord == nil || s.coord.RequireHeld(ctx) != nil {
		return nil, 0, revisioncoord.ErrUnavailable
	}
	meta, err := s.delegate.Get(id)
	if err != nil {
		return nil, 0, err
	}
	revision, err := s.coord.Current(ctx)
	if err != nil || revision == 0 {
		return nil, 0, revisioncoord.ErrUnavailable
	}
	return meta, revision, nil
}

// ListWithRevision reads cluster metadata only while the shared coordinator is held.
func (s *RevisionedClusterStore) ListWithRevision(ctx context.Context) ([]k8s.ClusterMeta, error) {
	if s == nil || s.coord == nil || s.coord.RequireHeld(ctx) != nil {
		return nil, revisioncoord.ErrUnavailable
	}
	return s.delegate.List()
}

func (s *RevisionedClusterStore) Save(meta *k8s.ClusterMeta, kubeconfig []byte) error {
	return s.coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		if _, err := s.coord.Advance(ctx); err != nil {
			return revisioncoord.ErrUnavailable
		}
		return s.delegate.Save(meta, kubeconfig)
	})
}

func (s *RevisionedClusterStore) Delete(id string) error {
	return s.coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		if _, err := s.coord.Advance(ctx); err != nil {
			return revisioncoord.ErrUnavailable
		}
		return s.delegate.Delete(id)
	})
}
