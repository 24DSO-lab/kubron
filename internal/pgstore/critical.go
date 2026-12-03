// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/audit"
)

// criticalRecorder — PostgreSQL-реализация audit.CriticalRecorder (таблицы critical_intents и critical_outcomes,
// миграция 0019; ADR-0038). Проходит тот же контрактный набор criticaltest.Run, что и файловая.
//
//   - AppendIntent/AppendOutcome возвращают nil только после COMMIT. Повтор идентичной записи идемпотентен,
//     отличающейся — ErrCriticalConflict. Гонку двух записей одного EventID решает уникальный ключ.
//   - Записи неизменяемы: триггеры БД отклоняют UPDATE и DELETE.
//   - Любой сбой БД — ErrCriticalDurability без текста драйвера; запись, которая не читается или расходится с
//     контрактом, — ErrCriticalRecoveryRequired (fail closed, а не «нет такой»).
//   - GetOutcome и ListPending ограничены организацией: чужое неотличимо от отсутствующего.
type criticalRecorder struct{ s *Store }

var _ audit.CriticalRecorder = criticalRecorder{}

// CriticalRecorder возвращает PostgreSQL-реализацию audit.CriticalRecorder.
func (s *Store) CriticalRecorder() audit.CriticalRecorder { return criticalRecorder{s: s} }

const criticalTimeLayout = time.RFC3339Nano

func critTime(t time.Time) string { return t.UTC().Round(0).Format(criticalTimeLayout) }

func parseCritTime(s string) (time.Time, bool) {
	t, err := time.Parse(criticalTimeLayout, s)
	return t.UTC(), err == nil
}

func sameIntent(a, b audit.CriticalIntent) bool {
	return a.EventID == b.EventID && a.MutationID == b.MutationID && a.RequestDigest == b.RequestDigest &&
		a.ActorKind == b.ActorKind && a.ActorID == b.ActorID &&
		a.PrincipalKind == b.PrincipalKind && a.PrincipalID == b.PrincipalID &&
		a.OrgID == b.OrgID && a.TeamID == b.TeamID && a.ClusterID == b.ClusterID &&
		a.Action == b.Action && a.ResourceType == b.ResourceType && a.ResourceID == b.ResourceID &&
		a.ExpectedRevision == b.ExpectedRevision && a.OccurredAt.Equal(b.OccurredAt)
}

func sameOutcome(a, b audit.CriticalOutcome) bool {
	return a.EventID == b.EventID && a.Result == b.Result && a.ResourceRevision == b.ResourceRevision &&
		a.ReasonCode == b.ReasonCode && a.CompletedAt.Equal(b.CompletedAt)
}

const (
	criticalIntentInsertCols = `event_id, mutation_id, request_digest, actor_kind, actor_id, principal_kind, principal_id,
	org_id, team_id, cluster_id, action, resource_type, resource_id, expected_revision, occurred_at`
	criticalIntentCols = `event_id, mutation_id, request_digest, actor_kind, actor_id, principal_kind, principal_id,
	org_id, team_id, cluster_id, action, resource_type, resource_id, expected_revision::text, occurred_at`
)

// checkCriticalIDs проверяет идентификаторы запроса теми же правилами, что и запись: подставляет их в заведомо
// валидный intent и вызывает Validate (правила алфавита и длины живут только в пакете audit).
func checkCriticalIDs(orgID, eventID string) error {
	return audit.CriticalIntent{
		EventID: eventID, MutationID: "m", RequestDigest: "d", ActorKind: "k", ActorID: "a", OrgID: orgID,
		Action: "a", ResourceType: "t", ResourceID: "r", OccurredAt: time.Unix(1, 0),
	}.Validate()
}

