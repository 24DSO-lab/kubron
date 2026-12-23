// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

func TestAutonomousEvidenceCompositionRequiresEveryTrustedProvider(t *testing.T) {
	if _, err := NewPostgresAutonomousEvidenceSource(PostgresAutonomousEvidenceDeps{}); !errors.Is(err, run.ErrUnavailable) {
		t.Fatalf("evidence source without trusted providers returned %v", err)
	}
	if _, err := NewPlanBoundActionPreconditions(nil, nil); !errors.Is(err, trigger.ErrUnavailable) {
		t.Fatalf("Action preconditions without a provider returned %v", err)
	}
}
