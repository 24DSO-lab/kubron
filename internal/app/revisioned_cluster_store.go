// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/store"
)

// Keep the application-local name for tests and existing composition code while
// sharing the single adapter implementation owned by the store package.
type revisionedClusterStore = store.RevisionedClusterStore

func newRevisionedClusterStore(delegate k8s.ClusterStore, coord *revisioncoord.Coordinator) *revisionedClusterStore {
	return store.NewRevisionedClusterStore(delegate, coord)
}
