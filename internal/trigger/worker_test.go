// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package trigger

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

type receiptProcessorFunc func(context.Context, ProcessingContext) (Handoff, error)

func (f receiptProcessorFunc) ProcessReceipt(ctx context.Context, c ProcessingContext) (Handoff, error) {
	return f(ctx, c)
}

func acceptWorkerFixture(t *testing.T, now time.Time) (*Ingress, *testInbox) {
	t.Helper()
	ingress, _, env, inbox := fixture(t, now)
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ingress.Accept(context.Background(), raw); err != nil {
		t.Fatal(err)
	}
	return ingress, inbox
}

func TestWorkerSeparatesShortClaimPhaseFromReceiptHandoff(t *testing.T) {
	ingress, inbox := acceptWorkerFixture(t, time.Now().UTC())
	called := 0
	worker := Worker{Ingress: ingress, Pending: inbox, WorkerID: "worker-a", Lease: time.Minute, BatchSize: 10,
		Processor: receiptProcessorFunc(func(context.Context, ProcessingContext) (Handoff, error) {
			called++
			return Handoff{PlanID: "plan-1", PlanDigest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", RunID: "run-1"}, nil
		})}

	batch, err := worker.ClaimPending(context.Background())
	if err != nil {
		t.Fatalf("ClaimPending: %v", err)
	}
	if called != 0 {
		t.Fatal("claim phase must not invoke the Plan/Run processor")
	}
	receipt, err := inbox.Get(context.Background(), "org-1", "source-1", "event-1")
	if err != nil || receipt.State != ReceiptProcessing {
		t.Fatalf("claim phase must leave a durable processing lease: %+v, %v", receipt, err)
	}
	processed, err := worker.ProcessClaimed(context.Background(), batch)
	if err != nil || processed != 1 || called != 1 {
		t.Fatalf("ProcessClaimed = (%d, %v), processor calls=%d", processed, err, called)
	}
	receipt, err = inbox.Get(context.Background(), "org-1", "source-1", "event-1")
	if err != nil || receipt.State != ReceiptCompleted {
		t.Fatalf("handoff did not complete the receipt: %+v, %v", receipt, err)
	}
}

func TestWorkerRejectsTypedNilDependencies(t *testing.T) {
	ingress, inbox := acceptWorkerFixture(t, time.Now().UTC())
	valid := Worker{Ingress: ingress, Pending: inbox, Processor: receiptProcessorFunc(func(context.Context, ProcessingContext) (Handoff, error) {
		return Handoff{}, nil
	}), WorkerID: "worker-a", Lease: time.Minute, BatchSize: 1}
	var nilInbox *testInbox
	var nilRegistry *testRegistry
	var nilProcessor receiptProcessorFunc
	cases := []struct {
		name  string
		setup func(*Worker)
	}{
		{name: "inbox", setup: func(w *Worker) { w.Ingress.Inbox = nilInbox }},
		{name: "registry", setup: func(w *Worker) { w.Ingress.Registry = nilRegistry }},
		{name: "pending inbox", setup: func(w *Worker) { w.Pending = nilInbox }},
		{name: "receipt processor", setup: func(w *Worker) { w.Processor = nilProcessor }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			worker := valid
			worker.Ingress = &Ingress{Registry: ingress.Registry, Inbox: ingress.Inbox}
			tc.setup(&worker)
			if err := worker.Validate(); !errors.Is(err, ErrInvalid) {
				t.Fatalf("typed-nil dependency validation = %v, want ErrInvalid", err)
			}
		})
	}
}

