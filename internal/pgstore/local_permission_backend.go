// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/jackc/pgx/v5"
)

var _ authorization.LocalPermissionGrantBackend = (*AuthorizationBackend)(nil)
var _ authorization.LocalPermissionGrantOwnerScopeReader = (*AuthorizationBackend)(nil)

func loadLocalPermissionGrant(ctx context.Context, q identityQueryer, id string, lock bool) (authorization.LocalPermissionGrant, error) {
	if !identity.ValidID(id) {
		return authorization.LocalPermissionGrant{}, authorization.ErrInvalid
	}
	query := `SELECT document FROM local_permission_grants WHERE grant_id=$1`
	if lock {
		query += ` FOR UPDATE`
	}
	var raw []byte
	if err := q.QueryRow(ctx, query, id).Scan(&raw); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return authorization.LocalPermissionGrant{}, authorization.ErrNotFound
		}
		return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
	}
	var grant authorization.LocalPermissionGrant
	if !strictJSON(raw, &grant) || grant.Validate() != nil || grant.ID != id {
		return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
	}
	return grant.Canonical(), nil
}

func normalizedLocalPermissionGrant(g authorization.LocalPermissionGrant) authorization.LocalPermissionGrant {
	g.Revision = 0
	g.LastMutationID = ""
	g.LastAuditEventID = ""
	return g.Canonical()
}

