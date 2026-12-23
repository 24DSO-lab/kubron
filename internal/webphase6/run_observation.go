// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

type runStatus struct {
	RunID         string             `json:"runId"`
	PlanID        string             `json:"planId"`
	State         runDomain.RunState `json:"state"`
	Version       uint64             `json:"version"`
	CreatedAt     time.Time          `json:"createdAt"`
	UpdatedAt     time.Time          `json:"updatedAt"`
	StartedAt     time.Time          `json:"startedAt,omitempty"`
	FinishedAt    time.Time          `json:"finishedAt,omitempty"`
	ExpiresAt     time.Time          `json:"expiresAt"`
	Succeeded     int                `json:"succeeded"`
	Failed        int                `json:"failed"`
	Blocked       int                `json:"blocked"`
	Unknown       int                `json:"unknown"`
	LastErrorCode string             `json:"lastErrorCode,omitempty"`
}

type stepStatus struct {
	StepID            string              `json:"stepId"`
	RunID             string              `json:"runId"`
	Ordinal           uint32              `json:"ordinal"`
	ActionID          string              `json:"actionId"`
	ActionVersion     uint64              `json:"actionVersion"`
	State             runDomain.StepState `json:"state"`
	Version           uint64              `json:"version"`
	Attempt           uint32              `json:"attempt"`
	CreatedAt         time.Time           `json:"createdAt"`
	UpdatedAt         time.Time           `json:"updatedAt"`
	StartedAt         time.Time           `json:"startedAt,omitempty"`
	FinishedAt        time.Time           `json:"finishedAt,omitempty"`
	ResultCode        string              `json:"resultCode,omitempty"`
	DispatchCommitted bool                `json:"dispatchCommitted"`
}

type runPageCursor struct {
	CreatedAt time.Time `json:"createdAt,omitempty"`
	ID        string    `json:"id"`
}

func (h *HTTPHandler) authorizeRunRead(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) bool {
	if h.runs == nil {
		writeAPIError(w, 503, "unavailable", "Run observation is not configured")
		return false
	}
	if err := h.access.tenantAdmin(r.Context(), actor, h.organizationID, auth.PermUsersManage); err != nil {
		writeDomainError(w, err)
		return false
	}
	return true
}

func (h *HTTPHandler) listRuns(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	if !h.authorizeRunRead(w, r, actor) {
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 100 {
			writeAPIError(w, 400, "bad_request", "invalid Run list limit")
			return
		}
		limit = n
	}
	var cursor runDomain.PageCursor
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		value, err := decodeRunPageCursor(raw, true)
		if err != nil {
			writeAPIError(w, 400, "bad_request", "invalid Run page cursor")
			return
		}
		cursor = runDomain.PageCursor{CreatedAt: value.CreatedAt, ID: value.ID}
	}
	filter := runDomain.RunFilter{}
	if raw := r.URL.Query().Get("state"); raw != "" {
		seen := make(map[runDomain.RunState]struct{})
		for _, part := range strings.Split(raw, ",") {
			state := runDomain.RunState(strings.TrimSpace(part))
			if !validRunObservationState(state) {
				writeAPIError(w, 400, "bad_request", "invalid Run state filter")
				return
			}
			if _, ok := seen[state]; !ok {
				filter.States = append(filter.States, state)
				seen[state] = struct{}{}
			}
		}
	}
	owner := runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: h.organizationID}
	runs, next, err := h.runs.ListRuns(r.Context(), owner, filter, cursor, limit)
	if err != nil {
		writeRunError(w, err)
		return
	}
	items := make([]runStatus, 0, len(runs))
	for _, value := range runs {
		items = append(items, projectRunStatus(value))
	}
	response := struct {
		Items      []runStatus `json:"items"`
		NextCursor string      `json:"nextCursor,omitempty"`
	}{Items: items}
	if next.ID != "" {
		response.NextCursor, _ = encodeRunPageCursor(runPageCursor{CreatedAt: next.CreatedAt, ID: next.ID})
	}
	writeAPIJSON(w, 200, response)
}

