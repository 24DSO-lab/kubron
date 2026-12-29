// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/target"
)

func (a *App) autonomousTargetContext() (*target.Service, target.Actor, context.Context, context.CancelFunc, error) {
	if a == nil || a.auth == nil {
		return nil, target.Actor{}, nil, func() {}, target.ErrForbidden
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return nil, target.Actor{}, nil, func() {}, target.ErrForbidden
	}
	svc, err := a.targetService()
	if err != nil {
		return nil, target.Actor{}, nil, func() {}, err
	}
	ctx, cancel := a.planOpCtx(planOperationTimeout)
	return svc, target.Actor{Kind: target.ActorUser, ID: user.ID}, ctx, cancel, nil
}

// ListAutonomousTargetGroups returns only groups visible to the active session's trusted Target Viewer.
func (a *App) ListAutonomousTargetGroups(limit int, after string, includeDeactivated bool) (target.GroupPage, error) {
	svc, actor, ctx, cancel, err := a.autonomousTargetContext()
	if err != nil {
		return target.GroupPage{}, err
	}
	defer cancel()
	return svc.ListGroups(ctx, actor, target.ListOptions{Limit: limit, After: after, IncludeDeactivated: includeDeactivated})
}

func (a *App) GetAutonomousTargetGroup(groupID string) (target.Group, error) {
	svc, actor, ctx, cancel, err := a.autonomousTargetContext()
	if err != nil {
		return target.Group{}, err
	}
	defer cancel()
	return svc.GetGroup(ctx, actor, groupID)
}

func (a *App) CreateAutonomousTargetGroup(owner target.OwnerScope, content target.GroupContent) (target.Group, error) {
	svc, actor, ctx, cancel, err := a.autonomousTargetContext()
	if err != nil {
		return target.Group{}, err
	}
	defer cancel()
	return svc.CreateGroup(ctx, actor, target.CreateGroupInput{Owner: owner, Content: content})
}

func (a *App) UpdateAutonomousTargetGroup(groupID string, expectedRevision uint64, content target.GroupContent) (target.Group, error) {
	svc, actor, ctx, cancel, err := a.autonomousTargetContext()
	if err != nil {
		return target.Group{}, err
	}
	defer cancel()
	return svc.UpdateGroup(ctx, actor, groupID, expectedRevision, content)
}

func (a *App) DeactivateAutonomousTargetGroup(groupID string, expectedRevision uint64) (target.Group, error) {
	svc, actor, ctx, cancel, err := a.autonomousTargetContext()
	if err != nil {
		return target.Group{}, err
	}
	defer cancel()
	return svc.DeactivateGroup(ctx, actor, groupID, expectedRevision)
}

func (a *App) PreviewAutonomousTargetGroup(groupID string, expectedRevision uint64) (target.ResolutionReport, error) {
	svc, actor, ctx, cancel, err := a.autonomousTargetContext()
	if err != nil {
		return target.ResolutionReport{}, err
	}
	defer cancel()
	return svc.PreviewResolution(ctx, target.ResolveRequest{Actor: actor, GroupID: groupID, ExpectedRevision: expectedRevision})
}

func (a *App) CreateAutonomousTargetSnapshot(groupID string, expectedRevision uint64) (target.TargetSnapshot, error) {
	svc, actor, ctx, cancel, err := a.autonomousTargetContext()
	if err != nil {
		return target.TargetSnapshot{}, err
	}
	defer cancel()
	snapshot, _, err := svc.CreateSnapshot(ctx, target.ResolveRequest{Actor: actor, GroupID: groupID, ExpectedRevision: expectedRevision})
	return snapshot, err
}

func (a *App) GetAutonomousTargetSnapshot(snapshotID string) (target.TargetSnapshot, error) {
	svc, actor, ctx, cancel, err := a.autonomousTargetContext()
	if err != nil {
		return target.TargetSnapshot{}, err
	}
	defer cancel()
	return svc.GetSnapshot(ctx, actor, snapshotID)
}
