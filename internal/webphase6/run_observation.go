// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

type ownerScopeView struct {
	Kind           string `json:"kind"`
	OrganizationID string `json:"organizationId"`
	TeamID         string `json:"teamId,omitempty"`
}

type runStatus struct {
	Owner         ownerScopeView     `json:"owner"`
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
	TotalSteps    int                `json:"totalSteps"`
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
	CreatedAt   time.Time `json:"createdAt,omitempty"`
	ID          string    `json:"id"`
	ScopeDigest string    `json:"scopeDigest,omitempty"`
}

func (h *HTTPHandler) listRuns(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	if h.runs == nil {
		writeAPIError(w, 503, "unavailable", "Run observation is not configured")
		return
	}
	owners, err := h.access.visibleRunOwners(r.Context(), actor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	limit := 50
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, parseErr := strconv.Atoi(raw)
		if parseErr != nil || n < 1 || n > 100 {
			writeAPIError(w, 400, "bad_request", "invalid Run list limit")
			return
		}
		limit = n
	}
	var cursor runDomain.PageCursor
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		value, parseErr := decodeRunPageCursor(raw, true)
		if parseErr != nil {
			writeAPIError(w, 400, "bad_request", "invalid Run page cursor")
			return
		}
		if value.ScopeDigest != runOwnerScopeDigest(owners) {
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
	all := make([]runDomain.Run, 0, limit*len(owners))
	type ownerPage struct {
		last    runDomain.Run
		hasMore bool
	}
	pages := make([]ownerPage, 0, len(owners))
	for _, owner := range owners {
		if authErr := h.access.authorizeRunOwner(r.Context(), actor, owner); authErr != nil {
			writeDomainError(w, authErr)
			return
		}
		page, next, listErr := h.runs.ListRuns(r.Context(), owner, filter, cursor, limit)
		if listErr != nil {
			writeRunError(w, listErr)
			return
		}
		all = append(all, page...)
		if len(page) > 0 {
			pages = append(pages, ownerPage{last: page[len(page)-1], hasMore: next.ID != ""})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].CreatedAt().Equal(all[j].CreatedAt()) {
			return all[i].ID() > all[j].ID()
		}
		return all[i].CreatedAt().After(all[j].CreatedAt())
	})
	hasMore := len(all) > limit
	if hasMore {
		all = all[:limit]
	}
	if len(all) > 0 && !hasMore {
		last := all[len(all)-1]
		for _, page := range pages {
			if page.hasMore && (page.last.CreatedAt().After(last.CreatedAt()) ||
				(page.last.CreatedAt().Equal(last.CreatedAt()) && page.last.ID() >= last.ID())) {
				hasMore = true
				break
			}
		}
	}
	for _, owner := range owners {
		if authErr := h.access.authorizeRunOwner(r.Context(), actor, owner); authErr != nil {
			writeDomainError(w, authErr)
			return
		}
	}
	items := make([]runStatus, 0, len(all))
	for _, value := range all {
		items = append(items, projectRunStatus(value))
	}
	response := struct {
		Items      []runStatus `json:"items"`
		NextCursor string      `json:"nextCursor,omitempty"`
	}{Items: items}
	if hasMore && len(all) > 0 {
		last := all[len(all)-1]
		response.NextCursor, _ = encodeRunPageCursor(runPageCursor{CreatedAt: last.CreatedAt(), ID: string(last.ID()), ScopeDigest: runOwnerScopeDigest(owners)})
	}
	writeAPIJSON(w, 200, response)
}

