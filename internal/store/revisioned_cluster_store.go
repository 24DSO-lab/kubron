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

// GetWithRevision reads cluster metadata only while the shared coordinator is held.
func (s *RevisionedClusterStore) GetWithRevision(ctx context.Context, id string) (*k8s.ClusterMeta, error) {
	if err := s.coord.RequireHeld(ctx); err != nil {
		return nil, err
	}
	return s.delegate.Get(id)
}

// ListWithRevision reads cluster metadata only while the shared coordinator is held.
func (s *RevisionedClusterStore) ListWithRevision(ctx context.Context) ([]k8s.ClusterMeta, error) {
	if err := s.coord.RequireHeld(ctx); err != nil {
		return nil, err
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
