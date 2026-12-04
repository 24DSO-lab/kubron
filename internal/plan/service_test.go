// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
)

type testAuthorizer struct {
	mu    sync.Mutex
	owner OwnerScope
	err   error
	calls int
}

func (a *testAuthorizer) ResolveOwnerAndAuthorizePlan(_ context.Context, _ ActorRef, _ OwnerScope, _ string) (OwnerScope, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.calls++
	return a.owner, a.err
}

type testCatalog struct {
	operation OperationPayload
	version   string
}

func (c testCatalog) NormalizeOperation(_ context.Context, _ OperationRef, _ []ActionInput) (OperationPayload, string, error) {
	return c.operation, c.version, nil
}

type testFacts struct {
	facts      TrustedPlanFacts
	seenOwner  OwnerScope
	seenTarget TargetSelection
	wrongOwner bool
}

func (f *testFacts) ResolvePlanFacts(_ context.Context, owner OwnerScope, actor ActorRef, target TargetSelection, _ OperationPayload) (TrustedPlanFacts, error) {
	f.seenOwner = owner
	f.seenTarget = target
	out := f.facts
	out.Owner = owner
	if f.wrongOwner {
		out.Owner = OwnerScope{Kind: OwnerOrganization, OrganizationID: "spoofed-tenant"}
	}
	out.Provenance.Initiator = actor
	out.Provenance.CreatedAt = time.Now().UTC()
	return out, nil
}

type testDrafts struct {
	draft Draft
	reads int
}

func (d *testDrafts) CreateDraft(_ context.Context, v Draft) error { d.draft = v; return nil }
func (d *testDrafts) GetDraft(_ context.Context, _ OwnerScope, _ string) (Draft, error) {
	d.reads++
	return d.draft, nil
}
func (d *testDrafts) UpdateDraft(_ context.Context, _ OwnerScope, _ string, _ uint64, v Draft) (Draft, error) {
	d.draft = v
	return v, nil
}

type testCommits struct {
	mu                   sync.Mutex
	plan                 Plan
	planReads            int
	listReads            int
	approvalReads        int
	appendCalls          int
	receipts             map[string]ApprovalReceipt
	events               []ApprovalEvent
	appendAfterWriteErr  bool
	appendBeforeWriteErr bool
}

func (c *testCommits) CommitPlan(context.Context, CommitRequest) (CommitReceipt, error) {
	return CommitReceipt{}, ErrUnavailable
}
func (c *testCommits) GetCommitByIdempotency(context.Context, OwnerScope, string) (CommitReceipt, error) {
	return CommitReceipt{}, ErrNotFound
}
func (c *testCommits) GetPlan(_ context.Context, _ OwnerScope, _ string) (Plan, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.planReads++
	return c.plan, nil
}
func (c *testCommits) GetApprovalByIdempotency(_ context.Context, _ OwnerScope, key string) (ApprovalReceipt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.approvalReads++
	if r, ok := c.receipts[key]; ok {
		return r, nil
	}
	return ApprovalReceipt{}, ErrNotFound
}
func (c *testCommits) AppendApproval(_ context.Context, _ OwnerScope, key, digest string, event ApprovalEvent) (ApprovalReceipt, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.appendCalls++
	if c.appendBeforeWriteErr {
		c.appendBeforeWriteErr = false
		return ApprovalReceipt{}, errors.New("injected failure before durable approval receipt")
	}
	if c.receipts == nil {
		c.receipts = map[string]ApprovalReceipt{}
	}
	if old, ok := c.receipts[key]; ok {
		if old.RequestDigest != digest {
			return ApprovalReceipt{}, ErrConflict
		}
		return old, nil
	}
	if event.Decision == DecisionRevoke {
		if err := validateApprovalRevocation(c.plan, c.events, event); err != nil {
			return ApprovalReceipt{}, err
		}
	}
	r := ApprovalReceipt{Event: event, RequestDigest: digest}
	c.receipts[key] = r
	c.events = append(c.events, event)
	if c.appendAfterWriteErr {
		c.appendAfterWriteErr = false
		return ApprovalReceipt{}, errors.New("response lost after append")
	}
	return r, nil
}
func (c *testCommits) ListApprovals(context.Context, OwnerScope, string) ([]ApprovalEvent, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.listReads++
	return append([]ApprovalEvent(nil), c.events...), nil
}

