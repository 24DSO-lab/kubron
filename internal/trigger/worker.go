// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"time"

	"github.com/24DSO-lab/kubron/internal/identity"
)

// Handoff is the durable result that the receipt may record. The processor is expected
// to call only the frozen Autonomous Plan and Run application services; it must never
// dispatch an Action or invoke the Runner.
type Handoff struct {
	PlanID     string
	PlanDigest string
	RunID      string
}

// ProcessorStage is a bounded diagnostic category for the durable receipt handoff.
type ProcessorStage string

const (
	// ProcessorStageVerifyProcessing identifies receipt/source/processor verification failures.
	ProcessorStageVerifyProcessing ProcessorStage = "verify_processing"
	// ProcessorStageCreatePlan identifies Autonomous Plan creation failures.
	ProcessorStageCreatePlan ProcessorStage = "create_plan"
	// ProcessorStageCreateRun identifies Autonomous Run creation failures.
	ProcessorStageCreateRun ProcessorStage = "create_run"
)

// ProcessorFailureReason is a bounded, non-sensitive failure classification.
type ProcessorFailureReason string

const (
	// ProcessorFailureUnknown means the cause did not match a known domain sentinel.
	ProcessorFailureUnknown ProcessorFailureReason = "unknown"
	// ProcessorFailureConflict means an authoritative revision or idempotency conflict occurred.
	ProcessorFailureConflict ProcessorFailureReason = "conflict"
	// ProcessorFailureUnavailable means a required dependency or durable store was unavailable.
	ProcessorFailureUnavailable ProcessorFailureReason = "unavailable"
	// ProcessorFailureForbidden means an authorization or policy check denied the operation.
	ProcessorFailureForbidden ProcessorFailureReason = "forbidden"
	// ProcessorFailureInvalid means the request or evidence was invalid.
	ProcessorFailureInvalid ProcessorFailureReason = "invalid"
)

// ProcessorFailure preserves an internal cause for errors.Is while exposing only a safe stage and reason.
// The Worker deliberately does not render Cause, because adapter and credential errors can be sensitive.
type ProcessorFailure struct {
	Stage      ProcessorStage
	Reason     ProcessorFailureReason
	ReasonCode string
	CauseType  string
	Cause      error
}

func (e *ProcessorFailure) Error() string {
	if e == nil {
		return "trigger: receipt processor failed"
	}
	stage := "trigger: receipt processor failed"
	switch e.Stage {
	case ProcessorStageVerifyProcessing, ProcessorStageCreatePlan, ProcessorStageCreateRun:
		stage += " at " + string(e.Stage)
	}
	switch e.Reason {
	case ProcessorFailureConflict, ProcessorFailureUnavailable, ProcessorFailureForbidden, ProcessorFailureInvalid:
		if e.ReasonCode != "" {
			return stage + " (" + string(e.Reason) + ": " + e.ReasonCode + ")"
		}
		return stage + " (" + string(e.Reason) + ")"
	default:
		if e.CauseType != "" {
			return stage + " (" + string(ProcessorFailureUnknown) + ": " + e.CauseType + ")"
		}
		return stage + " (" + string(ProcessorFailureUnknown) + ")"
	}
}

func (e *ProcessorFailure) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (h Handoff) Validate() error {
	if !identity.ValidID(h.PlanID) || !validDigest(h.PlanDigest) || !identity.ValidID(h.RunID) {
		return ErrInvalid
	}
	return nil
}

// ReceiptProcessor composes the Lane D application services. It returns only after
// the same receipt/idempotency keys resolve durably to one Plan and Run; the Run then executes
// under the independent server-owned Run lifecycle.
// Implementations must revalidate ProcessingContext in the same PostgreSQL transaction
// that commits the Autonomous Plan.
type ReceiptProcessor interface {
	ProcessReceipt(context.Context, ProcessingContext) (Handoff, error)
}

// PermanentError marks a verified, non-retryable rejection. ReasonCode must be a safe
// opaque code; the wrapped cause is deliberately never returned to the scheduler/log.
type PermanentError struct {
	ReasonCode string
	Cause      error
}

func (e *PermanentError) Error() string { return "trigger receipt rejected" }
func (e *PermanentError) Unwrap() error { return e.Cause }

// Worker claims receipts with durable fencing, reloads authoritative provenance, and
// records only a completed Plan/Run handoff. Any ambiguous/transient processor outcome
// leaves the lease to expire so a later worker can read back the same stable keys.
type Worker struct {
	Ingress   *Ingress
	Pending   PendingInbox
	Processor ReceiptProcessor
	WorkerID  string
	Lease     time.Duration
	BatchSize int
}

// ClaimedReceipt is an opaque handoff between the short scanner phase and the
// potentially long receipt-processing phase. Its fields are private so callers
// cannot manufacture a ProcessingContext or substitute a receipt.
type ClaimedReceipt struct {
	receipt    Receipt
	processing ProcessingContext
}

// ClaimBatch contains at most one live claim. Keeping the batch to one receipt
// avoids holding several leases while a single worker processes them serially.
type ClaimBatch struct {
	claimed  *ClaimedReceipt
	rejected int
}

