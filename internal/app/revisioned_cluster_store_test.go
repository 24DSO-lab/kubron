// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

type clusterStoreStub struct {
	meta       *k8s.ClusterMeta
	kubeconfig []byte
	saveErr    error
}

func (s *clusterStoreStub) List() ([]k8s.ClusterMeta, error) {
	if s.meta == nil {
		return nil, nil
	}
	return []k8s.ClusterMeta{*s.meta}, nil
}

func (s *clusterStoreStub) Get(string) (*k8s.ClusterMeta, error) {
	if s.meta == nil {
		return nil, errors.New("not found")
	}
	meta := *s.meta
	return &meta, nil
}

func (s *clusterStoreStub) Kubeconfig(string) ([]byte, error) {
	if s.kubeconfig == nil {
		return nil, errors.New("not found")
	}
	return append([]byte(nil), s.kubeconfig...), nil
}

func (s *clusterStoreStub) KubeconfigPath(string) string { return "/tmp/cluster.kubeconfig" }

func (s *clusterStoreStub) Save(meta *k8s.ClusterMeta, kubeconfig []byte) error {
	if s.saveErr != nil {
		return s.saveErr
	}
	copyMeta := *meta
	s.meta = &copyMeta
	if kubeconfig != nil {
		s.kubeconfig = append([]byte(nil), kubeconfig...)
	}
	return nil
}

func (s *clusterStoreStub) Delete(string) error {
	s.meta, s.kubeconfig = nil, nil
	return nil
}

func TestRevisionedClusterStoreUsesSharedFence(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	delegate := &clusterStoreStub{}
	store := newRevisionedClusterStore(delegate, coord)
	if store == nil {
		t.Fatal("adapter was not constructed")
	}

	meta := &k8s.ClusterMeta{ID: "cluster-1", DisplayName: "test"}
	if err := store.Save(meta, []byte("kubeconfig")); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if got, err := store.Get(meta.ID); err != nil || got.DisplayName != "test" {
		t.Fatalf("Get: %+v, %v", got, err)
	}
	if path := store.KubeconfigPath(meta.ID); path != "/tmp/cluster.kubeconfig" {
		t.Fatalf("KubeconfigPath = %q", path)
	}
	if _, err := store.GetWithRevision(context.Background(), meta.ID); err == nil {
		t.Fatal("trusted ownership read without the shared boundary must fail")
	}
	if err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		got, err := store.GetWithRevision(ctx, meta.ID)
		if err != nil {
			return err
		}
		if got == nil || got.ID != meta.ID {
			t.Fatalf("GetWithRevision = %+v", got)
		}
		return nil
	}); err != nil {
		t.Fatalf("GetWithRevision under coordinator: %v", err)
	}
	if err := store.Delete(meta.ID); err != nil {
		t.Fatalf("Delete: %v", err)
	}

	if err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		got, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		if got != 3 {
			t.Fatalf("fence revision = %d, want 3 (initial epoch + Save + Delete)", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestRevisionedClusterStoreAdvancesFenceBeforeFailedWrite(t *testing.T) {
	coord, err := revisioncoord.OpenFile(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	store := newRevisionedClusterStore(&clusterStoreStub{saveErr: errors.New("disk full")}, coord)
	if err := store.Save(&k8s.ClusterMeta{ID: "cluster-1"}, nil); err == nil {
		t.Fatal("Save must propagate delegate failure")
	}
	if err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		got, err := coord.Current(ctx)
		if err != nil {
			return err
		}
		if got != 2 {
			t.Fatalf("fence revision = %d, want 2 after attempted mutation", got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