type testAudit struct {
	mu              sync.Mutex
	intentsByID     map[string]audit.CriticalIntent
	outcomes        map[string]audit.CriticalOutcome
	failOutcomeOnce bool
	intents         int
}

func (a *testAudit) AppendIntent(_ context.Context, in audit.CriticalIntent) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.intents++
	if a.intentsByID == nil {
		a.intentsByID = map[string]audit.CriticalIntent{}
	}
	a.intentsByID[in.EventID] = in
	return nil
}
func (a *testAudit) GetIntent(_ context.Context, orgID, id string) (audit.CriticalIntent, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if in, ok := a.intentsByID[id]; ok && in.OrgID == orgID {
		return in, nil
	}
	return audit.CriticalIntent{}, audit.ErrCriticalNotFound
}
func (a *testAudit) AppendOutcome(_ context.Context, out audit.CriticalOutcome) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.failOutcomeOnce {
		a.failOutcomeOnce = false
		return errors.New("audit fsync failed")
	}
	if a.outcomes == nil {
		a.outcomes = map[string]audit.CriticalOutcome{}
	}
	a.outcomes[out.EventID] = out
	return nil
}
func (a *testAudit) GetOutcome(_ context.Context, _ string, id string) (audit.CriticalOutcome, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if out, ok := a.outcomes[id]; ok {
		return out, nil
	}
	return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
}
func (a *testAudit) ListPending(context.Context, string, int) ([]audit.CriticalIntent, error) {
	return nil, nil
}

func testService(t *testing.T, authz *testAuthorizer, drafts *testDrafts, commits *testCommits, facts *testFacts, auditLog *testAudit) *Service {
	t.Helper()
	p := validPayload()
	op := p.Operation
	if authz.owner.OrganizationID == "" {
		authz.owner = OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-trusted"}
	}
	if facts.facts.Target.SnapshotRef == "" {
		facts.facts = TrustedPlanFacts{Owner: authz.owner, Target: p.Target, Identities: p.Identities, Provenance: p.Provenance, Revisions: p.Revisions, Policy: p.Policy, Approvals: p.Approvals, Expiry: p.Expiry}
	}
	s, err := NewService(ServiceDeps{Drafts: drafts, Commits: commits, Catalog: testCatalog{operation: op, version: Digest([]byte("catalog"))}, Facts: facts, Access: authz, Audit: auditLog})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestApprovalStateAuthorizesBeforeAnyRepositoryRead(t *testing.T) {
	authz := &testAuthorizer{owner: OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}, err: ErrForbidden}
	commits := &testCommits{}
	s := testService(t, authz, &testDrafts{}, commits, &testFacts{}, &testAudit{})
	_, err := s.ApprovalState(context.Background(), ActorRef{Kind: "user", ID: "alice"}, authz.owner, "plan-1")
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected forbidden, got %v", err)
	}
	if commits.planReads != 0 || commits.listReads != 0 {
		t.Fatalf("unauthorized reads: plan=%d list=%d", commits.planReads, commits.listReads)
	}
}

func TestCreateDraftReplacesClientSecurityFieldsWithTrustedFacts(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-trusted"}
	authz := &testAuthorizer{owner: owner}
	drafts := &testDrafts{}
	facts := &testFacts{}
	s := testService(t, authz, drafts, &testCommits{}, facts, &testAudit{})
	client := validPayload()
	client.Target = TargetBinding{SnapshotRef: "attacker", SnapshotDigest: Digest([]byte("attacker"))}
	client.Policy = PolicyDecision{PolicyRef: "attacker", PolicyRevision: 999, Decision: string(autonomy.Assisted), Risk: 0}
	client.Approvals = ApprovalRequirements{Quorum: 0}
	client.Revisions = RevisionVector{FenceDomain: "fake", FenceRevision: 999, Items: []Revision{{Domain: "fake", Ref: "fake", Value: 999}}}
	client.Expiry = ExpiryConstraints{CommitExpiresAt: time.Unix(1, 0)}
	client.Provenance = Provenance{Initiator: ActorRef{Kind: "user", ID: "attacker"}, TriggerKind: "attacker", CreatedAt: time.Unix(1, 0)}
	client.CatalogVersion = Digest([]byte("attacker"))
	client.CanonicalizationVersion = 999
	client.Identities = []IdentityBinding{{PrincipalRef: "attacker", PrincipalRevision: 999, CredentialBindingRef: "fake", CredentialBindingRevision: 999, ClusterID: "fake"}}
	if _, err := s.CreateDraft(context.Background(), ActorRef{Kind: "user", ID: "alice"}, owner, "draft-1", client); err != nil {
		t.Fatal(err)
	}
	got := drafts.draft.Payload
	if got.Target.SnapshotRef == "attacker" || got.Policy.PolicyRef == "attacker" || got.Approvals.Quorum == 0 || got.Revisions.FenceDomain == "fake" || got.Identities[0].ClusterID == "fake" || got.Provenance.Initiator.ID == "attacker" || got.Provenance.TriggerKind == "attacker" || got.Expiry.CommitExpiresAt.Unix() == 1 || got.CatalogVersion == Digest([]byte("attacker")) || got.CanonicalizationVersion != CanonicalizationVersion {
		t.Fatal("client-controlled security fields survived trusted server resolution")
	}
	if facts.seenOwner != owner {
		t.Fatalf("facts resolved for wrong tenant: %+v", facts.seenOwner)
	}
	if facts.seenTarget != (TargetSelection{SnapshotRef: "attacker"}) {
		t.Fatalf("resolver did not receive only the caller-selected snapshot reference: %+v", facts.seenTarget)
	}
}