func (b *AuthorizationBackend) CreateLocalPermissionGrant(ctx context.Context, in authorization.LocalPermissionGrant) (authorization.LocalPermissionGrant, error) {
	in = in.Canonical()
	if in.Revision != 0 || in.State != authorization.LocalPermissionActive || in.ValidateNew() != nil {
		return authorization.LocalPermissionGrant{}, authorization.ErrInvalid
	}
	in.Revision = 1
	tx, err := b.begin(ctx, in.Principal.OrgID)
	if err != nil {
		return authorization.LocalPermissionGrant{}, err
	}
	var expiryValid bool
	if err := tx.QueryRow(ctx, `SELECT $1::timestamptz > clock_timestamp() AND $1::timestamptz <= clock_timestamp() + interval '90 days'`, in.ExpiresAt).Scan(&expiryValid); err != nil || !expiryValid {
		_ = tx.Rollback(context.Background())
		if err != nil {
			return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
		}
		return authorization.LocalPermissionGrant{}, authorization.ErrInvalid
	}
	var valid bool
	err = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM technical_identities
		WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id='' AND state='active' AND revision=$3)
		AND EXISTS (SELECT 1 FROM clusters WHERE id=$4 AND org_id=$2 AND COALESCE(team_id,'')=$5)
		`, in.Principal.ID, in.Principal.OrgID, in.PrincipalRevision, in.ClusterID, in.TeamID).Scan(&valid)
	if err != nil || !valid {
		_ = tx.Rollback(context.Background())
		if err != nil {
			return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
		}
		return authorization.LocalPermissionGrant{}, authorization.ErrConflict
	}
	current, readErr := loadLocalPermissionGrant(ctx, tx, in.ID, true)
	if readErr == nil {
		if current.Revision == 1 && current.LastMutationID == in.LastMutationID && current.LastAuditEventID == in.LastAuditEventID &&
			current.CreatedBy == in.CreatedBy && reflect.DeepEqual(normalizedLocalPermissionGrant(current), normalizedLocalPermissionGrant(in)) {
			if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
				return authorization.LocalPermissionGrant{}, err
			}
			return current, nil
		}
		_ = tx.Rollback(context.Background())
		return authorization.LocalPermissionGrant{}, authorization.ErrConflict
	}
	if !errors.Is(readErr, authorization.ErrNotFound) {
		_ = tx.Rollback(context.Background())
		return authorization.LocalPermissionGrant{}, readErr
	}
	raw, err := json.Marshal(in)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
	}
	_, err = tx.Exec(ctx, `INSERT INTO local_permission_grants
		(grant_id,principal_kind,principal_id,org_id,principal_team_id,principal_revision,permission,cluster_id,team_id,state,revision,document)
		VALUES ($1,'service',$2,$3,'',$4,$5,$6,$7,$8,1,$9::jsonb)`, in.ID, in.Principal.ID, in.Principal.OrgID,
		in.PrincipalRevision, string(in.Permission), in.ClusterID, in.TeamID, string(in.State), string(raw))
	if err != nil {
		_ = tx.Rollback(context.Background())
		if isUnique(err) {
			return authorization.LocalPermissionGrant{}, authorization.ErrConflict
		}
		return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
	}
	if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
		return authorization.LocalPermissionGrant{}, err
	}
	return in, nil
}

func (b *AuthorizationBackend) GetLocalPermissionGrant(ctx context.Context, id string) (authorization.LocalPermissionGrant, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil {
		return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
	}
	return loadLocalPermissionGrant(ctx, b.s.pool, id, false)
}

func (b *AuthorizationBackend) ListLocalPermissionGrants(ctx context.Context, principal identity.PrincipalRef) ([]authorization.LocalPermissionGrant, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil || principal.Validate() != nil || principal.Kind != identity.PrincipalService || principal.TeamID != "" {
		return nil, authorization.ErrInvalid
	}
	rows, err := b.s.pool.Query(ctx, `SELECT document FROM local_permission_grants WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 ORDER BY grant_id`, principal.ID, principal.OrgID)
	if err != nil {
		return nil, authorization.ErrUnavailable
	}
	defer rows.Close()
	var grants []authorization.LocalPermissionGrant
	for rows.Next() {
		var raw []byte
		var grant authorization.LocalPermissionGrant
		if rows.Scan(&raw) != nil || !strictJSON(raw, &grant) || grant.Validate() != nil || grant.Principal != principal {
			return nil, authorization.ErrUnavailable
		}
		grants = append(grants, grant.Canonical())
	}
	if rows.Err() != nil {
		return nil, authorization.ErrUnavailable
	}
	return grants, nil
}

// ListLocalPermissionGrantsByOwnerScope is a narrow read model for Web diagnostics.
// Cluster ownership is joined from the current clusters row; the grant's denormalized TeamID is not trusted.
func (b *AuthorizationBackend) ListLocalPermissionGrantsByOwnerScope(ctx context.Context, orgID, ownerTeamID string) ([]authorization.LocalPermissionGrant, error) {
	if b == nil || b.s == nil || b.s.pool == nil || ctx == nil || ctx.Err() != nil ||
		!identity.ValidID(orgID) || (ownerTeamID != "" && !identity.ValidID(ownerTeamID)) {
		return nil, authorization.ErrInvalid
	}
	rows, err := b.s.pool.Query(ctx, `SELECT g.document
		FROM local_permission_grants g
		LEFT JOIN clusters c ON c.id=g.cluster_id AND c.org_id=g.org_id
		WHERE g.org_id=$1 AND (c.id IS NULL OR COALESCE(c.team_id,'')=$2)
		ORDER BY g.grant_id`, orgID, ownerTeamID)
	if err != nil {
		return nil, authorization.ErrUnavailable
	}
	defer rows.Close()
	var grants []authorization.LocalPermissionGrant
	for rows.Next() {
		var raw []byte
		var grant authorization.LocalPermissionGrant
		if rows.Scan(&raw) != nil || !strictJSON(raw, &grant) || grant.Validate() != nil ||
			grant.Principal.OrgID != orgID || grant.Principal.Kind != identity.PrincipalService || grant.Principal.TeamID != "" {
			return nil, authorization.ErrUnavailable
		}
		grants = append(grants, grant.Canonical())
	}
	if rows.Err() != nil {
		return nil, authorization.ErrUnavailable
	}
	return grants, nil
}

func (b *AuthorizationBackend) RevokeLocalPermissionGrant(ctx context.Context, id string, expected uint64, mutationID, auditEventID string) (authorization.LocalPermissionGrant, error) {
	if !identity.ValidID(id) || expected == 0 || !identity.ValidID(mutationID) || !identity.ValidID(auditEventID) {
		return authorization.LocalPermissionGrant{}, authorization.ErrInvalid
	}
	if b == nil || b.s == nil || b.s.pool == nil || ctx.Err() != nil {
		return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
	}
	read, err := loadLocalPermissionGrant(ctx, b.s.pool, id, false)
	if err != nil {
		return authorization.LocalPermissionGrant{}, err
	}
	tx, err := b.begin(ctx, read.Principal.OrgID)
	if err != nil {
		return authorization.LocalPermissionGrant{}, err
	}
	current, err := loadLocalPermissionGrant(ctx, tx, id, true)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.LocalPermissionGrant{}, err
	}
	if current.Revision == expected+1 && current.LastMutationID == mutationID {
		if current.LastAuditEventID != auditEventID || current.State != authorization.LocalPermissionRevoked {
			_ = tx.Rollback(context.Background())
			return authorization.LocalPermissionGrant{}, authorization.ErrConflict
		}
		if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
			return authorization.LocalPermissionGrant{}, err
		}
		return current, nil
	}
	if current.Revision != expected || current.State != authorization.LocalPermissionActive {
		_ = tx.Rollback(context.Background())
		return authorization.LocalPermissionGrant{}, authorization.ErrConflict
	}
	current.Revision++
	current.State = authorization.LocalPermissionRevoked
	current.LastMutationID, current.LastAuditEventID = mutationID, auditEventID
	raw, err := json.Marshal(current)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `UPDATE local_permission_grants SET state='revoked',revision=$2,document=$3::jsonb WHERE grant_id=$1 AND revision=$4`, id, current.Revision, string(raw), expected)
	if err != nil {
		_ = tx.Rollback(context.Background())
		return authorization.LocalPermissionGrant{}, authorization.ErrUnavailable
	}
	if tag.RowsAffected() != 1 {
		_ = tx.Rollback(context.Background())
		return authorization.LocalPermissionGrant{}, authorization.ErrConflict
	}
	if err := finishAuthorizationTx(ctx, tx, nil); err != nil {
		return authorization.LocalPermissionGrant{}, err
	}
	return current, nil
}
