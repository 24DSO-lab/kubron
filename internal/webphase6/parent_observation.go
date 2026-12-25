// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/orchestration"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

type parentObservationRepository interface {
	orchestration.ObservationRepository
}

type parentEvidenceReader interface {
	GetPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error)
	ListApprovalsPage(context.Context, plan.OwnerScope, string, string, int) ([]plan.ApprovalEvent, string, error)
}

type parentView struct {
	ID    string         `json:"parentId"`
	Owner ownerScopeView `json:"owner"`
	// Empty when the caller cannot observe the entire aggregate.
	State orchestration.State `json:"state,omitempty"`
}

type childView struct {
	SlotID    string              `json:"slotId"`
	ClusterID string              `json:"clusterId"`
	Wave      uint32              `json:"wave"`
	Owner     ownerScopeView      `json:"owner"`
	State     orchestration.State `json:"state"`
	Run       *runStatus          `json:"run,omitempty"`
}

type parentCursor struct {
	Scope      string `json:"scope"`
	OwnerIndex int    `json:"ownerIndex"`
	After      string `json:"after"`
}

func parseParentPage(r *http.Request, max int) (int, string, bool) {
	limit := 20
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 || n > max {
			return 0, "", false
		}
		limit = n
	}
	cursor := r.URL.Query().Get("cursor")
	return limit, cursor, len(cursor) <= 1024
}

