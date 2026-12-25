// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"math"

	"github.com/24DSO-lab/kubron/internal/goal"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// GoalRepository stores planning provenance and serializes Goal transitions.
type GoalRepository struct{ s *Store }

var _ goal.Repository = (*GoalRepository)(nil)

func (s *Store) GoalRepository() (*GoalRepository, error) {
	if s == nil || s.pool == nil || s.ready() != nil {
		return nil, ErrNotInitialized
	}
	return &GoalRepository{s: s}, nil
}

func (r *GoalRepository) scoped(owner plan.OwnerScope) bool {
	return r != nil && r.s != nil && r.s.ready() == nil && owner.Validate() == nil && owner.OrganizationID == r.s.orgID
}

type goalRow interface{ Scan(...any) error }

func decodeGoal(row goalRow, owner plan.OwnerScope, id string) (goal.Record, error) {
	var raw []byte
	var version int64
	var state, inputDigest, planID, planDigest string
	if err := row.Scan(&raw, &version, &state, &inputDigest, &planID, &planDigest); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return goal.Record{}, goal.ErrNotFound
		}
		return goal.Record{}, goal.ErrDependency
	}
	var rec goal.Record
	if version <= 0 || !strictJSON(raw, &rec) || goal.ValidateRecord(rec) != nil ||
		rec.Input.Owner != owner || rec.Input.ID != id || rec.Version != uint64(version) ||
		string(rec.State) != state || rec.InputDigest != inputDigest || rec.PlanID != planID || rec.PlanDigest != planDigest {
		return goal.Record{}, goal.ErrDependency
	}
	return rec, nil
}

const goalSelect = `SELECT document,version,state,input_digest,COALESCE(plan_id,''),COALESCE(plan_digest,'')
	FROM goal_planning_records WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND goal_id=$4`

func (r *GoalRepository) Create(ctx context.Context, rec goal.Record) error {
	if !r.scoped(rec.Input.Owner) {
		return goal.ErrNotFound
	}
	if rec.State != goal.Validating || rec.Version != 1 || goal.ValidateRecord(rec) != nil {
		return goal.ErrRejected
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		return goal.ErrRejected
	}
	o := rec.Input.Owner
	_, err = r.s.pool.Exec(ctx, `INSERT INTO goal_planning_records
		(organization_id,owner_kind,team_id,owner_team_id,goal_id,version,state,input_digest,document)
		VALUES($1,$2,$3,NULLIF($3,''),$4,1,$5,$6,$7)`,
		o.OrganizationID, string(o.Kind), o.TeamID, rec.Input.ID, string(rec.State), rec.InputDigest, raw)
	if err != nil {
		var pe *pgconn.PgError
		if errors.As(err, &pe) && pe.Code == "23505" {
			return goal.ErrConflict
		}
		return goal.ErrDependency
	}
	return nil
}

func (r *GoalRepository) Get(ctx context.Context, owner plan.OwnerScope, id string) (goal.Record, error) {
	if !r.scoped(owner) || id == "" {
		return goal.Record{}, goal.ErrNotFound
	}
	return decodeGoal(r.s.pool.QueryRow(ctx, goalSelect, owner.OrganizationID, string(owner.Kind), owner.TeamID, id), owner, id)
}

func (r *GoalRepository) Swap(ctx context.Context, expected uint64, next goal.Record) error {
	owner, id := next.Input.Owner, next.Input.ID
	if !r.scoped(owner) {
		return goal.ErrNotFound
	}
	if expected == 0 || expected >= math.MaxInt64 || next.Version != expected+1 {
		return goal.ErrConflict
	}
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return goal.ErrDependency
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	old, err := decodeGoal(tx.QueryRow(ctx, goalSelect+" FOR UPDATE", owner.OrganizationID, string(owner.Kind), owner.TeamID, id), owner, id)
	if err != nil {
		return err
	}
	if old.Version != expected || goal.ValidateTransition(old, next) != nil {
		return goal.ErrConflict
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return goal.ErrRejected
	}
	tag, err := tx.Exec(ctx, `UPDATE goal_planning_records SET version=$5,state=$6,plan_id=NULLIF($7,''),plan_digest=NULLIF($8,''),document=$9
		WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND goal_id=$4`,
		owner.OrganizationID, string(owner.Kind), owner.TeamID, id, int64(next.Version), string(next.State), next.PlanID, next.PlanDigest, raw)
	if err != nil || tag.RowsAffected() != 1 {
		return goal.ErrDependency
	}
	if err := tx.Commit(ctx); err != nil {
		return goal.ErrDependency
	}
	return nil
}
