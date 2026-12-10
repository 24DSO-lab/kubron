// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
)

// approvalCatalog is the built-in catalog with a one-approver quorum on incident.open, so Plans need an
// Approval before a Run may exist. Same derivation as the Plan lifecycle integration test.
func approvalCatalog(t *testing.T) *actioncatalog.Catalog {
	t.Helper()
	base, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	action, err := base.Action(actioncatalog.Ref{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	operation, err := base.Operation(actioncatalog.Ref{ID: "incident.investigate", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	action.Approvals = &actioncatalog.ApprovalRequirements{Quorum: 1, RequireApproverDistinctFromInitiator: true, AllowedApproverKinds: []string{"user"}}
	c, err := actioncatalog.New(actioncatalog.Definition{Action: &action}, actioncatalog.Definition{Operation: &operation})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (f *revalFixture) loginAs(name, password string) {
	f.t.Helper()
	f.pa.app.auth.Logout()
	if _, err := f.pa.app.auth.Login(context.Background(), name, password); err != nil {
		f.t.Fatalf("login %s: %v", name, err)
	}
}

func (f *revalFixture) newUser(name string, role auth.Role) string {
	f.t.Helper()
	const final = "created-user-password-1"
	a := f.pa.app
	if _, err := a.auth.CreateUser(name, lifecyclePassword, role); err != nil {
		f.t.Fatal(err)
	}
	f.loginAs(name, lifecyclePassword)
	if err := a.auth.ChangePassword(context.Background(), lifecyclePassword, final); err != nil {
		f.t.Fatal(err)
	}
	f.loginAs("admin", lifecyclePassword)
	return final
}

func (f *revalFixture) approve(p plan.Plan, reviewer, password, key string) {
	f.t.Helper()
	f.loginAs(reviewer, password)
	defer f.loginAs("admin", lifecyclePassword)
	if _, err := f.pa.app.AppendPlanApproval(PlanApprovalInput{PlanID: p.ID, Decision: plan.DecisionApprove,
		Scope: []string{}, IdempotencyKey: key}); err != nil {
		f.t.Fatalf("approve %s: %v", p.ID, err)
	}
}

// TestDesktopRunCreationEnforcesAuthorizationApprovalAndIdempotency drives the production App.createRun on the
// real File graph with the domain CreateRunService, the production authorizer and a test allowlist (the
// production allowlist is empty and stays so). No negative case may create a Run or reach an Action.
func TestDesktopRunCreationEnforcesAuthorizationApprovalAndIdempotency(t *testing.T) {
	ctx := context.Background()
	f := newRevalFixtureWith(t, approvalCatalog(t))
	a := f.pa.app
	adapter := &rrAdapter{}
	registry, err := production.NewRegistry(production.Entry{Action: plan.ActionRef{ID: "incident.open", Version: 1}, Adapter: adapter})
	if err != nil {
		t.Fatal(err)
	}
	reviewerPW := f.newUser("reviewer", auth.RoleOperator)
	f.newUser("plain", auth.RoleUser)
	p1, p2 := f.plan, f.commit("second-plan")
	runCount := func() int {
		page, _, err := f.pa.graph.Runs.ListRuns(ctx, rrLocalOwner, run.RunFilter{}, run.PageCursor{}, 50)
		if err != nil {
			t.Fatal(err)
		}
		return len(page)
	}

	t.Run("actor without the operate permission", func(t *testing.T) {
		f.loginAs("plain", "created-user-password-1")
		defer f.loginAs("admin", lifecyclePassword)
		if _, err := a.createRun(ctx, registry, p1.ID, run.Digest(p1.Digest), "k-unauth", ""); err == nil {
			t.Fatal("a user without PermOperate created a Run")
		}
	})
	t.Run("no session", func(t *testing.T) {
		a.auth.Logout()
		defer f.loginAs("admin", lifecyclePassword)
		if _, err := a.createRun(ctx, registry, p1.ID, run.Digest(p1.Digest), "k-nosession", ""); err == nil {
			t.Fatal("a Run was created without a session")
		}
	})
	t.Run("draft plan", func(t *testing.T) {
		d := f.draft()
		if _, err := a.createRun(ctx, registry, d.ID, run.Digest(p1.Digest), "k-draft", ""); !errors.Is(err, run.ErrPlanMismatch) {
			t.Fatalf("a Draft became the basis of a Run: %v", err)
		}
	})
	t.Run("wrong plan digest", func(t *testing.T) {
		wrong := run.Digest("sha256:0000000000000000000000000000000000000000000000000000000000000000")
		if _, err := a.createRun(ctx, registry, p1.ID, wrong, "k-digest", ""); !errors.Is(err, run.ErrPlanMismatch) {
			t.Fatalf("wrong digest: %v", err)
		}
	})
	t.Run("approval missing", func(t *testing.T) {
		if _, err := a.createRun(ctx, registry, p1.ID, run.Digest(p1.Digest), "k-noapproval", ""); !errors.Is(err, run.ErrPlanMismatch) {
			t.Fatalf("a Plan without Approval became a Run: %v", err)
		}
	})
	t.Run("approval of another plan", func(t *testing.T) {
		f.approve(p2, "reviewer", reviewerPW, "approve-p2")
		if _, err := a.createRun(ctx, registry, p1.ID, run.Digest(p1.Digest), "k-otherapproval", ""); !errors.Is(err, run.ErrPlanMismatch) {
			t.Fatalf("the Approval of another Plan was accepted: %v", err)
		}
	})
	t.Run("empty production allowlist blocks every Run", func(t *testing.T) {
		if _, err := a.CreateRun(ctx, p2.ID, run.Digest(p2.Digest), "k-prod", ""); !errors.Is(err, run.ErrPlanMismatch) {
			t.Fatalf("the production allowlist must refuse the Action: %v", err)
		}
	})
	if n := runCount(); n != 0 {
		t.Fatalf("%d Runs exist after only negative cases", n)
	}

	f.approve(p1, "reviewer", reviewerPW, "approve-p1")
	first, err := a.createRun(ctx, registry, p1.ID, run.Digest(p1.Digest), "k-same", "corr")
	if err != nil {
		t.Fatalf("a committed, approved Plan must become a Run: %v", err)
	}
	t.Run("same key same digest replays", func(t *testing.T) {
		again, err := a.createRun(ctx, registry, p1.ID, run.Digest(p1.Digest), "k-same", "corr")
		if err != nil || again.Run().ID() != first.Run().ID() {
			t.Fatalf("replay = %v, %v", again, err)
		}
		if n := runCount(); n != 1 {
			t.Fatalf("a replay created %d Runs", n)
		}
	})
	t.Run("same key different digest conflicts", func(t *testing.T) {
		_, err := a.createRun(ctx, registry, p2.ID, run.Digest(p2.Digest), "k-same", "corr")
		if !errors.Is(err, run.ErrIdempotencyConflict) {
			t.Fatalf("a reused key with another request must conflict: %v", err)
		}
		if n := runCount(); n != 1 {
			t.Fatalf("a conflicting key created %d Runs", n)
		}
	})
	if adapter.dispatches.Load() != 0 {
		t.Fatal("Run creation must never dispatch an Action")
	}
}

func TestDesktopRunAuthorizerRejectsOtherTenantsAndActors(t *testing.T) {
	ctx := context.Background()
	f := newRevalFixture(t)
	authz := desktopRunAuthorizer{app: f.pa.app}
	me := plan.ActorRef{Kind: "user", ID: f.user.ID}
	if err := authz.AuthorizeCreateRun(ctx, me, rrLocalOwner, f.plan.ID); err != nil {
		t.Fatalf("the signed-in administrator must be authorized: %v", err)
	}
	for name, c := range map[string]struct {
		actor plan.ActorRef
		owner run.OwnerScope
	}{
		"other organization": {me, plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "other-org"}},
		"team owner":         {me, plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: rrLocalOwner.OrganizationID, TeamID: "t1"}},
		"empty owner":        {me, plan.OwnerScope{}},
		"another user":       {plan.ActorRef{Kind: "user", ID: "somebody-else"}, rrLocalOwner},
		"service actor":      {plan.ActorRef{Kind: "service", ID: f.user.ID}, rrLocalOwner},
		"empty actor":        {plan.ActorRef{}, rrLocalOwner},
	} {
		if err := authz.AuthorizeCreateRun(ctx, c.actor, c.owner, f.plan.ID); !errors.Is(err, run.ErrForbidden) {
			t.Errorf("%s: authorized (%v)", name, err)
		}
	}
	f.pa.app.auth.Logout()
	if err := authz.AuthorizeCreateRun(ctx, me, rrLocalOwner, f.plan.ID); !errors.Is(err, run.ErrForbidden) {
		t.Errorf("after logout: %v", err)
	}
	// A Plan of the local tenant is invisible to any other tenant at the repository.
	other := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "other-org"}
	if _, err := f.pa.graph.Plans.GetPlan(ctx, other, f.plan.ID); err == nil {
		t.Fatal("a Plan was readable under another tenant")
	}
}

func TestWebRunOwnerScopeMatchesOrganizationTenant(t *testing.T) {
	org := "org-1"
	tests := []struct {
		name  string
		owner run.OwnerScope
		want  bool
	}{
		{name: "organization owner", owner: run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: org}, want: true},
		{name: "team owner in organization", owner: run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: org, TeamID: "team-1"}, want: true},
		{name: "team id is not organization id", owner: run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: org, TeamID: "org-1"}, want: true},
		{name: "foreign organization", owner: run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-2", TeamID: "team-1"}, want: false},
		{name: "missing team id", owner: run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: org}, want: false},
		{name: "empty owner", owner: run.OwnerScope{}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := webRunOwnerScopeMatches(tt.owner, org); got != tt.want {
				t.Fatalf("webRunOwnerScopeMatches(%+v, %q) = %v, want %v", tt.owner, org, got, tt.want)
			}
		})
	}
}
