// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"crypto/ed25519"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/jobs"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type testInboxScannerLock struct {
	held         bool
	acquireCalls int
	releaseCalls int
}

func (l *testInboxScannerLock) Acquire(context.Context) bool {
	l.held = true
	l.acquireCalls++
	return true
}
func (l *testInboxScannerLock) Release() {
	l.held = false
	l.releaseCalls++
}

var _ jobs.Locker = (*testInboxScannerLock)(nil)

type testInboxPending struct{ candidate trigger.Receipt }

func (p testInboxPending) ListPending(context.Context, int) ([]trigger.Receipt, error) {
	return []trigger.Receipt{p.candidate}, nil
}

type testInboxRegistry struct {
	source trigger.Source
}

func (r testInboxRegistry) GetSourceByKeyID(context.Context, string) (trigger.Source, error) {
	return r.source, nil
}
func (r testInboxRegistry) GetPrincipalProvenance(context.Context, identity.PrincipalRef) (trigger.PrincipalProvenance, error) {
	return trigger.PrincipalProvenance{State: identity.IdentityActive, AuditEventID: "principal-audit-1"}, nil
}

type testInboxStore struct{ receipt trigger.Receipt }

func (s *testInboxStore) Accept(context.Context, trigger.Trigger) (trigger.Receipt, error) {
	return s.receipt, nil
}
func (s *testInboxStore) Get(context.Context, string, string, string) (trigger.Receipt, error) {
	return s.receipt, nil
}
func (s *testInboxStore) Lookup(context.Context, trigger.Trigger) (trigger.Receipt, error) {
	return s.receipt, nil
}
func (s *testInboxStore) Claim(context.Context, string, string, string, string, time.Duration) (trigger.Receipt, error) {
	return s.receipt, nil
}
func (s *testInboxStore) Complete(_ context.Context, _, _, _, _ string, _ uint64, _, _, _ string) (trigger.Receipt, error) {
	out := s.receipt
	out.State = trigger.ReceiptCompleted
	return out, nil
}
func (s *testInboxStore) Reject(context.Context, string, string, string, string, uint64, string) (trigger.Receipt, error) {
	return s.receipt, nil
}

type testInboxProcessor struct {
	lock   *testInboxScannerLock
	called bool
}

func (p *testInboxProcessor) ProcessReceipt(context.Context, trigger.ProcessingContext) (trigger.Handoff, error) {
	p.called = true
	if p.lock.held {
		return trigger.Handoff{}, trigger.ErrUnavailable
	}
	return trigger.Handoff{
		PlanID: "plan-1", PlanDigest: "sha256:" + strings.Repeat("b", 64), RunID: "run-1",
	}, nil
}

func newTestInboxWorker(lock *testInboxScannerLock) *trigger.Worker {
	now := time.Now().UTC().Truncate(time.Microsecond)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, OrgID: "org-1", ID: "service-1"}
	source := trigger.Source{
		ID: "source-1", OrganizationID: "org-1", SourceType: "webhook", Principal: principal,
		KeyID: "key-1", PublicKey: make([]byte, ed25519.PublicKeySize),
		AllowedEvents: []trigger.EventVersion{{Type: "event.created", Version: "v1"}},
		Mappings: map[string][]trigger.ActionCandidate{
			"event.created@v1": {{CatalogID: "action-1", Version: 1}},
		},
		MaxEventAge: time.Hour, RateLimitPerMinute: 60, State: trigger.SourceEnabled,
		Revision: 1, CreatedAt: now.Add(-time.Minute), UpdatedAt: now.Add(-time.Minute),
		MutationID: "source-mutation-1", LastAuditEventID: "source-audit-1",
	}
	mappingDigest, _ := source.MappingDigest()
	receipt := trigger.Receipt{
		ID:             trigger.ReceiptID("org-1", "source-1", "trigger-1"),
		OrganizationID: "org-1", SourceID: "source-1", TriggerID: "trigger-1",
		PayloadDigest: "sha256:" + strings.Repeat("a", 64),
		SourceType:    source.SourceType, KeyID: source.KeyID, SourceRevision: source.Revision,
		MappingDigest: mappingDigest, SourcePrincipal: principal, SourceMutationID: source.MutationID,
		SourceAuditID: source.LastAuditEventID, SourcePrincipalAuditID: "principal-audit-1",
		EventType: "event.created", EventVersion: "v1", ObservedAt: now.Add(-30 * time.Second),
		TargetReference: trigger.TargetReference{Reference: "opaque-target-reference"},
		CorrelationID:   "corr-1", State: trigger.ReceiptProcessing, CreatedAt: now.Add(-20 * time.Second),
		UpdatedAt: now.Add(-10 * time.Second), LeaseOwner: "worker-1", LeaseUntil: now.Add(time.Minute),
		FencingEpoch: 1,
	}
	pendingReceipt := receipt
	pendingReceipt.State = trigger.ReceiptAccepted
	pendingReceipt.LeaseOwner, pendingReceipt.LeaseUntil, pendingReceipt.FencingEpoch = "", time.Time{}, 0
	store := &testInboxStore{receipt: receipt}
	processor := &testInboxProcessor{lock: lock}
	return &trigger.Worker{
		Ingress:   &trigger.Ingress{Registry: testInboxRegistry{source: source}, Inbox: store},
		Pending:   testInboxPending{candidate: pendingReceipt},
		Processor: processor, WorkerID: "worker-1", Lease: time.Minute, BatchSize: 1,
	}
}

func TestNewInboxJobRequiresCompleteWorkerAndScannerLock(t *testing.T) {
	lock := &testInboxScannerLock{}
	if job := NewInboxJob(nil, lock, nil); job != nil {
		t.Fatal("job must be nil without worker")
	}
	if job := NewInboxJob(&trigger.Worker{}, lock, nil); job != nil {
		t.Fatal("job must be nil without a complete worker")
	}
	worker := newTestInboxWorker(lock)
	if job := NewInboxJob(worker, nil, nil); job != nil {
		t.Fatal("job must be nil without scanner lock")
	}
}

func TestNewInboxJobReleasesScannerLockBeforeProcessing(t *testing.T) {
	lock := &testInboxScannerLock{}
	worker := newTestInboxWorker(lock)
	job := NewInboxJob(worker, lock, nil)
	if job == nil {
		t.Fatal("expected a configured inbox job")
	}
	if job.Lock != nil || !job.NoDefaultLock {
		t.Fatal("scanner lock must not be held for the lifetime of the periodic job")
	}
	processed, err := job.Run(context.Background())
	if err != nil || processed != 1 {
		t.Fatalf("job.Run() = (%d, %v), want (1, nil)", processed, err)
	}
	if lock.held || lock.acquireCalls != 1 || lock.releaseCalls != 1 {
		t.Fatalf("scanner lock state = held:%v acquire:%d release:%d", lock.held, lock.acquireCalls, lock.releaseCalls)
	}
	processor := worker.Processor.(*testInboxProcessor)
	if !processor.called {
		t.Fatal("receipt processor was not called")
	}
}
