// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

// AutonomousRunFilter contains only tenant-local filter selectors.
type AutonomousRunFilter struct {
	PlanID string   `json:"planId,omitempty"`
	States []string `json:"states,omitempty"`
}

// AutonomousPageCursor is an opaque pagination position for a stable backend ordering.
type AutonomousPageCursor struct {
	CreatedAt string `json:"createdAt,omitempty"`
	ID        string `json:"id,omitempty"`
}

type AutonomousRunView struct {
	RunID         string    `json:"runId"`
	PlanID        string    `json:"planId"`
	PlanDigest    string    `json:"planDigest"`
	State         string    `json:"state"`
	Version       uint64    `json:"version"`
	CreatedAt     time.Time `json:"createdAt"`
	UpdatedAt     time.Time `json:"updatedAt"`
	StartedAt     time.Time `json:"startedAt,omitempty"`
	FinishedAt    time.Time `json:"finishedAt,omitempty"`
	ExpiresAt     time.Time `json:"expiresAt"`
	Succeeded     int       `json:"succeeded"`
	Failed        int       `json:"failed"`
	Blocked       int       `json:"blocked"`
	Unknown       int       `json:"unknown"`
	StepCount     int       `json:"stepCount"`
	LastErrorCode string    `json:"lastErrorCode,omitempty"`
}

type AutonomousRunPage struct {
	Items      []AutonomousRunView  `json:"items"`
	NextCursor AutonomousPageCursor `json:"nextCursor"`
}

