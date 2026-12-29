// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

// AutonomousCriticalAuditEntry is a safe read projection of one immutable intent/outcome pair.
type AutonomousCriticalAuditEntry struct {
	EventID          string     `json:"eventId"`
	MutationID       string     `json:"mutationId"`
	RequestDigest    string     `json:"requestDigest"`
	ActorKind        string     `json:"actorKind"`
	ActorID          string     `json:"actorId"`
	PrincipalKind    string     `json:"principalKind,omitempty"`
	PrincipalID      string     `json:"principalId,omitempty"`
	TeamID           string     `json:"teamId,omitempty"`
	ClusterID        string     `json:"clusterId,omitempty"`
	Action           string     `json:"action"`
	ResourceType     string     `json:"resourceType"`
	ResourceID       string     `json:"resourceId"`
	ExpectedRevision uint64     `json:"expectedRevision"`
	OccurredAt       time.Time  `json:"occurredAt"`
	Result           string     `json:"result"`
	ResourceRevision *uint64    `json:"resourceRevision,omitempty"`
	ReasonCode       string     `json:"reasonCode,omitempty"`
	CompletedAt      *time.Time `json:"completedAt,omitempty"`
}

// AutonomousCriticalAuditPage is a bounded page of owner-scoped critical audit entries.
type AutonomousCriticalAuditPage struct {
	Items     []AutonomousCriticalAuditEntry `json:"items"`
	Truncated bool                           `json:"truncated"`
}

// ListAutonomousCriticalAudit reads immutable critical mutation history for the exact owner scope.
// Authorization is the same Plan-read boundary used for Runs; team scope never broadens to its Organization.
func (a *App) ListAutonomousCriticalAudit(owner autonomy.OwnerScope, limit int) (AutonomousCriticalAuditPage, error) {
	_, _, ctx, cancel, err := a.autonomousRunReader(owner)
	if err != nil {
		return AutonomousCriticalAuditPage{}, err
	}
	defer cancel()
	if _, err := a.auth.Check(auth.PermAuditRead); err != nil {
		if owner.Kind != autonomy.OwnerTeam || a.auth.AuthorizeTeam(auth.PermClusterManage, owner.TeamID) != nil {
			return AutonomousCriticalAuditPage{}, auth.ErrForbidden
		}
	}
	pg, ok := a.postgresStore()
	if !ok || pg == nil {
		return AutonomousCriticalAuditPage{}, runDomain.ErrUnavailable
	}
	reader, ok := pg.CriticalRecorder().(audit.CriticalHistoryReader)
	if !ok {
		return AutonomousCriticalAuditPage{}, runDomain.ErrUnavailable
	}
	if limit <= 0 {
		limit = audit.CriticalHistoryDefaultLimit
	}
	if limit >= audit.CriticalHistoryMaxLimit {
		limit = audit.CriticalHistoryMaxLimit - 1
	}
	records, err := reader.ListHistory(ctx, owner.OrganizationID, owner.TeamID, limit+1)
	if err != nil {
		return AutonomousCriticalAuditPage{}, runDomain.ErrUnavailable
	}
	truncated := len(records) > limit
	if truncated {
		records = records[:limit]
	}
	page := AutonomousCriticalAuditPage{Items: make([]AutonomousCriticalAuditEntry, 0, len(records)), Truncated: truncated}
	for _, record := range records {
		in := record.Intent
		item := AutonomousCriticalAuditEntry{
			EventID: in.EventID, MutationID: in.MutationID, RequestDigest: in.RequestDigest,
			ActorKind: in.ActorKind, ActorID: in.ActorID, PrincipalKind: in.PrincipalKind, PrincipalID: in.PrincipalID,
			TeamID: in.TeamID, ClusterID: in.ClusterID, Action: in.Action, ResourceType: in.ResourceType,
			ResourceID: in.ResourceID, ExpectedRevision: in.ExpectedRevision, OccurredAt: in.OccurredAt,
			Result: "pending",
		}
		if record.Outcome != nil {
			outcome := record.Outcome
			revision, completed := outcome.ResourceRevision, outcome.CompletedAt
			item.Result, item.ResourceRevision, item.ReasonCode, item.CompletedAt =
				string(outcome.Result), &revision, outcome.ReasonCode, &completed
		}
		page.Items = append(page.Items, item)
	}
	return page, nil
}
