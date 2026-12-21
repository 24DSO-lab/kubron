// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"errors"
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

func (h Handoff) Validate() error {
	if !identity.ValidID(h.PlanID) || !validDigest(h.PlanDigest) || !identity.ValidID(h.RunID) {
		return ErrInvalid
	}
	return nil
}

// ReceiptProcessor composes the Lane D application services. It returns only after
// the same receipt/idempotency keys resolve to one Plan and Run and the Run is terminal;
// the Worker renews the fenced receipt lease while this wait is in progress.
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
	Ingress         *Ingress
	Pending         PendingInbox
	Renewer         LeaseRenewer
	Processor       ReceiptProcessor
	WorkerID        string
	Lease           time.Duration
	RenewalInterval time.Duration
	BatchSize       int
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

func (w *Worker) validate() error {
	if w == nil || w.Ingress == nil || w.Ingress.Inbox == nil || w.Ingress.Registry == nil ||
		w.Pending == nil || w.Renewer == nil || w.Processor == nil || !identity.ValidID(w.WorkerID) ||
		w.Lease <= 0 || w.Lease > 5*time.Minute || w.BatchSize < 1 || w.BatchSize > 100 ||
		(w.RenewalInterval > 0 && w.RenewalInterval >= w.Lease) || (w.RenewalInterval == 0 && w.Lease/3 <= 0) {
		return ErrInvalid
	}
	return nil
}

// ClaimPending performs only bounded database work: list candidates, claim one
// receipt and reload its verified ProcessingContext. The caller may protect this
// phase with the scanner leader lock, then release that lock before ProcessClaimed.
func (w *Worker) ClaimPending(ctx context.Context) (ClaimBatch, error) {
	if err := w.validate(); err != nil {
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

// ProcessClaimed performs the potentially long Plan/Run handoff after the scanner
// lock has been released. Receipt-level lease renewal and fencing remain authoritative.
func (w *Worker) ProcessClaimed(ctx context.Context, batch ClaimBatch) (int, error) {
	if err := w.validate(); err != nil {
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
	handoff, processErr, renewErr := w.processWithLease(ctx, claimed, item.processing)
	if renewErr != nil {
		return processed, ErrUnavailable
	}
	if processErr != nil {
		var permanent *PermanentError
		if errors.As(processErr, &permanent) && identity.ValidID(permanent.ReasonCode) {
			if _, rejectErr := w.Ingress.Inbox.Reject(ctx, claimed.OrganizationID, claimed.SourceID,
				claimed.TriggerID, w.WorkerID, claimed.FencingEpoch, permanent.ReasonCode); rejectErr != nil {
				return processed, ErrUnavailable
			}
			return processed + 1, nil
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

func (w *Worker) processWithLease(ctx context.Context, claimed Receipt, processing ProcessingContext) (Handoff, error, error) {
	processCtx, cancelProcess := context.WithCancel(ctx)
	defer cancelProcess()
	heartbeatCtx, cancelHeartbeat := context.WithCancel(ctx)
	renewErr := make(chan error, 1)
	heartbeatDone := make(chan struct{})
	interval := w.RenewalInterval
	if interval <= 0 {
		interval = w.Lease / 3
		if interval <= 0 {
			interval = w.Lease / 2
		}
	}
	go func() {
		defer close(heartbeatDone)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-heartbeatCtx.Done():
				return
			case <-ticker.C:
				_, err := w.Renewer.Renew(heartbeatCtx, claimed.OrganizationID, claimed.SourceID, claimed.TriggerID,
					w.WorkerID, claimed.FencingEpoch, w.Lease)
				if err != nil {
					renewErr <- err
					cancelProcess()
					return
				}
			}
		}
	}()
	handoff, processErr := w.Processor.ProcessReceipt(processCtx, processing)
	cancelHeartbeat()
	<-heartbeatDone
	select {
	case err := <-renewErr:
		return Handoff{}, processErr, err
	default:
		return handoff, processErr, nil
	}
}
