// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/trigger"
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


// d3CapturingReceiptProcessor is test-only: it keeps the underlying typed failure
// available to assertions without changing the production Worker redaction contract.
type d3CapturingReceiptProcessor struct {
	inner trigger.ReceiptProcessor
	cause error
}

func (p *d3CapturingReceiptProcessor) ProcessReceipt(ctx context.Context, processing trigger.ProcessingContext) (trigger.Handoff, error) {
	handoff, err := p.inner.ProcessReceipt(ctx, processing)
	if err != nil {
		var failure *trigger.ProcessorFailure
		if errors.As(err, &failure) && failure != nil {
			p.cause = failure.Cause
		}
	}
	return handoff, err
}

func d3TickWithCause(worker *trigger.Worker) (int, error) {
	capture := &d3CapturingReceiptProcessor{inner: worker.Processor}
	worker.Processor = capture
	processed, err := worker.Tick(context.Background())
	if err != nil && capture.cause != nil {
		return processed, fmt.Errorf("%w (test-only processor cause: %v)", err, capture.cause)
	}
	return processed, err
}