// Validate reports whether the worker has all dependencies and bounded settings required to claim and process receipts.
func (w *Worker) Validate() error {
	if w == nil || w.Ingress == nil || nilWorkerDependency(w.Ingress.Inbox) || nilWorkerDependency(w.Ingress.Registry) ||
		nilWorkerDependency(w.Pending) || nilWorkerDependency(w.Processor) || !identity.ValidID(w.WorkerID) ||
		w.Lease <= 0 || w.Lease > 5*time.Minute || w.BatchSize < 1 || w.BatchSize > 100 {
		return ErrInvalid
	}
	return nil
}

func nilWorkerDependency(dependency any) bool {
	if dependency == nil {
		return true
	}
	value := reflect.ValueOf(dependency)
	switch value.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return value.IsNil()
	default:
		return false
	}
}

// ClaimPending performs only bounded database work: list candidates, claim one
// receipt and reload its verified ProcessingContext. The caller may protect this
// phase with the scanner leader lock, then release that lock before ProcessClaimed.
func (w *Worker) ClaimPending(ctx context.Context) (ClaimBatch, error) {
	if err := w.Validate(); err != nil {
		return ClaimBatch{}, err
	}
	candidates, err := w.Pending.ListPending(ctx, w.BatchSize)
	if err != nil {
		return ClaimBatch{}, ErrUnavailable
	}
	var batch ClaimBatch
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return batch, ErrUnavailable
		}
		claimed, claimErr := w.Ingress.Inbox.Claim(ctx, candidate.OrganizationID, candidate.SourceID,
			candidate.TriggerID, w.WorkerID, w.Lease)
		if errors.Is(claimErr, ErrConflict) || errors.Is(claimErr, ErrNotFound) {
			continue
		}
		if claimErr != nil {
			return batch, ErrUnavailable
		}
		processing, processContextErr := w.Ingress.ProcessingContext(ctx, claimed)
		if processContextErr != nil {
			switch {
			case errors.Is(processContextErr, ErrConflict):
				continue
			case errors.Is(processContextErr, ErrSourceDisabled):
				if _, rejectErr := w.Ingress.Inbox.Reject(ctx, claimed.OrganizationID, claimed.SourceID,
					claimed.TriggerID, w.WorkerID, claimed.FencingEpoch, "source_unavailable"); rejectErr != nil {
					return batch, ErrUnavailable
				}
				batch.rejected++
				continue
			case errors.Is(processContextErr, ErrInvalid):
				if _, rejectErr := w.Ingress.Inbox.Reject(ctx, claimed.OrganizationID, claimed.SourceID,
					claimed.TriggerID, w.WorkerID, claimed.FencingEpoch, "receipt_invalid"); rejectErr != nil {
					return batch, ErrUnavailable
				}
				batch.rejected++
				continue
			default:
				return batch, ErrUnavailable
			}
		}
		batch.claimed = &ClaimedReceipt{receipt: claimed, processing: processing}
		break
	}
	return batch, nil
}

// ProcessClaimed records the durable Plan/Run handoff after the scanner lock is released.
// The receipt lease is not renewed during this call: the processor must use stable receipt and
// idempotency keys for durable readback, while the fencing epoch rejects stale terminal writes.
// Run execution has its own independent lifecycle.
func (w *Worker) ProcessClaimed(ctx context.Context, batch ClaimBatch) (int, error) {
	if err := w.Validate(); err != nil {
		return batch.rejected, err
	}
	processed := batch.rejected
	if batch.claimed == nil {
		return processed, nil
	}
	item := batch.claimed
	claimed := item.receipt
	if claimed.ValidateSnapshot() != nil || claimed.State != ReceiptProcessing ||
		claimed.FencingEpoch != item.processing.FencingEpoch() ||
		!claimed.SameProcessingSnapshot(item.processing.Receipt()) {
		return processed, ErrInvalid
	}
	if ctx.Err() != nil {
		return processed, ErrUnavailable
	}
	handoff, processErr := w.Processor.ProcessReceipt(ctx, item.processing)
	if processErr != nil {
		var permanent *PermanentError
		if errors.As(processErr, &permanent) && identity.ValidID(permanent.ReasonCode) {
			if _, rejectErr := w.Ingress.Inbox.Reject(ctx, claimed.OrganizationID, claimed.SourceID,
				claimed.TriggerID, w.WorkerID, claimed.FencingEpoch, permanent.ReasonCode); rejectErr != nil {
				return processed, ErrUnavailable
			}
			return processed + 1, nil
		}
		// Expose only a stable stage code from trusted handoff processors. Arbitrary
		// processor errors may contain credentials or payloads and must stay redacted.
		var diagnostic *ProcessorFailure
		if errors.As(processErr, &diagnostic) && diagnostic != nil {
			return processed, fmt.Errorf("%w: %s", ErrUnavailable, diagnostic.Error())
		}
		return processed, ErrUnavailable
	}
	if handoff.Validate() != nil {
		return processed, ErrUnavailable
	}
	if _, completeErr := w.Ingress.Inbox.Complete(ctx, claimed.OrganizationID, claimed.SourceID,
		claimed.TriggerID, w.WorkerID, claimed.FencingEpoch, handoff.PlanID, handoff.PlanDigest, handoff.RunID); completeErr != nil {
		if errors.Is(completeErr, ErrConflict) {
			return processed, nil
		}
		return processed, ErrUnavailable
	}
	return processed + 1, nil
}

// Tick preserves the simple one-shot worker API for tests and non-Web callers.
func (w *Worker) Tick(ctx context.Context) (int, error) {
	batch, err := w.ClaimPending(ctx)
	if err != nil {
		return batch.rejected, err
	}
	return w.ProcessClaimed(ctx, batch)
}