func TestWorkerStaleHandoffCannotOverwriteReclaimedReceipt(t *testing.T) {
	ingress, inbox := acceptWorkerFixture(t, time.Now().UTC())
	first := Worker{Ingress: ingress, Pending: inbox, WorkerID: "worker-a", Lease: time.Minute, BatchSize: 10,
		Processor: receiptProcessorFunc(func(context.Context, ProcessingContext) (Handoff, error) {
			return Handoff{PlanID: "plan-stale", PlanDigest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", RunID: "run-stale"}, nil
		})}
	firstBatch, err := first.ClaimPending(context.Background())
	if err != nil {
		t.Fatalf("first ClaimPending: %v", err)
	}

	// Expire the first lease deterministically so a second worker can take a higher epoch.
	inbox.mu.Lock()
	key := "org-1/source-1/event-1"
	receipt := inbox.rows[key]
	receipt.LeaseUntil = time.Now().UTC().Add(-time.Second)
	inbox.rows[key] = receipt
	inbox.mu.Unlock()

	second := Worker{Ingress: ingress, Pending: inbox, WorkerID: "worker-b", Lease: time.Minute, BatchSize: 10,
		Processor: receiptProcessorFunc(func(context.Context, ProcessingContext) (Handoff, error) {
			return Handoff{PlanID: "plan-current", PlanDigest: "sha256:abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789", RunID: "run-current"}, nil
		})}
	processed, err := second.Tick(context.Background())
	if err != nil || processed != 1 {
		t.Fatalf("second worker Tick = (%d, %v)", processed, err)
	}

	processed, err = first.ProcessClaimed(context.Background(), firstBatch)
	if err != nil || processed != 0 {
		t.Fatalf("stale worker ProcessClaimed = (%d, %v), want (0, nil)", processed, err)
	}
	final, err := inbox.Get(context.Background(), "org-1", "source-1", "event-1")
	if err != nil || final.State != ReceiptCompleted || final.FencingEpoch != 2 ||
		final.PlanID != "plan-current" || final.RunID != "run-current" {
		t.Fatalf("stale worker overwrote the reclaimed receipt: %+v, %v", final, err)
	}
}

func TestWorkerCompletesOnlyVerifiedReceiptHandoff(t *testing.T) {
	ingress, inbox := acceptWorkerFixture(t, time.Now().UTC())
	called := 0
	worker := Worker{Ingress: ingress, Pending: inbox, WorkerID: "worker-a", Lease: time.Minute, BatchSize: 10}
	worker.Processor = receiptProcessorFunc(func(_ context.Context, processing ProcessingContext) (Handoff, error) {
		called++
		if processing.Receipt().State != ReceiptProcessing || processing.FencingEpoch() != 1 || len(processing.MappingCandidates()) != 1 {
			t.Fatalf("processor received an unverified receipt: %+v", processing.Receipt())
		}
		return Handoff{PlanID: "plan-1", PlanDigest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", RunID: "run-1"}, nil
	})
	processed, err := worker.Tick(context.Background())
	if err != nil || processed != 1 || called != 1 {
		t.Fatalf("Tick = (%d, %v), processor calls=%d", processed, err, called)
	}
	receipt, err := inbox.Get(context.Background(), "org-1", "source-1", "event-1")
	if err != nil || receipt.State != ReceiptCompleted || receipt.PlanID != "plan-1" || receipt.RunID != "run-1" {
		t.Fatalf("receipt was not completed with the durable handoff: %+v, %v", receipt, err)
	}
}

func TestWorkerLeavesTransientOutcomeForFencedRetry(t *testing.T) {
	ingress, inbox := acceptWorkerFixture(t, time.Now().UTC())
	worker := Worker{Ingress: ingress, Pending: inbox, WorkerID: "worker-a", Lease: 10 * time.Millisecond, BatchSize: 10,
		Processor: receiptProcessorFunc(func(context.Context, ProcessingContext) (Handoff, error) {
			return Handoff{}, errors.New("sensitive processor detail")
		})}
	if _, err := worker.Tick(context.Background()); !errors.Is(err, ErrUnavailable) || err.Error() == "sensitive processor detail" {
		t.Fatalf("transient error was not safely normalized: %v", err)
	}
	receipt, err := inbox.Get(context.Background(), "org-1", "source-1", "event-1")
	if err != nil || receipt.State != ReceiptProcessing {
		t.Fatalf("transient result must retain its processing lease: %+v, %v", receipt, err)
	}
	time.Sleep(20 * time.Millisecond)
	worker.WorkerID = "worker-b"
	worker.Processor = receiptProcessorFunc(func(context.Context, ProcessingContext) (Handoff, error) {
		return Handoff{PlanID: "plan-1", PlanDigest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", RunID: "run-1"}, nil
	})
	processed, err := worker.Tick(context.Background())
	if err != nil || processed != 1 {
		t.Fatalf("fenced retry = (%d, %v)", processed, err)
	}
	receipt, err = inbox.Get(context.Background(), "org-1", "source-1", "event-1")
	if err != nil || receipt.State != ReceiptCompleted || receipt.FencingEpoch != 2 || receipt.LeaseOwner != "" {
		t.Fatalf("expired lease was not reclaimed with a new epoch: %+v, %v", receipt, err)
	}
}

func TestWorkerExposesSafeProcessorFailureStageWithoutCause(t *testing.T) {
	ingress, inbox := acceptWorkerFixture(t, time.Now().UTC())
	worker := Worker{Ingress: ingress, Pending: inbox, WorkerID: "worker-a", Lease: time.Minute, BatchSize: 1,
		Processor: receiptProcessorFunc(func(context.Context, ProcessingContext) (Handoff, error) {
			return Handoff{}, &ProcessorFailure{Stage: ProcessorStageCreatePlan, Cause: errors.New("secret credential payload")}
		})}
	_, err := worker.Tick(context.Background())
	if !errors.Is(err, ErrUnavailable) || !strings.Contains(err.Error(), string(ProcessorStageCreatePlan)) ||
		strings.Contains(err.Error(), "secret credential payload") {
		t.Fatalf("processor failure diagnostic was not safely classified: %v", err)
	}
	receipt, readErr := inbox.Get(context.Background(), "org-1", "source-1", "event-1")
	if readErr != nil || receipt.State != ReceiptProcessing {
		t.Fatalf("ambiguous processor failure must retain the receipt lease: %+v, %v", receipt, readErr)
	}
}

func TestWorkerRejectsOnlyExplicitPermanentFailures(t *testing.T) {
	ingress, inbox := acceptWorkerFixture(t, time.Now().UTC())
	worker := Worker{Ingress: ingress, Pending: inbox, WorkerID: "worker-a", Lease: time.Minute, BatchSize: 10,
		Processor: receiptProcessorFunc(func(context.Context, ProcessingContext) (Handoff, error) {
			return Handoff{}, &PermanentError{ReasonCode: "mapping_unsupported", Cause: ErrNotFound}
		})}
	processed, err := worker.Tick(context.Background())
	if err != nil || processed != 1 {
		t.Fatalf("Tick = (%d, %v)", processed, err)
	}
	receipt, err := inbox.Get(context.Background(), "org-1", "source-1", "event-1")
	if err != nil || receipt.State != ReceiptRejected || receipt.ReasonCode != "mapping_unsupported" {
		t.Fatalf("permanent rejection was not recorded: %+v, %v", receipt, err)
	}
}
