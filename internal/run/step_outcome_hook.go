// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/store/filejournal"
)

// StepOutcomeHook prepares an additional durable state change for a terminal Step.
// The Run repository applies the returned change in the same journal transaction as the Step.
type StepOutcomeHook interface {
	PrepareStepOutcome(context.Context, Step, time.Time) (filejournal.Change, bool, error)
}

// StopStateReader is a read-only, revision-bound guard used at the dispatch boundary.
// Implementations must read under the caller's held revision fence.
type StopStateReader interface {
	IsStopped(context.Context, string, string, string, uint64) (bool, error)
}
