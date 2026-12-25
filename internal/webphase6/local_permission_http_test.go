// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"testing"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/pkg/ext"
)

type localPermissionUsers struct{ records []ext.UserRecord }

func (u localPermissionUsers) Load() (*ext.UserData, error) {
	return &ext.UserData{Users: u.records}, nil
}
func (localPermissionUsers) Save(*ext.UserData) error { return nil }

type localPermissionDirectory struct{ members []auth.Member }

func (localPermissionDirectory) DefaultTeam() string                       { return "" }
func (localPermissionDirectory) Teams() ([]auth.Team, error)               { return nil, nil }
func (localPermissionDirectory) CreateTeam(string) (*auth.Team, error)     { return nil, nil }
func (localPermissionDirectory) RenameTeam(string, string) error           { return nil }
func (localPermissionDirectory) DeleteTeam(string) error                   { return nil }
func (d localPermissionDirectory) Members(string) ([]auth.Member, error)   { return d.members, nil }
func (localPermissionDirectory) SetMember(string, string, auth.Role) error { return nil }
func (localPermissionDirectory) RemoveMember(string, string) error         { return nil }
func (localPermissionDirectory) MoveCluster(string, string) error          { return nil }

func TestLocalPermissionAdminRequiresMatchingAdministratorScope(t *testing.T) {
	admin := webLocalPermissionAdmin{access: &webControlsAccess{orgID: "org-a", users: localPermissionUsers{records: []ext.UserRecord{
		{ID: "org-admin", Role: string(auth.RoleAdmin)}, {ID: "team-admin", Role: string(auth.RoleUser)},
	}}, directory: localPermissionDirectory{members: []auth.Member{{UserID: "team-admin", Role: auth.RoleAdmin}}}}}
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-a", OrgID: "org-a"}
	ctx := context.Background()
	if err := admin.AuthorizeLocalPermissionGrant(ctx, identity.ActorRef{Kind: identity.ActorUser, ID: "org-admin"}, principal, "cluster-a", "team-a", authorization.LocalPermissionCreate, identity.ActorRef{}); err == nil {
		t.Fatal("Organization Admin without Team membership must not issue a Team-owned grant")
	}
	if err := admin.AuthorizeLocalPermissionGrant(ctx, identity.ActorRef{Kind: identity.ActorUser, ID: "team-admin"}, principal, "cluster-a", "team-a", authorization.LocalPermissionCreate, identity.ActorRef{}); err != nil {
		t.Fatalf("Team Admin of the owning Team should issue the grant: %v", err)
	}
	if err := admin.AuthorizeLocalPermissionGrant(ctx, identity.ActorRef{Kind: identity.ActorUser, ID: "org-admin"}, principal, "cluster-a", "", authorization.LocalPermissionCreate, identity.ActorRef{}); err != nil {
		t.Fatalf("Organization Admin should issue an Organization-owned grant: %v", err)
	}
}