func TestAppendApprovalReconcilesUnknownAuditOutcomeWithoutDuplicate(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	actor := ActorRef{Kind: "user", ID: "reviewer"}
	commits := &testCommits{plan: committedPlan(t)}
	auditLog := &testAudit{failOutcomeOnce: true}
	s := testService(t, &testAuthorizer{owner: owner}, &testDrafts{}, commits, &testFacts{}, auditLog)
	event := ApprovalEvent{PlanID: commits.plan.ID, PlanDigest: commits.plan.Digest, Decision: DecisionApprove,
		Scope: []string{}, TargetDigest: commits.plan.Payload.Target.SnapshotDigest, PolicyRef: commits.plan.Payload.Policy.PolicyRef,
		PolicyRevision: commits.plan.Payload.Policy.PolicyRevision, Risk: commits.plan.Payload.Policy.Risk}
	if _, err := s.AppendApproval(context.Background(), actor, owner, "request-1", event); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("expected unknown audit outcome, got %v", err)
	}
	got, err := s.AppendApproval(context.Background(), actor, owner, "request-1", event)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == "" || commits.appendCalls != 1 || len(commits.events) != 1 {
		t.Fatalf("retry created a duplicate: event=%+v calls=%d events=%d", got, commits.appendCalls, len(commits.events))
	}
}

func TestAppendApprovalIntentWithoutReceiptIsNotReissuedAfterRetry(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	actor := ActorRef{Kind: "user", ID: "reviewer"}
	commits := &testCommits{plan: committedPlan(t), appendBeforeWriteErr: true}
	auditLog := &testAudit{}
	s := testService(t, &testAuthorizer{owner: owner}, &testDrafts{}, commits, &testFacts{}, auditLog)
	event := approvalRequest(commits.plan)

	if _, err := s.AppendApproval(context.Background(), actor, owner, "crash-window-key", event); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("first attempt = %v, want ErrOutcomeUnknown", err)
	}
	if commits.appendCalls != 1 || auditLog.intents != 1 {
		t.Fatalf("first attempt calls=%d intents=%d, want 1/1", commits.appendCalls, auditLog.intents)
	}
	if _, err := s.AppendApproval(context.Background(), actor, owner, "crash-window-key", event); !errors.Is(err, audit.ErrOutcomeUnknown) {
		t.Fatalf("retry with durable intent and no receipt = %v, want ErrOutcomeUnknown", err)
	}
	if commits.appendCalls != 1 || auditLog.intents != 1 {
		t.Fatalf("retry duplicated operation: append calls=%d intents=%d", commits.appendCalls, auditLog.intents)
	}
}

