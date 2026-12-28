// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package phase6handoff

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

func TestProcessorFailureClassifiesUnknownAuditOutcomeAsUnavailable(t *testing.T) {
	err := processorFailure(trigger.ProcessorStageCreatePlan, audit.ErrOutcomeUnknown)
	failure, ok := err.(*trigger.ProcessorFailure)
	if !ok {
		t.Fatalf("processorFailure returned %T, want *trigger.ProcessorFailure", err)
	}
	if failure.Reason != trigger.ProcessorFailureUnavailable {
		t.Fatalf("unknown Critical Audit outcome classified as %q, want unavailable", failure.Reason)
	}
	if got, want := failure.Error(), "trigger: receipt processor failed at create_plan (unavailable)"; got != want {
		t.Fatalf("safe diagnostic = %q, want %q", got, want)
	}
}