func scanCriticalIntent(r interface{ Scan(...any) error }) (audit.CriticalIntent, error) {
	var (
		in       audit.CriticalIntent
		rev, occ string
	)
	if err := r.Scan(&in.EventID, &in.MutationID, &in.RequestDigest, &in.ActorKind, &in.ActorID, &in.PrincipalKind,
		&in.PrincipalID, &in.OrgID, &in.TeamID, &in.ClusterID, &in.Action, &in.ResourceType, &in.ResourceID, &rev, &occ); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return audit.CriticalIntent{}, audit.ErrCriticalNotFound
		}
		return audit.CriticalIntent{}, audit.ErrCriticalDurability
	}
	n, err := strconv.ParseUint(rev, 10, 64)
	t, ok := parseCritTime(occ)
	if err != nil || !ok {
		return audit.CriticalIntent{}, audit.ErrCriticalRecoveryRequired
	}
	in.ExpectedRevision, in.OccurredAt = n, t
	if in.Validate() != nil {
		return audit.CriticalIntent{}, audit.ErrCriticalRecoveryRequired
	}
	return in, nil
}

func scanCriticalOutcome(r interface{ Scan(...any) error }) (audit.CriticalOutcome, error) {
	var (
		o        audit.CriticalOutcome
		res      string
		rev, cmp string
	)
	if err := r.Scan(&o.EventID, &res, &rev, &o.ReasonCode, &cmp); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return audit.CriticalOutcome{}, audit.ErrCriticalNotFound
		}
		return audit.CriticalOutcome{}, audit.ErrCriticalDurability
	}
	n, err := strconv.ParseUint(rev, 10, 64)
	t, ok := parseCritTime(cmp)
	if err != nil || !ok {
		return audit.CriticalOutcome{}, audit.ErrCriticalRecoveryRequired
	}
	o.Result, o.ResourceRevision, o.CompletedAt = audit.CriticalResult(res), n, t
	if o.Validate() != nil {
		return audit.CriticalOutcome{}, audit.ErrCriticalRecoveryRequired
	}
	return o, nil
}

