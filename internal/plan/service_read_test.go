// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestGetPlanAuthorizesBeforeRepositoryRead(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	authz := &testAuthorizer{owner: owner, err: ErrForbidden}
	commits := &testCommits{plan: committedPlan(t)}
	svc := testService(t, authz, &testDrafts{}, commits, &testFacts{}, &testAudit{})

	_, err := svc.GetPlan(context.Background(), ActorRef{Kind: "user", ID: "alice"}, owner, commits.plan.ID)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("GetPlan error = %v, want ErrForbidden", err)
	}
	if commits.planReads != 0 {
		t.Fatalf("unauthorized GetPlan touched repository %d times", commits.planReads)
	}
}

func TestGetPlanRejectsPlanOwnedByAnotherTenant(t *testing.T) {
	requested := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	foreign := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-2"}
	p := committedPlan(t)
	p.Owner = foreign
	commits := &testCommits{plan: p}
	svc := testService(t, &testAuthorizer{owner: requested}, &testDrafts{}, commits, &testFacts{}, &testAudit{})

	_, err := svc.GetPlan(context.Background(), ActorRef{Kind: "user", ID: "alice"}, requested, p.ID)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("GetPlan error = %v, want ErrForbidden", err)
	}
	if commits.planReads != 1 {
		t.Fatalf("authorized read should consult repository once, got %d", commits.planReads)
	}
}

func TestGetPlanReturnsValidatedImmutablePlan(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t)
	commits := &testCommits{plan: p}
	svc := testService(t, &testAuthorizer{owner: owner}, &testDrafts{}, commits, &testFacts{}, &testAudit{})

	got, err := svc.GetPlan(context.Background(), ActorRef{Kind: "user", ID: "alice"}, owner, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != p.ID || got.Digest != p.Digest || got.AuditEventID != p.AuditEventID {
		t.Fatalf("GetPlan changed immutable identity: got=%+v want=%+v", got, p)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("GetPlan returned an invalid Plan: %v", err)
	}
}


func TestGetDraftAuthorizesBeforeRepositoryRead(t *testing.T) {
	owner := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	authz := &testAuthorizer{owner: owner, err: ErrForbidden}
	drafts := &testDrafts{draft: Draft{ID: "draft-1", Owner: owner, Revision: 1, Payload: committedPlan(t).Payload, UpdatedAt: time.Now().UTC()}}
	svc := testService(t, authz, drafts, &testCommits{}, &testFacts{}, &testAudit{})

	_, err := svc.GetDraft(context.Background(), ActorRef{Kind: "user", ID: "alice"}, owner, drafts.draft.ID)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("GetDraft error = %v, want ErrForbidden", err)
	}
	if drafts.reads != 0 {
		t.Fatalf("unauthorized GetDraft touched repository %d times", drafts.reads)
	}
}

func TestGetDraftRejectsForeignOwnerAndInvalidDraft(t *testing.T) {
	requested := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}
	foreign := OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-2"}
	draft := Draft{ID: "draft-1", Owner: foreign, Revision: 1, Payload: committedPlan(t).Payload, UpdatedAt: time.Now().UTC()}
	drafts := &testDrafts{draft: draft}
	svc := testService(t, &testAuthorizer{owner: requested}, drafts, &testCommits{}, &testFacts{}, &testAudit{})

	_, err := svc.GetDraft(context.Background(), ActorRef{Kind: "user", ID: "alice"}, requested, draft.ID)
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("foreign Draft owner error = %v, want ErrForbidden", err)
	}
	if drafts.reads != 1 {
		t.Fatalf("authorized read should consult repository once, got %d", drafts.reads)
	}

	drafts.draft.Owner = requested
	drafts.draft.Revision = 0
	_, err = svc.GetDraft(context.Background(), ActorRef{Kind: "user", ID: "alice"}, requested, draft.ID)
	if !errors.Is(err, ErrInvalid) {
		t.Fatalf("invalid Draft error = %v, want ErrInvalid", err)
	}
}
