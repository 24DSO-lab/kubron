// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
)

// webLocalPermissionAdmin keeps LocalPermissionGrant administration separate from
// principal-owner administration: access is checked against the current cluster owner.
type webLocalPermissionAdmin struct{ app *App }

func (w webLocalPermissionAdmin) AuthorizeLocalPermissionOrganizationOwnerScope(ctx context.Context, actor identity.ActorRef, orgID, ownerTeamID string) error {
	if !identity.ValidID(orgID) || (ownerTeamID != "" && !identity.ValidID(ownerTeamID)) {
		return authorization.ErrForbidden
	}
	return w.authorize(ctx, actor, identity.PrincipalRef{Kind: identity.PrincipalService, OrgID: orgID},
		"", ownerTeamID, authorization.LocalPermissionRead, identity.ActorRef{}, false)
}

func (w webLocalPermissionAdmin) AuthorizeLocalPermissionOwnerScope(ctx context.Context, actor identity.ActorRef,
	principal identity.PrincipalRef, ownerTeamID string) error {
	return w.authorize(ctx, actor, principal, "", ownerTeamID, authorization.LocalPermissionRead, identity.ActorRef{}, false)
}

func (w webLocalPermissionAdmin) AuthorizeLocalPermissionGrant(ctx context.Context, actor identity.ActorRef,
	principal identity.PrincipalRef, clusterID, ownerTeamID string, action authorization.LocalPermissionAdminAction,
	createdBy identity.ActorRef) error {
	if !identity.ValidID(clusterID) {
		return authorization.ErrForbidden
	}
	return w.authorize(ctx, actor, principal, clusterID, ownerTeamID, action, createdBy, true)
}

func (w webLocalPermissionAdmin) authorize(ctx context.Context, actor identity.ActorRef, principal identity.PrincipalRef,
	clusterID, ownerTeamID string, action authorization.LocalPermissionAdminAction, createdBy identity.ActorRef, requireCluster bool) error {
	if ctx == nil || ctx.Err() != nil || w.app == nil || !w.app.sessionView || w.app.auth == nil ||
		actor.Kind != identity.ActorUser || principal.Kind != identity.PrincipalService || principal.TeamID != "" ||
		(requireCluster && !identity.ValidID(clusterID)) {
		return authorization.ErrForbidden
	}
	if ownerTeamID != "" && !identity.ValidID(ownerTeamID) {
		return authorization.ErrForbidden
	}
	pg, ok := w.app.postgresStore()
	if !ok || principal.OrgID != pg.OrgID() {
		return authorization.ErrForbidden
	}
	user, err := w.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword {
		return authorization.ErrForbidden
	}
	role := auth.Role(user.Role)
	orgAdmin := role == auth.RoleAdmin && role.Has(auth.PermOperate)
	teamAdmin := false
	if ownerTeamID != "" {
		if w.app.dir == nil {
			return authorization.ErrUnavailable
		}
		members, memberErr := w.app.dir.Members(ownerTeamID)
		if memberErr != nil {
			return authorization.ErrUnavailable
		}
		for _, member := range members {
			if member.UserID == actor.ID && member.Role == auth.RoleAdmin && member.Role.Has(auth.PermOperate) {
				teamAdmin = true
				break
			}
		}
	}
	switch action {
	case authorization.LocalPermissionCreate:
		if (ownerTeamID == "" && orgAdmin) || (ownerTeamID != "" && teamAdmin) {
			return nil
		}
	case authorization.LocalPermissionRevoke:
		if orgAdmin || (actor == createdBy && teamAdmin) {
			return nil
		}
	case authorization.LocalPermissionRead:
		if orgAdmin || teamAdmin {
			return nil
		}
	}
	return authorization.ErrForbidden
}
