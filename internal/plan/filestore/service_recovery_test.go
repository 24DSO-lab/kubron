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

type recoveryCatalog struct{ version string }

func (c recoveryCatalog) NormalizeOperation(_ context.Context, ref plan.OperationRef, actions []plan.ActionInput) (plan.OperationPayload, string, error) {
	return plan.OperationPayload{Operation: ref, Actions: actions}, c.version, nil
}

type recoveryFacts struct{ facts plan.TrustedPlanFacts }

func (r recoveryFacts) ResolvePlanFacts(context.Context, plan.OwnerScope, plan.ActorRef, plan.TargetSelection, plan.OperationPayload) (plan.TrustedPlanFacts, error) {
	return r.facts, nil
}

type recoveryAccess struct{}

func (recoveryAccess) ResolveOwnerAndAuthorizePlan(_ context.Context, _ plan.ActorRef, requested plan.OwnerScope, _ string) (plan.OwnerScope, error) {
	return requested, nil
}

type failFirstOutcome struct {
	audit.CriticalRecorder
	failed bool
}

type countAuditIntents struct {
	audit.CriticalRecorder
	intents int
}

func (r *countAuditIntents) AppendIntent(ctx context.Context, in audit.CriticalIntent) error {
	r.intents++
	return r.CriticalRecorder.AppendIntent(ctx, in)
}

func (r *countAuditIntents) GetIntent(ctx context.Context, orgID, eventID string) (audit.CriticalIntent, error) {
	reader, ok := r.CriticalRecorder.(audit.CriticalIntentReader)
	if !ok {
		return audit.CriticalIntent{}, audit.ErrCriticalRecoveryRequired
	}
	return reader.GetIntent(ctx, orgID, eventID)
}

func (r *failFirstOutcome) GetIntent(ctx context.Context, orgID, eventID string) (audit.CriticalIntent, error) {
	reader, ok := r.CriticalRecorder.(audit.CriticalIntentReader)
	if !ok {
		return audit.CriticalIntent{}, audit.ErrCriticalRecoveryRequired
	}
	return reader.GetIntent(ctx, orgID, eventID)
}

func (r *failFirstOutcome) AppendOutcome(ctx context.Context, out audit.CriticalOutcome) error {
	if !r.failed {
		r.failed = true
		return errors.New("injected outcome durability failure")
	}
	return r.CriticalRecorder.AppendOutcome(ctx, out)
}

func newRecoveryService(t *testing.T, commits *Store, recorder audit.CriticalRecorder, now time.Time, payload plan.Payload) *plan.Service {
	return newRecoveryServiceWithRepositories(t, commits, commits, recorder, now, payload)
}

func newRecoveryServiceWithRepositories(t *testing.T, drafts plan.DraftRepository, commits plan.CommitRepository, recorder audit.CriticalRecorder, now time.Time, payload plan.Payload) *plan.Service {
	t.Helper()
	facts := plan.TrustedPlanFacts{
		Owner:      payloadOwner(),
		Target:     payload.Target,
		Identities: append([]plan.IdentityBinding(nil), payload.Identities...),
		Provenance: payload.Provenance,
		Revisions:  payload.Revisions,
		Policy:     payload.Policy,
		Approvals:  payload.Approvals,
		Expiry:     payload.Expiry,
	}
	svc, err := plan.NewService(plan.ServiceDeps{
		Drafts:  drafts,
		Commits: commits,
		Catalog: recoveryCatalog{version: payload.CatalogVersion},
		Facts:   recoveryFacts{facts: facts},
		Access:  recoveryAccess{},
		Audit:   recorder,
		Clock:   func() time.Time { return now },
	})
	if err != nil {
		t.Fatalf("create Plan service: %v", err)
	}
	return svc
}

type rejectFirstCommit struct {
	plan.CommitRepository
	calls int
}

func (r *rejectFirstCommit) CommitPlan(ctx context.Context, request plan.CommitRequest) (plan.CommitReceipt, error) {
	r.calls++
	if r.calls == 1 {
		return plan.CommitReceipt{}, plan.ErrConflict
	}
	return r.CommitRepository.CommitPlan(ctx, request)
}

