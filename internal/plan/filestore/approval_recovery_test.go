// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

type failBeforeApprovalReceipt struct {
	plan.CommitRepository
	fail bool
}

func (r *failBeforeApprovalReceipt) AppendApproval(ctx context.Context, owner plan.OwnerScope, key, digest string, event plan.ApprovalEvent) (plan.ApprovalReceipt, error) {
	if r.fail {
		r.fail = false
		return plan.ApprovalReceipt{}, errors.New("injected crash before approval receipt")
	}
	return r.CommitRepository.AppendApproval(ctx, owner, key, digest, event)
}

func approvalRecoveryFixture(t *testing.T, root string, recorder audit.CriticalRecorder, now time.Time) (*Store, *plan.Service, plan.Plan, plan.Payload, plan.ActorRef, plan.OwnerScope) {
	t.Helper()
	payload := validCommittedPlan(t, now).Payload
	owner := payloadOwner()
	initiator := plan.ActorRef{Kind: "user", ID: "approval-initiator"}
	approver := plan.ActorRef{Kind: "user", ID: "approval-approver"}
	payload.Provenance.Initiator = initiator

	store, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("open Plan store: %v", err)
	}
	service := newRecoveryService(t, store, recorder, now, payload)
	if _, err := service.CreateDraft(context.Background(), initiator, owner, "approval-recovery-draft", payload); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	committed, err := service.CommitDraft(context.Background(), initiator, owner, "approval-recovery-draft", 1, "approval-recovery-commit")
	if err != nil {
		t.Fatalf("commit Plan: %v", err)
	}
	return store, service, committed, payload, approver, owner
}

func approvalRecoveryEvent(p plan.Plan) plan.ApprovalEvent {
	return plan.ApprovalEvent{
		PlanID: p.ID, PlanDigest: p.Digest, Decision: plan.DecisionApprove,
		Scope: []string{}, TargetDigest: p.Payload.Target.SnapshotDigest,
		PolicyRef: p.Payload.Policy.PolicyRef, PolicyRevision: p.Payload.Policy.PolicyRevision,
		Risk: p.Payload.Policy.Risk, ExpiresAt: p.Payload.Expiry.ApprovalExpiresAt,
	}
}

func TestApprovalCrashAfterIntentBeforeReceiptDoesNotCreateSecondIntent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	recorder, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("open critical audit: %v", err)
	}
	store, _, committed, payload, actor, owner := approvalRecoveryFixture(t, root, recorder, now)
	defer recorder.Close()
	wrapped := &failBeforeApprovalReceipt{CommitRepository: store, fail: true}
	service := newRecoveryServiceWithRepositories(t, store, wrapped, recorder, now, payload)
	event := approvalRecoveryEvent(committed)

	if _, err := service.AppendApproval(context.Background(), actor, owner, "approval-crash-key", event); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("first append = %v, want ErrOutcomeUnknown", err)
	}
	if pending, err := recorder.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 1 {
		t.Fatalf("pending after crash boundary = %+v, %v; want one intent", pending, err)
	}
	if _, err := store.GetApprovalByIdempotency(context.Background(), owner, "approval-crash-key"); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("receipt unexpectedly exists: %v", err)
	}
	if err := recorder.Close(); err != nil {
		t.Fatalf("close audit: %v", err)
	}

	reopenedAudit, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("reopen critical audit: %v", err)
	}
	defer reopenedAudit.Close()
	reopenedStore, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("reopen Plan store: %v", err)
	}
	restarted := newRecoveryService(t, reopenedStore, reopenedAudit, now, payload)
	if _, err := restarted.AppendApproval(context.Background(), actor, owner, "approval-crash-key", event); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("retry after reopen = %v, want ErrOutcomeUnknown", err)
	}
	pending, pendingErr := reopenedAudit.ListPending(context.Background(), owner.OrganizationID, 10)
	if pendingErr != nil || len(pending) != 1 {
		t.Fatalf("pending after retry = %+v, %v; want original intent only", pending, pendingErr)
	}
	if pending[0].EventID == "" || pending[0].MutationID == "" {
		t.Fatalf("original intent identifiers were not preserved: %+v", pending[0])
	}
	if _, err := reopenedStore.GetApprovalByIdempotency(context.Background(), owner, "approval-crash-key"); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("retry created a receipt without proof: %v", err)
	}
	changed := event
	changed.Decision = plan.DecisionReject
	if _, err := restarted.AppendApproval(context.Background(), actor, owner, "approval-crash-key", changed); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("same key with a different digest and pending intent = %v, want ErrConflict", err)
	}
}

