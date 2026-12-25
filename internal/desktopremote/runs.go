// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/identity"
)

const pathRuns = "/api/runs"

// RunView mirrors the deliberately small server observation DTO.
type RunView struct {
	Owner         AutonomyOwnerView `json:"owner"`
	RunID         string            `json:"runId"`
	PlanID        string            `json:"planId"`
	State         string            `json:"state"`
	Version       uint64            `json:"version"`
	CreatedAt     time.Time         `json:"createdAt"`
	UpdatedAt     time.Time         `json:"updatedAt"`
	StartedAt     time.Time         `json:"startedAt,omitempty"`
	FinishedAt    time.Time         `json:"finishedAt,omitempty"`
	ExpiresAt     time.Time         `json:"expiresAt"`
	Succeeded     int               `json:"succeeded"`
	Failed        int               `json:"failed"`
	Blocked       int               `json:"blocked"`
	Unknown       int               `json:"unknown"`
	TotalSteps    int               `json:"totalSteps"`
	LastErrorCode string            `json:"lastErrorCode,omitempty"`
}

// StepView exposes operational status only, never raw action inputs or target bindings.
type StepView struct {
	StepID            string    `json:"stepId"`
	RunID             string    `json:"runId"`
	Ordinal           uint32    `json:"ordinal"`
	ActionID          string    `json:"actionId"`
	ActionVersion     uint64    `json:"actionVersion"`
	State             string    `json:"state"`
	Version           uint64    `json:"version"`
	Attempt           uint32    `json:"attempt"`
	CreatedAt         time.Time `json:"createdAt"`
	UpdatedAt         time.Time `json:"updatedAt"`
	StartedAt         time.Time `json:"startedAt,omitempty"`
	FinishedAt        time.Time `json:"finishedAt,omitempty"`
	ResultCode        string    `json:"resultCode,omitempty"`
	DispatchCommitted bool      `json:"dispatchCommitted"`
}

type RunListResult struct {
	Result     string    `json:"result"`
	Items      []RunView `json:"items"`
	NextCursor string    `json:"nextCursor"`
}
type RunResult struct {
	Result string   `json:"result"`
	Run    *RunView `json:"run,omitempty"`
}
type StepListResult struct {
	Result     string     `json:"result"`
	Items      []StepView `json:"items"`
	NextCursor string     `json:"nextCursor,omitempty"`
}

func validObservationCursor(cursor string) bool {
	return len(cursor) <= 1024 && !strings.ContainsAny(cursor, " \r\n\t")
}
func validAutonomyOwner(owner AutonomyOwnerView) bool {
	if !identity.ValidID(owner.OrganizationID) {
		return false
	}
	switch owner.Kind {
	case "organization":
		return owner.TeamID == ""
	case "team":
		return identity.ValidID(owner.TeamID)
	default:
		return false
	}
}

func validRunView(v RunView) bool {
	// Older servers exposed only Organization-owned Runs and did not include owner metadata.
	// Keep those responses readable; current servers always return the canonical persisted scope.
	legacyOrganizationOwner := v.Owner == (AutonomyOwnerView{})
	return (legacyOrganizationOwner || validAutonomyOwner(v.Owner)) && identity.ValidID(v.RunID) && v.PlanID != "" && validRunObservationState(v.State) && v.Version > 0 &&
		!v.CreatedAt.IsZero() && !v.UpdatedAt.IsZero() && v.Succeeded >= 0 && v.Failed >= 0 && v.Blocked >= 0 && v.Unknown >= 0
}
func validStepView(v StepView, runID string) bool {
	return identity.ValidID(v.StepID) && v.RunID == runID && v.ActionID != "" && v.ActionVersion > 0 &&
		validStepObservationState(v.State) && v.Version > 0 && !v.CreatedAt.IsZero() && !v.UpdatedAt.IsZero()
}
func validRunObservationState(state string) bool {
	switch state {
	case "draft", "planned", "awaiting_approval", "approved", "queued", "running", "verifying",
		"succeeded", "partially_succeeded", "failed", "blocked", "cancel_requested", "cancelled",
		"interrupted", "unknown", "expired":
		return true
	default:
		return false
	}
}
func validStepObservationState(state string) bool {
	switch state {
	case "pending", "claimed", "precondition_check", "executing", "verification_pending", "succeeded",
		"failed", "blocked", "retry_wait", "cancel_requested", "interrupted", "unknown",
		"compensating", "compensated", "compensation_failed":
		return true
	default:
		return false
	}
}

// ListRuns reads a bounded page from the authenticated user's current owner scopes.
func (b *Bridge) ListRuns(limit int, cursor, state string) (RunListResult, error) {
	out := RunListResult{Result: ResultInvalid, Items: []RunView{}}
	if limit < 1 || limit > 100 || !validObservationCursor(cursor) || len(state) > 512 {
		return out, nil
	}
	query := url.Values{"limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if state != "" {
		query.Set("state", state)
	}
	var response struct {
		Items      []RunView `json:"items"`
		NextCursor string    `json:"nextCursor"`
	}
	result, err := b.call(http.MethodGet, pathRuns, query, nil, &response)
	if err != nil || result != ResultOK {
		out.Result = result
		return out, err
	}
	if len(response.Items) > limit || !validObservationCursor(response.NextCursor) {
		out.Result = ResultUnavailable
		return out, nil
	}
	for _, item := range response.Items {
		if !validRunView(item) {
			out.Result = ResultUnavailable
			return out, nil
		}
	}
	out.Result, out.Items, out.NextCursor = ResultOK, response.Items, response.NextCursor
	return out, nil
}

// GetRun reads one Run by its opaque identifier.
func (b *Bridge) GetRun(runID string) (RunResult, error) {
	out := RunResult{Result: ResultInvalid}
	if !identity.ValidID(runID) || strings.Contains(runID, "/") {
		return out, nil
	}
	var response RunView
	result, err := b.call(http.MethodGet, pathRuns+"/"+url.PathEscape(runID), nil, nil, &response)
	if err != nil || result != ResultOK {
		out.Result = result
		return out, err
	}
	if !validRunView(response) || response.RunID != runID {
		out.Result = ResultUnavailable
		return out, nil
	}
	out.Result, out.Run = ResultOK, &response
	return out, nil
}

// ListRunSteps reads a bounded page of Steps for one Run.
func (b *Bridge) ListRunSteps(runID string, limit int, cursor string) (StepListResult, error) {
	out := StepListResult{Result: ResultInvalid, Items: []StepView{}}
	if !identity.ValidID(runID) || strings.Contains(runID, "/") || limit < 1 || limit > 200 || !validObservationCursor(cursor) {
		return out, nil
	}
	query := url.Values{"limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	var response struct {
		Items      []StepView `json:"items"`
		NextCursor string     `json:"nextCursor"`
	}
	result, err := b.call(http.MethodGet, pathRuns+"/"+url.PathEscape(runID)+"/steps", query, nil, &response)
	if err != nil || result != ResultOK {
		out.Result = result
		return out, err
	}
	if len(response.Items) > limit || !validObservationCursor(response.NextCursor) {
		out.Result = ResultUnavailable
		return out, nil
	}
	for _, item := range response.Items {
		if !validStepView(item, runID) {
			out.Result = ResultUnavailable
			return out, nil
		}
	}
	out.Result, out.Items, out.NextCursor = ResultOK, response.Items, response.NextCursor
	return out, nil
}
