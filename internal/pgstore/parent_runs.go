// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/orchestration"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/jackc/pgx/v5"
)

// ParentRunRepository persists orchestration aggregates independently from executable durable_runs.
type ParentRunRepository struct{ s *Store }

var _ orchestration.Repository = (*ParentRunRepository)(nil)
var _ orchestration.LifecycleRepository = (*ParentRunRepository)(nil)
var _ orchestration.RecoverySource = (*ParentRunRepository)(nil)
var _ orchestration.ObservationRepository = (*ParentRunRepository)(nil)

func (r *ParentRunRepository) ListParents(ctx context.Context, owner run.OwnerScope, after orchestration.ParentID, limit int) ([]orchestration.ParentSnapshot, error) {
	if owner.Validate() != nil || limit < 1 || limit > 101 {
		return nil, orchestration.ErrInvalid
	}
	rows, err := r.s.pool.Query(ctx, `SELECT snapshot FROM durable_parent_runs
		WHERE owner_scope_key=$1 AND parent_id COLLATE "C" > $2 COLLATE "C"
		ORDER BY parent_id COLLATE "C" LIMIT $3`, parentOwnerKey(owner), string(after), limit)
	if err != nil {
		return nil, run.ErrUnavailable
	}
	defer rows.Close()
	var out []orchestration.ParentSnapshot
	for rows.Next() {
		var raw []byte
		var p orchestration.ParentSnapshot
		if rows.Scan(&raw) != nil || json.Unmarshal(raw, &p) != nil || p.Validate() != nil || p.Owner != owner {
			return nil, run.ErrUnavailable
		}
		out = append(out, p)
	}
	if rows.Err() != nil {
		return nil, run.ErrUnavailable
	}
	return out, nil
}

func (r *ParentRunRepository) ListParentWork(ctx context.Context, after orchestration.ParentID, limit int) ([]orchestration.ParentWork, error) {
	if limit < 1 || limit > 1000 {
		return nil, orchestration.ErrInvalid
	}
	rows, err := r.s.pool.Query(ctx, `SELECT snapshot FROM durable_parent_runs
		WHERE parent_id COLLATE "C" > $1 COLLATE "C"
		AND (snapshot->>'state' NOT IN ('succeeded','partially_succeeded','failed','cancelled')
		     OR (snapshot->'cancellation' IS NOT NULL AND COALESCE(snapshot->'cancellation'->>'audit_confirmed','false') <> 'true'))
		ORDER BY parent_id COLLATE "C" LIMIT $2`, string(after), limit)
	if err != nil {
		return nil, run.ErrUnavailable
	}
	defer rows.Close()
	var out []orchestration.ParentWork
	for rows.Next() {
		var raw []byte
		var p orchestration.ParentSnapshot
		if rows.Scan(&raw) != nil || json.Unmarshal(raw, &p) != nil || p.Validate() != nil {
			return nil, run.ErrUnavailable
		}
		out = append(out, orchestration.ParentWork{Owner: p.Owner, ID: p.ID})
	}
	if rows.Err() != nil {
		return nil, run.ErrUnavailable
	}
	return out, nil
}

func (r *ParentRunRepository) ConfirmCancellationAudit(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, eventID string, now time.Time) (out orchestration.ParentSnapshot, err error) {
	err = r.withParent(ctx, owner, id, func(tx pgx.Tx, p *orchestration.ParentSnapshot) error {
		changed, e := orchestration.ConfirmCancellationAudit(p, eventID, now)
		if e != nil {
			return e
		}
		out = *p
		if !changed {
			return nil
		}
		return saveParent(ctx, tx, *p)
	})
	return
}

func (r *ParentRunRepository) RequestCancellation(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, c orchestration.Cancellation, now time.Time) (out orchestration.ParentSnapshot, err error) {
	err = r.withParent(ctx, owner, id, func(tx pgx.Tx, p *orchestration.ParentSnapshot) error {
		changed, e := orchestration.RequestCancellation(p, c, now)
		if e != nil {
			return e
		}
		out = *p
		if !changed {
			return nil
		}
		return saveParent(ctx, tx, *p)
	})
	return
}

func (r *ParentRunRepository) AbandonIntent(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, slot orchestration.SlotID, lease orchestration.Lease, now time.Time) (out orchestration.ParentSnapshot, err error) {
	err = r.withParent(ctx, owner, id, func(tx pgx.Tx, p *orchestration.ParentSnapshot) error {
		changed, e := orchestration.AbandonIntent(p, slot, lease, now)
		if e != nil {
			return e
		}
		out = *p
		if !changed {
			return nil
		}
		return saveParent(ctx, tx, *p)
	})
	return
}

func (s *Store) ParentRunRepository() (*ParentRunRepository, error) {
	if s == nil || s.pool == nil {
		return nil, ErrNotInitialized
	}
	return &ParentRunRepository{s: s}, nil
}

