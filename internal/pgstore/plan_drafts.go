// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// PlanDraftRepository stores mutable, non-authorizing Plan previews. Every operation is
// owner-scoped; UpdateDraft is a single-statement compare-and-swap shared by all replicas.
type PlanDraftRepository struct{ s *Store }

var _ plan.DraftRepository = (*PlanDraftRepository)(nil)

func (s *Store) PlanDraftRepository() (*PlanDraftRepository, error) {
	if s == nil || s.pool == nil || s.ready() != nil {
		return nil, ErrNotInitialized
	}
	return &PlanDraftRepository{s: s}, nil
}

func decodePlanDraft(raw []byte, id, ownerKind, orgID, teamID string, revision int64, updatedAt time.Time) (plan.Draft, error) {
	var d plan.Draft
	if !strictJSON(raw, &d) {
		return plan.Draft{}, fmt.Errorf("%w: invalid Draft document JSON", plan.ErrUnavailable)
	}
	if err := d.Validate(); err != nil {
		return plan.Draft{}, fmt.Errorf("%w: invalid Draft document: %v", plan.ErrUnavailable, err)
	}
	if d.ID != id || string(d.Owner.Kind) != ownerKind || d.Owner.OrganizationID != orgID ||
		d.Owner.TeamID != teamID || d.Revision != uint64(revision) ||
		!d.UpdatedAt.UTC().Truncate(time.Microsecond).Equal(updatedAt.UTC().Truncate(time.Microsecond)) {
		return plan.Draft{}, fmt.Errorf("%w: Draft document/index mismatch", plan.ErrUnavailable)
	}
	return d, nil
}

func (r *PlanDraftRepository) CreateDraft(ctx context.Context, d plan.Draft) error {
	if r == nil || r.s == nil || r.s.ready() != nil || d.Validate() != nil || d.Revision != 1 {
		return plan.ErrInvalid
	}
	if d.Owner.OrganizationID != r.s.orgID {
		return plan.ErrNotFound
	}
	doc, err := json.Marshal(d)
	if err != nil {
		return plan.ErrInvalid
	}
	tag, err := r.s.pool.Exec(ctx, `
		INSERT INTO plan_drafts (draft_id, owner_kind, owner_org_id, owner_team_id, revision, document, updated_at)
		SELECT $1,$2,$3,NULLIF($4,''),$5,$6,$7
		WHERE ($2='organization' AND $4='' AND EXISTS (SELECT 1 FROM organizations WHERE id=$3))
		   OR ($2='team' AND EXISTS (SELECT 1 FROM teams WHERE id=$4 AND org_id=$3))`,
		d.ID, string(d.Owner.Kind), d.Owner.OrganizationID, d.Owner.TeamID, int64(d.Revision), doc, d.UpdatedAt)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return plan.ErrConflict
		}
		return fmt.Errorf("%w: create Draft SQL: %v", plan.ErrUnavailable, err)
	}
	if tag.RowsAffected() != 1 {
		return plan.ErrNotFound
	}
	return nil
}

func (r *PlanDraftRepository) GetDraft(ctx context.Context, owner plan.OwnerScope, id string) (plan.Draft, error) {
	if r == nil || r.s == nil || r.s.ready() != nil || owner.Validate() != nil || owner.OrganizationID != r.s.orgID || id == "" {
		return plan.Draft{}, plan.ErrNotFound
	}
	var raw []byte
	var kind, orgID, teamID string
	var revision int64
	var updatedAt time.Time
	err := r.s.pool.QueryRow(ctx, `
		SELECT document, owner_kind, owner_org_id, COALESCE(owner_team_id,''), revision, updated_at
		FROM plan_drafts
		WHERE draft_id=$1 AND owner_kind=$2 AND owner_org_id=$3 AND
		      COALESCE(owner_team_id,'')=$4`,
		id, string(owner.Kind), owner.OrganizationID, owner.TeamID).
		Scan(&raw, &kind, &orgID, &teamID, &revision, &updatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan.Draft{}, plan.ErrNotFound
	}
	if err != nil {
		return plan.Draft{}, plan.ErrUnavailable
	}
	return decodePlanDraft(raw, id, kind, orgID, teamID, revision, updatedAt)
}

func (r *PlanDraftRepository) UpdateDraft(ctx context.Context, owner plan.OwnerScope, id string, expected uint64, next plan.Draft) (plan.Draft, error) {
	if r == nil || r.s == nil || r.s.ready() != nil || owner.Validate() != nil || owner.OrganizationID != r.s.orgID ||
		next.Validate() != nil || next.ID != id || !next.Owner.Equal(owner) ||
		expected == 0 || expected >= uint64(^uint64(0)>>1) || next.Revision != expected+1 {
		return plan.Draft{}, plan.ErrInvalid
	}
	doc, err := json.Marshal(next)
	if err != nil {
		return plan.Draft{}, plan.ErrInvalid
	}
	tag, err := r.s.pool.Exec(ctx, `
		UPDATE plan_drafts SET revision=$6, document=$7, updated_at=$8
		WHERE draft_id=$1 AND owner_kind=$2 AND owner_org_id=$3 AND
		      COALESCE(owner_team_id,'')=$4 AND revision=$5`,
		id, string(owner.Kind), owner.OrganizationID, owner.TeamID, int64(expected), int64(next.Revision), doc, next.UpdatedAt)
	if err != nil {
		return plan.Draft{}, fmt.Errorf("%w: update Draft SQL: %v", plan.ErrUnavailable, err)
	}
	if tag.RowsAffected() != 1 {
		return plan.Draft{}, plan.ErrConflict
	}
	return next, nil
}
