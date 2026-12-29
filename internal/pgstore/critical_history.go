// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/24DSO-lab/kubron/internal/audit"
)

var _ audit.CriticalHistoryReader = criticalRecorder{}

var criticalProbeTime = time.Unix(1, 0).UTC()

// ListHistory returns a bounded immutable audit history for one exact Organization or Team scope.
func (r criticalRecorder) ListHistory(ctx context.Context, orgID, teamID string, limit int) ([]audit.CriticalHistoryRecord, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	probe := audit.CriticalIntent{
		EventID: "e", MutationID: "m", RequestDigest: "d", ActorKind: "k", ActorID: "a",
		OrgID: orgID, TeamID: teamID, Action: "a", ResourceType: "t", ResourceID: "r",
		OccurredAt: criticalProbeTime,
	}
	if err := probe.Validate(); err != nil {
		return nil, err
	}
	switch {
	case limit <= 0:
		limit = audit.CriticalHistoryDefaultLimit
	case limit > audit.CriticalHistoryMaxLimit:
		limit = audit.CriticalHistoryMaxLimit
	}
	rows, err := r.s.pool.Query(ctx, `
		SELECT i.event_id, i.mutation_id, i.request_digest, i.actor_kind, i.actor_id,
		       i.principal_kind, i.principal_id, i.org_id, i.team_id, i.cluster_id,
		       i.action, i.resource_type, i.resource_id, i.expected_revision::text, i.occurred_at,
		       o.result, o.resource_revision::text, o.reason_code, o.completed_at
		FROM critical_intents i
		LEFT JOIN critical_outcomes o ON o.event_id = i.event_id
		WHERE i.org_id = $1 AND ($2 = '' OR i.team_id = $2)
		ORDER BY i.seq DESC
		LIMIT $3`, orgID, teamID, limit)
	if err != nil {
		return nil, audit.ErrCriticalDurability
	}
	defer rows.Close()
	out := make([]audit.CriticalHistoryRecord, 0, limit)
	for rows.Next() {
		var in audit.CriticalIntent
		var revision, occurred string
		var result, resourceRevision, reason, completed pgtype.Text
		if err := rows.Scan(
			&in.EventID, &in.MutationID, &in.RequestDigest, &in.ActorKind, &in.ActorID,
			&in.PrincipalKind, &in.PrincipalID, &in.OrgID, &in.TeamID, &in.ClusterID,
			&in.Action, &in.ResourceType, &in.ResourceID, &revision, &occurred,
			&result, &resourceRevision, &reason, &completed,
		); err != nil {
			return nil, audit.ErrCriticalDurability
		}
		rev, err := strconv.ParseUint(revision, 10, 64)
		at, validTime := parseCritTime(occurred)
		if err != nil || !validTime {
			return nil, audit.ErrCriticalRecoveryRequired
		}
		in.ExpectedRevision, in.OccurredAt = rev, at
		if err := in.Validate(); err != nil {
			return nil, audit.ErrCriticalRecoveryRequired
		}
		record := audit.CriticalHistoryRecord{Intent: in}
		if result.Valid {
			if !resourceRevision.Valid || !reason.Valid || !completed.Valid {
				return nil, audit.ErrCriticalRecoveryRequired
			}
			resourceRev, err := strconv.ParseUint(resourceRevision.String, 10, 64)
			completedAt, validTime := parseCritTime(completed.String)
			if err != nil || !validTime {
				return nil, audit.ErrCriticalRecoveryRequired
			}
			outcome := audit.CriticalOutcome{
				EventID: in.EventID, Result: audit.CriticalResult(result.String),
				ResourceRevision: resourceRev, ReasonCode: reason.String, CompletedAt: completedAt,
			}
			if err := outcome.Validate(); err != nil {
				return nil, audit.ErrCriticalRecoveryRequired
			}
			record.Outcome = &outcome
		} else if resourceRevision.Valid || reason.Valid || completed.Valid {
			return nil, audit.ErrCriticalRecoveryRequired
		}
		out = append(out, record)
	}
	if rows.Err() != nil {
		return nil, audit.ErrCriticalDurability
	}
	return out, nil
}
