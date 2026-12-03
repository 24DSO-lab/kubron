// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/jackc/pgx/v5"
)

// PlanRepository persists immutable Plans and their idempotency receipts in PostgreSQL.
// The organization fence is the cross-process serialization point shared with domain triggers.
type PlanRepository struct{ s *Store }

var _ plan.CommitRepository = (*PlanRepository)(nil)

func (s *Store) PlanRepository() (*PlanRepository, error) {
	if s == nil || s.pool == nil || s.ready() != nil {
		return nil, ErrNotInitialized
	}
	return &PlanRepository{s: s}, nil
}

func ownerArgs(o plan.OwnerScope) (string, string, string) {
	return string(o.Kind), o.OrganizationID, o.TeamID
}

func decodePlan(raw []byte) (plan.Plan, error) {
	var p plan.Plan
	if err := json.Unmarshal(raw, &p); err != nil || p.Validate() != nil {
		return plan.Plan{}, plan.ErrUnavailable
	}
	return p, nil
}

func (r *PlanRepository) CommitPlan(ctx context.Context, req plan.CommitRequest) (plan.CommitReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || req.Owner.Validate() != nil ||
		req.Plan.Validate() != nil || !req.Plan.Owner.Equal(req.Owner) ||
		req.IdempotencyKey == "" || len(req.IdempotencyKey) > 128 ||
		len(req.RequestDigest) != 71 || req.AuditEventID == "" ||
		req.AuditEventID != req.Plan.AuditEventID || req.Plan.Payload.Revisions.FenceDomain != "organization" ||
		req.ExpectedRevisions.FenceDomain != "organization" {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	expected, _ := json.Marshal(req.ExpectedRevisions)
	actual, _ := json.Marshal(req.Plan.Payload.Revisions)
	if string(expected) != string(actual) {
		return plan.CommitReceipt{}, plan.ErrConflict
	}

	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.Background()) }()

	var fence uint64
	if err = tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 FOR UPDATE`, req.Owner.OrganizationID).Scan(&fence); err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	if fence != req.ExpectedRevisions.FenceRevision {
		return plan.CommitReceipt{}, plan.ErrConflict
	}

	kind, org, team := ownerArgs(req.Owner)
	var priorRaw []byte
	var priorDigest, priorAudit string
	err = tx.QueryRow(ctx, `SELECT p.document, i.request_digest, i.audit_event_id
		FROM plan_idempotency i JOIN committed_plans p
		  ON p.organization_id=i.organization_id AND p.owner_kind=i.owner_kind AND p.team_id=i.team_id AND p.plan_id=i.plan_id
		WHERE i.organization_id=$1 AND i.owner_kind=$2 AND i.team_id=$3 AND i.idempotency_key=$4`,
		org, kind, team, req.IdempotencyKey).Scan(&priorRaw, &priorDigest, &priorAudit)
	if err == nil {
		if priorDigest != req.RequestDigest {
			return plan.CommitReceipt{}, plan.ErrConflict
		}
		p, decodeErr := decodePlan(priorRaw)
		if decodeErr != nil || priorAudit != req.AuditEventID || p.AuditEventID != priorAudit {
			return plan.CommitReceipt{}, plan.ErrUnavailable
		}
		if err = tx.Commit(ctx); err != nil {
			return plan.CommitReceipt{}, plan.ErrUnavailable
		}
		return plan.CommitReceipt{Plan: p, AuditEventID: priorAudit, RequestDigest: priorDigest, Replayed: true}, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}

	// The durable intent must precede the protected commit and must describe this exact request.
	var intentDigest string
	if err = tx.QueryRow(ctx, `SELECT request_digest FROM critical_intents WHERE event_id=$1 AND org_id=$2 AND team_id=$3`,
		req.AuditEventID, org, team).Scan(&intentDigest); err != nil || intentDigest != req.RequestDigest {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	raw, err := json.Marshal(req.Plan)
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	_, err = tx.Exec(ctx, `INSERT INTO committed_plans (plan_id,organization_id,owner_kind,team_id,digest,audit_event_id,document)
		VALUES ($1,$2,$3,$4,$5,$6,$7::jsonb)`, req.Plan.ID, org, kind, team, req.Plan.Digest, req.AuditEventID, string(raw))
	if err != nil {
		if isUnique(err) {
			return plan.CommitReceipt{}, plan.ErrConflict
		}
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO plan_idempotency (organization_id,owner_kind,team_id,idempotency_key,request_digest,plan_id,audit_event_id)
		VALUES ($1,$2,$3,$4,$5,$6,$7)`, org, kind, team, req.IdempotencyKey, req.RequestDigest, req.Plan.ID, req.AuditEventID)
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	if err = tx.Commit(ctx); err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	return plan.CommitReceipt{Plan: req.Plan, AuditEventID: req.AuditEventID, RequestDigest: req.RequestDigest}, nil
}

func (r *PlanRepository) GetCommitByIdempotency(ctx context.Context, o plan.OwnerScope, key string) (plan.CommitReceipt, error) {
	if r == nil || o.Validate() != nil || key == "" {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	kind, org, team := ownerArgs(o)
	var raw []byte
	var digest, auditID string
	err := r.s.pool.QueryRow(ctx, `SELECT p.document,i.request_digest,i.audit_event_id FROM plan_idempotency i
		JOIN committed_plans p ON p.organization_id=i.organization_id AND p.owner_kind=i.owner_kind AND p.team_id=i.team_id AND p.plan_id=i.plan_id
		WHERE i.organization_id=$1 AND i.owner_kind=$2 AND i.team_id=$3 AND i.idempotency_key=$4`, org, kind, team, key).Scan(&raw, &digest, &auditID)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan.CommitReceipt{}, plan.ErrNotFound
	}
	if err != nil {
		return plan.CommitReceipt{}, plan.ErrUnavailable
	}
	p, err := decodePlan(raw)
	if err != nil {
		return plan.CommitReceipt{}, err
	}
	return plan.CommitReceipt{Plan: p, AuditEventID: auditID, RequestDigest: digest, Replayed: true}, nil
}

func (r *PlanRepository) GetPlan(ctx context.Context, o plan.OwnerScope, id string) (plan.Plan, error) {
	if r == nil || o.Validate() != nil || id == "" {
		return plan.Plan{}, plan.ErrInvalid
	}
	kind, org, team := ownerArgs(o)
	var raw []byte
	err := r.s.pool.QueryRow(ctx, `SELECT document FROM committed_plans WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4`, org, kind, team, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return plan.Plan{}, plan.ErrNotFound
	}
	if err != nil {
		return plan.Plan{}, plan.ErrUnavailable
	}
	return decodePlan(raw)
}

func (r *PlanRepository) GetApprovalByIdempotency(context.Context, plan.OwnerScope, string) (plan.ApprovalReceipt, error) {
	return plan.ApprovalReceipt{}, plan.ErrNotFound
}

func (r *PlanRepository) AppendApproval(context.Context, plan.OwnerScope, string, string, plan.ApprovalEvent) (plan.ApprovalReceipt, error) {
	return plan.ApprovalReceipt{}, plan.ErrUnavailable
}

func (r *PlanRepository) ListApprovals(context.Context, plan.OwnerScope, string) ([]plan.ApprovalEvent, error) {
	return nil, plan.ErrUnavailable
}

// String makes accidental logging of the repository harmless.
func (r *PlanRepository) String() string {
	return fmt.Sprintf("PostgreSQL PlanRepository(%p)", r.s)
}
