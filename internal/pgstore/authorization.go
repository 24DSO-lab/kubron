// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
)

// AuthorizationBackend persists grants and delegations in PostgreSQL. All writes serialize
// through the same Organization fence used by Plan commits and other security writers.
type AuthorizationBackend struct{ s *Store }

var (
	_ authorization.GrantBackend      = (*AuthorizationBackend)(nil)
	_ authorization.DelegationBackend = (*AuthorizationBackend)(nil)
)

func (s *Store) AuthorizationBackend() *AuthorizationBackend {
	if s == nil || s.pool == nil {
		return nil
	}
	return &AuthorizationBackend{s: s}
}

func (b *AuthorizationBackend) begin(ctx context.Context, orgID string) (pgx.Tx, error) {
	if b == nil || b.s == nil || b.s.pool == nil || !identity.ValidID(orgID) || ctx.Err() != nil {
		return nil, authorization.ErrUnavailable
	}
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, authorization.ErrUnavailable
	}
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 FOR UPDATE`, orgID).Scan(&revision); err != nil {
		_ = tx.Rollback(context.Background())
		return nil, authorization.ErrUnavailable
	}
	return tx, nil
}

// advanceAuthorizationFence makes grant/delegation mutations visible to Plan Commit's
// organization revision fence in the same transaction as the record revision update.
func advanceAuthorizationFence(ctx context.Context, tx pgx.Tx, orgID string) error {
	tag, err := tx.Exec(ctx, `UPDATE organization_revision_fences
		SET revision=revision+1 WHERE organization_id=$1 AND revision < 9223372036854775807`, orgID)
	if err != nil || tag.RowsAffected() != 1 {
		return authorization.ErrUnavailable
	}
	return nil
}

func finishAuthorizationTx(ctx context.Context, tx pgx.Tx, operationErr error) error {
	if operationErr != nil {
		_ = tx.Rollback(context.Background())
		return operationErr
	}
	if err := tx.Commit(ctx); err != nil {
		return authorization.ErrUnavailable
	}
	return nil
}

func loadGrant(ctx context.Context, q identityQueryer, id string, lock bool) (authorization.Grant, error) {
	if !identity.ValidID(id) {
		return authorization.Grant{}, authorization.ErrInvalid
	}
	query := `SELECT document FROM authorization_grants WHERE grant_id=$1`
	if lock {
		query += ` FOR UPDATE`
	}
	var raw []byte
	if err := q.QueryRow(ctx, query, id).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return authorization.Grant{}, authorization.ErrNotFound
		}
		return authorization.Grant{}, authorization.ErrUnavailable
	}
	var out authorization.Grant
	if !strictJSON(raw, &out) || out.Validate() != nil || out.ID != id {
		return authorization.Grant{}, authorization.ErrUnavailable
	}
	return out.Canonical(), nil
}

func loadDelegation(ctx context.Context, q identityQueryer, id string, lock bool) (authorization.Delegation, error) {
	if !identity.ValidID(id) {
		return authorization.Delegation{}, authorization.ErrInvalid
	}
	query := `SELECT document FROM authorization_delegations WHERE delegation_id=$1`
	if lock {
		query += ` FOR UPDATE`
	}
	var raw []byte
	if err := q.QueryRow(ctx, query, id).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return authorization.Delegation{}, authorization.ErrNotFound
		}
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	var out authorization.Delegation
	if !strictJSON(raw, &out) || out.Validate() != nil || out.ID != id {
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	return out.Canonical(), nil
}

func normalizedGrant(g authorization.Grant) authorization.Grant {
	g.Revision = 0
	g.LastMutationID = ""
	g.LastAuditEventID = ""
	return g.Canonical()
}

func normalizedDelegation(d authorization.Delegation) authorization.Delegation {
	d.Revision = 0
	d.LastMutationID = ""
	d.LastAuditEventID = ""
	return d.Canonical()
}

func saveGrant(ctx context.Context, tx pgx.Tx, g authorization.Grant) error {
	raw, err := json.Marshal(g)
	if err != nil {
		return authorization.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `UPDATE authorization_grants SET state=$2,revision=$3,document=$4::jsonb
		WHERE grant_id=$1 AND revision=$5`, g.ID, string(g.State), g.Revision, string(raw), g.Revision-1)
	if err != nil || tag.RowsAffected() != 1 {
		return authorization.ErrUnavailable
	}
	return nil
}

func saveDelegation(ctx context.Context, tx pgx.Tx, d authorization.Delegation) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return authorization.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `UPDATE authorization_delegations SET state=$2,revision=$3,document=$4::jsonb
		WHERE delegation_id=$1 AND revision=$5`, d.ID, string(d.State), d.Revision, string(raw), d.Revision-1)
	if err != nil || tag.RowsAffected() != 1 {
		return authorization.ErrUnavailable
	}
	return nil
}

func (b *AuthorizationBackend) CreateGrant(ctx context.Context, in authorization.Grant) (authorization.Grant, error) {
	in = in.Canonical()
	if in.Revision != 0 || in.State != authorization.GrantActive {
		return authorization.Grant{}, authorization.ErrInvalid
	}
	in.Revision = 1
	if in.Validate() != nil {
		return authorization.Grant{}, authorization.ErrInvalid
	}
	tx, err := b.begin(ctx, in.Principal.OrgID)
	if err != nil {
		return authorization.Grant{}, err
	}
	var principalActive bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM technical_identities
		WHERE principal_kind=$1 AND principal_id=$2 AND org_id=$3 AND team_id=$4 AND state='active')`,
		string(in.Principal.Kind), in.Principal.ID, in.Principal.OrgID, in.Principal.TeamID).Scan(&principalActive); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrUnavailable
	}
	if !principalActive {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrNotFound
	}
	current, readErr := loadGrant(ctx, tx, in.ID, true)
	if readErr == nil {
		if current.Revision == 1 && current.LastMutationID == in.LastMutationID &&
			current.LastAuditEventID == in.LastAuditEventID && current.CreatedBy == in.CreatedBy &&
			reflect.DeepEqual(normalizedGrant(current), normalizedGrant(in)) {
			if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
				return authorization.Grant{}, err
			}
			return current, nil
		}
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrConflict
	}
	if !errors.Is(readErr, authorization.ErrNotFound) {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, readErr
	}
	raw, err := json.Marshal(in)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO authorization_grants
		(grant_id,principal_kind,principal_id,org_id,team_id,state,revision,document)
		VALUES ($1,$2,$3,$4,$5,$6,1,$7::jsonb)`,
		in.ID, string(in.Principal.Kind), in.Principal.ID, in.Principal.OrgID, in.Principal.TeamID,
		string(in.State), string(raw))
	if err != nil {
		_ = tx.Rollback(context.Background())
		if isUnique(err) {
			return authorization.Grant{}, authorization.ErrConflict
		}
		return authorization.Grant{}, authorization.ErrUnavailable
	}
	if err := advanceAuthorizationFence(ctx, tx, in.Principal.OrgID); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, err
	}
	if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
		return authorization.Grant{}, err
	}
	return in, nil
}

func (b *AuthorizationBackend) GetGrant(ctx context.Context, id string) (authorization.Grant, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil {
		return authorization.Grant{}, authorization.ErrUnavailable
	}
	return loadGrant(ctx, b.s.pool, id, false)
}

func (b *AuthorizationBackend) ListGrants(ctx context.Context, principal identity.PrincipalRef) ([]authorization.Grant, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil || principal.Validate() != nil || !principal.IsTechnical() {
		return nil, authorization.ErrInvalid
	}
	rows, err := b.s.pool.Query(ctx, `SELECT document FROM authorization_grants
		WHERE principal_kind=$1 AND principal_id=$2 ORDER BY grant_id`, string(principal.Kind), principal.ID)
	if err != nil {
		return nil, authorization.ErrUnavailable
	}
	defer rows.Close()
	out := make([]authorization.Grant, 0)
	for rows.Next() {
		var raw []byte
		var item authorization.Grant
		if rows.Scan(&raw) != nil || !strictJSON(raw, &item) || item.Validate() != nil || item.Principal != principal {
			return nil, authorization.ErrUnavailable
		}
		out = append(out, item.Canonical())
	}
	if rows.Err() != nil {
		return nil, authorization.ErrUnavailable
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (b *AuthorizationBackend) UpdateGrant(ctx context.Context, in authorization.Grant, expected uint64) (authorization.Grant, error) {
	if expected == 0 || (in.Revision != 0 && in.Revision != expected) {
		return authorization.Grant{}, authorization.ErrInvalid
	}
	in.Revision = 1
	if in.State == "" {
		in.State = authorization.GrantActive
	}
	in = in.Canonical()
	if in.State != authorization.GrantActive || in.Validate() != nil {
		return authorization.Grant{}, authorization.ErrInvalid
	}
	tx, err := b.begin(ctx, in.Principal.OrgID)
	if err != nil {
		return authorization.Grant{}, err
	}
	cur, err := loadGrant(ctx, tx, in.ID, true)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, err
	}
	if cur.Principal != in.Principal || cur.CreatedBy != in.CreatedBy {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrInvalid
	}
	if cur.LastMutationID == in.LastMutationID {
		if cur.Revision == expected+1 && cur.State == authorization.GrantActive &&
			cur.LastAuditEventID == in.LastAuditEventID &&
			reflect.DeepEqual(normalizedGrant(cur), normalizedGrant(in)) {
			if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
				return authorization.Grant{}, err
			}
			return cur, nil
		}
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrConflict
	}
	if cur.Revision != expected {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrConflict
	}
	if cur.State == authorization.GrantRevoked {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrRevoked
	}
	in.Revision = cur.Revision + 1
	if err := saveGrant(ctx, tx, in); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, err
	}
	if err := advanceAuthorizationFence(ctx, tx, cur.Principal.OrgID); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, err
	}
	if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
		return authorization.Grant{}, err
	}
	return in, nil
}

func (b *AuthorizationBackend) RevokeGrant(ctx context.Context, id string, expected uint64, mutationID, auditEventID string) (authorization.Grant, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil {
		return authorization.Grant{}, authorization.ErrUnavailable
	}
	if !identity.ValidID(id) || expected == 0 || !identity.ValidID(mutationID) || !identity.ValidID(auditEventID) {
		return authorization.Grant{}, authorization.ErrInvalid
	}
	var orgID string
	if err := b.s.pool.QueryRow(ctx, `SELECT org_id FROM authorization_grants WHERE grant_id=$1`, id).Scan(&orgID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return authorization.Grant{}, authorization.ErrNotFound
		}
		return authorization.Grant{}, authorization.ErrUnavailable
	}
	tx, err := b.begin(ctx, orgID)
	if err != nil {
		return authorization.Grant{}, err
	}
	cur, err := loadGrant(ctx, tx, id, true)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, err
	}
	if cur.LastMutationID == mutationID {
		if cur.State == authorization.GrantRevoked && cur.Revision == expected+1 && cur.LastAuditEventID == auditEventID {
			if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
				return authorization.Grant{}, err
			}
			return cur, nil
		}
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrConflict
	}
	if cur.Revision != expected {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrConflict
	}
	if cur.State == authorization.GrantRevoked {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, authorization.ErrRevoked
	}
	cur.State = authorization.GrantRevoked
	cur.Revision++
	cur.LastMutationID, cur.LastAuditEventID = mutationID, auditEventID
	if err := saveGrant(ctx, tx, cur); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, err
	}
	if err := advanceAuthorizationFence(ctx, tx, orgID); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Grant{}, err
	}
	if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
		return authorization.Grant{}, err
	}
	return cur, nil
}

func (b *AuthorizationBackend) CreateDelegation(ctx context.Context, in authorization.Delegation) (authorization.Delegation, error) {
	in = in.Canonical()
	if in.Revision != 0 || in.State != authorization.DelegationActive {
		return authorization.Delegation{}, authorization.ErrInvalid
	}
	in.Revision = 1
	if in.Validate() != nil {
		return authorization.Delegation{}, authorization.ErrInvalid
	}
	tx, err := b.begin(ctx, in.OrgID)
	if err != nil {
		return authorization.Delegation{}, err
	}
	var ownerTeamExists, servicePrincipalActive bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM teams WHERE id=$1 AND org_id=$2)`,
		in.OwnerTeamID, in.OrgID).Scan(&ownerTeamExists); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND state='active')`,
		in.ServicePrincipal.ID, in.OrgID).Scan(&servicePrincipalActive); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	if !ownerTeamExists || !servicePrincipalActive {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrNotFound
	}
	current, readErr := loadDelegation(ctx, tx, in.ID, true)
	if readErr == nil {
		if current.Revision == 1 && current.LastMutationID == in.LastMutationID &&
			current.LastAuditEventID == in.LastAuditEventID && current.CreatedBy == in.CreatedBy &&
			reflect.DeepEqual(normalizedDelegation(current), normalizedDelegation(in)) {
			if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
				return authorization.Delegation{}, err
			}
			return current, nil
		}
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrConflict
	}
	if !errors.Is(readErr, authorization.ErrNotFound) {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, readErr
	}
	raw, err := json.Marshal(in)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO authorization_delegations
		(delegation_id,org_id,owner_team_id,service_principal_kind,service_principal_id,state,revision,document)
		VALUES ($1,$2,$3,'service',$4,$5,1,$6::jsonb)`,
		in.ID, in.OrgID, in.OwnerTeamID, in.ServicePrincipal.ID, string(in.State), string(raw))
	if err != nil {
		_ = tx.Rollback(context.Background())
		if isUnique(err) {
			return authorization.Delegation{}, authorization.ErrConflict
		}
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	if err := advanceAuthorizationFence(ctx, tx, in.OrgID); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, err
	}
	if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
		return authorization.Delegation{}, err
	}
	return in, nil
}

