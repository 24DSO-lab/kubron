// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

type desktopControlsAccess struct{ app *App }

func (a desktopControlsAccess) authorize(ctx context.Context, actor autonomy.Actor) error {
	if a.app == nil || a.app.auth == nil || ctx.Err() != nil || actor.Kind != autonomy.ActorUser {
		return autonomy.ErrForbidden
	}
	user, err := a.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword ||
		!user.Role.Has(auth.PermClusterManage) {
		return autonomy.ErrForbidden
	}
	return nil
}

func (a desktopControlsAccess) ownsCluster(ctx context.Context, organizationID, clusterID string) error {
	if a.app == nil || a.app.store == nil || organizationID != target.LocalOrgID || clusterID == "" || ctx.Err() != nil {
		return autonomy.ErrForbidden
	}
	owner, err := store.NewTargetOwnership(a.app.store).ResolveClusterOwner(ctx, clusterID)
	if err != nil {
		return autonomy.ErrForbidden
	}
	if owner.OrgID != organizationID {
		return autonomy.ErrForbidden
	}
	return nil
}

func (a desktopControlsAccess) AuthorizeKillSwitch(ctx context.Context, actor autonomy.Actor, scope autonomy.KillSwitchScope, _ bool) error {
	if err := a.authorize(ctx, actor); err != nil {
		return err
	}
	if scope.Validate() != nil || scope.DeploymentID != desktopDeploymentID {
		return autonomy.ErrForbidden
	}
	switch scope.Kind {
	case autonomy.KillScopeGlobal:
		return nil
	case autonomy.KillScopeOrganization:
		if scope.OrganizationID == target.LocalOrgID {
			return nil
		}
	case autonomy.KillScopeCluster:
		return a.ownsCluster(ctx, scope.OrganizationID, scope.ClusterID)
	case autonomy.KillScopeAction:
		if scope.OrganizationID == "" || scope.OrganizationID == target.LocalOrgID {
			return nil
		}
	}
	return autonomy.ErrForbidden
}

func (a desktopControlsAccess) AuthorizeRollout(ctx context.Context, actor autonomy.Actor, scope autonomy.RolloutScope) error {
	if err := a.authorize(ctx, actor); err != nil {
		return err
	}
	if scope.Validate() != nil || scope.DeploymentID != desktopDeploymentID {
		return autonomy.ErrForbidden
	}
	return a.ownsCluster(ctx, scope.OrganizationID, scope.ClusterID)
}

// SetAutonomyKillSwitch is the Desktop-only audited control mutation boundary. Actor identity
// comes from the current local session; caller-supplied actor identities are never accepted.
func (a *App) SetAutonomyKillSwitch(scope autonomy.KillSwitchScope, active bool, expectedRevision uint64, reasonCode string) (autonomy.KillSwitchRecord, error) {
	if a == nil || a.controls == nil {
		return autonomy.KillSwitchRecord{}, autonomy.ErrUnavailable
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	return a.controls.SetKillSwitch(context.Background(), actor, scope, active, expectedRevision, reasonCode)
}

// SetAutonomyRollout is the Desktop-only audited rollout mutation boundary.
func (a *App) SetAutonomyRollout(config autonomy.RolloutConfig, expectedRevision uint64, reasonCode string) (autonomy.RolloutRecord, error) {
	if a == nil || a.controls == nil {
		return autonomy.RolloutRecord{}, autonomy.ErrUnavailable
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	return a.controls.SetRollout(context.Background(), actor, config, expectedRevision, reasonCode)
}

// GetAutonomyControls returns one complete controls snapshot only after the current local
// administrator is authorized for every requested scope. Partial snapshots are never returned.
func (a *App) GetAutonomyControls(scopes []autonomy.KillSwitchScope, rollout autonomy.RolloutScope) (autonomy.ControlsSnapshot, error) {
	if a == nil || a.store == nil {
		return autonomy.ControlsSnapshot{}, autonomy.ErrUnavailable
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok {
		return autonomy.ControlsSnapshot{}, autonomy.ErrUnavailable
	}
	graph := graphStore.Phase3Graph()
	if graph == nil || graph.Controls == nil {
		return autonomy.ControlsSnapshot{}, autonomy.ErrUnavailable
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return autonomy.ControlsSnapshot{}, err
	}
	access := desktopControlsAccess{app: a}
	for _, scope := range scopes {
		if err := access.AuthorizeKillSwitch(context.Background(), actor, scope, false); err != nil {
			return autonomy.ControlsSnapshot{}, autonomy.ErrForbidden
		}
	}
	if err := access.AuthorizeRollout(context.Background(), actor, rollout); err != nil {
		return autonomy.ControlsSnapshot{}, autonomy.ErrForbidden
	}
	snapshot, err := graph.Controls.ControlsReader().Observe(context.Background(), scopes, rollout)
	if err != nil {
		return autonomy.ControlsSnapshot{}, autonomy.ErrUnavailable
	}
	return snapshot, nil
}
