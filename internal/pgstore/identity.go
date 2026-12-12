// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/identity"
)

// IdentityBackend is the PostgreSQL implementation of identity.Backend.
// Every mutation takes the same organization fence before locking domain rows.
type IdentityBackend struct{ s *Store }

var _ identity.Backend = (*IdentityBackend)(nil)

func (s *Store) IdentityBackend() *IdentityBackend {
	if s == nil || s.pool == nil {
		return nil
	}
	return &IdentityBackend{s: s}
}

type identityQueryer interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func (b *IdentityBackend) begin(ctx context.Context, orgID string) (pgx.Tx, error) {
	if b == nil || b.s == nil || b.s.pool == nil || !identity.ValidID(orgID) || ctx.Err() != nil {
		return nil, identity.ErrUnavailable
	}
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, identity.ErrUnavailable
	}
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 FOR UPDATE`, orgID).Scan(&revision); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, identity.ErrUnavailable
	}
	return tx, nil
}

func finishIdentityTx(ctx context.Context, tx pgx.Tx, operationErr error) error {
	if operationErr != nil {
		_ = tx.Rollback(context.Background())
		return operationErr
	}
	if err := tx.Commit(ctx); err != nil {
		return identity.ErrUnavailable
	}
	return nil
}

func identityOwner(ref identity.PrincipalRef) (identity.OwnerScope, error) {
	owner, err := ref.Owner()
	if err != nil || owner.Validate() != nil {
		return identity.OwnerScope{}, identity.ErrInvalid
	}
	return owner, nil
}

func loadIdentity(ctx context.Context, q identityQueryer, ref identity.PrincipalRef, lock bool) (identity.Identity, error) {
	if ref.Validate() != nil || !ref.IsTechnical() {
		return identity.Identity{}, identity.ErrInvalid
	}
	query := `SELECT document FROM technical_identities WHERE principal_kind=$1 AND principal_id=$2`
	if lock {
		query += ` FOR UPDATE`
	}
	var raw []byte
	if err := q.QueryRow(ctx, query, string(ref.Kind), ref.ID).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return identity.Identity{}, identity.ErrNotFound
		}
		return identity.Identity{}, identity.ErrUnavailable
	}
	var out identity.Identity
	if !strictJSON(raw, &out) || out.Validate() != nil {
		return identity.Identity{}, identity.ErrUnavailable
	}
	if out.Ref != ref {
		return identity.Identity{}, identity.ErrNotFound
	}
	return out, nil
}

func loadIdentityBinding(ctx context.Context, q identityQueryer, id string, lock bool) (identity.CredentialBinding, error) {
	if !identity.ValidID(id) {
		return identity.CredentialBinding{}, identity.ErrInvalid
	}
	query := `SELECT document FROM identity_credential_bindings WHERE binding_id=$1`
	if lock {
		query += ` FOR UPDATE`
	}
	var raw []byte
	if err := q.QueryRow(ctx, query, id).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return identity.CredentialBinding{}, identity.ErrNotFound
		}
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	var out identity.CredentialBinding
	if !strictJSON(raw, &out) || out.Validate() != nil {
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	return out, nil
}

func saveIdentity(ctx context.Context, tx pgx.Tx, in identity.Identity) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return identity.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `UPDATE technical_identities SET state=$3, revision=$4, document=$5::jsonb
		WHERE principal_kind=$1 AND principal_id=$2 AND revision=$6`,
		string(in.Ref.Kind), in.Ref.ID, string(in.State), in.Revision, string(raw), in.Revision-1)
	if err != nil || tag.RowsAffected() != 1 {
		return identity.ErrUnavailable
	}
	return nil
}

func saveIdentityBinding(ctx context.Context, tx pgx.Tx, in identity.CredentialBinding) error {
	raw, err := json.Marshal(in)
	if err != nil {
		return identity.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `UPDATE identity_credential_bindings SET state=$2, revision=$3, document=$4::jsonb
		WHERE binding_id=$1 AND revision=$5`, in.ID, string(in.State), in.Revision, string(raw), in.Revision-1)
	if err != nil || tag.RowsAffected() != 1 {
		return identity.ErrUnavailable
	}
	return nil
}

func (b *IdentityBackend) Create(ctx context.Context, in identity.Identity) (identity.Identity, error) {
	owner, err := identityOwner(in.Ref)
	if err != nil || in.Owner != owner || in.State != identity.IdentityActive || in.Revision != 0 ||
		in.CreatedAt.IsZero() || !identity.ValidID(in.LastMutationID) || !identity.ValidID(in.LastAuditEventID) {
		return identity.Identity{}, identity.ErrInvalid
	}
	in.Revision = 1
	in.UpdatedAt = in.CreatedAt.UTC().Round(0)
	in.CreatedAt = in.CreatedAt.UTC().Round(0)
	if in.Validate() != nil {
		return identity.Identity{}, identity.ErrInvalid
	}
	tx, err := b.begin(ctx, owner.OrgID)
	if err != nil {
		return identity.Identity{}, err
	}
	if owner.Kind == identity.OwnerTeam {
		var teamExists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM teams WHERE id=$1 AND org_id=$2)`,
			owner.TeamID, owner.OrgID).Scan(&teamExists); err != nil {
			_ = tx.Rollback(context.Background())
			return identity.Identity{}, identity.ErrUnavailable
		}
		if !teamExists {
			_ = tx.Rollback(context.Background())
			return identity.Identity{}, identity.ErrNotFound
		}
	}
	current, readErr := loadIdentity(ctx, tx, in.Ref, true)
	if readErr == nil {
		if current.Revision == 1 && current.LastMutationID == in.LastMutationID &&
			current.LastAuditEventID == in.LastAuditEventID && current.Owner == in.Owner &&
			current.DisplayName == in.DisplayName && current.CreatedBy == in.CreatedBy &&
			current.CreatedAt.Equal(in.CreatedAt) {
			if err := finishIdentityTx(ctx, tx, nil); err != nil {
				return identity.Identity{}, err
			}
			return current, nil
		}
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, identity.ErrConflict
	}
	if !errors.Is(readErr, identity.ErrNotFound) {
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, readErr
	}
	raw, err := json.Marshal(in)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, identity.ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO technical_identities
		(principal_kind,principal_id,org_id,team_id,owner_kind,owner_team_id,state,revision,document)
		VALUES ($1,$2,$3,$4,$5,$6,$7,1,$8::jsonb)`,
		string(in.Ref.Kind), in.Ref.ID, in.Ref.OrgID, in.Ref.TeamID, string(owner.Kind), owner.TeamID, string(in.State), string(raw))
	if err != nil {
		_ = tx.Rollback(context.Background())
		if isUnique(err) {
			return identity.Identity{}, identity.ErrConflict
		}
		return identity.Identity{}, identity.ErrUnavailable
	}
	if err := finishIdentityTx(ctx, tx, nil); err != nil {
		return identity.Identity{}, err
	}
	return in, nil
}

func (b *IdentityBackend) Get(ctx context.Context, ref identity.PrincipalRef) (identity.Identity, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil {
		return identity.Identity{}, identity.ErrUnavailable
	}
	return loadIdentity(ctx, b.s.pool, ref, false)
}

// GetByID resolves the immutable principal key independently of Plan Owner.
func (b *IdentityBackend) GetByID(ctx context.Context, kind identity.PrincipalKind, id string) (identity.Identity, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil ||
		(kind != identity.PrincipalTeam && kind != identity.PrincipalService) || !identity.ValidID(id) {
		return identity.Identity{}, identity.ErrInvalid
	}
	var raw []byte
	if err := b.s.pool.QueryRow(ctx, `SELECT document FROM technical_identities WHERE principal_kind=$1 AND principal_id=$2`,
		string(kind), id).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return identity.Identity{}, identity.ErrNotFound
		}
		return identity.Identity{}, identity.ErrUnavailable
	}
	var out identity.Identity
	if !strictJSON(raw, &out) || out.Validate() != nil || out.Ref.Kind != kind || out.Ref.ID != id {
		return identity.Identity{}, identity.ErrUnavailable
	}
	return out, nil
}

func (b *IdentityBackend) List(ctx context.Context, owner identity.OwnerScope) ([]identity.Identity, error) {
	if b == nil || b.s == nil || b.s.pool == nil || owner.Validate() != nil || ctx.Err() != nil {
		return nil, identity.ErrInvalid
	}
	rows, err := b.s.pool.Query(ctx, `SELECT document FROM technical_identities
		WHERE owner_kind=$1 AND org_id=$2 AND owner_team_id=$3 ORDER BY principal_kind,principal_id`,
		string(owner.Kind), owner.OrgID, owner.TeamID)
	if err != nil {
		return nil, identity.ErrUnavailable
	}
	defer rows.Close()
	out := make([]identity.Identity, 0)
	for rows.Next() {
		var raw []byte
		var item identity.Identity
		if rows.Scan(&raw) != nil || !strictJSON(raw, &item) || item.Validate() != nil || item.Owner != owner {
			return nil, identity.ErrUnavailable
		}
		out = append(out, item)
	}
	if rows.Err() != nil {
		return nil, identity.ErrUnavailable
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Ref.Kind != out[j].Ref.Kind {
			return out[i].Ref.Kind < out[j].Ref.Kind
		}
		return out[i].Ref.ID < out[j].Ref.ID
	})
	return out, nil
}

func (b *IdentityBackend) SetState(ctx context.Context, ref identity.PrincipalRef, expected uint64,
	next identity.IdentityState, mutationID, auditEventID string) (identity.Identity, error) {
	owner, err := identityOwner(ref)
	if err != nil || expected == 0 || !identity.ValidID(mutationID) || !identity.ValidID(auditEventID) {
		return identity.Identity{}, identity.ErrInvalid
	}
	tx, err := b.begin(ctx, owner.OrgID)
	if err != nil {
		return identity.Identity{}, err
	}
	cur, err := loadIdentity(ctx, tx, ref, true)
	if err == nil {
		switch {
		case cur.LastMutationID == mutationID && cur.LastAuditEventID == auditEventID &&
			cur.State == next && cur.Revision == expected+1:
			err = finishIdentityTx(ctx, tx, nil)
			return cur, err
		case cur.LastMutationID == mutationID:
			err = identity.ErrConflict
		case cur.Revision != expected:
			err = identity.ErrConflict
		default:
			err = identity.ValidateIdentityTransition(cur.State, next)
		}
	}
	if err != nil {
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, err
	}
	cur.State = next
	cur.Revision++
	cur.UpdatedAt = laterIdentityTime(time.Now().UTC(), cur.UpdatedAt)
	cur.LastMutationID, cur.LastAuditEventID = mutationID, auditEventID
	if err = saveIdentity(ctx, tx, cur); err != nil {
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, err
	}
	if err = finishIdentityTx(ctx, tx, nil); err != nil {
		return identity.Identity{}, err
	}
	return cur, nil
}

func (b *IdentityBackend) UpdateDisplayName(ctx context.Context, ref identity.PrincipalRef, expected uint64,
	displayName, mutationID, auditEventID string) (identity.Identity, error) {
	owner, err := identityOwner(ref)
	if err != nil || expected == 0 || !identity.ValidID(mutationID) || !identity.ValidID(auditEventID) {
		return identity.Identity{}, identity.ErrInvalid
	}
	tx, err := b.begin(ctx, owner.OrgID)
	if err != nil {
		return identity.Identity{}, err
	}
	cur, err := loadIdentity(ctx, tx, ref, true)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, err
	}
	if cur.LastMutationID == mutationID {
		if cur.DisplayName == displayName && cur.LastAuditEventID == auditEventID && cur.Revision == expected+1 {
			return cur, finishIdentityTx(ctx, tx, nil)
		}
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, identity.ErrConflict
	}
	if cur.Revision != expected {
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, identity.ErrConflict
	}
	cur.DisplayName = displayName
	cur.Revision++
	cur.UpdatedAt = laterIdentityTime(time.Now().UTC(), cur.UpdatedAt)
	cur.LastMutationID, cur.LastAuditEventID = mutationID, auditEventID
	if cur.Validate() != nil {
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, identity.ErrInvalid
	}
	if err := saveIdentity(ctx, tx, cur); err != nil {
		_ = tx.Rollback(context.Background())
		return identity.Identity{}, err
	}
	if err := finishIdentityTx(ctx, tx, nil); err != nil {
		return identity.Identity{}, err
	}
	return cur, nil
}

func laterIdentityTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

func (b *IdentityBackend) PutBinding(ctx context.Context, in identity.CredentialBinding, expected uint64,
	mutationID, auditEventID string) (identity.CredentialBinding, error) {
	if expected != 0 || !identity.ValidID(mutationID) || !identity.ValidID(auditEventID) ||
		(in.LastMutationID != "" && in.LastMutationID != mutationID) ||
		(in.LastAuditEventID != "" && in.LastAuditEventID != auditEventID) {
		return identity.CredentialBinding{}, identity.ErrInvalid
	}
	owner, err := identityOwner(in.Principal)
	if err != nil || in.State != identity.BindingPending || in.Revision != 0 || in.CreatedAt.IsZero() {
		return identity.CredentialBinding{}, identity.ErrInvalid
	}
	in.Revision = 1
	in.UpdatedAt = in.CreatedAt.UTC().Round(0)
	in.CreatedAt = in.CreatedAt.UTC().Round(0)
	in.LastMutationID, in.LastAuditEventID = mutationID, auditEventID
	if in.Validate() != nil {
		return identity.CredentialBinding{}, identity.ErrInvalid
	}
	tx, err := b.begin(ctx, owner.OrgID)
	if err != nil {
		return identity.CredentialBinding{}, err
	}
	ident, err := loadIdentity(ctx, tx, in.Principal, true)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, err
	}
	if ident.State == identity.IdentityRevoked {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrRevoked
	}
	if ident.State != identity.IdentityActive {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrInvalid
	}
	existing, err := loadIdentityBinding(ctx, tx, in.ID, true)
	if err == nil {
		if existing.Principal == in.Principal && existing.ClusterID == in.ClusterID &&
			existing.Revision == 1 && existing.LastMutationID == mutationID &&
			existing.LastAuditEventID == auditEventID && existing.CreatedBy == in.CreatedBy &&
			existing.CreatedAt.Equal(in.CreatedAt) {
			if e := finishIdentityTx(ctx, tx, nil); e != nil {
				return identity.CredentialBinding{}, e
			}
			return existing, nil
		}
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrConflict
	}
	if !errors.Is(err, identity.ErrNotFound) {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, err
	}
	var clusterOrg, clusterTeam string
	if err := tx.QueryRow(ctx, `SELECT c.org_id,COALESCE(c.team_id,'') FROM clusters c
		WHERE c.id=$1 AND (c.team_id IS NULL OR EXISTS (SELECT 1 FROM teams t WHERE t.id=c.team_id AND t.org_id=c.org_id))`,
		in.ClusterID).Scan(&clusterOrg, &clusterTeam); err != nil {
		_ = tx.Rollback(context.Background())
		if errors.Is(err, pgx.ErrNoRows) {
			return identity.CredentialBinding{}, identity.ErrNotFound
		}
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	if clusterOrg != owner.OrgID {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrNotFound
	}
	if in.Principal.Kind == identity.PrincipalTeam && clusterTeam != owner.TeamID {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrInvalid
	}
	var live int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM identity_credential_bindings
		WHERE principal_kind=$1 AND principal_id=$2 AND cluster_id=$3 AND state IN ('pending','active')`,
		string(in.Principal.Kind), in.Principal.ID, in.ClusterID).Scan(&live); err != nil {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	if live != 0 {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrConflict
	}
	raw, err := json.Marshal(in)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO identity_credential_bindings
		(binding_id,principal_kind,principal_id,org_id,team_id,cluster_id,state,revision,created_at,document)
		VALUES ($1,$2,$3,$4,$5,$6,$7,1,$8,$9::jsonb)`,
		in.ID, string(in.Principal.Kind), in.Principal.ID, in.Principal.OrgID, in.Principal.TeamID,
		in.ClusterID, string(in.State), in.CreatedAt, string(raw))
	if err != nil {
		_ = tx.Rollback(context.Background())
		if isUnique(err) {
			return identity.CredentialBinding{}, identity.ErrConflict
		}
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	if err := finishIdentityTx(ctx, tx, nil); err != nil {
		return identity.CredentialBinding{}, err
	}
	return in, nil
}

func (b *IdentityBackend) GetBinding(ctx context.Context, principal identity.PrincipalRef, clusterID string) (identity.CredentialBinding, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil || principal.Validate() != nil ||
		!principal.IsTechnical() || !identity.ValidID(clusterID) {
		return identity.CredentialBinding{}, identity.ErrInvalid
	}
	if _, err := loadIdentity(ctx, b.s.pool, principal, false); err != nil {
		return identity.CredentialBinding{}, err
	}
	rows, err := b.s.pool.Query(ctx, `SELECT document FROM identity_credential_bindings
		WHERE principal_kind=$1 AND principal_id=$2 AND cluster_id=$3
		ORDER BY created_at DESC,binding_id DESC`, string(principal.Kind), principal.ID, clusterID)
	if err != nil {
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	defer rows.Close()
	live := make([]identity.CredentialBinding, 0, 1)
	revoked := make([]identity.CredentialBinding, 0, 1)
	for rows.Next() {
		var raw []byte
		var item identity.CredentialBinding
		if rows.Scan(&raw) != nil || !strictJSON(raw, &item) || item.Validate() != nil || item.Principal != principal {
			return identity.CredentialBinding{}, identity.ErrUnavailable
		}
		if item.State == identity.BindingRevoked {
			revoked = append(revoked, item)
		} else {
			live = append(live, item)
		}
	}
	if rows.Err() != nil {
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	if len(live) > 1 {
		return identity.CredentialBinding{}, identity.ErrConflict
	}
	if len(live) == 1 {
		return live[0], nil
	}
	if len(revoked) > 0 {
		return revoked[0], identity.ErrRevoked
	}
	return identity.CredentialBinding{}, identity.ErrNotFound
}

func (b *IdentityBackend) ListBindings(ctx context.Context, principal identity.PrincipalRef) ([]identity.CredentialBinding, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil || principal.Validate() != nil || !principal.IsTechnical() {
		return nil, identity.ErrInvalid
	}
	if _, err := loadIdentity(ctx, b.s.pool, principal, false); err != nil {
		return nil, err
	}
	rows, err := b.s.pool.Query(ctx, `SELECT document FROM identity_credential_bindings
		WHERE principal_kind=$1 AND principal_id=$2 ORDER BY cluster_id,created_at,binding_id`,
		string(principal.Kind), principal.ID)
	if err != nil {
		return nil, identity.ErrUnavailable
	}
	defer rows.Close()
	out := make([]identity.CredentialBinding, 0)
	for rows.Next() {
		var raw []byte
		var item identity.CredentialBinding
		if rows.Scan(&raw) != nil || !strictJSON(raw, &item) || item.Validate() != nil || item.Principal != principal {
			return nil, identity.ErrUnavailable
		}
		out = append(out, item)
	}
	if rows.Err() != nil {
		return nil, identity.ErrUnavailable
	}
	return out, nil
}

func (b *IdentityBackend) transitionBinding(ctx context.Context, id string, expected uint64, next identity.BindingState,
	mutationID, auditEventID string) (identity.CredentialBinding, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil {
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	if !identity.ValidID(id) || expected == 0 || !identity.ValidID(mutationID) || !identity.ValidID(auditEventID) {
		return identity.CredentialBinding{}, identity.ErrInvalid
	}
	// The owner is resolved from the immutable indexed row before taking the fence; it is
	// rechecked under the row lock before mutation.
	var orgID string
	if err := b.s.pool.QueryRow(ctx, `SELECT org_id FROM identity_credential_bindings WHERE binding_id=$1`, id).Scan(&orgID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return identity.CredentialBinding{}, identity.ErrNotFound
		}
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	tx, err := b.begin(ctx, orgID)
	if err != nil {
		return identity.CredentialBinding{}, err
	}
	cur, err := loadIdentityBinding(ctx, tx, id, true)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, err
	}
	if cur.Principal.OrgID != orgID {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrUnavailable
	}
	if cur.LastMutationID == mutationID {
		if cur.State == next && cur.LastAuditEventID == auditEventID && cur.Revision == expected+1 {
			if e := finishIdentityTx(ctx, tx, nil); e != nil {
				return identity.CredentialBinding{}, e
			}
			return cur, nil
		}
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrConflict
	}
	if cur.Revision != expected {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, identity.ErrConflict
	}
	if err := identity.ValidateBindingTransition(cur.State, next); err != nil {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, err
	}
	if next == identity.BindingActive {
		ident, err := loadIdentity(ctx, tx, cur.Principal, true)
		if err != nil {
			_ = tx.Rollback(context.Background())
			return identity.CredentialBinding{}, err
		}
		if ident.State == identity.IdentityRevoked {
			_ = tx.Rollback(context.Background())
			return identity.CredentialBinding{}, identity.ErrRevoked
		}
		if ident.State != identity.IdentityActive {
			_ = tx.Rollback(context.Background())
			return identity.CredentialBinding{}, identity.ErrInvalid
		}
	}
	cur.State = next
	cur.Revision++
	cur.UpdatedAt = laterIdentityTime(time.Now().UTC(), cur.UpdatedAt)
	cur.LastMutationID, cur.LastAuditEventID = mutationID, auditEventID
	if err := saveIdentityBinding(ctx, tx, cur); err != nil {
		_ = tx.Rollback(context.Background())
		return identity.CredentialBinding{}, err
	}
	if err := finishIdentityTx(ctx, tx, nil); err != nil {
		return identity.CredentialBinding{}, err
	}
	return cur, nil
}

func (b *IdentityBackend) ActivateBinding(ctx context.Context, id string, expected uint64,
	mutationID, auditEventID string) (identity.CredentialBinding, error) {
	return b.transitionBinding(ctx, id, expected, identity.BindingActive, mutationID, auditEventID)
}

func (b *IdentityBackend) RevokeBinding(ctx context.Context, id string, expected uint64,
	mutationID, auditEventID string) (identity.CredentialBinding, error) {
	return b.transitionBinding(ctx, id, expected, identity.BindingRevoked, mutationID, auditEventID)
}

func (b *IdentityBackend) String() string {
	return fmt.Sprintf("PostgreSQL IdentityBackend(%p)", b.s)
}
