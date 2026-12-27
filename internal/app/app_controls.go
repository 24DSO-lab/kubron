// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy/controlfile"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

type desktopControlsAccess struct{ app *App }

func (a desktopControlsAccess) authorize(ctx context.Context, actor autonomy.Actor) error {
	if a.app == nil || a.app.auth == nil || ctx == nil || ctx.Err() != nil || actor.Kind != autonomy.ActorUser {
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
	if a.app == nil || a.app.store == nil || organizationID != target.LocalOrgID || clusterID == "" || ctx == nil || ctx.Err() != nil {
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

func (a *App) desktopControlsFacade() (*controlfile.Facade, autonomy.Actor, error) {
	actor, err := a.autonomyActor()
	if err != nil {
		return nil, autonomy.Actor{}, autonomy.ErrUnauthenticated
	}
	if a == nil || a.store == nil {
		return nil, autonomy.Actor{}, autonomy.ErrUnavailable
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok {
		return nil, autonomy.Actor{}, autonomy.ErrUnavailable
	}
	graph := graphStore.Phase3Graph()
	if graph == nil || graph.Controls == nil {
		return nil, autonomy.Actor{}, autonomy.ErrUnavailable
	}
	recorder := a.criticalAudit
	if recorder == nil {
		recorder, err = store.OpenCriticalRecorder(a.store)
		if err != nil {
			return nil, autonomy.Actor{}, autonomy.ErrUnavailable
		}
		a.criticalAudit = recorder
	}
	if err := graph.Controls.SetAuditReader(recorder, target.LocalOrgID); err != nil {
		return nil, autonomy.Actor{}, autonomy.ErrUnavailable
	}
	facade, err := graph.Controls.NewFacade(desktopControlsAccess{app: a}, recorder, desktopDeploymentID, target.LocalOrgID)
	if err != nil {
		return nil, autonomy.Actor{}, err
	}
	return facade, actor, nil
}

func (a *App) SetSafetySwitch(ctx context.Context, scope autonomy.KillSwitchScope, active bool,
	expectedRevision uint64, reasonCode string) (autonomy.KillSwitchRecord, error) {
	facade, actor, err := a.desktopControlsFacade()
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	return facade.SetSafetySwitch(ctx, actor, scope, active, expectedRevision, reasonCode)
}

func (a *App) ReadSafetySwitch(ctx context.Context, scope autonomy.KillSwitchScope) (autonomy.KillSwitchRecord, error) {
	facade, actor, err := a.desktopControlsFacade()
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	return facade.ReadSafetySwitch(ctx, actor, scope)
}

func (a *App) SetReleaseGuard(ctx context.Context, config autonomy.RolloutConfig,
	expectedRevision uint64, reasonCode string) (autonomy.RolloutRecord, error) {
	facade, actor, err := a.desktopControlsFacade()
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	return facade.SetReleaseGuard(ctx, actor, config, expectedRevision, reasonCode)
}

func (a *App) ReadReleaseGuard(ctx context.Context, scope autonomy.RolloutScope) (autonomy.RolloutRecord, error) {
	facade, actor, err := a.desktopControlsFacade()
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	return facade.ReadReleaseGuard(ctx, actor, scope)
}
