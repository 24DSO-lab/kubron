// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

type phase3ClusterStoreStub struct {
	meta    *k8s.ClusterMeta
	saveErr error
}

func (s *phase3ClusterStoreStub) List() ([]k8s.ClusterMeta, error) {
	if s.meta == nil {
		return nil, nil
	}
	return []k8s.ClusterMeta{*s.meta}, nil
}

func (s *phase3ClusterStoreStub) Get(string) (*k8s.ClusterMeta, error) {
	if s.meta == nil {
		return nil, errors.New("not found")
	}
	meta := *s.meta
	return &meta, nil
}

func (*phase3ClusterStoreStub) Kubeconfig(string) ([]byte, error) { return nil, nil }
func (*phase3ClusterStoreStub) KubeconfigPath(string) string      { return "" }

func (s *phase3ClusterStoreStub) Save(meta *k8s.ClusterMeta, _ []byte) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	copyMeta := *meta
	s.meta = &copyMeta
	return nil
}

func (s *phase3ClusterStoreStub) Delete(string) error {
	s.meta = nil
	return nil
}

func TestRevisionedClusterStoreRequiresHeldCoordinatorForTrustedReads(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	delegate := &phase3ClusterStoreStub{meta: &k8s.ClusterMeta{ID: "cluster-1"}}
	clusters := NewRevisionedClusterStore(delegate, coord)
	if _, err := clusters.GetWithRevision(context.Background(), "cluster-1"); err == nil {
		t.Fatal("GetWithRevision without coordinator must fail")
	}
	if err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		got, err := clusters.GetWithRevision(ctx, "cluster-1")
		if err != nil {
			return err
		}
		if got == nil || got.ID != "cluster-1" {
			t.Fatalf("GetWithRevision = %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("GetWithRevision under coordinator: %v", err)
	}
}

func TestRevisionedClusterStoreAdvancesFenceForWrites(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clusters := NewRevisionedClusterStore(&phase3ClusterStoreStub{}, coord)
	meta := &k8s.ClusterMeta{ID: "cluster-1"}
	if err := clusters.Save(meta, nil); err != nil {
		t.Fatal(err)
	}
	if err := clusters.Delete(meta.ID); err != nil {
		t.Fatal(err)
	}
	if err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		got, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		if got != 3 {
			t.Fatalf("revision = %d, want 3", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRevisionedClusterStoreReturnsMetadataAndFenceTogether(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	delegate := &phase3ClusterStoreStub{meta: &k8s.ClusterMeta{ID: "cluster-1", TeamID: "team-1"}}
	clusters := NewRevisionedClusterStore(delegate, coord)
	if _, _, err := clusters.GetWithFence(context.Background(), "cluster-1"); err == nil {
		t.Fatal("GetWithFence without coordinator must fail")
	}
	if err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		meta, revision, err := clusters.GetWithFence(ctx, "cluster-1")
		if err != nil {
			return err
		}
		if meta == nil || meta.TeamID != "team-1" || revision == 0 {
			t.Fatalf("metadata/fence = %+v/%d", meta, revision)
		}
		return nil
	}); err != nil {
		t.Fatalf("GetWithFence under coordinator: %v", err)
	}
}

func TestRevisionedClusterStoreAdvancesFenceBeforeFailedWrite(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clusters := NewRevisionedClusterStore(&phase3ClusterStoreStub{saveErr: errors.New("disk full")}, coord)
	if err := clusters.Save(&k8s.ClusterMeta{ID: "cluster-1"}, nil); err == nil {
		t.Fatal("Save must propagate delegate error")
	}
	if err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		got, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		if got != 2 {
			t.Fatalf("revision = %d, want 2", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