func (b *AuthorizationBackend) GetDelegation(ctx context.Context, id string) (authorization.Delegation, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil {
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	return loadDelegation(ctx, b.s.pool, id, false)
}

func (b *AuthorizationBackend) ListDelegations(ctx context.Context, service identity.PrincipalRef, ownerTeamID string) ([]authorization.Delegation, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil || service.Validate() != nil ||
		service.Kind != identity.PrincipalService || !identity.ValidID(ownerTeamID) {
		return nil, authorization.ErrInvalid
	}
	rows, err := b.s.pool.Query(ctx, `SELECT document FROM authorization_delegations
		WHERE service_principal_id=$1 AND owner_team_id=$2 ORDER BY delegation_id`, service.ID, ownerTeamID)
	if err != nil {
		return nil, authorization.ErrUnavailable
	}
	defer rows.Close()
	out := make([]authorization.Delegation, 0)
	for rows.Next() {
		var raw []byte
		var item authorization.Delegation
		if rows.Scan(&raw) != nil || !strictJSON(raw, &item) || item.Validate() != nil ||
			item.ServicePrincipal != service || item.OwnerTeamID != ownerTeamID {
			return nil, authorization.ErrUnavailable
		}
		out = append(out, item.Canonical())
	}
	if rows.Err() != nil {
		return nil, authorization.ErrUnavailable
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

func (b *AuthorizationBackend) UpdateDelegation(ctx context.Context, in authorization.Delegation, expected uint64) (authorization.Delegation, error) {
	if expected == 0 || (in.Revision != 0 && in.Revision != expected) ||
		(in.State != authorization.DelegationActive && in.State != authorization.DelegationSuspended) {
		return authorization.Delegation{}, authorization.ErrInvalid
	}
	in.Revision = 1
	in = in.Canonical()
	if in.Validate() != nil {
		return authorization.Delegation{}, authorization.ErrInvalid
	}
	tx, err := b.begin(ctx, in.OrgID)
	if err != nil {
		return authorization.Delegation{}, err
	}
	cur, err := loadDelegation(ctx, tx, in.ID, true)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, err
	}
	if cur.OrgID != in.OrgID || cur.OwnerTeamID != in.OwnerTeamID ||
		cur.ServicePrincipal != in.ServicePrincipal || cur.CreatedBy != in.CreatedBy {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrInvalid
	}
	if cur.LastMutationID == in.LastMutationID {
		if cur.Revision == expected+1 && cur.State != authorization.DelegationRevoked &&
			cur.LastAuditEventID == in.LastAuditEventID &&
			reflect.DeepEqual(normalizedDelegation(cur), normalizedDelegation(in)) {
			if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
				return authorization.Delegation{}, err
			}
			return cur, nil
		}
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrConflict
	}
	if cur.Revision != expected {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrConflict
	}
	if cur.State == authorization.DelegationRevoked {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrRevoked
	}
	in.Revision = cur.Revision + 1
	if err := saveDelegation(ctx, tx, in); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, err
	}
	if err := advanceAuthorizationFence(ctx, tx, cur.OrgID); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, err
	}
	if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
		return authorization.Delegation{}, err
	}
	return in, nil
}

