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

func (w *Worker) Tick(ctx context.Context) (int, error) {
	if w == nil || w.Ingress == nil || w.Ingress.Inbox == nil || w.Ingress.Registry == nil ||
		w.Pending == nil || w.Renewer == nil || w.Processor == nil || !identity.ValidID(w.WorkerID) ||
		w.Lease <= 0 || w.Lease > 5*time.Minute || w.BatchSize < 1 || w.BatchSize > 100 ||
		(w.RenewalInterval > 0 && w.RenewalInterval >= w.Lease) || (w.RenewalInterval == 0 && w.Lease/3 <= 0) {
		return 0, ErrInvalid
	}
	candidates, err := w.Pending.ListPending(ctx, w.BatchSize)
	if err != nil {
		return 0, ErrUnavailable
	}
	processed := 0
	for _, candidate := range candidates {
		if ctx.Err() != nil {
			return processed, ErrUnavailable
		}
		claimed, claimErr := w.Ingress.Inbox.Claim(ctx, candidate.OrganizationID, candidate.SourceID,
			candidate.TriggerID, w.WorkerID, w.Lease)
		if errors.Is(claimErr, ErrConflict) || errors.Is(claimErr, ErrNotFound) {
			continue
		}
		if claimErr != nil {
			return processed, ErrUnavailable
		}
		processing, processContextErr := w.Ingress.ProcessingContext(ctx, claimed)
		if processContextErr != nil {
			switch {
			case errors.Is(processContextErr, ErrConflict):
				continue
			case errors.Is(processContextErr, ErrSourceDisabled):
				if _, rejectErr := w.Ingress.Inbox.Reject(ctx, claimed.OrganizationID, claimed.SourceID,
					claimed.TriggerID, w.WorkerID, claimed.FencingEpoch, "source_unavailable"); rejectErr != nil {
					return processed, ErrUnavailable
				}
				processed++
				continue
			case errors.Is(processContextErr, ErrInvalid):
				if _, rejectErr := w.Ingress.Inbox.Reject(ctx, claimed.OrganizationID, claimed.SourceID,
					claimed.TriggerID, w.WorkerID, claimed.FencingEpoch, "receipt_invalid"); rejectErr != nil {
					return processed, ErrUnavailable
				}
				processed++
				continue
			default:
				return processed, ErrUnavailable
			}
		}
		handoff, processErr, renewErr := w.processWithLease(ctx, claimed, processing)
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
				processed++
				continue
			}
			return processed, ErrUnavailable
		}
		if handoff.Validate() != nil {
			return processed, ErrUnavailable
		}
		if _, completeErr := w.Ingress.Inbox.Complete(ctx, claimed.OrganizationID, claimed.SourceID,
			claimed.TriggerID, w.WorkerID, claimed.FencingEpoch, handoff.PlanID, handoff.PlanDigest, handoff.RunID); completeErr != nil {
			if errors.Is(completeErr, ErrConflict) {
				continue
			}
			return processed, ErrUnavailable
		}
		processed++
	}
	return processed, nil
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
