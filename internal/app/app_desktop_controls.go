// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/autonomy/controlfile"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

// desktopControlsFacade creates a session-bound facade over the shared local controls
// document. The App owns neither control state nor a cached authority object.
func (a *App) desktopControlsFacade() (*controlfile.Facade, error) {
	if a == nil || a.store == nil || a.auth == nil {
		return nil, autonomy.ErrUnavailable
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok {
		return nil, autonomy.ErrUnavailable
	}
	graph := graphStore.Phase3Graph()
	if graph == nil || graph.Controls == nil {
		return nil, autonomy.ErrUnavailable
	}
	recorder := a.criticalAudit
	if recorder == nil {
		var err error
		recorder, err = store.OpenCriticalRecorder(a.store)
		if err != nil {
			return nil, autonomy.ErrUnavailable
		}
		a.criticalAudit = recorder
	}
	if err := graph.Controls.SetAuditReader(recorder, target.LocalOrgID); err != nil {
		return nil, autonomy.ErrUnavailable
	}
	return graph.Controls.NewFacade(desktopControlsAccess{app: a}, recorder, desktopDeploymentID, target.LocalOrgID)
}

// SetSafetySwitch is the Wails-safe, session-bound Kill Switch mutation surface.
// The actor is always derived from the active Desktop session, never from the request.
func (a *App) SetSafetySwitch(ctx context.Context, scope autonomy.KillSwitchScope, active bool,
	expectedRevision uint64, reasonCode string) (autonomy.KillSwitchRecord, error) {
	actor, err := a.autonomyActor()
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	facade, err := a.desktopControlsFacade()
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	return facade.SetSafetySwitch(ctx, actor, scope, active, expectedRevision, reasonCode)
}

// SetReleaseGuard changes the exact local Rollout configuration through Critical Audit and CAS.
func (a *App) SetReleaseGuard(ctx context.Context, config autonomy.RolloutConfig,
	expectedRevision uint64, reasonCode string) (autonomy.RolloutRecord, error) {
	actor, err := a.autonomyActor()
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	facade, err := a.desktopControlsFacade()
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	return facade.SetReleaseGuard(ctx, actor, config, expectedRevision, reasonCode)
}

func (a *App) ReadSafetySwitch(ctx context.Context, scope autonomy.KillSwitchScope) (autonomy.KillSwitchRecord, error) {
	actor, err := a.autonomyActor()
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	facade, err := a.desktopControlsFacade()
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	return facade.ReadSafetySwitch(ctx, actor, scope)
}

func (a *App) ReadReleaseGuard(ctx context.Context, scope autonomy.RolloutScope) (autonomy.RolloutRecord, error) {
	actor, err := a.autonomyActor()
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	facade, err := a.desktopControlsFacade()
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	return facade.ReadReleaseGuard(ctx, actor, scope)
}
