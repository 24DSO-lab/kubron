// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/pkg/ext"
)

// webControlsAccess is the Web-only authorization boundary for control-plane mutations.
// Tenant-owned scopes require an active Organization administrator and, for Cluster scopes,
// an authoritative cluster-owner match. Global and server-owned Action scopes require the
// explicit deployment operator allowlist; an Organization administrator is not implicitly a
// deployment operator.
type webControlsAccess struct {
	users     ext.UserBackend
	orgID     string
	owners    target.OwnershipResolver
	operators map[string]struct{}
}

func newWebControlsAccess(users ext.UserBackend, orgID string, owners target.OwnershipResolver, operatorIDs []string) (*webControlsAccess, error) {
	if users == nil || !identity.ValidID(orgID) || owners == nil {
		return nil, autonomy.ErrInvalid
	}
	operators := make(map[string]struct{}, len(operatorIDs))
	for _, id := range operatorIDs {
		if !identity.ValidID(id) {
			return nil, autonomy.ErrInvalid
		}
		if _, exists := operators[id]; exists {
			return nil, autonomy.ErrInvalid
		}
		operators[id] = struct{}{}
	}
	return &webControlsAccess{users: users, orgID: orgID, owners: owners, operators: operators}, nil
}

func (a *webControlsAccess) activeUser(ctx context.Context, id string) (ext.UserRecord, error) {
	if a == nil || ctx.Err() != nil || !identity.ValidID(id) {
		return ext.UserRecord{}, autonomy.ErrForbidden
	}
	data, err := a.users.Load()
	if err != nil || data == nil {
		return ext.UserRecord{}, autonomy.ErrUnavailable
	}
	for _, user := range data.Users {
		if user.ID != id {
			continue
		}
		if user.Disabled || user.MustChangePassword || !auth.Role(user.Role).Valid() {
			return ext.UserRecord{}, autonomy.ErrForbidden
		}
		return user, nil
	}
	return ext.UserRecord{}, autonomy.ErrForbidden
}

func (a *webControlsAccess) deploymentOperator(ctx context.Context, actor autonomy.Actor) error {
	if actor.Kind != autonomy.ActorUser || !identity.ValidID(actor.ID) {
		return autonomy.ErrForbidden
	}
	if _, ok := a.operators[actor.ID]; !ok {
		return autonomy.ErrForbidden
	}
	_, err := a.activeUser(ctx, actor.ID)
	return err
}

func (a *webControlsAccess) tenantAdmin(ctx context.Context, actor autonomy.Actor, organizationID string, permission auth.Permission) error {
	if a == nil {
		return autonomy.ErrUnavailable
	}
	if actor.Kind != autonomy.ActorUser || organizationID != a.orgID {
		return autonomy.ErrForbidden
	}
	user, err := a.activeUser(ctx, actor.ID)
	if err != nil {
		return err
	}
	if !auth.Role(user.Role).Has(permission) {
		return autonomy.ErrForbidden
	}
	return nil
}

func (a *webControlsAccess) AuthorizeTriggerSourceMutation(ctx context.Context, actor identity.ActorRef, organizationID, sourceID string) error {
	if actor.Kind != identity.ActorUser || !identity.ValidID(sourceID) {
		return autonomy.ErrForbidden
	}
	return a.tenantAdmin(ctx, autonomy.Actor{Kind: autonomy.ActorUser, ID: actor.ID}, organizationID, auth.PermUsersManage)
}

func (a *webControlsAccess) AuthorizeKillSwitch(ctx context.Context, actor autonomy.Actor, scope autonomy.KillSwitchScope, _ bool) error {
	if a == nil {
		return autonomy.ErrUnavailable
	}
	switch scope.Kind {
	case autonomy.KillScopeGlobal:
		return a.deploymentOperator(ctx, actor)
	case autonomy.KillScopeAction:
		if scope.OrganizationID == "" {
			return a.deploymentOperator(ctx, actor)
		}
		return a.tenantAdmin(ctx, actor, scope.OrganizationID, auth.PermUsersManage)
	case autonomy.KillScopeOrganization:
		return a.tenantAdmin(ctx, actor, scope.OrganizationID, auth.PermUsersManage)
	case autonomy.KillScopeCluster:
		if err := a.tenantAdmin(ctx, actor, scope.OrganizationID, auth.PermClusterManage); err != nil {
			return err
		}
		owner, err := a.owners.ResolveClusterOwner(ctx, scope.ClusterID)
		if err != nil {
			if errors.Is(err, target.ErrNotFound) {
				return autonomy.ErrForbidden
			}
			return autonomy.ErrUnavailable
		}
		if owner.OrgID != scope.OrganizationID {
			return autonomy.ErrForbidden
		}
		return nil
	default:
		return autonomy.ErrForbidden
	}
}

func (a *webControlsAccess) AuthorizeRollout(ctx context.Context, actor autonomy.Actor, scope autonomy.RolloutScope) error {
	if a == nil {
		return autonomy.ErrUnavailable
	}
	if err := a.tenantAdmin(ctx, actor, scope.OrganizationID, auth.PermClusterManage); err != nil {
		return err
	}
	owner, err := a.owners.ResolveClusterOwner(ctx, scope.ClusterID)
	if err != nil {
		if errors.Is(err, target.ErrNotFound) {
			return autonomy.ErrForbidden
		}
		return autonomy.ErrUnavailable
	}
	if owner.OrgID != scope.OrganizationID {
		return autonomy.ErrForbidden
	}
	return nil
}

// NewControlsService composes the durable PostgreSQL control repositories with
// server-owned deployment identity and Web authorization. The audit Organization must be
// the same Organization used by this PostgreSQL Store; callers validate it against Config.
func NewControlsService(pg *pgstore.Store, deploymentID, auditOrganizationID string, operatorIDs []string) (*autonomy.ControlsService, error) {
	return NewControlsServiceWithIDs(pg, deploymentID, auditOrganizationID, operatorIDs, nil, nil)
}

// NewControlsServiceWithIDs composes the same trusted dependencies while allowing the Web
// adapter to supply a stable per-command ID generator and original-intent clock for HTTP retries.
func NewControlsServiceWithIDs(pg *pgstore.Store, deploymentID, auditOrganizationID string, operatorIDs []string,
	ids autonomy.IDGenerator, clock autonomy.Clock) (*autonomy.ControlsService, error) {
	if pg == nil || !identity.ValidID(deploymentID) || auditOrganizationID == "" || auditOrganizationID != pg.OrgID() {
		return nil, autonomy.ErrInvalid
	}
	access, err := newWebControlsAccess(pg.Users(), pg.OrgID(), store.NewTargetOwnership(store.FromPostgres(pg)), operatorIDs)
	if err != nil {
		return nil, err
	}
	repositories := pg.AutonomyControls()
	return autonomy.NewControlsService(autonomy.ControlsDeps{
		KillSwitches:                  repositories.KillSwitches,
		Rollouts:                      repositories.Rollouts,
		Access:                        access,
		Audit:                         pg.CriticalRecorder(),
		Clock:                         clock,
		IDs:                           ids,
		DeploymentID:                  deploymentID,
		DeploymentAuditOrganizationID: auditOrganizationID,
	})
}
