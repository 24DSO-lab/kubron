// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"crypto/ed25519"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type testPrincipalReader struct{ value identity.Identity }

func (r testPrincipalReader) Get(_ context.Context, ref identity.PrincipalRef) (identity.Identity, error) {
	if r.value.Ref != ref {
		return identity.Identity{}, errors.New("identity not found")
	}
	return r.value, nil
}

type testAudit struct {
	outcomes map[string]audit.CriticalOutcome
	intents  map[string]audit.CriticalIntent
}

func newTestAudit() *testAudit {
	return &testAudit{outcomes: map[string]audit.CriticalOutcome{}, intents: map[string]audit.CriticalIntent{}}
}

func (a *testAudit) AppendIntent(_ context.Context, in audit.CriticalIntent) error {
	if previous, ok := a.intents[in.EventID]; ok && previous != in {
		return audit.ErrCriticalConflict
	}
	a.intents[in.EventID] = in
	return nil
}

func (a *testAudit) AppendOutcome(_ context.Context, out audit.CriticalOutcome) error {
	if _, ok := a.intents[out.EventID]; !ok {
		return audit.ErrCriticalNotFound
	}
	if previous, ok := a.outcomes[out.EventID]; ok && previous != out {
		return audit.ErrCriticalConflict
	}
	a.outcomes[out.EventID] = out
	return nil
}

func (a *testAudit) GetIntent(_ context.Context, orgID, eventID string) (audit.CriticalIntent, error) {
	intent, ok := a.intents[eventID]
	if !ok || intent.OrgID != orgID {
		return audit.CriticalIntent{}, audit.ErrCriticalNotFound
	}
	return intent, nil
}

func (a *testAudit) GetOutcome(_ context.Context, orgID, eventID string) (audit.CriticalOutcome, error) {
	if _, ok := a.intents[eventID]; !ok {
		return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
	}
	out, ok := a.outcomes[eventID]
	if !ok {
		return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
	}
	return out, nil
}

func (a *testAudit) ListPending(_ context.Context, _ string, limit int) ([]audit.CriticalIntent, error) {
	out := make([]audit.CriticalIntent, 0)
	for id, in := range a.intents {
		if _, ok := a.outcomes[id]; !ok {
			out = append(out, in)
		}
	}
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, nil
}

type allowSourceMutation struct{}

func (allowSourceMutation) AuthorizeTriggerSourceMutation(context.Context, identity.ActorRef, string, string) error {
	return nil
}

type shouldNotProcessReceipt struct{ called bool }

func (p *shouldNotProcessReceipt) ProcessReceipt(context.Context, trigger.ProcessingContext) (trigger.Handoff, error) {
	p.called = true
	return trigger.Handoff{}, errors.New("disabled Source reached processor")
}

type persistedHandoff struct {
	PlanID     string `json:"plan_id"`
	PlanDigest string `json:"plan_digest"`
	RunID      string `json:"run_id"`
	Creates    int    `json:"creates"`
}

type crashAfterHandoffProcessor struct {
	path      string
	crashOnce bool
}

func (p *crashAfterHandoffProcessor) ProcessReceipt(_ context.Context, processing trigger.ProcessingContext) (trigger.Handoff, error) {
	var durable persistedHandoff
	if raw, err := os.ReadFile(p.path); err == nil {
		if err := json.Unmarshal(raw, &durable); err != nil {
			return trigger.Handoff{}, err
		}
	} else if errors.Is(err, os.ErrNotExist) {
		durable = persistedHandoff{PlanID: "plan-crash-recovery", PlanDigest: "sha256:" + strings.Repeat("c", 64),
			RunID: "run-crash-recovery", Creates: 1}
		raw, err := json.Marshal(durable)
		if err != nil {
			return trigger.Handoff{}, err
		}
		if err := os.WriteFile(p.path, raw, 0o600); err != nil {
			return trigger.Handoff{}, err
		}
	} else {
		return trigger.Handoff{}, err
	}
	if p.crashOnce {
		p.crashOnce = false
		return trigger.Handoff{}, errors.New("simulated process crash after durable Plan/Run handoff")
	}
	if processing.Receipt().State != trigger.ReceiptProcessing {
		return trigger.Handoff{}, trigger.ErrConflict
	}
	return trigger.Handoff{PlanID: durable.PlanID, PlanDigest: durable.PlanDigest, RunID: durable.RunID}, nil
}

