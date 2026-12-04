// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"errors"
	"testing"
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
