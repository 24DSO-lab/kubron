// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
)

func TestUnavailablePhase3GraphDoesNotOpenIndependentRepositories(t *testing.T) {
	st := WithUnavailablePhase3Graph(NewFile(t.TempDir()))
	if st == nil {
		t.Fatal("unavailable graph wrapper is nil")
	}
	if _, err := OpenTargetBackend(st); err == nil {
		t.Fatal("Target backend must fail closed instead of opening a second file backend")
	}
	if _, err := openAutonomyRepos(st); err == nil {
		t.Fatal("Autonomy repositories must fail closed instead of opening a second file backend")
	}
	if _, ok := phase2Dir(st); !ok {
		t.Fatal("base application store must remain available for unrelated persistence")
	}
}

func TestPhase3GraphUsesOneOpenedRepositorySet(t *testing.T) {
	dir := t.TempDir()
	graph, err := phase3file.OpenRepositories(dir, credential.NewSealer(nil))
	if err != nil {
		t.Fatalf("open Phase 3 graph: %v", err)
	}
	t.Cleanup(func() { _ = graph.Close() })
	st := WithPhase3Graph(NewFile(dir), graph)
	if st == nil {
		t.Fatal("composed store is nil")
	}

	targetBackend, err := OpenTargetBackend(st)
	if err != nil {
		t.Fatalf("open Target backend: %v", err)
	}
	revisionedTarget, ok := targetBackend.(*revisionedTargetBackend)
	if !ok {
		t.Fatal("Target service did not receive the revisioned graph adapter")
	}
	if revisionedTarget.Backend != graph.Target || revisionedTarget.coord != graph.Coord || revisionedTarget.owners == nil {
		t.Fatal("Target adapter is not wired to the graph-owned repository, coordinator, and ownership resolver")
	}
	autonomyRepos, err := openAutonomyRepos(st)
	if err != nil {
		t.Fatalf("open Autonomy repositories: %v", err)
	}
	if autonomyRepos != graph.Autonomy {
		t.Fatal("Autonomy service did not receive the graph-owned repositories")
	}
	clusters, ok := st.Clusters().(*RevisionedClusterStore)
	if !ok {
		t.Fatal("cluster catalog is not revisioned")
	}
	if clusters.coord != graph.Coord {
		t.Fatal("cluster catalog does not share the graph coordinator")
	}
	if got, ok := phase2Dir(st); !ok || got != dir {
		t.Fatalf("base store directory = %q, %v; want %q, true", got, ok, dir)
	}
}