func TestApprovalCrashAfterReceiptBeforeOutcomeReconcilesOriginalOperation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	recorder, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("open critical audit: %v", err)
	}
	store, _, committed, payload, actor, owner := approvalRecoveryFixture(t, root, recorder, now)
	defer recorder.Close()
	failingAudit := &failFirstOutcome{CriticalRecorder: recorder}
	service := newRecoveryService(t, store, failingAudit, now, payload)
	event := approvalRecoveryEvent(committed)

	if _, err := service.AppendApproval(context.Background(), actor, owner, "approval-outcome-key", event); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("first append = %v, want ErrOutcomeUnknown", err)
	}
	original, err := store.GetApprovalByIdempotency(context.Background(), owner, "approval-outcome-key")
	if err != nil {
		t.Fatalf("durable Approval receipt missing: %v", err)
	}
	if pending, err := recorder.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 1 {
		t.Fatalf("pending before restart = %+v, %v; want one intent", pending, err)
	}
	if err := recorder.Close(); err != nil {
		t.Fatalf("close audit: %v", err)
	}

	reopenedAudit, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("reopen critical audit: %v", err)
	}
	defer reopenedAudit.Close()
	reopenedStore, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("reopen Plan store: %v", err)
	}
	restarted := newRecoveryService(t, reopenedStore, reopenedAudit, now, payload)
	got, err := restarted.AppendApproval(context.Background(), actor, owner, "approval-outcome-key", event)
	if err != nil {
		t.Fatalf("retry after receipt: %v", err)
	}
	if got.ID != original.Event.ID || got.AuditEventID != original.Event.AuditEventID {
		t.Fatalf("retry returned a different operation: got=%+v original=%+v", got, original.Event)
	}
	outcome, err := reopenedAudit.GetOutcome(context.Background(), owner.OrganizationID, original.Event.AuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("original audit outcome = %+v, %v", outcome, err)
	}
	if pending, err := reopenedAudit.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending after reconciliation = %+v, %v", pending, err)
	}
	events, err := reopenedStore.ListApprovals(context.Background(), owner, committed.ID)
	if err != nil || len(events) != 1 || events[0].ID != original.Event.ID {
		t.Fatalf("Approval stream after retry = %+v, %v", events, err)
	}
}

func TestConcurrentApprovalRetriesConvergeOnOneDurableOperation(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	recorder, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("open critical audit: %v", err)
	}
	defer recorder.Close()
	store, service, committed, _, actor, owner := approvalRecoveryFixture(t, root, recorder, now)
	event := approvalRecoveryEvent(committed)
	start := make(chan struct{})
	type result struct {
		event plan.ApprovalEvent
		err   error
	}
	results := make(chan result, 2)
	for i := 0; i < 2; i++ {
		go func() {
			<-start
			got, err := service.AppendApproval(context.Background(), actor, owner, "approval-concurrent-key", event)
			results <- result{event: got, err: err}
		}()
	}
	close(start)
	first, second := <-results, <-results
	successes := 0
	var original plan.ApprovalEvent
	for _, res := range []result{first, second} {
		if res.err == nil {
			successes++
			original = res.event
		} else if !errors.Is(res.err, audit.ErrOutcomeUnknown) {
			t.Fatalf("unexpected concurrent retry result: %v", res.err)
		}
	}
	if successes == 0 {
		t.Fatalf("neither concurrent caller observed the durable receipt: first=%v second=%v", first.err, second.err)
	}
	// A caller that raced the Intent before the receipt may safely retry after the
	// winner completes; it must converge on the same durable IDs.
	got, err := service.AppendApproval(context.Background(), actor, owner, "approval-concurrent-key", event)
	if err != nil {
		t.Fatalf("post-race retry: %v", err)
	}
	if got.ID != original.ID || got.AuditEventID != original.AuditEventID {
		t.Fatalf("retry returned different identifiers: got=%+v original=%+v", got, original)
	}
	events, err := store.ListApprovals(context.Background(), owner, committed.ID)
	if err != nil || len(events) != 1 || events[0].ID != got.ID {
		t.Fatalf("durable Approval stream = %+v, %v; want exactly one event", events, err)
	}
	var reader audit.CriticalIntentReader = recorder
	intent, err := reader.GetIntent(context.Background(), owner.OrganizationID, got.AuditEventID)
	if err != nil || intent.MutationID != got.ID {
		t.Fatalf("durable Critical Audit intent = %+v, %v", intent, err)
	}
	if pending, err := recorder.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending audit intents = %+v, %v; want none", pending, err)
	}
}
