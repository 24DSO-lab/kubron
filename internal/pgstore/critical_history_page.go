// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/24DSO-lab/kubron/internal/audit"
)

var _ audit.CriticalHistoryPageReader = criticalRecorder{}

// ListHistoryPage returns the next newest-first page within an exact owner scope.
// beforeSequence is an exclusive keyset cursor; zero starts at the newest record.
func (r criticalRecorder) ListHistoryPage(ctx context.Context, orgID, teamID string, query audit.CriticalHistoryQuery, beforeSequence uint64, limit int) ([]audit.CriticalHistoryRecord, error) {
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
	for _, value := range []struct {
		name string
		text string
	}{{"Text", query.Text}, {"ResourceID", query.ResourceID}, {"ResourceType", query.ResourceType}, {"ActorKind", query.ActorKind}} {
		if len(value.text) > 128 {
			return nil, audit.ErrCriticalInvalid
		}
		if strings.ContainsAny(value.text, "\x00") {
			return nil, audit.ErrCriticalInvalid
		}
	}
	if query.Result != "" && query.Result != "pending" && query.Result != string(audit.CriticalSucceeded) &&
		query.Result != string(audit.CriticalFailed) && query.Result != string(audit.CriticalUnknown) {
		return nil, audit.ErrCriticalInvalid
	}
	switch {
	case limit <= 0:
		limit = audit.CriticalHistoryDefaultLimit
	case limit > audit.CriticalHistoryMaxLimit:
		limit = audit.CriticalHistoryMaxLimit
	}
	if beforeSequence > uint64(^uint64(0)>>1) {
		return nil, audit.ErrCriticalInvalid
	}
	textFilter := query.Text
	resourceFilter := query.ResourceID
	rows, err := r.s.pool.Query(ctx, `
		SELECT i.seq, i.event_id, i.mutation_id, i.request_digest, i.actor_kind, i.actor_id,
		       i.principal_kind, i.principal_id, i.org_id, i.team_id, i.cluster_id,
		       i.action, i.resource_type, i.resource_id, i.expected_revision::text, i.occurred_at,
		       o.result, o.resource_revision::text, o.reason_code, o.completed_at
		FROM critical_intents i
		LEFT JOIN critical_outcomes o ON o.event_id = i.event_id
		WHERE i.org_id = $1 AND i.team_id = $2
		  AND ($3::bigint = 0 OR i.seq < $3)
		  AND ($4 = '' OR position(lower($4) in lower(concat_ws(' ', i.event_id, i.mutation_id, i.request_digest, i.action, i.actor_id, i.resource_type, i.resource_id, o.reason_code))) > 0)
		  AND ($6 = '' OR position(lower($6) in lower(i.resource_id)) > 0)
		  AND ($8 = '' OR i.resource_type = $8)
		  AND ($9 = '' OR i.actor_kind = $9)
		  AND ($10 = '' OR ($10 = 'pending' AND o.event_id IS NULL) OR o.result = $10)
		ORDER BY i.seq DESC
		LIMIT $11`, orgID, teamID, int64(beforeSequence), query.Text, textFilter,
		query.ResourceID, resourceFilter, query.ResourceType, query.ActorKind, query.Result, limit)
	if err != nil {
		return nil, audit.ErrCriticalDurability
	}
	defer rows.Close()
	out := make([]audit.CriticalHistoryRecord, 0, limit)
	for rows.Next() {
		var in audit.CriticalIntent
		var sequence int64
		var revision, occurred string
		var result, resourceRevision, reason, completed pgtype.Text
		if err := rows.Scan(
			&sequence, &in.EventID, &in.MutationID, &in.RequestDigest, &in.ActorKind, &in.ActorID,
			&in.PrincipalKind, &in.PrincipalID, &in.OrgID, &in.TeamID, &in.ClusterID,
			&in.Action, &in.ResourceType, &in.ResourceID, &revision, &occurred,
			&result, &resourceRevision, &reason, &completed,
		); err != nil {
			return nil, audit.ErrCriticalDurability
		}
		rev, parseErr := strconv.ParseUint(revision, 10, 64)
		at, validTime := parseCritTime(occurred)
		if parseErr != nil || sequence <= 0 || !validTime {
			return nil, audit.ErrCriticalRecoveryRequired
		}
		in.ExpectedRevision, in.OccurredAt = rev, at
		if err := in.Validate(); err != nil {
			return nil, audit.ErrCriticalRecoveryRequired
		}
		record := audit.CriticalHistoryRecord{Sequence: uint64(sequence), Intent: in}
		if result.Valid {
			if !resourceRevision.Valid || !reason.Valid || !completed.Valid {
				return nil, audit.ErrCriticalRecoveryRequired
			}
			resourceRev, parseErr := strconv.ParseUint(resourceRevision.String, 10, 64)
			completedAt, validTime := parseCritTime(completed.String)
			if parseErr != nil || !validTime {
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
