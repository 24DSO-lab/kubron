// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"errors"
	"reflect"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
)

func TestDesktopPlanAPIIsExportedAndUsesCurrentSessionIdentity(t *testing.T) {
	methods := reflect.TypeOf((*App)(nil))
	for _, name := range []string{
		"CreatePlanDraft", "UpdatePlanDraft", "CommitPlanDraft", "GetPlanDraft", "GetPlan",
		"AppendPlanApproval", "GetPlanApprovalState", "GetPlanCatalog",
	} {
		if _, ok := methods.MethodByName(name); !ok {
			t.Errorf("Wails-composed App does not expose %s", name)
		}
	}

	a := startedDesktop(t)
	admin, err := a.auth.Setup("admin", testPass)
	if err != nil {
		t.Fatal(err)
	}
	actor, owner, err := a.planSession()
	if err != nil {
		t.Fatal(err)
	}
	if actor != (plan.ActorRef{Kind: "user", ID: admin.ID}) {
		t.Fatalf("Plan actor was not derived from current session: %+v", actor)
	}
	if owner != (plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}) {
		t.Fatalf("Plan owner was not derived from local organization: %+v", owner)
	}
	a.auth.Logout()
	if _, _, err := a.planSession(); err == nil {
		t.Fatal("Plan API retained an actor after logout")
	}
}

func TestPlanApprovalInputContainsNoClientSecurityFacts(t *testing.T) {
	typ := reflect.TypeOf(PlanApprovalInput{})
	for _, name := range []string{"Actor", "Owner", "PolicyDecision", "IdentityBinding", "RevisionVector", "TargetDigest", "PlanDigest"} {
		if _, ok := typ.FieldByName(name); ok {
			t.Errorf("PlanApprovalInput exposes client-controlled security field %q", name)
		}
	}
}

func TestDesktopPlanAuthorizerAllowsReadOnlyUserToReadDraft(t *testing.T) {
	a := startedDesktop(t)
	if _, err := a.auth.Setup("admin", testPass); err != nil {
		t.Fatal(err)
	}
	user, err := a.auth.CreateUser("reader", testPass, auth.RoleUser)
	if err != nil {
		t.Fatal(err)
	}
	a.auth.Logout()
	if _, err := a.auth.Login(t.Context(), "reader", testPass); err != nil {
		t.Fatal(err)
	}
	if err := a.auth.ChangePassword(t.Context(), testPass, "different-test-password"); err != nil {
		t.Fatal(err)
	}

	d := desktopPlanAuthorizer{app: a}
	actor := plan.ActorRef{Kind: "user", ID: user.ID}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	if _, err := d.ResolveOwnerAndAuthorizePlan(t.Context(), actor, owner, plan.ActionDraftRead); err != nil {
		t.Fatalf("PermRead user could not read Draft: %v", err)
	}
	if _, err := d.ResolveOwnerAndAuthorizePlan(t.Context(), actor, owner, plan.ActionDraftUpdate); err == nil {
		t.Fatal("read-only user was allowed to update Draft")
	}
}

func TestDesktopAndWebPlanAuthorizationShareActionPermissionMatrix(t *testing.T) {
	cases := []struct {
		action string
		want   auth.Permission
	}{
		{action: plan.ActionDraftRead, want: auth.PermRead},
		{action: plan.ActionPlanRead, want: auth.PermRead},
		{action: plan.ActionApprovalRead, want: auth.PermRead},
		{action: plan.ActionDraftCreate, want: auth.PermOperate},
		{action: plan.ActionDraftUpdate, want: auth.PermOperate},
		{action: plan.ActionCommit, want: auth.PermOperate},
		{action: plan.ActionApprovalAppend, want: auth.PermOperate},
	}
	for _, tc := range cases {
		got, err := planPermissionForAction(tc.action)
		if err != nil || got != tc.want {
			t.Errorf("Plan action %q permission = %q, err=%v; want %q", tc.action, got, err, tc.want)
		}
	}
	if _, err := planPermissionForAction("unknown.action"); !errors.Is(err, plan.ErrForbidden) {
		t.Fatalf("unknown Plan action = %v, want fail-closed plan.ErrForbidden", err)
	}
}


func TestGetPlanCatalogReturnsTrustedDefinitionsForCurrentSession(t *testing.T) {
	a := startedDesktop(t)
	if _, err := a.auth.Setup("admin", testPass); err != nil {
		t.Fatal(err)
	}
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	SetPlanCatalog(a, catalog)

	view, err := a.GetPlanCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if view.Version == "" || len(view.Operations) == 0 || len(view.Actions) == 0 {
		t.Fatalf("catalog view is incomplete: %+v", view)
	}

	a.auth.Logout()
	if _, err := a.GetPlanCatalog(); err == nil {
		t.Fatal("catalog was exposed after logout")
	}
}
