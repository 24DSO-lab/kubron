// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

// revisionedClusterStore adapts the legacy ClusterStore contract to the shared
// Desktop/File consistency boundary without changing the k8s package API.
type revisionedClusterStore struct {
	delegate k8s.ClusterStore
	coord    *revisioncoord.Coordinator
}

var _ k8s.ClusterStore = (*revisionedClusterStore)(nil)

func newRevisionedClusterStore(delegate k8s.ClusterStore, coord *revisioncoord.Coordinator) *revisionedClusterStore {
	if delegate == nil || coord == nil {
		return nil
	}
	return &revisionedClusterStore{delegate: delegate, coord: coord}
}

// The legacy ClusterStore reads cannot carry a caller context. Keep them compatible;
// security-sensitive readers use the context-aware methods below while holding Coord.
func (s *revisionedClusterStore) List() ([]k8s.ClusterMeta, error) {
	return s.delegate.List()
}

func (s *revisionedClusterStore) Get(id string) (*k8s.ClusterMeta, error) {
	return s.delegate.Get(id)
}

func (s *revisionedClusterStore) Kubeconfig(id string) ([]byte, error) {
	return s.delegate.Kubeconfig(id)
}

func (s *revisionedClusterStore) KubeconfigPath(id string) string {
	if pather, ok := s.delegate.(interface{ KubeconfigPath(string) string }); ok {
		return pather.KubeconfigPath(id)
	}
	return ""
}

// GetWithRevision reads trusted ownership metadata inside the shared consistency boundary.
func (s *revisionedClusterStore) GetWithRevision(ctx context.Context, id string) (*k8s.ClusterMeta, error) {
	if err := s.coord.RequireHeld(ctx); err != nil {
		return nil, err
	}
	return s.delegate.Get(id)
}

// ListWithRevision reads the cluster catalog inside the shared consistency boundary.
func (s *revisionedClusterStore) ListWithRevision(ctx context.Context) ([]k8s.ClusterMeta, error) {
	if err := s.coord.RequireHeld(ctx); err != nil {
		return nil, err
	}
	return s.delegate.List()
}

func (s *revisionedClusterStore) Save(meta *k8s.ClusterMeta, kubeconfig []byte) error {
	return s.coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		if _, err := s.coord.Advance(ctx); err != nil {
			return revisioncoord.ErrUnavailable
		}
		return s.delegate.Save(meta, kubeconfig)
	})
}

func (s *revisionedClusterStore) Delete(id string) error {
	return s.coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		if _, err := s.coord.Advance(ctx); err != nil {
			return revisioncoord.ErrUnavailable
		}
		return s.delegate.Delete(id)
	})
}