func encodeParentCursor(c parentCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeParentCursor(raw, scope string) (parentCursor, bool) {
	var c parentCursor
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || json.Unmarshal(b, &c) != nil || c.Scope != scope ||
		c.OwnerIndex < 0 || len(c.After) > 160 || c.After == "" {
		return c, false
	}
	return c, true
}

// Each request resolves current permissions. A denied child contributes no IDs, counts,
// cursors or metadata. Unavailable authorization aborts the response.
func (h *HTTPHandler) childPermission(ctx context.Context, actor autonomy.Actor, owner run.OwnerScope) (bool, error) {
	err := h.access.authorizeRunOwner(ctx, actor, owner)
	if errors.Is(err, autonomy.ErrForbidden) {
		return false, nil
	}
	return err == nil, err
}

func (h *HTTPHandler) parentProjection(ctx context.Context, actor autonomy.Actor, p orchestration.ParentSnapshot) (parentView, error) {
	if p.Validate() != nil || len(p.Manifest.Slots) > 1000 {
		return parentView{}, run.ErrUnavailable
	}
	out := parentView{ID: string(p.ID), Owner: ownerScopeDTO(p.Owner), State: p.State}
	seen := map[run.OwnerScope]bool{}
	for _, slot := range p.Manifest.Slots {
		if _, ok := seen[slot.Owner]; ok {
			continue
		}
		allowed, err := h.childPermission(ctx, actor, slot.Owner)
		if err != nil {
			return parentView{}, err
		}
		seen[slot.Owner] = allowed
		if !allowed {
			out.State = ""
		}
	}
	return out, nil
}

func (h *HTTPHandler) observeParents(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	if h.parents == nil || h.runs == nil {
		writeAPIError(w, 503, "unavailable", "Parent observation is unavailable")
		return
	}
	if r.URL.Path == "/api/parents" {
		h.listParents(w, r, actor)
		return
	}
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/parents/"), "/")
	if len(parts) < 1 || len(parts) > 2 || !identity.ValidID(parts[0]) ||
		(len(parts) == 2 && parts[1] != "children" && parts[1] != "evidence") {
		writeAPIError(w, 404, "not_found", "Parent resource not found")
		return
	}
	p, err := h.resolveParent(r.Context(), actor, orchestration.ParentID(parts[0]))
	if err != nil {
		writeParentError(w, err)
		return
	}
	if len(parts) == 1 {
		view, err := h.parentProjection(r.Context(), actor, p)
		if err != nil {
			writeParentError(w, err)
			return
		}
		var scopes []run.OwnerScope
		if view.State != "" {
			for _, slot := range p.Manifest.Slots {
				scopes = append(scopes, slot.Owner)
			}
		}
		if !h.recheckParentAccess(r.Context(), actor, p.Owner, scopes) {
			writeParentError(w, run.ErrNotFound)
			return
		}
		writeAPIJSON(w, 200, view)
		return
	}
	if len(p.Manifest.Slots) > 1000 {
		writeParentError(w, run.ErrUnavailable)
		return
	}
	if parts[1] == "evidence" {
		h.parentEvidence(w, r, actor, p)
		return
	}
	h.parentChildren(w, r, actor, p)
}

func (h *HTTPHandler) resolveParent(ctx context.Context, actor autonomy.Actor, id orchestration.ParentID) (orchestration.ParentSnapshot, error) {
	owners, err := h.access.visibleRunOwners(ctx, actor)
	if err != nil {
		return orchestration.ParentSnapshot{}, err
	}
	var found *orchestration.ParentSnapshot
	for _, owner := range owners {
		allowed, err := h.childPermission(ctx, actor, owner)
		if err != nil {
			return orchestration.ParentSnapshot{}, err
		}
		if !allowed {
			continue
		}
		p, err := h.parents.Get(ctx, owner, id)
		if errors.Is(err, run.ErrNotFound) {
			continue
		}
		if err != nil {
			return orchestration.ParentSnapshot{}, err
		}
		if p.Owner != owner || p.ID != id || p.Validate() != nil {
			return orchestration.ParentSnapshot{}, run.ErrUnavailable
		}
		if found != nil {
			return orchestration.ParentSnapshot{}, run.ErrNotFound
		}
		copyP := p
		found = &copyP
	}
	if found == nil {
		return orchestration.ParentSnapshot{}, run.ErrNotFound
	}
	if err := h.access.authorizeRunOwner(ctx, actor, found.Owner); err != nil {
		return orchestration.ParentSnapshot{}, run.ErrNotFound
	}
	return *found, nil
}

func (h *HTTPHandler) listParents(w http.ResponseWriter, r *http.Request, actor autonomy.Actor) {
	limit, raw, ok := parseParentPage(r, 50)
	if !ok {
		writeAPIError(w, 400, "bad_request", "Invalid page")
		return
	}
	owners, err := h.access.visibleRunOwners(r.Context(), actor)
	if err != nil {
		writeParentError(w, err)
		return
	}
	sort.Slice(owners, func(i, j int) bool {
		a, b := owners[i], owners[j]
		if a.Kind != b.Kind {
			return a.Kind < b.Kind
		}
		return a.TeamID < b.TeamID
	})
	scope := runOwnerScopeDigest(owners)
	c := parentCursor{Scope: scope}
	if raw != "" {
		c, ok = decodeParentCursor(raw, scope)
		if !ok || c.OwnerIndex >= len(owners) {
			writeAPIError(w, 400, "bad_request", "Invalid page")
			return
		}
	}
	items := make([]parentView, 0, limit)
	var used []run.OwnerScope
	next := ""
	var last parentCursor
	for i := c.OwnerIndex; i < len(owners); i++ {
		owner := owners[i]
		if err := h.access.authorizeRunOwner(r.Context(), actor, owner); err != nil {
			writeParentError(w, err)
			return
		}
		after := ""
		if i == c.OwnerIndex {
			after = c.After
		}
		page, err := h.parents.ListParents(r.Context(), owner, orchestration.ParentID(after), limit+1)
		if err != nil {
			writeParentError(w, err)
			return
		}
		for _, p := range page {
			if p.Owner != owner || string(p.ID) <= after {
				writeParentError(w, run.ErrUnavailable)
				return
			}
			if len(items) == limit {
				next = encodeParentCursor(last)
				break
			}
			v, err := h.parentProjection(r.Context(), actor, p)
			if err != nil {
				writeParentError(w, err)
				return
			}
			items = append(items, v)
			if v.State != "" {
				for _, slot := range p.Manifest.Slots {
					used = append(used, slot.Owner)
				}
			}
			last = parentCursor{Scope: scope, OwnerIndex: i, After: string(p.ID)}
			after = string(p.ID)
		}
		if next != "" {
			break
		}
	}
	// Recheck the parent scopes after reading, including permissions used for aggregate state.
	for _, owner := range owners {
		if err := h.access.authorizeRunOwner(r.Context(), actor, owner); err != nil {
			writeParentError(w, err)
			return
		}
	}
	for _, owner := range used {
		if err := h.access.authorizeRunOwner(r.Context(), actor, owner); err != nil {
			writeParentError(w, err)
			return
		}
	}
	writeAPIJSON(w, 200, struct {
		Items []parentView `json:"items"`
		Next  string       `json:"nextCursor,omitempty"`
	}{items, next})
}

func (h *HTTPHandler) parentChildren(w http.ResponseWriter, r *http.Request, actor autonomy.Actor, p orchestration.ParentSnapshot) {
	limit, raw, ok := parseParentPage(r, 100)
	owners, err := h.access.visibleRunOwners(r.Context(), actor)
	if err != nil {
		writeParentError(w, err)
		return
	}
	scope := "children:" + string(p.ID) + ":" + runOwnerScopeDigest([]run.OwnerScope{p.Owner}) + ":" + runOwnerScopeDigest(owners)
	after := ""
	if ok && raw != "" {
		c, valid := decodeParentCursor(raw, scope)
		ok = valid && c.OwnerIndex == 0
		after = c.After
	}
	if !ok {
		writeAPIError(w, 400, "bad_request", "Invalid page")
		return
	}
	slots := append([]orchestration.Slot(nil), p.Manifest.Slots...)
	sort.Slice(slots, func(i, j int) bool { return slots[i].ID < slots[j].ID })
	links := make(map[orchestration.SlotID]orchestration.ChildLink, len(p.Links))
	for _, link := range p.Links {
		links[link.SlotID] = link
	}
	visible := make(map[run.OwnerScope]bool, len(owners))
	for _, owner := range owners {
		visible[owner] = true
	}
	// Effective states can depend on any slot under StopScheduling. Do not
	// expose those results when any contributing owner is outside the scope.
	allVisible := true
	for _, slot := range slots {
		if !visible[slot.Owner] {
			allVisible = false
			break
		}
	}
	states := orchestration.ObservedSlotStates(p)
	items := make([]childView, 0, limit)
	var used []run.OwnerScope
	if allVisible {
		for _, slot := range slots {
			used = append(used, slot.Owner)
		}
	}
	next := ""
	for _, slot := range slots {
		if string(slot.ID) <= after {
			continue
		}
		allowed, err := h.childPermission(r.Context(), actor, slot.Owner)
		if err != nil {
			writeParentError(w, err)
			return
		}
		if !allowed {
			continue
		}
		if len(items) == limit {
			next = encodeParentCursor(parentCursor{Scope: scope, After: items[len(items)-1].SlotID})
			break
		}
		v := childView{SlotID: string(slot.ID), ClusterID: slot.ClusterID, Wave: slot.Wave,
			Owner: ownerScopeDTO(slot.Owner), State: orchestration.Unknown}
		if allVisible {
			v.State = states[slot.ID]
		}
		if link, exists := links[slot.ID]; exists {
			v.State = orchestration.Unknown
			child, err := h.runs.GetRun(r.Context(), slot.Owner, link.RunID)
			if err == nil && child.ID() == link.RunID && orchestration.MatchesChild(p, slot, child) {
				v.State = orchestration.ObservedChildState(child)
				if v.State == "" {
					v.State = orchestration.Unknown
				}
				status := projectRunStatus(child)
				v.Run = &status
			}
		}
		items = append(items, v)
		used = append(used, slot.Owner)
	}
	if !h.recheckParentAccess(r.Context(), actor, p.Owner, used) {
		writeParentError(w, run.ErrNotFound)
		return
	}
	writeAPIJSON(w, 200, struct {
		Items []childView `json:"items"`
		Next  string      `json:"nextCursor,omitempty"`
	}{items, next})
}

func (h *HTTPHandler) recheckParentAccess(ctx context.Context, actor autonomy.Actor, owner run.OwnerScope, children []run.OwnerScope) bool {
	seen := map[run.OwnerScope]bool{owner: true}
	if h.access.authorizeRunOwner(ctx, actor, owner) != nil {
		return false
	}
	for _, child := range children {
		if !seen[child] && h.access.authorizeRunOwner(ctx, actor, child) != nil {
			return false
		}
		seen[child] = true
	}
	return true
}

type evidenceView struct {
	PlanID          string             `json:"planId"`
	RunID           string             `json:"runId"`
	PlanAuditID     string             `json:"planAuditId"`
	Approvals       []approvalEvidence `json:"approvals"`
	StepAuditIDs    []string           `json:"stepAuditIds"`
	NextAuditCursor string             `json:"nextAuditCursor,omitempty"`
}

type evidenceCursor struct {
	Scope         string `json:"scope"`
	ApprovalAfter string `json:"approvalAfter"`
	StepAfter     string `json:"stepAfter"`
	ApprovalsDone bool   `json:"approvalsDone"`
	StepsDone     bool   `json:"stepsDone"`
}
type approvalEvidence struct {
	ID         string                `json:"id"`
	Decision   plan.ApprovalDecision `json:"decision"`
	AuditID    string                `json:"auditId"`
	OccurredAt time.Time             `json:"occurredAt"`
}

func (h *HTTPHandler) parentEvidence(w http.ResponseWriter, r *http.Request, actor autonomy.Actor, p orchestration.ParentSnapshot) {
	if h.plans == nil {
		writeParentError(w, run.ErrUnavailable)
		return
	}
	slotID := r.URL.Query().Get("slot")
	for _, slot := range p.Manifest.Slots {
		if string(slot.ID) != slotID {
			continue
		}
		allowed, err := h.childPermission(r.Context(), actor, slot.Owner)
		if err != nil || !allowed {
			writeParentError(w, run.ErrNotFound)
			return
		}
		for _, link := range p.Links {
			if link.SlotID != slot.ID {
				continue
			}
			child, err := h.runs.GetRun(r.Context(), slot.Owner, link.RunID)
			if err != nil || child.ID() != link.RunID || !orchestration.MatchesChild(p, slot, child) {
				writeParentError(w, run.ErrNotFound)
				return
			}
			pl, err := h.plans.GetPlan(r.Context(), slot.Owner, child.PlanID())
			if err != nil || pl.Owner != slot.Owner || pl.ID != child.PlanID() || pl.Digest != string(child.PlanDigest()) || pl.Validate() != nil {
				writeParentError(w, run.ErrUnavailable)
				return
			}
			scope := string(p.ID) + ":" + string(slot.ID) + ":" + string(child.ID()) + ":" + runOwnerScopeDigest([]run.OwnerScope{slot.Owner})
			page := evidenceCursor{Scope: scope}
			if raw := r.URL.Query().Get("cursor"); raw != "" {
				if len(raw) > 1024 {
					writeAPIError(w, 400, "bad_request", "Invalid page")
					return
				}
				b, err := base64.RawURLEncoding.DecodeString(raw)
				if err != nil || json.Unmarshal(b, &page) != nil || page.Scope != scope ||
					(page.ApprovalAfter != "" && !identity.ValidID(page.ApprovalAfter)) ||
					(page.StepAfter != "" && !identity.ValidID(page.StepAfter)) {
					writeAPIError(w, 400, "bad_request", "Invalid page")
					return
				}
			}
			var approvals []plan.ApprovalEvent
			var approvalNext string
			if !page.ApprovalsDone {
				approvals, approvalNext, err = h.plans.ListApprovalsPage(r.Context(), slot.Owner, pl.ID, page.ApprovalAfter, 50)
			}
			if err != nil || len(approvals) > 50 {
				writeParentError(w, run.ErrUnavailable)
				return
			}
			out := evidenceView{PlanID: pl.ID, RunID: string(child.ID()), PlanAuditID: pl.AuditEventID, Approvals: []approvalEvidence{}}
			for _, a := range approvals {
				if a.Owner != slot.Owner || a.PlanID != pl.ID || a.PlanDigest != pl.Digest || a.Validate() != nil {
					writeParentError(w, run.ErrUnavailable)
					return
				}
				out.Approvals = append(out.Approvals, approvalEvidence{a.ID, a.Decision, a.AuditEventID, a.OccurredAt})
			}
			var steps []run.Step
			var next run.PageCursor
			if !page.StepsDone {
				steps, next, err = h.runs.ListSteps(r.Context(), slot.Owner, child.ID(), run.PageCursor{ID: page.StepAfter}, 50)
			}
			if err != nil {
				writeParentError(w, run.ErrUnavailable)
				return
			}
			out.StepAuditIDs = []string{}
			for _, step := range steps {
				if step.Owner() != slot.Owner || step.RunID() != child.ID() {
					writeParentError(w, run.ErrUnavailable)
					return
				}
				if id := step.IntentAuditEventID(); id != "" {
					out.StepAuditIDs = append(out.StepAuditIDs, id)
				}
				if id := step.OutcomeAuditEventID(); id != "" {
					out.StepAuditIDs = append(out.StepAuditIDs, id)
				}
			}
			if approvalNext != "" || next.ID != "" {
				page.ApprovalsDone = approvalNext == ""
				page.ApprovalAfter = approvalNext
				page.StepsDone = next.ID == ""
				page.StepAfter = next.ID
				b, _ := json.Marshal(page)
				out.NextAuditCursor = base64.RawURLEncoding.EncodeToString(b)
			}
			if !h.recheckParentAccess(r.Context(), actor, p.Owner, []run.OwnerScope{slot.Owner}) {
				writeParentError(w, run.ErrNotFound)
				return
			}
			writeAPIJSON(w, 200, out)
			return
		}
		break
	}
	writeParentError(w, run.ErrNotFound)
}

func writeParentError(w http.ResponseWriter, err error) {
	if errors.Is(err, run.ErrNotFound) {
		writeAPIError(w, 404, "not_found", "Parent resource not found")
	} else if errors.Is(err, autonomy.ErrForbidden) {
		writeDomainError(w, err)
	} else {
		writeAPIError(w, 503, "unavailable", "Parent observation is unavailable")
	}
}
