// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/audit"
)

// GetIntent preserves the optional reconciliation contract when the recording
// adapter wraps a CriticalRecorder. Embedding CriticalRecorder alone does not
// promote methods from the separate CriticalIntentReader interface.
func (r *d3RecordingAudit) GetIntent(ctx context.Context, orgID, eventID string) (audit.CriticalIntent, error) {
	if r == nil || r.CriticalRecorder == nil {
		return audit.CriticalIntent{}, audit.ErrOutcomeUnknown
	}
	reader, ok := r.CriticalRecorder.(audit.CriticalIntentReader)
	if !ok {
		return audit.CriticalIntent{}, audit.ErrOutcomeUnknown
	}
	return reader.GetIntent(ctx, orgID, eventID)
}

var _ audit.CriticalIntentReader = (*d3RecordingAudit)(nil)