func (r *ParentRunRepository) Create(ctx context.Context, c orchestration.CreateCommand) (out orchestration.ParentSnapshot, replay bool, err error) {
	p := c.Parent
	if c.Validate() != nil {
		return out, false, orchestration.ErrInvalid
	}
	tx, err := r.s.pool.Begin(ctx)
	if err != nil {
		return out, false, run.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()
	kind, org, team, key := parentOwnerArgs(p.Owner)
	raw, err := json.Marshal(p)
	if err != nil {
		return out, false, run.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `INSERT INTO durable_parent_runs(parent_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,idempotency_key,request_digest,manifest_digest,version,created_at,updated_at,snapshot) VALUES($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,$12::jsonb) ON CONFLICT DO NOTHING`, string(p.ID), kind, org, team, key, string(p.IdempotencyKey), string(p.RequestDigest), string(p.ManifestDigest), p.Version, p.CreatedAt, p.UpdatedAt, raw)
	if err != nil {
		return out, false, run.ErrUnavailable
	}
	if tag.RowsAffected() == 1 {
		if e := tx.Commit(ctx); e != nil {
			return out, false, run.ErrUnavailable
		}
		return p, false, nil
	}
	// An insert may conflict on either the idempotency key or parent identity. Resolve only the
	// exact owner-scoped idempotency row; all other collisions fail closed.
	err = tx.QueryRow(ctx, `SELECT snapshot FROM durable_parent_runs WHERE owner_scope_key=$1 AND idempotency_key=$2`, key, string(p.IdempotencyKey)).Scan(&raw)
	if err == nil {
		var prior orchestration.ParentSnapshot
		if json.Unmarshal(raw, &prior) != nil || prior.Validate() != nil {
			return out, false, run.ErrUnavailable
		}
		if prior.RequestDigest != p.RequestDigest {
			return out, false, orchestration.ErrConflict
		}
		out = prior
		if e := tx.Commit(ctx); e != nil {
			return orchestration.ParentSnapshot{}, false, run.ErrUnavailable
		}
		return out, true, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return out, false, run.ErrUnavailable
	}
	return out, false, orchestration.ErrConflict
}

func (r *ParentRunRepository) Get(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID) (out orchestration.ParentSnapshot, err error) {
	if owner.Validate() != nil {
		return out, orchestration.ErrInvalid
	}
	var raw []byte
	err = r.s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_parent_runs WHERE owner_scope_key=$1 AND parent_id=$2`, parentOwnerKey(owner), string(id)).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, run.ErrNotFound
	}
	if err != nil || json.Unmarshal(raw, &out) != nil || out.Validate() != nil {
		return orchestration.ParentSnapshot{}, run.ErrUnavailable
	}
	return out, nil
}

func (r *ParentRunRepository) Claim(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, worker string, now time.Time, ttl time.Duration) (out orchestration.Lease, err error) {
	if owner.Validate() != nil || worker == "" || now.IsZero() || ttl <= 0 || ttl > 5*time.Minute {
		return out, orchestration.ErrInvalid
	}
	err = r.withParent(ctx, owner, id, func(tx pgx.Tx, p *orchestration.ParentSnapshot) error {
		l, err := orchestration.ClaimLease(p.Lease, worker, now, ttl)
		if err != nil {
			return err
		}
		p.Lease = l
		p.Version++
		p.UpdatedAt = now.UTC()
		out = l
		return saveParent(ctx, tx, *p)
	})
	return
}

func (r *ParentRunRepository) BindChild(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, slot orchestration.SlotID, lease orchestration.Lease, child run.RunID, state orchestration.State, now time.Time) (out orchestration.ParentSnapshot, err error) {
	if child == "" || now.IsZero() || !validParentChildState(state) {
		return out, orchestration.ErrInvalid
	}
	err = r.withParent(ctx, owner, id, func(tx pgx.Tx, p *orchestration.ParentSnapshot) error {
		if !orchestration.LeaseValid(p.Lease, lease, now) {
			return orchestration.ErrFenced
		}
		found := false
		var childOwner run.OwnerScope
		for _, s := range p.Manifest.Slots {
			if s.ID == slot {
				found = true
				childOwner = s.Owner
			}
		}
		if !found {
			return orchestration.ErrInvalid
		}
		reserved := false
		for _, intent := range p.Intents {
			if intent.SlotID == slot && !intent.Abandoned {
				reserved = true
				break
			}
		}
		if !reserved {
			return orchestration.ErrFenced
		}
		for _, l := range p.Links {
			if l.SlotID == slot || l.RunID == child {
				if l.SlotID == slot && l.RunID == child {
					out = *p
					return nil
				}
				return orchestration.ErrConflict
			}
		}
		_, e := tx.Exec(ctx, `INSERT INTO durable_parent_child_links(owner_scope_key,parent_id,slot_id,child_owner_scope_key,child_run_id,child_state,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7)`, parentOwnerKey(owner), string(id), string(slot), parentOwnerKey(childOwner), string(child), string(state), now.UTC())
		if e != nil {
			return orchestration.ErrConflict
		}
		p.Links = append(p.Links, orchestration.ChildLink{SlotID: slot, RunID: child, State: state, UpdatedAt: now.UTC()})
		if orchestration.RecomputeAggregateState(p) != nil {
			return orchestration.ErrInvalid
		}
		p.Version++
		p.UpdatedAt = now.UTC()
		out = *p
		return saveParent(ctx, tx, *p)
	})
	return
}

func (r *ParentRunRepository) ReserveChild(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, slot orchestration.SlotID, lease orchestration.Lease, now time.Time) (out orchestration.ParentSnapshot, err error) {
	err = r.withParent(ctx, owner, id, func(tx pgx.Tx, p *orchestration.ParentSnapshot) error {
		changed, e := orchestration.ReserveIntent(p, slot, lease, now)
		if e != nil {
			return e
		}
		out = *p
		if !changed {
			return nil
		}
		return saveParent(ctx, tx, *p)
	})
	return
}

func (r *ParentRunRepository) UpdateChild(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, slot orchestration.SlotID, lease orchestration.Lease, child run.RunID, state orchestration.State, now time.Time) (out orchestration.ParentSnapshot, err error) {
	if now.IsZero() || !validParentChildState(state) {
		return out, orchestration.ErrInvalid
	}
	err = r.withParent(ctx, owner, id, func(tx pgx.Tx, p *orchestration.ParentSnapshot) error {
		if !orchestration.LeaseValid(p.Lease, lease, now) {
			return orchestration.ErrFenced
		}
		changed, e := orchestration.SetChildState(p, slot, child, state, now)
		if e != nil {
			return e
		}
		out = *p
		if !changed {
			return nil
		}
		tag, e := tx.Exec(ctx, `UPDATE durable_parent_child_links SET child_state=$4,updated_at=$5 WHERE owner_scope_key=$1 AND parent_id=$2 AND slot_id=$3 AND child_run_id=$6`, parentOwnerKey(owner), string(id), string(slot), string(state), now.UTC(), string(child))
		if e != nil || tag.RowsAffected() != 1 {
			return run.ErrUnavailable
		}
		out = *p
		return saveParent(ctx, tx, *p)
	})
	return
}

func (r *ParentRunRepository) withParent(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, fn func(pgx.Tx, *orchestration.ParentSnapshot) error) error {
	if owner.Validate() != nil || fn == nil {
		return orchestration.ErrInvalid
	}
	tx, err := r.s.pool.Begin(ctx)
	if err != nil {
		return run.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var raw []byte
	err = tx.QueryRow(ctx, `SELECT snapshot FROM durable_parent_runs WHERE owner_scope_key=$1 AND parent_id=$2 FOR UPDATE`, parentOwnerKey(owner), string(id)).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return run.ErrNotFound
	}
	if err != nil {
		return run.ErrUnavailable
	}
	var p orchestration.ParentSnapshot
	if json.Unmarshal(raw, &p) != nil || p.Validate() != nil {
		return run.ErrUnavailable
	}
	if err = fn(tx, &p); err != nil {
		return err
	}
	if err = tx.Commit(ctx); err != nil {
		return run.ErrUnavailable
	}
	return nil
}

func saveParent(ctx context.Context, tx pgx.Tx, p orchestration.ParentSnapshot) error {
	if p.Validate() != nil {
		return orchestration.ErrInvalid
	}
	raw, e := json.Marshal(p)
	if e != nil {
		return run.ErrUnavailable
	}
	tag, e := tx.Exec(ctx, `UPDATE durable_parent_runs SET version=$3,updated_at=$4,snapshot=$5::jsonb WHERE owner_scope_key=$1 AND parent_id=$2`, parentOwnerKey(p.Owner), string(p.ID), p.Version, p.UpdatedAt, raw)
	if e != nil || tag.RowsAffected() != 1 {
		return run.ErrUnavailable
	}
	return nil
}
func parentOwnerKey(o run.OwnerScope) string {
	if o.Kind == plan.OwnerTeam {
		return "team|" + o.OrganizationID + "|" + o.TeamID
	}
	return "organization|" + o.OrganizationID
}
func parentOwnerArgs(o run.OwnerScope) (string, string, string, string) {
	team := o.TeamID
	return string(o.Kind), o.OrganizationID, team, parentOwnerKey(o)
}
func validParentChildState(s orchestration.State) bool {
	switch s {
	case orchestration.Pending, orchestration.Ready, orchestration.Running, orchestration.Succeeded, orchestration.PartiallySucceeded, orchestration.Failed, orchestration.Blocked, orchestration.Unknown, orchestration.CancelRequested, orchestration.Cancelled:
		return true
	}
	return false
}