func (b *AuthorizationBackend) RevokeDelegation(ctx context.Context, id string, expected uint64, mutationID, auditEventID string) (authorization.Delegation, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil {
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	if !identity.ValidID(id) || expected == 0 || !identity.ValidID(mutationID) || !identity.ValidID(auditEventID) {
		return authorization.Delegation{}, authorization.ErrInvalid
	}
	var orgID string
	if err := b.s.pool.QueryRow(ctx, `SELECT org_id FROM authorization_delegations WHERE delegation_id=$1`, id).Scan(&orgID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return authorization.Delegation{}, authorization.ErrNotFound
		}
		return authorization.Delegation{}, authorization.ErrUnavailable
	}
	tx, err := b.begin(ctx, orgID)
	if err != nil {
		return authorization.Delegation{}, err
	}
	cur, err := loadDelegation(ctx, tx, id, true)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, err
	}
	if cur.LastMutationID == mutationID {
		if cur.State == authorization.DelegationRevoked && cur.Revision == expected+1 && cur.LastAuditEventID == auditEventID {
			if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
				return authorization.Delegation{}, err
			}
			return cur, nil
		}
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrConflict
	}
	if cur.Revision != expected {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrConflict
	}
	if cur.State == authorization.DelegationRevoked {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, authorization.ErrRevoked
	}
	cur.State = authorization.DelegationRevoked
	cur.Revision++
	cur.LastMutationID, cur.LastAuditEventID = mutationID, auditEventID
	if err := saveDelegation(ctx, tx, cur); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, err
	}
	if err := advanceAuthorizationFence(ctx, tx, orgID); err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.Delegation{}, err
	}
	if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
		return authorization.Delegation{}, err
	}
	return cur, nil
}

func (b *AuthorizationBackend) String() string {
	return fmt.Sprintf("PostgreSQL AuthorizationBackend(%p)", b.s)
}
