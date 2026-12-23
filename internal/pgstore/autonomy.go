// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/autonomyrepo"
)

// AutonomyRepositories — PostgreSQL-реализация autonomy.PolicyRepository, ProfileRepository и BindingRepository
// (таблицы autonomy_heads и autonomy_revisions, миграция 0018). Семантика совпадает с файловой
// (internal/store/autonomyrepo): обе используют одни и те же правила и проходят один контрактный набор.
//
//   - Строка head — точка CAS и блокировки (FOR UPDATE); каждая revision — неизменяемая строка с документом.
//   - Update/Deactivate читают head под блокировкой, применяют общие правила к текущей версии и пишут head и новую
//     revision в одной транзакции; условный UPDATE по revision — дополнительная защита.
//   - Binding при create/update берёт head своего Profile FOR SHARE, а deactivate Profile — FOR UPDATE: ссылка на
//     Profile и его жизненный цикл проверяются атомарно.
//   - Любой сбой БД (в том числе неподтверждённый COMMIT) — ErrUnavailable без текста драйвера. Внутри транзакций
//     инфраструктурные сбои сразу превращаются в ErrUnavailable, всё остальное — доменные ошибки autonomy.
//   - Документ из БД проверяется (Validate) и сверяется с колонками (id, owner, revision, lifecycle): расхождение —
//     повреждение, ErrUnavailable, а не «нет такого».
type AutonomyRepositories struct{ s *Store }

var (
	_ autonomy.PolicyRepository  = (*AutonomyRepositories)(nil)
	_ autonomy.ProfileRepository = (*AutonomyRepositories)(nil)
	_ autonomy.BindingRepository = (*AutonomyRepositories)(nil)
)

// AutonomyRepositories возвращает PostgreSQL-репозитории Autonomy.
func (s *Store) AutonomyRepositories() *AutonomyRepositories { return &AutonomyRepositories{s: s} }

type autonomyKind string

const (
	kindPolicy  autonomyKind = "policy"
	kindProfile autonomyKind = "profile"
	kindBinding autonomyKind = "binding"
)

func autonomyOwnerCols(o autonomy.OwnerScope) (kind, org, team string) {
	return string(o.Kind), o.OrganizationID, o.TeamID
}

func autonomyInTx(ctx context.Context, s *Store, fn func(tx pgx.Tx) error) error {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return autonomy.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return autonomy.ErrUnavailable
	}
	return nil
}

// head — строка autonomy_heads.
type autonomyHead struct {
	revision  uint64
	lifecycle string
}

// loadHead читает head агрегата; lock — "", "FOR SHARE" или "FOR UPDATE".
func loadHead(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, kind autonomyKind, o autonomy.OwnerScope, id, lock string) (autonomyHead, error) {
	_, org, team := autonomyOwnerCols(o)
	var (
		rev int64
		lc  string
	)
	err := q.QueryRow(ctx, `
		SELECT revision, lifecycle FROM autonomy_heads
		WHERE kind = $1 AND owner_org_id = $2 AND owner_team_id = $3 AND id = $4 `+lock,
		string(kind), org, team, id).Scan(&rev, &lc)
	if errors.Is(err, pgx.ErrNoRows) {
		return autonomyHead{}, autonomy.ErrNotFound
	}
	if err != nil {
		return autonomyHead{}, autonomy.ErrUnavailable
	}
	return autonomyHead{revision: uint64(rev), lifecycle: lc}, nil
}

// decodeAutonomy разбирает документ и сверяет его с ключом и колонками.
func decodeAutonomy[T any](ops autonomyrepo.Ops[T], doc []byte, o autonomy.OwnerScope, id string, revision uint64, lifecycle string) (T, error) {
	var v T
	if !atomicfile.DecodeStrict(doc, &v) || ops.Validate(v) != nil ||
		ops.ID(v) != id || ops.Owner(v) != o || ops.Revision(v) != revision ||
		(lifecycle != "" && string(ops.Lifecycle(v)) != lifecycle) {
		var zero T
		return zero, autonomy.ErrUnavailable
	}
	return ops.Clone(v), nil
}

// loadCurrent читает текущую версию агрегата (head и документ его revision).
func loadCurrent[T any](ctx context.Context, tx pgx.Tx, ops autonomyrepo.Ops[T], kind autonomyKind, o autonomy.OwnerScope, id, lock string) (T, error) {
	var zero T
	h, err := loadHead(ctx, tx, kind, o, id, lock)
	if err != nil {
		return zero, err
	}
	return loadRevisionDoc(ctx, tx, ops, kind, o, id, h.revision, h.lifecycle)
}