func payloadOwner() plan.OwnerScope {
	return plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
}

type ambiguousFirstCommit struct {
	plan.CommitRepository
	calls int
}

func (r *ambiguousFirstCommit) CommitPlan(ctx context.Context, request plan.CommitRequest) (plan.CommitReceipt, error) {
	r.calls++
	if r.calls == 1 {
		return plan.CommitReceipt{}, errors.New("injected ambiguous commit failure")
	}
	return r.CommitRepository.CommitPlan(ctx, request)
}

func TestPendingCommitIntentIsNotReexecutedAfterRestart(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	owner := payloadOwner()
	actor := plan.ActorRef{Kind: "user", ID: "owner"}
	template := validCommittedPlan(t, now)
	payload := template.Payload
	payload.Provenance.Initiator = actor

	recorder, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("open critical audit: %v", err)
	}
	store, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("open Plan store: %v", err)
	}
	counted := &countAuditIntents{CriticalRecorder: recorder}
	commits := &ambiguousFirstCommit{CommitRepository: store}
	service := newRecoveryServiceWithRepositories(t, store, commits, counted, now, payload)
	if _, err := service.CreateDraft(context.Background(), actor, owner, "draft-pending-recovery", payload); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if _, err := service.CommitDraft(context.Background(), actor, owner, "draft-pending-recovery", 1, "commit-pending-recovery"); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("ambiguous first commit = %v, want ErrOutcomeUnknown", err)
	}
	if commits.calls != 1 || counted.intents != 1 {
		t.Fatalf("first attempt commit calls=%d intents=%d, want 1/1", commits.calls, counted.intents)
	}
	if pending, err := recorder.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 1 {
		t.Fatalf("intent should remain pending for reconciliation: %+v, %v", pending, err)
	}
	if err := recorder.Close(); err != nil {
		t.Fatalf("close critical audit: %v", err)
	}

	reopened, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("reopen critical audit: %v", err)
	}
	defer reopened.Close()
	reopenedStore, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("reopen Plan store: %v", err)
	}
	countedAfterRestart := &countAuditIntents{CriticalRecorder: reopened}
	restartedCommits := &ambiguousFirstCommit{CommitRepository: reopenedStore}
	restartedService := newRecoveryServiceWithRepositories(t, reopenedStore, restartedCommits, countedAfterRestart, now, payload)
	if _, err := restartedService.CommitDraft(context.Background(), actor, owner, "draft-pending-recovery", 1, "commit-pending-recovery"); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("retry with unresolved intent = %v, want ErrOutcomeUnknown", err)
	}
	if countedAfterRestart.intents != 0 || restartedCommits.calls != 0 {
		t.Fatalf("retry appended intents=%d and called CommitPlan=%d; both must be zero", countedAfterRestart.intents, restartedCommits.calls)
	}
}

func TestFailedCommitIntentIsNotRecreatedAfterRestart(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	owner := payloadOwner()
	actor := plan.ActorRef{Kind: "user", ID: "owner"}
	template := validCommittedPlan(t, now)
	payload := template.Payload
	payload.Provenance.Initiator = actor

	recorder, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("open critical audit: %v", err)
	}
	store, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("open Plan store: %v", err)
	}
	counted := &countAuditIntents{CriticalRecorder: recorder}
	commits := &rejectFirstCommit{CommitRepository: store}
	service := newRecoveryServiceWithRepositories(t, store, commits, counted, now, payload)
	if _, err := service.CreateDraft(context.Background(), actor, owner, "draft-failed-recovery", payload); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if _, err := service.CommitDraft(context.Background(), actor, owner, "draft-failed-recovery", 1, "commit-failed-recovery"); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("first commit = %v, want ErrConflict", err)
	}
	if counted.intents != 1 || commits.calls != 1 {
		t.Fatalf("first attempt intents=%d commit calls=%d, want 1/1", counted.intents, commits.calls)
	}
	if pending, err := recorder.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 0 {
		t.Fatalf("failed intent must have a durable outcome: %+v, %v", pending, err)
	}
	if err := recorder.Close(); err != nil {
		t.Fatalf("close critical audit: %v", err)
	}

	// A new process sees the durable failed outcome. It must return the original
	// failure without appending an intent or retrying the domain mutation.
	reopened, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("reopen critical audit: %v", err)
	}
	defer reopened.Close()
	reopenedStore, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("reopen Plan store: %v", err)
	}
	countedAfterRestart := &countAuditIntents{CriticalRecorder: reopened}
	restartedCommits := &rejectFirstCommit{CommitRepository: reopenedStore}
	restartedService := newRecoveryServiceWithRepositories(t, reopenedStore, restartedCommits, countedAfterRestart, now, payload)
	if _, err := restartedService.CommitDraft(context.Background(), actor, owner, "draft-failed-recovery", 1, "commit-failed-recovery"); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("retry after restart = %v, want original ErrConflict", err)
	}
	if countedAfterRestart.intents != 0 {
		t.Fatalf("retry appended %d new intents, want zero", countedAfterRestart.intents)
	}
	if restartedCommits.calls != 0 {
		t.Fatalf("retry executed CommitPlan again: calls=%d", restartedCommits.calls)
	}
}