func TestAppendApprovalReconcilesRepositoryErrorAfterDurableAppend(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	commits := &testCommits{plan: committedPlan(t), appendAfterWriteErr: true}
	s := testService(t, &testAuthorizer{owner: owner}, &testDrafts{}, commits, &testFacts{}, &testAudit{})
	event := ApprovalEvent{PlanID: commits.plan.ID, PlanDigest: commits.plan.Digest, Decision: DecisionApprove,
		Scope: []string{}, TargetDigest: commits.plan.Payload.Target.SnapshotDigest, PolicyRef: commits.plan.Payload.Policy.PolicyRef,
		PolicyRevision: commits.plan.Payload.Policy.PolicyRevision, Risk: commits.plan.Payload.Policy.Risk}
	got, err := s.AppendApproval(context.Background(), ActorRef{Kind: "user", ID: "reviewer"}, owner, "request-2", event)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID == "" || commits.appendCalls != 1 || len(commits.events) != 1 {
		t.Fatal("append was not reconciled idempotently")
	}
}

func TestAllServiceReadPathsAuthorizeBeforeRepositoryAccess(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	authz := &testAuthorizer{owner: owner, err: ErrForbidden}
	drafts := &testDrafts{}
	commits := &testCommits{}
	s := testService(t, authz, drafts, commits, &testFacts{}, &testAudit{})
	actor := ActorRef{Kind: "user", ID: "alice"}
	if _, err := s.UpdateDraft(context.Background(), actor, owner, "draft-1", 1, validPayload()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("UpdateDraft: %v", err)
	}
	if _, err := s.CommitDraft(context.Background(), actor, owner, "draft-1", 1, "commit-key"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("CommitDraft: %v", err)
	}
	if _, err := s.AppendApproval(context.Background(), actor, owner, "approval-key", ApprovalEvent{PlanID: "plan-1"}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("AppendApproval: %v", err)
	}
	if drafts.reads != 0 || commits.planReads != 0 || commits.approvalReads != 0 {
		t.Fatalf("repository reads before auth: drafts=%d plans=%d idempotency=%d", drafts.reads, commits.planReads, commits.approvalReads)
	}
}

func TestAppendApprovalSameKeyDifferentDigestConflicts(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	commits := &testCommits{plan: committedPlan(t)}
	s := testService(t, &testAuthorizer{owner: owner}, &testDrafts{}, commits, &testFacts{}, &testAudit{})
	actor := ActorRef{Kind: "user", ID: "reviewer"}
	event := approvalRequest(commits.plan)
	if _, err := s.AppendApproval(context.Background(), actor, owner, "same-key", event); err != nil {
		t.Fatal(err)
	}
	event.Decision = DecisionReject
	if _, err := s.AppendApproval(context.Background(), actor, owner, "same-key", event); !errors.Is(err, ErrConflict) {
		t.Fatalf("same key with different digest must conflict, got %v", err)
	}
	if commits.appendCalls != 1 || len(commits.events) != 1 {
		t.Fatal("conflicting retry created another approval event")
	}
}

func TestServiceRejectsCrossTenantRepositoryResults(t *testing.T) {
	tenantA := OwnerScope{Kind: OwnerOrganization, OrganizationID: "tenant-a"}
	tenantB := OwnerScope{Kind: OwnerOrganization, OrganizationID: "tenant-b"}
	drafts := &testDrafts{draft: Draft{ID: "draft-1", Owner: tenantB, Revision: 1, Payload: validPayload(), UpdatedAt: time.Now()}}
	commits := &testCommits{plan: committedPlan(t)}
	commits.plan.Owner = tenantB
	s := testService(t, &testAuthorizer{owner: tenantA}, drafts, commits, &testFacts{}, &testAudit{})
	actor := ActorRef{Kind: "user", ID: "alice"}
	if _, err := s.UpdateDraft(context.Background(), actor, tenantA, "draft-1", 1, validPayload()); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-tenant draft read must be rejected, got %v", err)
	}
	if _, err := s.ApprovalState(context.Background(), actor, tenantA, commits.plan.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("cross-tenant plan read must be rejected, got %v", err)
	}
	if commits.listReads != 0 {
		t.Fatal("approval list was read for a cross-tenant Plan")
	}
}

func TestCreateDraftRejectsFactsForDifferentTenant(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	drafts := &testDrafts{}
	facts := &testFacts{wrongOwner: true}
	s := testService(t, &testAuthorizer{owner: owner}, drafts, &testCommits{}, facts, &testAudit{})
	_, err := s.CreateDraft(context.Background(), ActorRef{Kind: "user", ID: "alice"}, owner, "draft-tenant", validPayload())
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected trusted facts tenant mismatch rejection, got %v", err)
	}
	if drafts.draft.ID != "" {
		t.Fatal("draft persisted with facts from another tenant")
	}
}