func (h *HTTPHandler) getRunResource(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	if h.runs == nil {
		writeAPIError(w, 503, "unavailable", "Run observation is not configured")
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
	owners, err := h.access.visibleRunOwners(r.Context(), actor)
	if err != nil {
		writeDomainError(w, err)
		return
	}
	runID := runDomain.RunID(parts[0])
	var value runDomain.Run
	var owner runDomain.OwnerScope
	found := false
	for _, candidate := range owners {
		if authErr := h.access.authorizeRunOwner(r.Context(), actor, candidate); authErr != nil {
			if errors.Is(authErr, autonomy.ErrUnavailable) {
				writeDomainError(w, authErr)
				return
			}
			continue
		}
		current, getErr := h.runs.GetRun(r.Context(), candidate, runID)
		if errors.Is(getErr, runDomain.ErrNotFound) {
			continue
		}
		if getErr != nil {
			writeRunError(w, getErr)
			return
		}
		if found { // duplicate opaque IDs across owner scopes are ambiguous; fail closed.
			writeRunError(w, runDomain.ErrNotFound)
			return
		}
		value, owner, found = current, candidate, true
	}
	if !found || value.Owner() != owner {
		writeRunError(w, runDomain.ErrNotFound)
		return
	}
	if authErr := h.access.authorizeRunOwner(r.Context(), actor, owner); authErr != nil {
		if errors.Is(authErr, autonomy.ErrUnavailable) {
			writeDomainError(w, authErr)
			return
		}
		writeRunError(w, runDomain.ErrNotFound)
		return
	}
	if len(parts) == 1 {
		writeAPIJSON(w, 200, projectRunStatus(value))
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, parseErr := strconv.Atoi(raw)
		if parseErr != nil || n < 1 || n > 200 {
			writeAPIError(w, 400, "bad_request", "invalid Step list limit")
			return
		}
		limit = n
	}
	var cursor runDomain.PageCursor
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		value, parseErr := decodeRunPageCursor(raw, false)
		if parseErr != nil {
			writeAPIError(w, 400, "bad_request", "invalid Step page cursor")
			return
		}
		cursor.ID = value.ID
	}
	if authErr := h.access.authorizeRunOwner(r.Context(), actor, owner); authErr != nil {
		if errors.Is(authErr, autonomy.ErrUnavailable) {
			writeDomainError(w, authErr)
			return
		}
		writeRunError(w, runDomain.ErrNotFound)
		return
	}
	steps, next, err := h.runs.ListSteps(r.Context(), owner, runID, cursor, limit)
	if err != nil {
		writeRunError(w, err)
		return
	}
	if authErr := h.access.authorizeRunOwner(r.Context(), actor, owner); authErr != nil {
		if errors.Is(authErr, autonomy.ErrUnavailable) {
			writeDomainError(w, authErr)
			return
		}
		writeRunError(w, runDomain.ErrNotFound)
		return
	}
	items := make([]stepStatus, 0, len(steps))
	for _, step := range steps {
		items = append(items, projectStepStatus(step))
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

func ownerScopeDTO(owner runDomain.OwnerScope) ownerScopeView {
	return ownerScopeView{Kind: string(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
}

func projectRunStatus(value runDomain.Run) runStatus {
	outcome := value.Outcome()
	return runStatus{
		Owner: ownerScopeDTO(value.Owner()), RunID: string(value.ID()), PlanID: value.PlanID(), State: value.State(), Version: value.Version(),
		CreatedAt: value.CreatedAt(), UpdatedAt: value.UpdatedAt(), StartedAt: value.StartedAt(),
		FinishedAt: value.FinishedAt(), ExpiresAt: value.ExpiresAt(), Succeeded: outcome.Succeeded(),
		Failed: outcome.Failed(), Blocked: outcome.Blocked(), Unknown: outcome.Unknown(), LastErrorCode: value.LastErrorCode(),
		TotalSteps: len(value.StepIDs()),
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

func validScopeDigest(value string) bool {
	if len(value) != sha256.Size*2 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil
}

func runOwnerScopeDigest(owners []runDomain.OwnerScope) string {
	ordered := append([]runDomain.OwnerScope(nil), owners...)
	sort.Slice(ordered, func(i, j int) bool {
		if ordered[i].Kind != ordered[j].Kind {
			return ordered[i].Kind < ordered[j].Kind
		}
		if ordered[i].OrganizationID != ordered[j].OrganizationID {
			return ordered[i].OrganizationID < ordered[j].OrganizationID
		}
		return ordered[i].TeamID < ordered[j].TeamID
	})
	encoded, _ := json.Marshal(ordered)
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:])
}

func decodeRunPageCursor(raw string, requireTimestamp bool) (runPageCursor, error) {
	var value runPageCursor
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(decoded, &value) != nil || !identity.ValidID(value.ID) ||
		(requireTimestamp && (value.CreatedAt.IsZero() || !validScopeDigest(value.ScopeDigest))) ||
		(!requireTimestamp && (!value.CreatedAt.IsZero() || value.ScopeDigest != "")) {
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
