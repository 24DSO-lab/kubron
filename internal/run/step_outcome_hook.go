// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import "context"

// StopStateReader is a read-only, revision-bound guard used at the dispatch boundary.
// Implementations must read under the caller's held revision fence.
type StopStateReader interface {
	IsStopped(context.Context, string, string, string, uint64) (bool, error)
}