func approvalRequest(p Plan) ApprovalEvent {
	return ApprovalEvent{
		PlanID: p.ID, PlanDigest: p.Digest, Decision: DecisionApprove, Scope: []string{},
		TargetDigest: p.Payload.Target.SnapshotDigest, PolicyRef: p.Payload.Policy.PolicyRef,
		PolicyRevision: p.Payload.Policy.PolicyRevision, Risk: p.Payload.Policy.Risk,
	}
}

func TestAppendApprovalRevocationRequiresEarlierApproval(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	plan := committedPlan(t)
	approve := approvalRequest(plan)
	approve.ID, approve.AuditEventID = "approval-original", "audit-original"
	approve.Approver = ActorRef{Kind: "user", ID: "reviewer"}
	approve.OccurredAt = time.Now().UTC()
	base := func() ApprovalEvent {
		return ApprovalEvent{PlanID: plan.ID, PlanDigest: plan.Digest, Owner: owner, Approver: ActorRef{Kind: "user", ID: "owner"},
			Decision: DecisionRevoke, RevokesEventID: approve.ID, Scope: []string{}, TargetDigest: plan.Payload.Target.SnapshotDigest,
			PolicyRef: plan.Payload.Policy.PolicyRef, PolicyRevision: plan.Payload.Policy.PolicyRevision, Risk: plan.Payload.Policy.Risk,
			OccurredAt: approve.OccurredAt.Add(time.Second)}
	}
	revokeOfOther := approve
	revokeOfOther.ID, revokeOfOther.AuditEventID = "prior-revoke", "audit-prior-revoke"
	revokeOfOther.Decision = DecisionRevoke
	revokeOfOther.RevokesEventID = approve.ID
	revokeOfOther.OccurredAt = approve.OccurredAt.Add(time.Second)
	cases := []struct {
		name    string
		history []ApprovalEvent
		target  string
	}{
		{name: "unknown_reference", target: "missing-approval"},
		{name: "reject_reference", history: []ApprovalEvent{func() ApprovalEvent {
			e := approve
			e.Decision = DecisionReject
			return e
		}()}},
		{name: "revoke_reference", history: []ApprovalEvent{approve, revokeOfOther}, target: revokeOfOther.ID},
		{name: "different_plan", history: []ApprovalEvent{func() ApprovalEvent {
			e := approve
			e.PlanID = "other-plan"
			return e
		}()}},
		{name: "different_digest", history: []ApprovalEvent{func() ApprovalEvent {
			e := approve
			e.PlanDigest = Digest([]byte("other"))
			return e
		}()}},
		{name: "different_owner", history: []ApprovalEvent{func() ApprovalEvent {
			e := approve
			e.Owner = OwnerScope{Kind: OwnerOrganization, OrganizationID: "other-org"}
			return e
		}()}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			commits := &testCommits{plan: plan, events: append([]ApprovalEvent(nil), tc.history...)}
			auditLog := &testAudit{}
			s := testService(t, &testAuthorizer{owner: owner}, &testDrafts{}, commits, &testFacts{}, auditLog)
			revoke := base()
			if tc.target != "" {
				revoke.RevokesEventID = tc.target
			}
			_, err := s.AppendApproval(context.Background(), ActorRef{Kind: "user", ID: "owner"}, owner, "revoke-"+tc.name, revoke)
			if !errors.Is(err, ErrApproval) {
				t.Fatalf("expected ErrApproval, got %v", err)
			}
			if commits.appendCalls != 0 || len(commits.events) != len(tc.history) || auditLog.intents != 0 {
				t.Fatalf("invalid revoke reached persistence/audit: calls=%d events=%d intents=%d", commits.appendCalls, len(commits.events), auditLog.intents)
			}
		})
	}
}

