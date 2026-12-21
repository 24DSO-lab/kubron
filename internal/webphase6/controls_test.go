// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/pkg/ext"
)

type controlsUsers struct {
	data *ext.UserData
	err  error
}

func (u controlsUsers) Load() (*ext.UserData, error) { return u.data, u.err }
func (u controlsUsers) Save(*ext.UserData) error     { return nil }

type controlsOwners struct {
	owner target.ClusterOwner
	err   error
}

func (o controlsOwners) ResolveClusterOwner(context.Context, string) (target.ClusterOwner, error) {
	return o.owner, o.err
}

func controlsAccessFixture(t *testing.T) *webControlsAccess {
	t.Helper()
	users := controlsUsers{data: &ext.UserData{Users: []ext.UserRecord{
		{ID: "tenant-admin", Role: string(auth.RoleAdmin)},
		{ID: "tenant-user", Role: string(auth.RoleUser)},
		{ID: "deployment-operator", Role: string(auth.RoleUser)},
		{ID: "disabled-operator", Role: string(auth.RoleAdmin), Disabled: true},
	}}}
	access, err := newWebControlsAccess(users, "org-1", controlsOwners{owner: target.ClusterOwner{OrgID: "org-1", TeamID: "team-1"}}, []string{"deployment-operator", "disabled-operator"})
	if err != nil {
		t.Fatal(err)
	}
	return access
}

func TestControlsAccessSeparatesDeploymentOperatorsFromTenantAdmins(t *testing.T) {
	a := controlsAccessFixture(t)
	ctx := context.Background()
	global := autonomy.KillSwitchScope{Kind: autonomy.KillScopeGlobal, DeploymentID: "deployment-1"}
	if err := a.AuthorizeKillSwitch(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, global, true); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("tenant admin implicitly gained deployment-wide authority: %v", err)
	}
	if err := a.AuthorizeKillSwitch(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "deployment-operator"}, global, true); err != nil {
		t.Fatalf("configured deployment operator was denied: %v", err)
	}
	if err := a.AuthorizeKillSwitch(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "disabled-operator"}, global, true); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("disabled deployment operator was accepted: %v", err)
	}
}

func TestControlsAccessRequiresTenantAdminAndAuthoritativeClusterOwner(t *testing.T) {
	a := controlsAccessFixture(t)
	ctx := context.Background()
	orgScope := autonomy.KillSwitchScope{Kind: autonomy.KillScopeOrganization, DeploymentID: "deployment-1", OrganizationID: "org-1"}
	if err := a.AuthorizeKillSwitch(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-user"}, orgScope, true); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("tenant user changed organization control: %v", err)
	}
	if err := a.AuthorizeKillSwitch(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, orgScope, true); err != nil {
		t.Fatalf("tenant admin could not change organization control: %v", err)
	}
	clusterScope := autonomy.KillSwitchScope{Kind: autonomy.KillScopeCluster, DeploymentID: "deployment-1", OrganizationID: "org-1", ClusterID: "cluster-1"}
	if err := a.AuthorizeKillSwitch(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, clusterScope, true); err != nil {
		t.Fatalf("tenant admin could not change owned cluster control: %v", err)
	}
	a.owners = controlsOwners{owner: target.ClusterOwner{OrgID: "org-other"}}
	if err := a.AuthorizeKillSwitch(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, clusterScope, true); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("cross-organization cluster owner was accepted: %v", err)
	}
}

func TestControlsAccessFailsClosedWhenPermissionSourceIsUnavailable(t *testing.T) {
	a := controlsAccessFixture(t)
	a.users = controlsUsers{err: errors.New("database detail")}
	scope := autonomy.KillSwitchScope{Kind: autonomy.KillScopeOrganization, DeploymentID: "deployment-1", OrganizationID: "org-1"}
	if err := a.AuthorizeKillSwitch(context.Background(), autonomy.Actor{Kind: autonomy.ActorUser, ID: "tenant-admin"}, scope, true); !errors.Is(err, autonomy.ErrUnavailable) {
		t.Fatalf("permission-store outage was not fail-closed: %v", err)
	}
}

func TestControlsAccessAuthorizesTriggerSourceMutationOnlyForTenantAdmins(t *testing.T) {
	a := controlsAccessFixture(t)
	ctx := context.Background()
	if err := a.AuthorizeTriggerSourceMutation(ctx, identity.ActorRef{Kind: identity.ActorUser, ID: "tenant-user"}, "org-1", "source-1"); !errors.Is(err, autonomy.ErrForbidden) {
		t.Fatalf("tenant user changed a trigger source: %v", err)
	}
	if err := a.AuthorizeTriggerSourceMutation(ctx, identity.ActorRef{Kind: identity.ActorUser, ID: "tenant-admin"}, "org-1", "source-1"); err != nil {
		t.Fatalf("tenant admin could not manage trigger source: %v", err)
	}
}