func (h *HTTPHandler) getRunResource(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	if !h.authorizeRunRead(w, r, actor) {
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/runs/"), "/")
	if len(parts) < 1 || len(parts) > 2 || !identity.ValidID(parts[0]) {
		writeAPIError(w, 400, "bad_request", "invalid Run ID")
		return
	}
	if len(parts) == 2 && parts[1] != "steps" {
		writeAPIError(w, 404, "not_found", "resource not found")
		return
	}
	owner := runDomain.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: h.organizationID}
	runID := runDomain.RunID(parts[0])
	if len(parts) == 1 {
		value, err := h.runs.GetRun(r.Context(), owner, runID)
		if err != nil {
			writeRunError(w, err)
			return
		}
		writeAPIJSON(w, 200, projectRunStatus(value))
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > 200 {
			writeAPIError(w, 400, "bad_request", "invalid Step list limit")
			return
		}
		limit = n
	}
	var cursor runDomain.PageCursor
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		value, err := decodeRunPageCursor(raw, false)
		if err != nil {
			writeAPIError(w, 400, "bad_request", "invalid Step page cursor")
			return
		}
		cursor.ID = value.ID
	}
	steps, next, err := h.runs.ListSteps(r.Context(), owner, runID, cursor, limit)
	if err != nil {
		writeRunError(w, err)
		return
	}
	items := make([]stepStatus, 0, len(steps))
	for _, value := range steps {
		items = append(items, projectStepStatus(value))
	}
	response := struct {
		Items      []stepStatus `json:"items"`
		NextCursor string       `json:"nextCursor,omitempty"`
	}{Items: items}
	if next.ID != "" {
		response.NextCursor, _ = encodeRunPageCursor(runPageCursor{ID: next.ID})
	}
	writeAPIJSON(w, 200, response)
}

func validRunObservationState(state runDomain.RunState) bool {
	switch state {
	case runDomain.RunDraft, runDomain.RunPlanned, runDomain.RunAwaitingApproval, runDomain.RunApproved,
		runDomain.RunQueued, runDomain.RunRunning, runDomain.RunVerifying, runDomain.RunSucceeded,
		runDomain.RunPartiallySucceeded, runDomain.RunFailed, runDomain.RunBlocked, runDomain.RunCancelRequested,
		runDomain.RunCancelled, runDomain.RunInterrupted, runDomain.RunUnknown, runDomain.RunExpired:
		return true
	default:
		return false
	}
}

func projectRunStatus(value runDomain.Run) runStatus {
	outcome := value.Outcome()
	return runStatus{
		RunID: string(value.ID()), PlanID: value.PlanID(), State: value.State(), Version: value.Version(),
		CreatedAt: value.CreatedAt(), UpdatedAt: value.UpdatedAt(), StartedAt: value.StartedAt(),
		FinishedAt: value.FinishedAt(), ExpiresAt: value.ExpiresAt(), Succeeded: outcome.Succeeded(),
		Failed: outcome.Failed(), Blocked: outcome.Blocked(), Unknown: outcome.Unknown(), LastErrorCode: value.LastErrorCode(),
	}
}

func projectStepStatus(value runDomain.Step) stepStatus {
	return stepStatus{
		StepID: string(value.ID()), RunID: string(value.RunID()), Ordinal: value.Ordinal(),
		ActionID: value.ActionID(), ActionVersion: value.ActionVersion(), State: value.State(),
		Version: value.Version(), Attempt: value.Attempt(), CreatedAt: value.CreatedAt(),
		UpdatedAt: value.UpdatedAt(), StartedAt: value.StartedAt(), FinishedAt: value.FinishedAt(),
		ResultCode: value.ResultCode(), DispatchCommitted: value.DispatchCommitted(),
	}
}

func encodeRunPageCursor(value runPageCursor) (string, error) {
	encoded, err := json.Marshal(value)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

func decodeRunPageCursor(raw string, requireTimestamp bool) (runPageCursor, error) {
	var value runPageCursor
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(decoded, &value) != nil || !identity.ValidID(value.ID) ||
		(requireTimestamp && value.CreatedAt.IsZero()) || (!requireTimestamp && !value.CreatedAt.IsZero()) {
		return runPageCursor{}, errors.New("invalid page cursor")
	}
	return value, nil
}

func writeRunError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, runDomain.ErrNotFound):
		writeAPIError(w, 404, "not_found", "Run resource not found")
	case errors.Is(err, runDomain.ErrInvalid):
		writeAPIError(w, 400, "bad_request", "invalid Run query")
	case errors.Is(err, runDomain.ErrUnavailable):
		writeAPIError(w, 503, "unavailable", "Run observation is unavailable")
	default:
		writeAPIError(w, 503, "unavailable", "Run observation is unavailable")
	}
}
