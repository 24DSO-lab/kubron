// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/target"
)

// AutonomyConfigurationView is an owner-scoped snapshot. It contains policy data only;
// it never claims that a policy by itself authorizes execution.
type AutonomyConfigurationView struct {
	Policies []autonomy.Policy `json:"policies"`
	Profiles []autonomy.Profile `json:"profiles"`
	Bindings []autonomy.Binding `json:"bindings"`
}

// authorizeAutonomyOwner applies the same tenant boundary as identity and Plan administration.
// The owner supplied by the browser is only a selector; the active session and the authoritative
// organization/team membership decide whether it can be used.
func (a *App) authorizeAutonomyOwner(owner autonomy.OwnerScope) error {
	if a == nil || a.auth == nil || owner.Validate() != nil {
		return autonomy.ErrForbidden
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return autonomy.ErrForbidden
	}
	if !a.sessionView {
		if owner.Kind != autonomy.OwnerOrganization || owner.OrganizationID != target.LocalOrgID {
			return autonomy.ErrForbidden
		}
		if err := a.authz(auth.PermClusterManage); err != nil {
			return autonomy.ErrForbidden
		}
		return nil
	}
	pg, ok := a.postgresStore()
	if !ok || pg == nil || owner.OrganizationID != pg.OrgID() {
		return autonomy.ErrForbidden
	}
	switch owner.Kind {
	case autonomy.OwnerOrganization:
		if _, err := a.auth.Check(auth.PermUsersManage); err != nil {
			return autonomy.ErrForbidden
		}
	case autonomy.OwnerTeam:
		// Organization Admin is not a substitute for membership in a Team.
		if _, err := a.auth.Check(auth.PermUsersManage); err == nil {
			return autonomy.ErrForbidden
		}
		if err := a.auth.AuthorizeTeam(auth.PermClusterManage, owner.TeamID); err != nil {
			return autonomy.ErrForbidden
		}
	default:
		return autonomy.ErrForbidden
	}
	return nil
}

func (a *App) autonomyAdminCall(owner autonomy.OwnerScope) (*autonomy.Service, autonomy.Actor, context.Context, context.CancelFunc, error) {
	if err := a.authorizeAutonomyOwner(owner); err != nil {
		return nil, autonomy.Actor{}, nil, nil, autonomy.ErrForbidden
	}
	svc, err := a.autonomyService()
	if err != nil {
		return nil, autonomy.Actor{}, nil, nil, autonomy.ErrUnavailable
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return nil, autonomy.Actor{}, nil, nil, autonomy.ErrForbidden
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	return svc, actor, ctx, cancel, nil
}

// GetAutonomyConfiguration returns the complete, bounded policy/profile/binding snapshot
// for the exact Organization or Team owner. An oversized or unavailable snapshot is an error,
// never a silently truncated configuration.
func (a *App) GetAutonomyConfiguration(owner autonomy.OwnerScope, includeDeactivated bool) (AutonomyConfigurationView, error) {
	svc, _, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil {
		return AutonomyConfigurationView{}, err
	}
	defer cancel()
	const limit = 100
	policies, pComplete, err := svc.ListPoliciesBounded(ctx, owner, includeDeactivated, limit)
	if err != nil || !pComplete {
		return AutonomyConfigurationView{}, autonomy.ErrUnavailable
	}
	profiles, prComplete, err := svc.ListProfilesBounded(ctx, owner, includeDeactivated, limit)
	if err != nil || !prComplete {
		return AutonomyConfigurationView{}, autonomy.ErrUnavailable
	}
	bindings, bComplete, err := svc.ListBindingsBounded(ctx, owner, includeDeactivated, limit)
	if err != nil || !bComplete {
		return AutonomyConfigurationView{}, autonomy.ErrUnavailable
	}
	return AutonomyConfigurationView{Policies: policies, Profiles: profiles, Bindings: bindings}, nil
}

func (a *App) CreateAutonomyPolicy(owner autonomy.OwnerScope, input autonomy.PolicyInput) (autonomy.Policy, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Policy{}, err }
	defer cancel()
	return svc.CreatePolicy(ctx, actor, owner, input)
}
func (a *App) UpdateAutonomyPolicy(owner autonomy.OwnerScope, id string, expectedRevision uint64, input autonomy.PolicyInput) (autonomy.Policy, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Policy{}, err }
	defer cancel()
	return svc.UpdatePolicy(ctx, actor, owner, id, expectedRevision, input)
}
func (a *App) DeactivateAutonomyPolicy(owner autonomy.OwnerScope, id string, expectedRevision uint64) (autonomy.Policy, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Policy{}, err }
	defer cancel()
	return svc.DeactivatePolicy(ctx, actor, owner, id, expectedRevision)
}
func (a *App) CreateAutonomyProfile(owner autonomy.OwnerScope, input autonomy.ProfileInput) (autonomy.Profile, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Profile{}, err }
	defer cancel()
	return svc.CreateProfile(ctx, actor, owner, input)
}
func (a *App) UpdateAutonomyProfile(owner autonomy.OwnerScope, id string, expectedRevision uint64, input autonomy.ProfileInput) (autonomy.Profile, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Profile{}, err }
	defer cancel()
	return svc.UpdateProfile(ctx, actor, owner, id, expectedRevision, input)
}
func (a *App) DeactivateAutonomyProfile(owner autonomy.OwnerScope, id string, expectedRevision uint64) (autonomy.Profile, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Profile{}, err }
	defer cancel()
	return svc.DeactivateProfile(ctx, actor, owner, id, expectedRevision)
}
func (a *App) CreateAutonomyBinding(owner autonomy.OwnerScope, input autonomy.BindingInput) (autonomy.Binding, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Binding{}, err }
	defer cancel()
	return svc.CreateBinding(ctx, actor, owner, input)
}
func (a *App) UpdateAutonomyBinding(owner autonomy.OwnerScope, id string, expectedRevision uint64, input autonomy.BindingInput) (autonomy.Binding, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Binding{}, err }
	defer cancel()
	return svc.UpdateBinding(ctx, actor, owner, id, expectedRevision, input)
}
func (a *App) DeactivateAutonomyBinding(owner autonomy.OwnerScope, id string, expectedRevision uint64) (autonomy.Binding, error) {
	svc, actor, ctx, cancel, err := a.autonomyAdminCall(owner)
	if err != nil { return autonomy.Binding{}, err }
	defer cancel()
	return svc.DeactivateBinding(ctx, actor, owner, id, expectedRevision)
}

// Keep pgstore in this file's compile-time dependency list: Web administration is only
// available for a PostgreSQL-backed session view, never via the Desktop bridge.
var _ *pgstore.Store
