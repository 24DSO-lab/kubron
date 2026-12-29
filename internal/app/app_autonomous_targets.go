// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/target"
)

func (a *App) autonomousTargetActor() (target.Actor, error) {
	if a == nil || a.auth == nil {
		return target.Actor{}, target.ErrForbidden
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return target.Actor{}, target.ErrForbidden
	}
	return target.Actor{Kind: target.ActorUser, ID: user.ID}, nil
}

// ListAutonomousTargetGroups returns only groups visible to the active session's trusted Target Viewer.
func (a *App) ListAutonomousTargetGroups(limit int, after string, includeDeactivated bool) (target.GroupPage, error) {
	svc, err := a.targetService()
	if err != nil {
		return target.GroupPage{}, err
	}
	actor, err := a.autonomousTargetActor()
	if err != nil {
		return target.GroupPage{}, err
	}
	_ = actor // ListGroups derives the viewer from the service's current-session access adapter.
	return svc.ListGroups(a.beginOpContext(), target.ListOptions{Limit: limit, After: after, IncludeDeactivated: includeDeactivated})
}

func (a *App) GetAutonomousTargetGroup(groupID string) (target.Group, error) {
	svc, err := a.targetService()
	if err != nil {
		return target.Group{}, err
	}
	actor, err := a.autonomousTargetActor()
	if err != nil {
		return target.Group{}, err
	}
	return svc.GetGroup(a.beginOpContext(), actor, groupID)
}

func (a *App) CreateAutonomousTargetGroup(owner target.OwnerScope, content target.GroupContent) (target.Group, error) {
	svc, err := a.targetService()
	if err != nil {
		return target.Group{}, err
	}
	actor, err := a.autonomousTargetActor()
	if err != nil {
		return target.Group{}, err
	}
	return svc.CreateGroup(a.beginOpContext(), actor, target.CreateGroupInput{Owner: owner, Content: content})
}

func (a *App) UpdateAutonomousTargetGroup(groupID string, expectedRevision uint64, content target.GroupContent) (target.Group, error) {
	svc, err := a.targetService()
	if err != nil {
		return target.Group{}, err
	}
	actor, err := a.autonomousTargetActor()
	if err != nil {
		return target.Group{}, err
	}
	return svc.UpdateGroup(a.beginOpContext(), actor, groupID, expectedRevision, content)
}

func (a *App) DeactivateAutonomousTargetGroup(groupID string, expectedRevision uint64) (target.Group, error) {
	svc, err := a.targetService()
	if err != nil {
		return target.Group{}, err
	}
	actor, err := a.autonomousTargetActor()
	if err != nil {
		return target.Group{}, err
	}
	return svc.DeactivateGroup(a.beginOpContext(), actor, groupID, expectedRevision)
}

func (a *App) PreviewAutonomousTargetGroup(groupID string, expectedRevision uint64) (target.ResolutionReport, error) {
	svc, err := a.targetService()
	if err != nil {
		return target.ResolutionReport{}, err
	}
	actor, err := a.autonomousTargetActor()
	if err != nil {
		return target.ResolutionReport{}, err
	}
	return svc.PreviewResolution(a.beginOpContext(), target.ResolveRequest{
		Actor: actor, GroupID: groupID, ExpectedRevision: expectedRevision,
	})
}

func (a *App) CreateAutonomousTargetSnapshot(groupID string, expectedRevision uint64) (target.TargetSnapshot, error) {
	svc, err := a.targetService()
	if err != nil {
		return target.TargetSnapshot{}, err
	}
	actor, err := a.autonomousTargetActor()
	if err != nil {
		return target.TargetSnapshot{}, err
	}
	snapshot, _, err := svc.CreateSnapshot(a.beginOpContext(), target.ResolveRequest{
		Actor: actor, GroupID: groupID, ExpectedRevision: expectedRevision,
	})
	return snapshot, err
}

func (a *App) GetAutonomousTargetSnapshot(snapshotID string) (target.TargetSnapshot, error) {
	svc, err := a.targetService()
	if err != nil {
		return target.TargetSnapshot{}, err
	}
	actor, err := a.autonomousTargetActor()
	if err != nil {
		return target.TargetSnapshot{}, err
	}
	return svc.GetSnapshot(a.beginOpContext(), actor, snapshotID)
}

var _ = auth.PermClusterManage