func TestAppendApprovalValidRevokePreservesAppendOnlyHistory(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	plan := committedPlan(t)
	commits := &testCommits{plan: plan}
	s := testService(t, &testAuthorizer{owner: owner}, &testDrafts{}, commits, &testFacts{}, &testAudit{})
	actor := ActorRef{Kind: "user", ID: "reviewer"}
	approved, err := s.AppendApproval(context.Background(), actor, owner, "approve-key", approvalRequest(plan))
	if err != nil {
		t.Fatal(err)
	}
	revoke := ApprovalEvent{PlanID: plan.ID, PlanDigest: plan.Digest, Decision: DecisionRevoke, RevokesEventID: approved.ID,
		Scope: []string{}, TargetDigest: plan.Payload.Target.SnapshotDigest, PolicyRef: plan.Payload.Policy.PolicyRef,
		PolicyRevision: plan.Payload.Policy.PolicyRevision, Risk: plan.Payload.Policy.Risk}
	if _, err := s.AppendApproval(context.Background(), ActorRef{Kind: "user", ID: "owner"}, owner, "revoke-key", revoke); err != nil {
		t.Fatal(err)
	}
	if len(commits.events) != 2 || commits.events[0].ID != approved.ID || commits.events[0].Decision != DecisionApprove || commits.events[1].Decision != DecisionRevoke {
		t.Fatalf("approval history was rewritten instead of appended: %+v", commits.events)
	}
}

func TestAppendApprovalConcurrentRevocationsAreSerialized(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	plan := committedPlan(t)
	commits := &testCommits{plan: plan}
	s := testService(t, &testAuthorizer{owner: owner}, &testDrafts{}, commits, &testFacts{}, &testAudit{})
	approved, err := s.AppendApproval(context.Background(), ActorRef{Kind: "user", ID: "reviewer"}, owner, "approve-concurrent", approvalRequest(plan))
	if err != nil {
		t.Fatal(err)
	}
	revoke := func(key string) error {
		e := ApprovalEvent{PlanID: plan.ID, PlanDigest: plan.Digest, Decision: DecisionRevoke, RevokesEventID: approved.ID,
			Scope: []string{}, TargetDigest: plan.Payload.Target.SnapshotDigest, PolicyRef: plan.Payload.Policy.PolicyRef,
			PolicyRevision: plan.Payload.Policy.PolicyRevision, Risk: plan.Payload.Policy.Risk}
		_, err := s.AppendApproval(context.Background(), ActorRef{Kind: "user", ID: "owner"}, owner, key, e)
		return err
	}
	start := make(chan struct{})
	results := make(chan error, 2)
	for _, key := range []string{"revoke-concurrent-a", "revoke-concurrent-b"} {
		go func(k string) { <-start; results <- revoke(k) }(key)
	}
	close(start)
	first, second := <-results, <-results
	successes, rejected := 0, 0
	for _, err := range []error{first, second} {
		if err == nil {
			successes++
		} else if errors.Is(err, ErrApproval) {
			rejected++
		} else {
			t.Fatalf("unexpected concurrent result: %v", err)
		}
	}
	if successes != 1 || rejected != 1 {
		t.Fatalf("expected one winning revoke and one rejected transition, got success=%d rejected=%d", successes, rejected)
	}
	if len(commits.events) != 2 || commits.events[0].Decision != DecisionApprove || commits.events[1].Decision != DecisionRevoke {
		t.Fatalf("expected exactly one appended revoke: %+v", commits.events)
	}
}

func TestTargetSelectionRequiresValidSnapshotReference(t *testing.T) {
	for _, ref := range []string{"", "contains spaces", "bad<id"} {
		if err := (TargetSelection{SnapshotRef: ref}).Validate(); err == nil {
			t.Fatalf("invalid snapshot reference %q was accepted", ref)
		}
	}
	if err := (TargetSelection{SnapshotRef: "snapshot-1"}).Validate(); err != nil {
		t.Fatalf("valid snapshot reference rejected: %v", err)
	}
}

func TestGetDraftAuthorizesBeforeRepositoryRead(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	actor := ActorRef{Kind: "user", ID: "user-1"}
	authorizer := &testAuthorizer{owner: owner, err: ErrForbidden}
	drafts := &testDrafts{}
	svc, err := NewService(ServiceDeps{
		Drafts: drafts, Commits: &testCommits{}, Catalog: testCatalog{}, Facts: &testFacts{},
		Access: authorizer, Audit: &testAudit{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.GetDraft(context.Background(), actor, owner, "draft-1"); !errors.Is(err, ErrForbidden) {
		t.Fatalf("unauthorized Draft read should fail closed, got %v", err)
	}
	if drafts.reads != 0 {
		t.Fatalf("Draft repository was called before authorization: reads=%d", drafts.reads)
	}
	if authorizer.calls != 1 {
		t.Fatalf("expected exactly one authorization check, got %d", authorizer.calls)
	}
}