func TestFileTriggerRegistryInboxAndReceiptRecovery(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	coord := revisioncoord.New()
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	principalRef := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "svc-1", OrgID: "org-1"}
	owner, err := principalRef.Owner()
	if err != nil {
		t.Fatal(err)
	}
	principal := identity.Identity{
		Ref: principalRef, Owner: owner, DisplayName: "trigger processor", State: identity.IdentityActive,
		Revision: 1, CreatedBy: identity.ActorRef{Kind: identity.ActorUser, ID: "user-1"},
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now.Add(-time.Hour),
		LastMutationID: "mut-principal", LastAuditEventID: "evt-principal",
	}
	if err := principal.Validate(); err != nil {
		t.Fatal(err)
	}
	auditLog := newTestAudit()
	auditLog.intents["evt-principal"] = audit.CriticalIntent{EventID: "evt-principal", OrgID: "org-1"}
	auditLog.outcomes["evt-principal"] = audit.CriticalOutcome{
		EventID: "evt-principal", Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now.Add(-time.Hour),
	}
	principals := testPrincipalReader{value: principal}
	store, err := Open(root, root, coord, principals, auditLog, auditLog)
	if err != nil {
		t.Fatal(err)
	}
	store.clock = func() time.Time { return now }

	source := trigger.Source{
		ID: "source-1", OrganizationID: "org-1", SourceType: "kubernetes", Principal: principalRef,
		KeyID: "key-1", PublicKey: make([]byte, ed25519.PublicKeySize),
		AllowedEvents:  []trigger.EventVersion{{Type: "deployment.changed", Version: "1"}},
		Mappings:       map[string][]trigger.ActionCandidate{"deployment.changed@1": {{CatalogID: "kubernetes.deployment.scale", Version: 1, OperationID: "kubernetes.deployment.scale", OperationVersion: 1, InputTemplate: json.RawMessage(`{}`)}}},
		TargetBindings: map[string]trigger.TargetBinding{"target-ref": {SnapshotRef: "snapshot-1"}},
		MaxEventAge:    time.Hour, RateLimitPerMinute: 10, State: trigger.SourceEnabled, Revision: 1,
		CreatedAt: now.Add(-time.Minute), UpdatedAt: now,
		MutationID: "mut-source", LastAuditEventID: "evt-source",
	}
	manager := trigger.RegistryManager{Authorizer: allowSourceMutation{}, Repository: store, Audit: auditLog, Now: func() time.Time { return now }}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "user-1"}
	if _, err := manager.Put(ctx, source, 0, actor, source.MutationID, source.LastAuditEventID); err != nil {
		t.Fatalf("create audited source: %v", err)
	}
	if _, err := store.GetSourceByKeyID(ctx, source.KeyID); err != nil {
		t.Fatalf("read current enabled source: %v", err)
	}

	event := trigger.Trigger{
		SourceID: source.ID, SourceType: source.SourceType, OrganizationID: source.OrganizationID,
		TriggerID: "trigger-1", EventType: "deployment.changed", EventVersion: "1",
		ObservedAt: now.Add(-time.Second).UTC(), TargetReference: trigger.TargetReference{Reference: "target-ref"},
		CorrelationID: "correlation-1", PayloadDigest: "sha256:" + strings.Repeat("a", 64),
		SourceRevision: source.Revision, KeyID: source.KeyID, AuthenticatedAt: now,
	}
	if err := event.Validate(); err != nil {
		t.Fatal(err)
	}
	accepted, err := store.Accept(ctx, event)
	if err != nil || accepted.State != trigger.ReceiptAccepted || accepted.SourceAuditID != source.LastAuditEventID {
		t.Fatalf("accept durable event: %+v %v", accepted, err)
	}
	replay, err := store.Accept(ctx, event)
	if err != nil || !replay.Replay || replay.ID != accepted.ID {
		t.Fatalf("identical retry must return the original receipt: %+v %v", replay, err)
	}
	conflict := event
	conflict.PayloadDigest = "sha256:" + strings.Repeat("b", 64)
	if _, err := store.Accept(ctx, conflict); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("same event key with a different digest must conflict: %v", err)
	}

	claimed, err := store.Claim(ctx, event.OrganizationID, event.SourceID, event.TriggerID, "desktop-worker", time.Minute)
	if err != nil || claimed.State != trigger.ReceiptProcessing || claimed.FencingEpoch != 1 {
		t.Fatalf("claim receipt with a durable fencing epoch: %+v %v", claimed, err)
	}
	ingress := trigger.Ingress{Registry: store, Inbox: store, Now: func() time.Time { return now }}
	processing, err := ingress.ProcessingContext(ctx, claimed)
	if err != nil || processing.FencingEpoch() != claimed.FencingEpoch ||
		processing.SourcePrincipal() != principalRef || processing.MappingDigest() == "" {
		t.Fatalf("reload immutable processing provenance: %+v %v", processing, err)
	}
	completed, err := store.Complete(ctx, event.OrganizationID, event.SourceID, event.TriggerID,
		"desktop-worker", claimed.FencingEpoch, "plan-1", "sha256:"+strings.Repeat("c", 64), "run-1")
	if err != nil || completed.State != trigger.ReceiptCompleted || completed.RunID != "run-1" {
		t.Fatalf("complete durable Plan/Run handoff: %+v %v", completed, err)
	}
	if _, err := store.Claim(ctx, event.OrganizationID, event.SourceID, event.TriggerID, "other-worker", time.Minute); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("completed receipt must not be reclaimed: %v", err)
	}
	// Simulate a process crash after durable Plan/Run creation but before the receipt's
	// Completed transition. The receipt store is reopened only after its lease expires;
	// the second processor instance must replay the persisted handoff IDs.
	recoveryEvent := event
	recoveryEvent.TriggerID = "trigger-crash-recovery"
	recoveryEvent.CorrelationID = "correlation-crash-recovery"
	recoveryEvent.PayloadDigest = "sha256:" + strings.Repeat("e", 64)
	if _, err := store.Accept(ctx, recoveryEvent); err != nil {
		t.Fatalf("accept crash-recovery receipt: %v", err)
	}
	handoffPath := filepath.Join(root, "persisted-plan-run.json")
	firstWorker := trigger.Worker{Ingress: &trigger.Ingress{Registry: store, Inbox: store, Now: func() time.Time { return now }},
		Pending: store, Processor: &crashAfterHandoffProcessor{path: handoffPath, crashOnce: true},
		WorkerID: "desktop-worker-crash-1", Lease: time.Minute, BatchSize: 10}
	if _, err := firstWorker.Tick(ctx); !errors.Is(err, trigger.ErrUnavailable) {
		t.Fatalf("crash after Plan/Run persistence should leave receipt incomplete: %v", err)
	}
	processingReceipt, err := store.GetReceiptByID(ctx, recoveryEvent.OrganizationID,
		trigger.ReceiptID(recoveryEvent.OrganizationID, recoveryEvent.SourceID, recoveryEvent.TriggerID))
	if err != nil || processingReceipt.State != trigger.ReceiptProcessing || processingReceipt.PlanID != "" || processingReceipt.RunID != "" {
		t.Fatalf("receipt must remain processing when crash interrupts completion: %+v %v", processingReceipt, err)
	}
	now = now.Add(2 * time.Minute)
	if err := store.Close(); err != nil {
		t.Fatalf("close store at simulated process exit: %v", err)
	}
	store, err = Open(root, root, coord, principals, auditLog, auditLog)
	if err != nil {
		t.Fatalf("reopen receipt store after simulated crash: %v", err)
	}
	store.clock = func() time.Time { return now }
	manager.Repository = store
	recoveryWorker := trigger.Worker{Ingress: &trigger.Ingress{Registry: store, Inbox: store, Now: func() time.Time { return now }},
		Pending: store, Processor: &crashAfterHandoffProcessor{path: handoffPath},
		WorkerID: "desktop-worker-crash-2", Lease: time.Minute, BatchSize: 10}
	if processed, err := recoveryWorker.Tick(ctx); err != nil || processed != 1 {
		t.Fatalf("retry after receipt lease expiry = (%d, %v)", processed, err)
	}
	recovered, err := store.GetReceiptByID(ctx, recoveryEvent.OrganizationID,
		trigger.ReceiptID(recoveryEvent.OrganizationID, recoveryEvent.SourceID, recoveryEvent.TriggerID))
	if err != nil || recovered.State != trigger.ReceiptCompleted || recovered.FencingEpoch != 2 ||
		recovered.PlanID != "plan-crash-recovery" || recovered.RunID != "run-crash-recovery" {
		t.Fatalf("recovered receipt did not bind the original durable Plan/Run: %+v %v", recovered, err)
	}
	var durable persistedHandoff
	if raw, err := os.ReadFile(handoffPath); err != nil || json.Unmarshal(raw, &durable) != nil || durable.Creates != 1 {
		t.Fatalf("Plan/Run persistence was duplicated after recovery: %+v err=%v", durable, err)
	}
	secondEvent := event
	secondEvent.TriggerID = "trigger-disabled-source"
	secondEvent.PayloadDigest = "sha256:" + strings.Repeat("d", 64)
	secondReceipt, err := store.Accept(ctx, secondEvent)
	if err != nil || secondReceipt.State != trigger.ReceiptAccepted {
		t.Fatalf("accept second receipt before disabling Source: %+v %v", secondReceipt, err)
	}
	source.State, source.Revision = trigger.SourceRevoked, 2
	source.UpdatedAt, source.MutationID, source.LastAuditEventID = now.Add(time.Second), "mut-source-revoke", "evt-source-revoke"
	if _, err := manager.Put(ctx, source, 1, actor, source.MutationID, source.LastAuditEventID); err != nil {
		t.Fatalf("revoke source: %v", err)
	}
	if _, err := store.GetSourceByKeyID(ctx, source.KeyID); !errors.Is(err, trigger.ErrSourceDisabled) {
		t.Fatalf("revoked source must not authenticate new events: %v", err)
	}
	processor := &shouldNotProcessReceipt{}
	worker := &trigger.Worker{Ingress: &trigger.Ingress{Registry: store, Inbox: store}, Pending: store,
		Processor: processor, WorkerID: "desktop-worker", Lease: time.Minute, BatchSize: 10}
	processed, err := worker.Tick(ctx)
	if err != nil || processed != 1 || processor.called {
		t.Fatalf("disabled Source receipt must be terminally rejected before processing: processed=%d called=%t err=%v", processed, processor.called, err)
	}
	rejected, err := store.GetReceiptByID(ctx, event.OrganizationID, secondReceipt.ID)
	if err != nil || rejected.State != trigger.ReceiptRejected || rejected.ReasonCode != "source_unavailable" {
		t.Fatalf("disabled Source receipt must persist a terminal rejection: %+v %v", rejected, err)
	}
	source.State, source.Revision = trigger.SourceEnabled, 3
	source.UpdatedAt, source.MutationID, source.LastAuditEventID = now.Add(2*time.Second), "mut-source-restore", "evt-source-restore"
	if _, err := manager.Put(ctx, source, 2, actor, source.MutationID, source.LastAuditEventID); !errors.Is(err, trigger.ErrConflict) {
		t.Fatalf("source revocation must be terminal: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}

	reopened, err := Open(root, root, coord, principals, auditLog, auditLog)
	if err != nil {
		t.Fatalf("reopen trigger File store: %v", err)
	}
	defer reopened.Close()
	stored, err := reopened.GetReceiptByID(ctx, event.OrganizationID, accepted.ID)
	if err != nil || stored.State != trigger.ReceiptCompleted || stored.PlanID != "plan-1" || stored.RunID != "run-1" {
		t.Fatalf("receipt and Plan/Run handoff survive reopen: %+v %v", stored, err)
	}
}