// AppendIntent реализует audit.CriticalRecorder.
func (r criticalRecorder) AppendIntent(ctx context.Context, in audit.CriticalIntent) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := in.Validate(); err != nil {
		return err
	}
	in.OccurredAt = in.OccurredAt.UTC().Round(0)
	tag, err := r.s.pool.Exec(ctx, `
		INSERT INTO critical_intents (`+criticalIntentInsertCols+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14::numeric, $15)
		ON CONFLICT (event_id) DO NOTHING`,
		in.EventID, in.MutationID, in.RequestDigest, in.ActorKind, in.ActorID, in.PrincipalKind, in.PrincipalID,
		in.OrgID, in.TeamID, in.ClusterID, in.Action, in.ResourceType, in.ResourceID,
		strconv.FormatUint(in.ExpectedRevision, 10), critTime(in.OccurredAt))
	if err != nil {
		return audit.ErrCriticalDurability
	}
	if tag.RowsAffected() == 1 {
		return nil
	}
	// Тот же EventID уже записан: идемпотентный повтор или конфликт.
	stored, err := scanCriticalIntent(r.s.pool.QueryRow(ctx, `SELECT `+criticalIntentCols+` FROM critical_intents WHERE event_id = $1`, in.EventID))
	if err != nil {
		if errors.Is(err, audit.ErrCriticalNotFound) {
			return audit.ErrCriticalDurability
		}
		return err
	}
	if sameIntent(stored, in) {
		return nil
	}
	return audit.ErrCriticalConflict
}

// AppendOutcome реализует audit.CriticalRecorder.
func (r criticalRecorder) AppendOutcome(ctx context.Context, out audit.CriticalOutcome) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := out.Validate(); err != nil {
		return err
	}
	out.CompletedAt = out.CompletedAt.UTC().Round(0)
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return audit.ErrCriticalDurability
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var one int
	if err := tx.QueryRow(ctx, `SELECT 1 FROM critical_intents WHERE event_id = $1 FOR SHARE`, out.EventID).Scan(&one); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return audit.ErrCriticalNotFound
		}
		return audit.ErrCriticalDurability
	}
	tag, err := tx.Exec(ctx, `
		INSERT INTO critical_outcomes (event_id, result, resource_revision, reason_code, completed_at)
		VALUES ($1, $2, $3::numeric, $4, $5)
		ON CONFLICT (event_id) DO NOTHING`,
		out.EventID, string(out.Result), strconv.FormatUint(out.ResourceRevision, 10), out.ReasonCode, critTime(out.CompletedAt))
	if err != nil {
		return audit.ErrCriticalDurability
	}
	if tag.RowsAffected() == 0 {
		stored, err := scanCriticalOutcome(tx.QueryRow(ctx,
			`SELECT event_id, result, resource_revision::text, reason_code, completed_at FROM critical_outcomes WHERE event_id = $1`, out.EventID))
		if err != nil {
			if errors.Is(err, audit.ErrCriticalNotFound) {
				return audit.ErrCriticalDurability
			}
			return err
		}
		if sameOutcome(stored, out) {
			return nil
		}
		return audit.ErrCriticalConflict
	}
	if err := tx.Commit(ctx); err != nil {
		return audit.ErrCriticalDurability
	}
	return nil
}

// GetOutcome реализует audit.CriticalRecorder.
func (r criticalRecorder) GetOutcome(ctx context.Context, orgID, eventID string) (audit.CriticalOutcome, error) {
	if err := ctx.Err(); err != nil {
		return audit.CriticalOutcome{}, err
	}
	if err := checkCriticalIDs(orgID, eventID); err != nil {
		return audit.CriticalOutcome{}, err
	}
	return scanCriticalOutcome(r.s.pool.QueryRow(ctx, `
		SELECT o.event_id, o.result, o.resource_revision::text, o.reason_code, o.completed_at
		FROM critical_outcomes o JOIN critical_intents i ON i.event_id = o.event_id
		WHERE o.event_id = $1 AND i.org_id = $2`, eventID, orgID))
}

// ListPending реализует audit.CriticalRecorder.
func (r criticalRecorder) ListPending(ctx context.Context, orgID string, limit int) ([]audit.CriticalIntent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := checkCriticalIDs(orgID, "e"); err != nil {
		return nil, err
	}
	switch {
	case limit <= 0:
		limit = audit.CriticalDefaultPending
	case limit > audit.CriticalMaxPending:
		limit = audit.CriticalMaxPending
	}
	rows, err := r.s.pool.Query(ctx, `
		SELECT `+criticalIntentCols+` FROM critical_intents i
		WHERE i.org_id = $1 AND NOT EXISTS (SELECT 1 FROM critical_outcomes o WHERE o.event_id = i.event_id)
		ORDER BY i.seq LIMIT $2`, orgID, limit)
	if err != nil {
		return nil, audit.ErrCriticalDurability
	}
	defer rows.Close()
	out := make([]audit.CriticalIntent, 0, 8)
	for rows.Next() {
		in, err := scanCriticalIntent(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, in)
	}
	if rows.Err() != nil {
		return nil, audit.ErrCriticalDurability
	}
	return out, nil
}

 // GetIntent implements audit.CriticalIntentReader. The organization predicate keeps
 // cross-tenant event identifiers indistinguishable from missing records.
func (r criticalRecorder) GetIntent(ctx context.Context, orgID, eventID string) (audit.CriticalIntent, error) {
	if err := ctx.Err(); err != nil {
		return audit.CriticalIntent{}, err
	}
	if err := checkCriticalIDs(orgID, eventID); err != nil {
		return audit.CriticalIntent{}, err
	}
	in, err := scanCriticalIntent(r.s.pool.QueryRow(ctx, `
		SELECT `+criticalIntentCols+` FROM critical_intents
		WHERE event_id = $1 AND org_id = $2`, eventID, orgID))
	if errors.Is(err, audit.ErrCriticalNotFound) {
		return audit.CriticalIntent{}, audit.ErrCriticalNotFound
	}
	return in, err
}