func loadRevisionDoc[T any](ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, ops autonomyrepo.Ops[T], kind autonomyKind, o autonomy.OwnerScope, id string, rev uint64, lifecycle string) (T, error) {
	var zero T
	_, org, team := autonomyOwnerCols(o)
	var doc []byte
	err := q.QueryRow(ctx, `
		SELECT doc FROM autonomy_revisions
		WHERE kind = $1 AND owner_org_id = $2 AND owner_team_id = $3 AND id = $4 AND revision = $5`,
		string(kind), org, team, id, int64(rev)).Scan(&doc)
	if errors.Is(err, pgx.ErrNoRows) {
		if lifecycle != "" {
			return zero, autonomy.ErrUnavailable // head без документа своей revision — повреждение
		}
		return zero, autonomy.ErrNotFound
	}
	if err != nil {
		return zero, autonomy.ErrUnavailable
	}
	return decodeAutonomy(ops, doc, o, id, rev, lifecycle)
}

func insertRevision[T any](ctx context.Context, tx pgx.Tx, ops autonomyrepo.Ops[T], kind autonomyKind, v T) error {
	doc, err := json.Marshal(v)
	if err != nil {
		return autonomy.ErrUnavailable
	}
	_, org, team := autonomyOwnerCols(ops.Owner(v))
	if _, err := tx.Exec(ctx, `
		INSERT INTO autonomy_revisions (kind, owner_org_id, owner_team_id, id, revision, doc)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)`,
		string(kind), org, team, ops.ID(v), int64(ops.Revision(v)), string(doc)); err != nil {
		return autonomy.ErrUnavailable
	}
	return nil
}

// bindingProfile возвращает profile_id Binding'а для колонки head ("" для остальных видов).
func profileRefOf(v any) string {
	if b, ok := v.(autonomy.Binding); ok {
		return b.ProfileID
	}
	return ""
}

// checkBindingProfile блокирует head Profile FOR SHARE и проверяет ссылку (общие правила).
func checkBindingProfile(ctx context.Context, tx pgx.Tx, b autonomy.Binding) error {
	p, err := loadCurrent(ctx, tx, autonomyrepo.ProfileOps, kindProfile, b.Owner, b.ProfileID, "FOR SHARE")
	if err != nil {
		return err // нет Profile — ErrNotFound; повреждён — ErrUnavailable
	}
	return autonomyrepo.CheckBindingProfile(b, p)
}

func pgCreate[T any](ctx context.Context, s *Store, ops autonomyrepo.Ops[T], kind autonomyKind, v T) error {
	if err := ops.CheckCreate(v); err != nil {
		return err
	}
	return autonomyInTx(ctx, s, func(tx pgx.Tx) error {
		if err := lockOrganizationRevisionFence(ctx, tx, ops.Owner(v).OrganizationID, "FOR UPDATE"); err != nil {
			return autonomy.ErrUnavailable
		}
		if b, ok := any(v).(autonomy.Binding); ok {
			if err := checkBindingProfile(ctx, tx, b); err != nil {
				return err
			}
		}
		okind, org, team := autonomyOwnerCols(ops.Owner(v))
		tag, err := tx.Exec(ctx, `
			INSERT INTO autonomy_heads (kind, owner_kind, owner_org_id, owner_team_id, id, revision, lifecycle, profile_id)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
			ON CONFLICT (kind, owner_org_id, owner_team_id, id) DO NOTHING`,
			string(kind), okind, org, team, ops.ID(v), int64(ops.Revision(v)), string(ops.Lifecycle(v)), profileRefOf(v))
		if err != nil {
			return autonomy.ErrUnavailable
		}
		if tag.RowsAffected() == 0 {
			return autonomy.ErrConflict
		}
		return insertRevision(ctx, tx, ops, kind, v)
	})
}

