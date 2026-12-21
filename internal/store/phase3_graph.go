// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import (
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
)

// phase3GraphStore composes Phase 3 repositories with the application's existing
// settings/authentication store without creating another persistence graph.
type phase3GraphStore struct {
	Store
	graph *phase3file.Store
}

// WithPhase3Graph returns a Store whose Phase 3 repositories are taken from graph.
// The wrapped Store continues to own unrelated application settings and legacy data.
func WithPhase3Graph(base Store, graph *phase3file.Store) Store {
	if base == nil || graph == nil || graph.Coord == nil ||
		graph.Target == nil || graph.Autonomy == nil || graph.Identity == nil ||
		graph.Authorization == nil || graph.Credentials == nil {
		return nil
	}
	return phase3GraphStore{Store: base, graph: graph}
}

// WithUnavailablePhase3Graph keeps unrelated application storage available while making
// Phase 3 repository access fail closed. It prevents fallback to independent file backends.
func WithUnavailablePhase3Graph(base Store) Store {
	if base == nil {
		return nil
	}
	return phase3GraphStore{Store: base}
}

// Phase3Graph exposes the already-open graph to store composition code.
func (s phase3GraphStore) Phase3Graph() *phase3file.Store { return s.graph }

// Clusters places cluster metadata writes on the same durable revision fence.
func (s phase3GraphStore) Clusters() k8s.ClusterStore {
	if s.graph == nil {
		return s.Store.Clusters()
	}
	return NewRevisionedClusterStore(s.Store.Clusters(), s.graph.Coord)
}

// BaseStore returns the wrapped application store for capabilities that predate Phase 3.
func (s phase3GraphStore) BaseStore() Store { return s.Store }
