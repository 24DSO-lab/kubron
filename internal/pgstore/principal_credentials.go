// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/jackc/pgx/v5"
)

var _ credential.PrincipalStore = (*Credentials)(nil)

func (c *Credentials) getPrincipal(ctx context.Context, k credential.Key) (credential.Record, error) {
	var (
		blob []byte
		m credential.Meta
	)
	m.Key = k
	err := c.s.pool.QueryRow(ctx, `
		SELECT kind,secret_enc,secret_key_id,enc_format,principal,expires_at,version,updated_at,last_audit_event_id
		FROM principal_credentials
		WHERE cluster_id=$1 AND principal_kind=$2 AND principal_id=$3 AND org_id=$4 AND team_id=$5 AND binding_id=$6`,
		k.ClusterID, string(k.Principal.Kind), k.Principal.ID, k.Principal.OrgID, k.Principal.TeamID, k.BindingID).
		Scan(&m.Kind, &blob, &m.KeyID, &m.EncFormat, &m.Principal, &m.ExpiresAt, &m.Version, &m.UpdatedAt, &m.LastAuditEventID)
	if errors.Is(err, pgx.ErrNoRows) {
		return credential.Record{}, credential.ErrNotFound
	}
	if err != nil {
		return credential.Record{}, err
	}
	if err := m.ValidateAny(); err != nil {
		return credential.Record{}, credential.ErrInvalidKey
	}
	plain, err := c.sealer.Open(k, blob, m.KeyID, m.EncFormat)
	if err != nil {
		return credential.Record{}, err
	}
	return credential.Record{Meta: m, Secret: plain}, nil
}

func (c *Credentials) putPrincipal(ctx context.Context, rec credential.Record, expected int64) (credential.Meta, error) {
	k := rec.Key
	if err := rec.Meta.ValidateAny(); err != nil || rec.Scope != credential.ScopePrincipal ||
		rec.Kind == "" || rec.LastAuditEventID == "" {
		return credential.Meta{}, credential.ErrInvalidKey
	}
	blob, keyID, err := c.sealer.Seal(k, rec.Secret)
	if err != nil {
		return credential.Meta{}, err
	}
	args := []any{k.ClusterID, string(k.Principal.Kind), k.Principal.ID, k.Principal.OrgID, k.Principal.TeamID,
		k.BindingID, string(rec.Kind), blob, keyID, credential.EncEnvelopeV1, rec.Principal, rec.ExpiresAt, rec.LastAuditEventID}
	var q string
	switch {
	case expected == 0:
		q = `INSERT INTO principal_credentials
			(cluster_id,principal_kind,principal_id,org_id,team_id,binding_id,kind,secret_enc,secret_key_id,enc_format,principal,expires_at,last_audit_event_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			ON CONFLICT (cluster_id,principal_kind,principal_id,org_id,team_id,binding_id) DO NOTHING
			RETURNING version,updated_at`
	case expected == credential.AnyVersion:
		q = `INSERT INTO principal_credentials
			(cluster_id,principal_kind,principal_id,org_id,team_id,binding_id,kind,secret_enc,secret_key_id,enc_format,principal,expires_at,last_audit_event_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
			ON CONFLICT (cluster_id,principal_kind,principal_id,org_id,team_id,binding_id) DO UPDATE SET
				kind=EXCLUDED.kind,secret_enc=EXCLUDED.secret_enc,secret_key_id=EXCLUDED.secret_key_id,
				enc_format=EXCLUDED.enc_format,principal=EXCLUDED.principal,expires_at=EXCLUDED.expires_at,
				last_audit_event_id=EXCLUDED.last_audit_event_id,version=principal_credentials.version+1,updated_at=now()
			RETURNING version,updated_at`
	case expected > 0:
		q = `UPDATE principal_credentials SET kind=$7,secret_enc=$8,secret_key_id=$9,enc_format=$10,
				principal=$11,expires_at=$12,last_audit_event_id=$13,version=version+1,updated_at=now()
			WHERE cluster_id=$1 AND principal_kind=$2 AND principal_id=$3 AND org_id=$4 AND team_id=$5 AND binding_id=$6 AND version=$14
			RETURNING version,updated_at`
		args = append(args, expected)
	default:
		return credential.Meta{}, credential.ErrVersionConflict
	}
	m := rec.Meta
	m.KeyID, m.EncFormat = keyID, credential.EncEnvelopeV1
	err = c.s.pool.QueryRow(ctx, q, args...).Scan(&m.Version, &m.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return credential.Meta{}, credential.ErrVersionConflict
	}
	if err != nil {
		return credential.Meta{}, err
	}
	return m, nil
}

