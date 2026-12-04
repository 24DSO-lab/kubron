// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
)

func TestAuthorizeLocalActionRequiresMatchingActiveSessionAndRBAC(t *testing.T) {
	facts := actioncatalog.ActionFacts{
		Operation:                actioncatalog.Ref{ID: "workload.inspect.op", Version: 1},
		Action:                   actioncatalog.Ref{ID: "workload.inspect", Version: 1},
		RequiredLocalPermissions: []string{string(auth.PermRead)},
	}
	current := &auth.UserInfo{
		ID:          "user-1",
		Permissions: []auth.Permission{auth.PermRead},
	}
	if err := AuthorizeLocalAction(ActorRef{Kind: "user", ID: "user-1"}, current, facts); err != nil {
		t.Fatalf("authorized local user was rejected: %v", err)
	}

	cases := []struct {
		name  string
		actor ActorRef
		user  *auth.UserInfo
		want  error
	}{
		{name: "wrong actor kind", actor: ActorRef{Kind: "service", ID: "user-1"}, user: current, want: ErrForbidden},
		{name: "different session user", actor: ActorRef{Kind: "user", ID: "user-2"}, user: current, want: ErrForbidden},
		{name: "missing session", actor: ActorRef{Kind: "user", ID: "user-1"}, user: nil, want: ErrForbidden},
		{name: "disabled user", actor: ActorRef{Kind: "user", ID: "user-1"}, user: &auth.UserInfo{ID: "user-1", Disabled: true, Permissions: []auth.Permission{auth.PermRead}}, want: ErrForbidden},
		{name: "password change required", actor: ActorRef{Kind: "user", ID: "user-1"}, user: &auth.UserInfo{ID: "user-1", MustChangePassword: true, Permissions: []auth.Permission{auth.PermRead}}, want: ErrForbidden},
		{name: "permission denied", actor: ActorRef{Kind: "user", ID: "user-1"}, user: &auth.UserInfo{ID: "user-1", Permissions: []auth.Permission{auth.PermOperate}}, want: ErrForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuthorizeLocalAction(tc.actor, tc.user, facts); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestAuthorizeLocalActionFailsClosedForIncompleteOrHistoricalFacts(t *testing.T) {
	user := &auth.UserInfo{ID: "user-1", Permissions: []auth.Permission{auth.PermRead}}
	actor := ActorRef{Kind: "user", ID: "user-1"}
	cases := []struct {
		name  string
		facts actioncatalog.ActionFacts
	}{
		{name: "no permissions", facts: actioncatalog.ActionFacts{Operation: actioncatalog.Ref{ID: "workload.inspect.op", Version: 1}, Action: actioncatalog.Ref{ID: "workload.inspect", Version: 1}}},
		{name: "missing operation", facts: actioncatalog.ActionFacts{Action: actioncatalog.Ref{ID: "workload.inspect", Version: 1}, RequiredLocalPermissions: []string{"read"}}},
		{name: "unsupported technical capabilities", facts: actioncatalog.ActionFacts{Operation: actioncatalog.Ref{ID: "workload.inspect.op", Version: 1}, Action: actioncatalog.Ref{ID: "workload.inspect", Version: 1}, RequiredCapabilities: []actioncatalog.CapabilityRequirement{{Name: "kubernetes.read"}}, RequiredLocalPermissions: []string{"read"}}},
		{name: "historical catalog", facts: actioncatalog.ActionFacts{Historical: true, Operation: actioncatalog.Ref{ID: "workload.inspect.op", Version: 1}, Action: actioncatalog.Ref{ID: "workload.inspect", Version: 1}, RequiredLocalPermissions: []string{"read"}}},
		{name: "missing action version", facts: actioncatalog.ActionFacts{Operation: actioncatalog.Ref{ID: "workload.inspect.op", Version: 1}, Action: actioncatalog.Ref{ID: "workload.inspect"}, RequiredLocalPermissions: []string{"read"}}},
		{name: "unknown permission", facts: actioncatalog.ActionFacts{Operation: actioncatalog.Ref{ID: "workload.inspect.op", Version: 1}, Action: actioncatalog.Ref{ID: "workload.inspect", Version: 1}, RequiredLocalPermissions: []string{"future.permission"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := AuthorizeLocalAction(actor, user, tc.facts); !errors.Is(err, ErrUnavailable) {
				t.Fatalf("got %v, want ErrUnavailable", err)
			}
		})
	}
}
