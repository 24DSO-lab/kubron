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

type ParentView struct {
	ParentID string            `json:"parentId"`
	Owner    AutonomyOwnerView `json:"owner"`
	State    string            `json:"state,omitempty"`
}
type ChildView struct {
	SlotID    string            `json:"slotId"`
	ClusterID string            `json:"clusterId"`
	Wave      uint32            `json:"wave"`
	Owner     AutonomyOwnerView `json:"owner"`
	State     string            `json:"state"`
	Run       *RunView          `json:"run,omitempty"`
}
type ParentListResult struct {
	Result     string       `json:"result"`
	Items      []ParentView `json:"items"`
	NextCursor string       `json:"nextCursor,omitempty"`
}
type ChildListResult struct {
	Result     string      `json:"result"`
	Items      []ChildView `json:"items"`
	NextCursor string      `json:"nextCursor,omitempty"`
}
type ApprovalEvidence struct {
	ID         string    `json:"id"`
	Decision   string    `json:"decision"`
	AuditID    string    `json:"auditId"`
	OccurredAt time.Time `json:"occurredAt"`
}
type ParentEvidence struct {
	PlanID          string             `json:"planId"`
	RunID           string             `json:"runId"`
	PlanAuditID     string             `json:"planAuditId"`
	Approvals       []ApprovalEvidence `json:"approvals"`
	StepAuditIDs    []string           `json:"stepAuditIds"`
	NextAuditCursor string             `json:"nextAuditCursor,omitempty"`
}
type ParentEvidenceResult struct {
	Result   string          `json:"result"`
	Evidence *ParentEvidence `json:"evidence,omitempty"`
}

func validParentState(s string) bool {
	switch s {
	case "pending", "ready", "running", "succeeded", "partially_succeeded", "failed", "blocked", "unknown", "cancel_requested", "cancelled":
		return true
	}
	return false
}

func validParentID(id string) bool { return identity.ValidID(id) && !strings.Contains(id, "/") }

func (b *Bridge) ListParents(limit int, cursor string) (ParentListResult, error) {
	out := ParentListResult{Result: ResultInvalid, Items: []ParentView{}}
	if limit < 1 || limit > 50 || !validObservationCursor(cursor) {
		return out, nil
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var reply ParentListResult
	result, err := b.call(http.MethodGet, "/api/parents", q, nil, &reply)
	if err != nil || result != ResultOK {
		out.Result = result
		return out, err
	}
	if len(reply.Items) > limit || !validObservationCursor(reply.NextCursor) {
		out.Result = ResultUnavailable
		return out, nil
	}
	for _, p := range reply.Items {
		if !validParentID(p.ParentID) || !validAutonomyOwner(p.Owner) || (p.State != "" && !validParentState(p.State)) {
			out.Result = ResultUnavailable
			return out, nil
		}
	}
	reply.Result = ResultOK
	return reply, nil
}

func (b *Bridge) ListParentChildren(parentID string, limit int, cursor string) (ChildListResult, error) {
	out := ChildListResult{Result: ResultInvalid, Items: []ChildView{}}
	if !validParentID(parentID) || limit < 1 || limit > 100 || !validObservationCursor(cursor) {
		return out, nil
	}
	q := url.Values{"limit": {strconv.Itoa(limit)}}
	if cursor != "" {
		q.Set("cursor", cursor)
	}
	var reply ChildListResult
	result, err := b.call(http.MethodGet, "/api/parents/"+url.PathEscape(parentID)+"/children", q, nil, &reply)
	if err != nil || result != ResultOK {
		out.Result = result
		return out, err
	}
	if len(reply.Items) > limit || !validObservationCursor(reply.NextCursor) {
		out.Result = ResultUnavailable
		return out, nil
	}
	for _, c := range reply.Items {
		if c.SlotID == "" || len(c.SlotID) > 160 || !identity.ValidID(c.ClusterID) || c.Wave == 0 ||
			!validAutonomyOwner(c.Owner) || !validParentState(c.State) || (c.Run != nil && (!validRunView(*c.Run) || c.Run.Owner != c.Owner)) {
			out.Result = ResultUnavailable
			return out, nil
		}
	}
	reply.Result = ResultOK
	return reply, nil
}

func (b *Bridge) GetParentEvidence(parentID, slot, cursor string) (ParentEvidenceResult, error) {
	out := ParentEvidenceResult{Result: ResultInvalid}
	if !validParentID(parentID) || slot == "" || len(slot) > 160 || strings.ContainsAny(slot, "\x00\r\n") || !validObservationCursor(cursor) {
		return out, nil
	}
	var reply ParentEvidence
	result, err := b.call(http.MethodGet, "/api/parents/"+url.PathEscape(parentID)+"/evidence", url.Values{"slot": {slot}, "cursor": {cursor}}, nil, &reply)
	if err != nil || result != ResultOK {
		out.Result = result
		return out, err
	}
	if !validParentID(reply.PlanID) || !validParentID(reply.RunID) || !validParentID(reply.PlanAuditID) || len(reply.Approvals) > 100 || len(reply.StepAuditIDs) > 100 || !validObservationCursor(reply.NextAuditCursor) {
		out.Result = ResultUnavailable
		return out, nil
	}
	for _, a := range reply.Approvals {
		if !validParentID(a.ID) || !validParentID(a.AuditID) {
			out.Result = ResultUnavailable
			return out, nil
		}
	}
	for _, id := range reply.StepAuditIDs {
		if !validParentID(id) {
			out.Result = ResultUnavailable
			return out, nil
		}
	}
	return ParentEvidenceResult{Result: ResultOK, Evidence: &reply}, nil
}