func TestCommitAuditOutcomeIsReconciledAfterRestart(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	owner := payloadOwner()
	actor := plan.ActorRef{Kind: "user", ID: "owner"}
	template := validCommittedPlan(t, now)
	payload := template.Payload
	payload.Provenance.Initiator = actor

	recorder, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("open critical audit: %v", err)
	}
	firstStore, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("open Plan store: %v", err)
	}
	service := newRecoveryService(t, firstStore, &failFirstOutcome{CriticalRecorder: recorder}, now, payload)
	if _, err := service.CreateDraft(context.Background(), actor, owner, "draft-recovery", payload); err != nil {
		t.Fatalf("create draft: %v", err)
	}
	if got, err := service.CommitDraft(context.Background(), actor, owner, "draft-recovery", 1, "commit-recovery"); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("commit with uncertain audit outcome = %v, want ErrOutcomeUnknown", err)
	} else if got.ID != "" {
		t.Fatalf("uncertain commit returned a success-shaped Plan: %+v", got)
	}
	prior, err := firstStore.GetCommitByIdempotency(context.Background(), owner, "commit-recovery")
	if err != nil || prior.Plan.ID == "" || prior.AuditEventID != prior.Plan.AuditEventID {
		t.Fatalf("durable Plan after uncertain outcome: %+v, %v", prior, err)
	}
	if pending, err := recorder.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 1 || pending[0].EventID != prior.AuditEventID {
		t.Fatalf("pending audit intent = %+v, %v", pending, err)
	}
	if err := recorder.Close(); err != nil {
		t.Fatalf("close critical audit: %v", err)
	}

	// New store instances model a process restart. The Plan idempotency index must
	// locate the committed Plan before a second intent can be created.
	reopenedRecorder, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatalf("reopen critical audit: %v", err)
	}
	defer reopenedRecorder.Close()
	reopenedStore, err := Open(filepath.Join(root, "plans"), revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatalf("reopen Plan store: %v", err)
	}
	countedRecorder := &countAuditIntents{CriticalRecorder: reopenedRecorder}
	restartedService := newRecoveryService(t, reopenedStore, countedRecorder, now, payload)
	reconciled, err := restartedService.CommitDraft(context.Background(), actor, owner, "draft-recovery", 1, "commit-recovery")
	if err != nil {
		t.Fatalf("reconcile commit after restart: %v", err)
	}
	if reconciled.ID != prior.Plan.ID || reconciled.AuditEventID != prior.AuditEventID {
		t.Fatalf("retry created a different Plan or audit event: got %+v, prior %+v", reconciled, prior)
	}
	if countedRecorder.intents != 0 {
		t.Fatalf("retry appended %d new audit intents, want zero", countedRecorder.intents)
	}
	outcome, err := reopenedRecorder.GetOutcome(context.Background(), owner.OrganizationID, prior.AuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("reconciled audit outcome = %+v, %v", outcome, err)
	}
	if pending, err := reopenedRecorder.ListPending(context.Background(), owner.OrganizationID, 10); err != nil || len(pending) != 0 {
		t.Fatalf("pending intents after reconciliation = %+v, %v", pending, err)
	}
}
