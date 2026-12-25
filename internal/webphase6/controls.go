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
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/pkg/ext"
)

// webControlsAccess is the Web-only authorization boundary. Run/configuration reads and
// cluster-scoped controls resolve the exact owner and current Team membership; Organization
// administration never implies Team membership. Deployment-wide controls retain their explicit
// operator allowlist.
type webControlsAccess struct {
	directory auth.Directory
	users     ext.UserBackend
	orgID     string
	owners    target.OwnershipResolver
	operators map[string]struct{}
}

func newWebControlsAccess(users ext.UserBackend, orgID string, owners target.OwnershipResolver, operatorIDs []string) (*webControlsAccess, error) {
	return newWebControlsAccessWithDirectory(users, orgID, owners, operatorIDs, nil)
}

func newWebControlsAccessWithDirectory(users ext.UserBackend, orgID string, owners target.OwnershipResolver, operatorIDs []string, directory auth.Directory) (*webControlsAccess, error) {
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
	return &webControlsAccess{directory: directory, users: users, orgID: orgID, owners: owners, operators: operators}, nil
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

// visibleRunOwners resolves the caller's current data scopes from the server-side user and
// membership directory. Organization administration grants only the Organization scope;
// it never implies membership in, or visibility into, any Team.
func (a *webControlsAccess) visibleRunOwners(ctx context.Context, actor autonomy.Actor) ([]runDomain.OwnerScope, error) {
	if a == nil || actor.Kind != autonomy.ActorUser || !identity.ValidID(actor.ID) {
		return nil, autonomy.ErrForbidden
	}
	if _, err := a.activeUser(ctx, actor.ID); err != nil {
		return nil, err
	}
	owners := make([]runDomain.OwnerScope, 0)
	orgAdminErr := a.tenantAdmin(ctx, actor, a.orgID, auth.PermUsersManage)
	if orgAdminErr == nil {
		owners = append(owners, runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: a.orgID})
	} else if errors.Is(orgAdminErr, autonomy.ErrUnavailable) {
		return nil, autonomy.ErrUnavailable
	}
	if a.directory == nil {
		if len(owners) == 0 {
			return nil, autonomy.ErrForbidden
		}
		return owners, nil
	}
	if memberships, ok := a.directory.(auth.TeamMembershipReader); ok {
		current, err := memberships.MembershipsForUser(actor.ID)
		if err != nil {
			return nil, autonomy.ErrUnavailable
		}
		for _, membership := range current {
			if !identity.ValidID(membership.TeamID) {
				return nil, autonomy.ErrUnavailable
			}
			if membership.Role.Has(auth.PermRead) {
				owners = append(owners, runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: a.orgID, TeamID: membership.TeamID})
				if len(owners) > 100 {
					return nil, autonomy.ErrUnavailable
				}
			}
		}
	} else {
		// Compatibility fallback for in-memory/test directories without the batch reader.
		teams, err := a.directory.Teams()
		if err != nil {
			return nil, autonomy.ErrUnavailable
		}
		for _, team := range teams {
			if !identity.ValidID(team.ID) {
				return nil, autonomy.ErrUnavailable
			}
			members, err := a.directory.Members(team.ID)
			if err != nil {
				return nil, autonomy.ErrUnavailable
			}
			for _, member := range members {
				if member.UserID == actor.ID && member.Role.Has(auth.PermRead) {
					owners = append(owners, runDomain.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: a.orgID, TeamID: team.ID})
					if len(owners) > 100 {
						return nil, autonomy.ErrUnavailable
					}
					break
				}
			}
		}
	}
	if len(owners) == 0 {
		return nil, autonomy.ErrForbidden
	}
	return owners, nil
}