type AutonomousStepView struct {
	StepID            string    `json:"stepId"`
	RunID             string    `json:"runId"`
	Ordinal           uint32    `json:"ordinal"`
	ActionID          string    `json:"actionId"`
	ActionVersion     uint64    `json:"actionVersion"`
	State             string    `json:"state"`
	Version           uint64    `json:"version"`
	Attempt           uint32    `json:"attempt"`
	LastAttemptID     string    `json:"lastAttemptId,omitempty"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	StartedAt         time.Time `json:"startedAt,omitempty"`
	FinishedAt        time.Time `json:"finishedAt,omitempty"`
	ResultCode        string    `json:"resultCode,omitempty"`
	DispatchCommitted bool      `json:"dispatchCommitted"`
}

type AutonomousStepPage struct {
	Items      []AutonomousStepView `json:"items"`
	NextCursor AutonomousPageCursor `json:"nextCursor"`
}

type AutonomousAttemptView struct {
	AttemptID           string    `json:"attemptId"`
	StepID              string    `json:"stepId"`
	Number              uint32    `json:"number"`
	ActionID            string    `json:"actionId"`
	ActionVersion       uint64    `json:"actionVersion"`
	IntentAt            time.Time `json:"intentAt,omitempty"`
	DispatchCommittedAt time.Time `json:"dispatchCommittedAt,omitempty"`
	ResultCode          string    `json:"resultCode,omitempty"`
}

func (a *App) autonomousRunReader(owner autonomy.OwnerScope) (*pgstore.RunRepository, runDomain.OwnerScope, context.Context, context.CancelFunc, error) {
	if a == nil || !a.sessionView || !a.webPlan || owner.Validate() != nil {
		return nil, runDomain.OwnerScope{}, nil, func() {}, runDomain.ErrUnavailable
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	actor, _, err := a.planSession()
	if err != nil {
		cancel()
		return nil, runDomain.OwnerScope{}, nil, func() {}, runDomain.ErrForbidden
	}
	planOwner := plan.OwnerScope{Kind: plan.OwnerKind(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
	if _, err := (webPlanAuthorizer{app: a}).ResolveOwnerAndAuthorizePlan(ctx, actor, planOwner, plan.ActionPlanRead); err != nil {
		cancel()
		return nil, runDomain.OwnerScope{}, nil, func() {}, runDomain.ErrForbidden
	}
	pg, ok := a.postgresStore()
	if !ok {
		cancel()
		return nil, runDomain.OwnerScope{}, nil, func() {}, runDomain.ErrUnavailable
	}
	repository, err := pg.RunRepository()
	if err != nil {
		cancel()
		return nil, runDomain.OwnerScope{}, nil, func() {}, runDomain.ErrUnavailable
	}
	return repository, runDomain.OwnerScope{Kind: plan.OwnerKind(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}, ctx, cancel, nil
}

func parseAutonomousPageCursor(cursor AutonomousPageCursor) (runDomain.PageCursor, error) {
	if cursor.CreatedAt == "" && cursor.ID == "" {
		return runDomain.PageCursor{}, nil
	}
	if cursor.CreatedAt == "" || cursor.ID == "" {
		return runDomain.PageCursor{}, runDomain.ErrInvalid
	}
	createdAt, err := time.Parse(time.RFC3339Nano, cursor.CreatedAt)
	if err != nil {
		return runDomain.PageCursor{}, runDomain.ErrInvalid
	}
	return runDomain.PageCursor{CreatedAt: createdAt, ID: cursor.ID}, nil
}

func pageCursorView(cursor runDomain.PageCursor) AutonomousPageCursor {
	if cursor.ID == "" {
		return AutonomousPageCursor{}
	}
	return AutonomousPageCursor{CreatedAt: cursor.CreatedAt.UTC().Format(time.RFC3339Nano), ID: cursor.ID}
}

func runView(value runDomain.Run) AutonomousRunView {
	s := value.Snapshot()
	return AutonomousRunView{
		RunID: string(s.ID), PlanID: s.PlanID, PlanDigest: string(s.PlanDigest), State: string(s.State),
		Version: s.Version, CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt, StartedAt: s.StartedAt,
		FinishedAt: s.FinishedAt, ExpiresAt: s.ExpiresAt, Succeeded: s.Succeeded, Failed: s.Failed,
		Blocked: s.Blocked, Unknown: s.Unknown, StepCount: len(s.StepIDs), LastErrorCode: s.LastErrorCode,
	}
}

func stepView(value runDomain.Step) AutonomousStepView {
	s := value.Snapshot()
	return AutonomousStepView{
		StepID: string(s.ID), RunID: string(s.RunID), Ordinal: s.Ordinal, ActionID: s.ActionID,
		ActionVersion: s.ActionVersion, State: string(s.State), Version: s.Version, Attempt: s.Attempt,
		LastAttemptID: string(s.LastAttemptID), CreatedAt: s.CreatedAt, UpdatedAt: s.UpdatedAt,
		StartedAt: s.StartedAt, FinishedAt: s.FinishedAt, ResultCode: s.ResultCode,
		DispatchCommitted: s.DispatchCommitted,
	}
}

func (a *App) ListAutonomousRuns(owner autonomy.OwnerScope, filter AutonomousRunFilter, cursor AutonomousPageCursor, limit int) (AutonomousRunPage, error) {
	if limit < 1 || limit > 100 {
		return AutonomousRunPage{}, runDomain.ErrInvalid
	}
	repo, runOwner, ctx, cancel, err := a.autonomousRunReader(owner)
	if err != nil {
		return AutonomousRunPage{}, err
	}
	defer cancel()
	pageCursor, err := parseAutonomousPageCursor(cursor)
	if err != nil {
		return AutonomousRunPage{}, err
	}
	states := make([]runDomain.RunState, 0, len(filter.States))
	for _, state := range filter.States {
		states = append(states, runDomain.RunState(state))
	}
	items, next, err := repo.ListRuns(ctx, runOwner, runDomain.RunFilter{States: states, PlanID: filter.PlanID},
		pageCursor, limit)
	if err != nil {
		return AutonomousRunPage{}, err
	}
	out := AutonomousRunPage{Items: make([]AutonomousRunView, 0, len(items)), NextCursor: pageCursorView(next)}
	for _, item := range items {
		out.Items = append(out.Items, runView(item))
	}
	return out, nil
}

func (a *App) GetAutonomousRun(owner autonomy.OwnerScope, runID string) (AutonomousRunView, error) {
	repo, runOwner, ctx, cancel, err := a.autonomousRunReader(owner)
	if err != nil {
		return AutonomousRunView{}, err
	}
	defer cancel()
	value, err := repo.GetRun(ctx, runOwner, runDomain.RunID(runID))
	if err != nil {
		return AutonomousRunView{}, err
	}
	return runView(value), nil
}

func (a *App) ListAutonomousRunSteps(owner autonomy.OwnerScope, runID string, cursor AutonomousPageCursor, limit int) (AutonomousStepPage, error) {
	if limit < 1 || limit > 100 || runID == "" {
		return AutonomousStepPage{}, runDomain.ErrInvalid
	}
	repo, runOwner, ctx, cancel, err := a.autonomousRunReader(owner)
	if err != nil {
		return AutonomousStepPage{}, err
	}
	defer cancel()
	pageCursor, err := parseAutonomousPageCursor(cursor)
	if err != nil {
		return AutonomousStepPage{}, err
	}
	items, next, err := repo.ListSteps(ctx, runOwner, runDomain.RunID(runID), pageCursor, limit)
	if err != nil {
		return AutonomousStepPage{}, err
	}
	out := AutonomousStepPage{Items: make([]AutonomousStepView, 0, len(items)), NextCursor: pageCursorView(next)}
	for _, item := range items {
		out.Items = append(out.Items, stepView(item))
	}
	return out, nil
}

func (a *App) GetAutonomousRunAttempt(owner autonomy.OwnerScope, stepID, attemptID string) (AutonomousAttemptView, error) {
	if stepID == "" || attemptID == "" {
		return AutonomousAttemptView{}, runDomain.ErrInvalid
	}
	repo, runOwner, ctx, cancel, err := a.autonomousRunReader(owner)
	if err != nil {
		return AutonomousAttemptView{}, err
	}
	defer cancel()
	value, err := repo.GetAttempt(ctx, runOwner, runDomain.StepID(stepID), runDomain.AttemptID(attemptID))
	if err != nil {
		return AutonomousAttemptView{}, err
	}
	s := value.Snapshot()
	return AutonomousAttemptView{
		AttemptID: string(s.ID), StepID: string(s.StepID), Number: s.Number, ActionID: s.ActionID,
		ActionVersion: s.ActionVersion, IntentAt: s.IntentAt, DispatchCommittedAt: s.DispatchCommittedAt,
		ResultCode: s.ResultCode,
	}, nil
}