func pgGet[T any](ctx context.Context, s *Store, ops autonomyrepo.Ops[T], kind autonomyKind, o autonomy.OwnerScope, id string) (T, error) {
	var out T
	err := autonomyInTx(ctx, s, func(tx pgx.Tx) error {
		v, err := loadCurrent(ctx, tx, ops, kind, o, id, "")
		out = v
		return err
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}

func pgGetRevision[T any](ctx context.Context, s *Store, ops autonomyrepo.Ops[T], kind autonomyKind, o autonomy.OwnerScope, id string, rev uint64) (T, error) {
	var zero T
	if rev == 0 || rev > 1<<62 {
		if ctx.Err() != nil {
			return zero, autonomy.ErrUnavailable
		}
		return zero, autonomy.ErrNotFound
	}
	v, err := loadRevisionDoc(ctx, s.pool, ops, kind, o, id, rev, "")
	if err != nil {
		return zero, err
	}
	return v, nil
}

// pgWrite применяет next к head под блокировкой: проверка (check) уже выполнена над cur, здесь — запись.
func pgWrite[T any](ctx context.Context, tx pgx.Tx, ops autonomyrepo.Ops[T], kind autonomyKind, expected uint64, next T) error {
	_, org, team := autonomyOwnerCols(ops.Owner(next))
	tag, err := tx.Exec(ctx, `
		UPDATE autonomy_heads SET revision = $5, lifecycle = $6, profile_id = $7
		WHERE kind = $1 AND owner_org_id = $2 AND owner_team_id = $3 AND id = $4 AND revision = $8`,
		string(kind), org, team, ops.ID(next), int64(ops.Revision(next)), string(ops.Lifecycle(next)), profileRefOf(next), int64(expected))
	if err != nil {
		return autonomy.ErrUnavailable
	}
	if tag.RowsAffected() != 1 {
		return autonomy.ErrConflict
	}
	return insertRevision(ctx, tx, ops, kind, next)
}

func pgUpdate[T any](ctx context.Context, s *Store, ops autonomyrepo.Ops[T], kind autonomyKind, o autonomy.OwnerScope, id string, expected uint64, next T) (T, error) {
	var out T
	err := autonomyInTx(ctx, s, func(tx pgx.Tx) error {
		if err := lockOrganizationRevisionFence(ctx, tx, o.OrganizationID, "FOR UPDATE"); err != nil {
			return autonomy.ErrUnavailable
		}
		cur, err := loadCurrent(ctx, tx, ops, kind, o, id, "FOR UPDATE")
		if err != nil {
			return err
		}
		if err := ops.CheckUpdate(cur, expected, next); err != nil {
			return err
		}
		if b, ok := any(next).(autonomy.Binding); ok {
			if err := checkBindingProfile(ctx, tx, b); err != nil {
				return err
			}
		}
		if err := pgWrite(ctx, tx, ops, kind, expected, next); err != nil {
			return err
		}
		out = ops.Clone(next)
		return nil
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}

func pgDeactivate[T any](ctx context.Context, s *Store, ops autonomyrepo.Ops[T], kind autonomyKind, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (T, error) {
	var out T
	err := autonomyInTx(ctx, s, func(tx pgx.Tx) error {
		if err := lockOrganizationRevisionFence(ctx, tx, o.OrganizationID, "FOR UPDATE"); err != nil {
			return autonomy.ErrUnavailable
		}
		cur, err := loadCurrent(ctx, tx, ops, kind, o, id, "FOR UPDATE")
		if err != nil {
			return err
		}
		next, err := ops.ApplyDeactivate(cur, expected, meta)
		if err != nil {
			return err
		}
		if err := pgWrite(ctx, tx, ops, kind, expected, next); err != nil {
			return err
		}
		out = ops.Clone(next)
		return nil
	})
	if err != nil {
		var zero T
		return zero, err
	}
	return out, nil
}

func pgList[T any](ctx context.Context, s *Store, ops autonomyrepo.Ops[T], kind autonomyKind, o autonomy.OwnerScope, includeDeactivated bool) ([]T, error) {
	_, org, team := autonomyOwnerCols(o)
	rows, err := s.pool.Query(ctx, `
		SELECT h.id, h.revision, h.lifecycle, r.doc
		FROM autonomy_heads h
		LEFT JOIN autonomy_revisions r ON r.kind = h.kind AND r.owner_org_id = h.owner_org_id
		     AND r.owner_team_id = h.owner_team_id AND r.id = h.id AND r.revision = h.revision
		WHERE h.kind = $1 AND h.owner_org_id = $2 AND h.owner_team_id = $3 AND ($4 OR h.lifecycle = 'active')
		ORDER BY h.id`, string(kind), org, team, includeDeactivated)
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	defer rows.Close()
	var out []T
	for rows.Next() {
		var (
			id, lc string
			rev    int64
			doc    []byte
		)
		if err := rows.Scan(&id, &rev, &lc, &doc); err != nil || doc == nil {
			return nil, autonomy.ErrUnavailable // head без документа своей revision — повреждение, а не «пусто»
		}
		v, err := decodeAutonomy(ops, doc, o, id, uint64(rev), lc)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if rows.Err() != nil {
		return nil, autonomy.ErrUnavailable
	}
	return out, nil
}

func pgListBounded[T any](ctx context.Context, s *Store, ops autonomyrepo.Ops[T], kind autonomyKind, o autonomy.OwnerScope, includeDeactivated bool, limit int) ([]T, bool, error) {
	if s == nil || s.pool == nil || o.Validate() != nil || limit < 1 || limit > 10000 {
		return nil, false, autonomy.ErrInvalid
	}
	_, org, team := autonomyOwnerCols(o)
	rows, err := s.pool.Query(ctx, `
		SELECT h.id, h.revision, h.lifecycle, r.doc
		FROM autonomy_heads h
		LEFT JOIN autonomy_revisions r ON r.kind = h.kind AND r.owner_org_id = h.owner_org_id
		     AND r.owner_team_id = h.owner_team_id AND r.id = h.id AND r.revision = h.revision
		WHERE h.kind = $1 AND h.owner_org_id = $2 AND h.owner_team_id = $3 AND ($4 OR h.lifecycle = 'active')
		ORDER BY h.id LIMIT $5`, string(kind), org, team, includeDeactivated, limit+1)
	if err != nil {
		return nil, false, autonomy.ErrUnavailable
	}
	defer rows.Close()
	out := make([]T, 0, min(limit, 64))
	for rows.Next() {
		if len(out) == limit {
			return nil, true, nil
		}
		var (
			id, lc string
			rev    int64
			doc    []byte
		)
		if err := rows.Scan(&id, &rev, &lc, &doc); err != nil || doc == nil {
			return nil, false, autonomy.ErrUnavailable
		}
		v, err := decodeAutonomy(ops, doc, o, id, uint64(rev), lc)
		if err != nil {
			return nil, false, err
		}
		out = append(out, v)
	}
	if rows.Err() != nil {
		return nil, false, autonomy.ErrUnavailable
	}
	return out, false, nil
}

// ---------- PolicyRepository ----------

// CreatePolicy реализует autonomy.PolicyRepository.
func (r *AutonomyRepositories) CreatePolicy(ctx context.Context, v autonomy.Policy) error {
	return pgCreate(ctx, r.s, autonomyrepo.PolicyOps, kindPolicy, v)
}

// GetPolicy реализует autonomy.PolicyRepository.
func (r *AutonomyRepositories) GetPolicy(ctx context.Context, o autonomy.OwnerScope, id string) (autonomy.Policy, error) {
	return pgGet(ctx, r.s, autonomyrepo.PolicyOps, kindPolicy, o, id)
}

// GetPolicyRevision реализует autonomy.PolicyRepository.
func (r *AutonomyRepositories) GetPolicyRevision(ctx context.Context, o autonomy.OwnerScope, id string, rev uint64) (autonomy.Policy, error) {
	return pgGetRevision(ctx, r.s, autonomyrepo.PolicyOps, kindPolicy, o, id, rev)
}

// UpdatePolicy реализует autonomy.PolicyRepository.
func (r *AutonomyRepositories) UpdatePolicy(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Policy) (autonomy.Policy, error) {
	return pgUpdate(ctx, r.s, autonomyrepo.PolicyOps, kindPolicy, o, id, expected, next)
}

// DeactivatePolicy реализует autonomy.PolicyRepository.
func (r *AutonomyRepositories) DeactivatePolicy(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Policy, error) {
	return pgDeactivate(ctx, r.s, autonomyrepo.PolicyOps, kindPolicy, o, id, expected, meta)
}

// ListPolicies возвращает текущие версии Policy owner'а, упорядоченные по ID.
func (r *AutonomyRepositories) ListPolicies(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Policy, error) {
	return pgList(ctx, r.s, autonomyrepo.PolicyOps, kindPolicy, o, includeDeactivated)
}

// ListPoliciesBounded reads at most limit+1 rows, returning more=true and no partial collection when the limit is exceeded.
func (r *AutonomyRepositories) ListPoliciesBounded(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool, limit int) ([]autonomy.Policy, bool, error) {
	return pgListBounded(ctx, r.s, autonomyrepo.PolicyOps, kindPolicy, o, includeDeactivated, limit)
}

// ---------- ProfileRepository ----------

// CreateProfile реализует autonomy.ProfileRepository.
func (r *AutonomyRepositories) CreateProfile(ctx context.Context, v autonomy.Profile) error {
	return pgCreate(ctx, r.s, autonomyrepo.ProfileOps, kindProfile, v)
}

// GetProfile реализует autonomy.ProfileRepository.
func (r *AutonomyRepositories) GetProfile(ctx context.Context, o autonomy.OwnerScope, id string) (autonomy.Profile, error) {
	return pgGet(ctx, r.s, autonomyrepo.ProfileOps, kindProfile, o, id)
}

// GetProfileRevision реализует autonomy.ProfileRepository.
func (r *AutonomyRepositories) GetProfileRevision(ctx context.Context, o autonomy.OwnerScope, id string, rev uint64) (autonomy.Profile, error) {
	return pgGetRevision(ctx, r.s, autonomyrepo.ProfileOps, kindProfile, o, id, rev)
}

// UpdateProfile реализует autonomy.ProfileRepository.
func (r *AutonomyRepositories) UpdateProfile(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Profile) (autonomy.Profile, error) {
	return pgUpdate(ctx, r.s, autonomyrepo.ProfileOps, kindProfile, o, id, expected, next)
}

// DeactivateProfile реализует autonomy.ProfileRepository.
func (r *AutonomyRepositories) DeactivateProfile(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Profile, error) {
	return pgDeactivate(ctx, r.s, autonomyrepo.ProfileOps, kindProfile, o, id, expected, meta)
}

// ListProfiles возвращает текущие версии Profile owner'а, упорядоченные по ID.
func (r *AutonomyRepositories) ListProfiles(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Profile, error) {
	return pgList(ctx, r.s, autonomyrepo.ProfileOps, kindProfile, o, includeDeactivated)
}

// ListProfilesBounded reads at most limit+1 rows, returning more=true and no partial collection when the limit is exceeded.
func (r *AutonomyRepositories) ListProfilesBounded(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool, limit int) ([]autonomy.Profile, bool, error) {
	return pgListBounded(ctx, r.s, autonomyrepo.ProfileOps, kindProfile, o, includeDeactivated, limit)
}

// ---------- BindingRepository ----------

// CreateBinding реализует autonomy.BindingRepository.
func (r *AutonomyRepositories) CreateBinding(ctx context.Context, v autonomy.Binding) error {
	return pgCreate(ctx, r.s, autonomyrepo.BindingOps, kindBinding, v)
}

// GetBinding реализует autonomy.BindingRepository.
func (r *AutonomyRepositories) GetBinding(ctx context.Context, o autonomy.OwnerScope, id string) (autonomy.Binding, error) {
	return pgGet(ctx, r.s, autonomyrepo.BindingOps, kindBinding, o, id)
}

// GetBindingRevision реализует autonomy.BindingRepository.
func (r *AutonomyRepositories) GetBindingRevision(ctx context.Context, o autonomy.OwnerScope, id string, rev uint64) (autonomy.Binding, error) {
	return pgGetRevision(ctx, r.s, autonomyrepo.BindingOps, kindBinding, o, id, rev)
}

// UpdateBinding реализует autonomy.BindingRepository.
func (r *AutonomyRepositories) UpdateBinding(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, next autonomy.Binding) (autonomy.Binding, error) {
	return pgUpdate(ctx, r.s, autonomyrepo.BindingOps, kindBinding, o, id, expected, next)
}

// DeactivateBinding реализует autonomy.BindingRepository.
func (r *AutonomyRepositories) DeactivateBinding(ctx context.Context, o autonomy.OwnerScope, id string, expected uint64, meta autonomy.MutationMeta) (autonomy.Binding, error) {
	return pgDeactivate(ctx, r.s, autonomyrepo.BindingOps, kindBinding, o, id, expected, meta)
}

// ListBindings возвращает текущие версии Binding owner'а, упорядоченные по ID.
func (r *AutonomyRepositories) ListBindings(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Binding, error) {
	return pgList(ctx, r.s, autonomyrepo.BindingOps, kindBinding, o, includeDeactivated)
}

// ListBindingsBounded reads at most limit+1 rows, returning more=true and no partial collection when the limit is exceeded.
func (r *AutonomyRepositories) ListBindingsBounded(ctx context.Context, o autonomy.OwnerScope, includeDeactivated bool, limit int) ([]autonomy.Binding, bool, error) {
	return pgListBounded(ctx, r.s, autonomyrepo.BindingOps, kindBinding, o, includeDeactivated, limit)
}
