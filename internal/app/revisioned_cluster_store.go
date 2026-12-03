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

func (s *revisionedClusterStore) List() ([]k8s.ClusterMeta, error) {
	var clusters []k8s.ClusterMeta
	err := s.coord.WithExclusive(context.Background(), func(context.Context) error {
		var err error
		clusters, err = s.delegate.List()
		return err
	})
	return clusters, err
}

func (s *revisionedClusterStore) Get(id string) (*k8s.ClusterMeta, error) {
	var meta *k8s.ClusterMeta
	err := s.coord.WithExclusive(context.Background(), func(context.Context) error {
		var err error
		meta, err = s.delegate.Get(id)
		return err
	})
	return meta, err
}

func (s *revisionedClusterStore) Kubeconfig(id string) ([]byte, error) {
	var data []byte
	err := s.coord.WithExclusive(context.Background(), func(context.Context) error {
		var err error
		data, err = s.delegate.Kubeconfig(id)
		return err
	})
	return data, err
}

func (s *revisionedClusterStore) KubeconfigPath(id string) string {
	var path string
	_ = s.coord.WithExclusive(context.Background(), func(context.Context) error {
		if pather, ok := s.delegate.(interface{ KubeconfigPath(string) string }); ok {
			path = pather.KubeconfigPath(id)
		}
		return nil
	})
	return path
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