func (c *Credentials) deletePrincipal(ctx context.Context, k credential.Key, expected *int64) error {
	if err := k.ValidateAny(); err != nil || !k.IsPrincipal() {
		return credential.ErrInvalidKey
	}
	q := `DELETE FROM principal_credentials WHERE cluster_id=$1 AND principal_kind=$2 AND principal_id=$3 AND org_id=$4 AND team_id=$5 AND binding_id=$6`
	args := []any{k.ClusterID, string(k.Principal.Kind), k.Principal.ID, k.Principal.OrgID, k.Principal.TeamID, k.BindingID}
	if expected != nil {
		q += " AND version=$7"
		args = append(args, *expected)
	}
	tag, err := c.s.pool.Exec(ctx, q, args...)
	if err != nil {
		return err
	}
	if expected != nil && tag.RowsAffected() != 1 {
		return credential.ErrVersionConflict
	}
	return nil
}

// ListPrincipal returns only exact technical records for one principal; legacy rows are stored elsewhere.
func (c *Credentials) ListPrincipal(ctx context.Context, principal identity.PrincipalRef) ([]credential.Meta, error) {
	if !principal.IsTechnical() || principal.Validate() != nil {
		return nil, credential.ErrInvalidKey
	}
	rows, err := c.s.pool.Query(ctx, `
		SELECT cluster_id,team_id,binding_id,kind,principal,expires_at,version,updated_at,secret_key_id,enc_format,last_audit_event_id
		FROM principal_credentials
		WHERE principal_kind=$1 AND principal_id=$2 AND org_id=$3 AND team_id=$4
		ORDER BY cluster_id,binding_id`,
		string(principal.Kind), principal.ID, principal.OrgID, principal.TeamID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []credential.Meta
	for rows.Next() {
		var m credential.Meta
		m.Scope, m.Principal = credential.ScopePrincipal, ""
		m.Key = credential.Key{Scope: credential.ScopePrincipal, Principal: principal}
		if err := rows.Scan(&m.ClusterID, &m.TeamID, &m.BindingID, &m.Kind, &m.Principal,
			&m.ExpiresAt, &m.Version, &m.UpdatedAt, &m.KeyID, &m.EncFormat, &m.LastAuditEventID); err != nil {
			return nil, err
		}
		if err := m.ValidateAny(); err != nil {
			return nil, credential.ErrInvalidKey
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func (c *Credentials) revokePrincipal(ctx context.Context, f credential.RevokeFilter) (int, error) {
	if f.IsPrincipal() {
		if err := f.ValidatePrincipal(); err != nil {
			return 0, err
		}
		tag, err := c.s.pool.Exec(ctx, `DELETE FROM principal_credentials
			WHERE cluster_id=$1 AND principal_kind=$2 AND principal_id=$3 AND org_id=$4 AND team_id=$5 AND binding_id=$6`,
			f.ClusterID, string(f.Principal.Kind), f.Principal.ID, f.Principal.OrgID, f.Principal.TeamID, f.BindingID)
		return int(tag.RowsAffected()), err
	}
	if f.Scope == credential.ScopeUser || f.Scope == credential.ScopeTeam {
		return 0, nil
	}
	tag, err := c.s.pool.Exec(ctx, `DELETE FROM principal_credentials
		WHERE ($1='' OR cluster_id=$1) AND ($2='' OR org_id=$2) AND ($3='' OR principal_kind=$3)`,
		f.ClusterID, f.OwnerID, "")
	return int(tag.RowsAffected()), err
}
