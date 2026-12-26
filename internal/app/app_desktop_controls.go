// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/auth"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/autonomy/controlfile"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

// DesktopSafetySwitch is the Wails-safe projection of a durable Kill Switch record.
type DesktopSafetySwitch struct {
	Scope        autonomy.KillSwitchScope
	Active       bool
	Revision     uint64
	Actor        autonomy.Actor
	At           string
	ReasonCode   string
	AuditEventID string
}

// DesktopReleaseGuard is the Wails-safe projection of a durable Rollout record.
type DesktopReleaseGuard struct {
	Config       autonomy.RolloutConfig
	Revision     uint64
	Actor        autonomy.Actor
	At           string
	ReasonCode   string
	AuditEventID string
}

func desktopSafetySwitchView(record autonomy.KillSwitchRecord) DesktopSafetySwitch {
	at := ""
	if !record.At.IsZero() {
		at = record.At.UTC().Format(time.RFC3339Nano)
	}
	return DesktopSafetySwitch{Scope: record.Scope, Active: record.Active, Revision: record.Revision,
		Actor: record.Actor, At: at, ReasonCode: record.ReasonCode, AuditEventID: record.AuditEventID}
}

func desktopReleaseGuardView(record autonomy.RolloutRecord) DesktopReleaseGuard {
	at := ""
	if !record.At.IsZero() {
		at = record.At.UTC().Format(time.RFC3339Nano)
	}
	return DesktopReleaseGuard{Config: record.Config, Revision: record.Revision, Actor: record.Actor,
		At: at, ReasonCode: record.ReasonCode, AuditEventID: record.AuditEventID}
}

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
	expectedRevision uint64, reasonCode string) (DesktopSafetySwitch, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopSafetySwitch{}, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return DesktopSafetySwitch{}, err
	}
	facade, err := a.desktopControlsFacade()
	if err != nil {
		return DesktopSafetySwitch{}, err
	}
	record, err := facade.SetSafetySwitch(ctx, actor, scope, active, expectedRevision, reasonCode)
	if err != nil {
		return DesktopSafetySwitch{}, err
	}
	return desktopSafetySwitchView(record), nil
}

// SetReleaseGuard changes the exact local Rollout configuration through Critical Audit and CAS.
func (a *App) SetReleaseGuard(ctx context.Context, config autonomy.RolloutConfig,
	expectedRevision uint64, reasonCode string) (DesktopReleaseGuard, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopReleaseGuard{}, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return DesktopReleaseGuard{}, err
	}
	facade, err := a.desktopControlsFacade()
	if err != nil {
		return DesktopReleaseGuard{}, err
	}
	record, err := facade.SetReleaseGuard(ctx, actor, config, expectedRevision, reasonCode)
	if err != nil {
		return DesktopReleaseGuard{}, err
	}
	return desktopReleaseGuardView(record), nil
}

func (a *App) ReadSafetySwitch(ctx context.Context, scope autonomy.KillSwitchScope) (DesktopSafetySwitch, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopSafetySwitch{}, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return DesktopSafetySwitch{}, err
	}
	facade, err := a.desktopControlsFacade()
	if err != nil {
		return DesktopSafetySwitch{}, err
	}
	record, err := facade.ReadSafetySwitch(ctx, actor, scope)
	if err != nil {
		return DesktopSafetySwitch{}, err
	}
	return desktopSafetySwitchView(record), nil
}

func (a *App) ReadReleaseGuard(ctx context.Context, scope autonomy.RolloutScope) (DesktopReleaseGuard, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopReleaseGuard{}, err
	}
	actor, err := a.autonomyActor()
	if err != nil {
		return DesktopReleaseGuard{}, err
	}
	facade, err := a.desktopControlsFacade()
	if err != nil {
		return DesktopReleaseGuard{}, err
	}
	record, err := facade.ReadReleaseGuard(ctx, actor, scope)
	if err != nil {
		return DesktopReleaseGuard{}, err
	}
	return desktopReleaseGuardView(record), nil
}