// authorizeOwnerPermission independently checks the exact persisted owner scope and the
// current role for one operation. It is intentionally separate from Kubernetes grants and
// delegation, which authorize technical-principal execution rather than interactive reads.
func (a *webControlsAccess) authorizeOwnerPermission(ctx context.Context, actor autonomy.Actor, owner runDomain.OwnerScope, permission auth.Permission) error {
	if a == nil || owner.Validate() != nil || owner.OrganizationID != a.orgID || actor.Kind != autonomy.ActorUser {
		return autonomy.ErrForbidden
	}
	if _, err := a.activeUser(ctx, actor.ID); err != nil {
		return err
	}
	switch owner.Kind {
	case plan.OwnerOrganization:
		return a.tenantAdmin(ctx, actor, owner.OrganizationID, permission)
	case plan.OwnerTeam:
		if a.directory == nil {
			return autonomy.ErrForbidden
		}
		members, err := a.directory.Members(owner.TeamID)
		if err != nil {
			if errors.Is(err, auth.ErrTeamNotFound) {
				return autonomy.ErrForbidden
			}
			return autonomy.ErrUnavailable
		}
		for _, member := range members {
			if member.UserID == actor.ID && member.Role.Has(permission) {
				return nil
			}
		}
		return autonomy.ErrForbidden
	default:
		return autonomy.ErrForbidden
	}
}

func (a *webControlsAccess) authorizeRunOwner(ctx context.Context, actor autonomy.Actor, owner runDomain.OwnerScope) error {
	permission := auth.PermRead
	if owner.Kind == plan.OwnerOrganization {
		permission = auth.PermUsersManage
	}
	return a.authorizeOwnerPermission(ctx, actor, owner, permission)
}

func (a *webControlsAccess) authorizeClusterOwnerPermission(ctx context.Context, actor autonomy.Actor, organizationID, clusterID string, teamPermission, organizationPermission auth.Permission) error {
	if a == nil || a.owners == nil || organizationID != a.orgID || !identity.ValidID(clusterID) {
		return autonomy.ErrForbidden
	}
	owner, err := a.owners.ResolveClusterOwner(ctx, clusterID)
	if err != nil {
		if errors.Is(err, target.ErrNotFound) {
			return autonomy.ErrForbidden
		}
		return autonomy.ErrUnavailable
	}
	if owner.OrgID != organizationID {
		return autonomy.ErrForbidden
	}
	scope, err := owner.Scope()
	if err != nil {
		return autonomy.ErrForbidden
	}
	resolved := runDomain.OwnerScope{Kind: plan.OwnerKind(scope.Kind), OrganizationID: scope.OrgID, TeamID: scope.TeamID}
	permission := organizationPermission
	if resolved.Kind == plan.OwnerTeam {
		permission = teamPermission
	}
	return a.authorizeOwnerPermission(ctx, actor, resolved, permission)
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
		return a.authorizeClusterOwnerPermission(ctx, actor, scope.OrganizationID, scope.ClusterID,
			auth.PermClusterManage, auth.PermClusterManage)
	default:
		return autonomy.ErrForbidden
	}
}

// AuthorizeKillSwitchRead preserves Organization-owned visibility while allowing Team members
// with read permission to inspect a Team-owned Cluster's switch state.
func (a *webControlsAccess) AuthorizeKillSwitchRead(ctx context.Context, actor autonomy.Actor, scope autonomy.KillSwitchScope) error {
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
		return a.authorizeClusterOwnerPermission(ctx, actor, scope.OrganizationID, scope.ClusterID,
			auth.PermRead, auth.PermClusterManage)
	default:
		return autonomy.ErrForbidden
	}
}

func (a *webControlsAccess) AuthorizeRollout(ctx context.Context, actor autonomy.Actor, scope autonomy.RolloutScope) error {
	if a == nil {
		return autonomy.ErrUnavailable
	}
	return a.authorizeClusterOwnerPermission(ctx, actor, scope.OrganizationID, scope.ClusterID,
		auth.PermClusterManage, auth.PermClusterManage)
}

// AuthorizeRolloutRead permits Team members with read permission to inspect only their own
// Team-owned Cluster rollout state. Organization-owned rollout behavior remains unchanged.
func (a *webControlsAccess) AuthorizeRolloutRead(ctx context.Context, actor autonomy.Actor, scope autonomy.RolloutScope) error {
	if a == nil {
		return autonomy.ErrUnavailable
	}
	return a.authorizeClusterOwnerPermission(ctx, actor, scope.OrganizationID, scope.ClusterID,
		auth.PermRead, auth.PermClusterManage)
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
	access, err := newWebControlsAccessWithDirectory(pg.Users(), pg.OrgID(), store.NewTargetOwnership(store.FromPostgres(pg)), operatorIDs, pg.Directory())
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
