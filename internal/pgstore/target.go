// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/target"
)

// targetBackend — PostgreSQL-реализация target.Backend (таблицы target_groups и target_snapshots, миграция 0017;
// ADR-0054 п.9, ADR-0055). Семантика совпадает с файловой (internal/store/filetarget): обе проходят targettest.Run.
//
//   - Переходы состояния выполняют только чистые функции домена (Created, ApplyUpdate, ApplyDeactivate,
//     CheckSnapshotPublishable) над строкой, заблокированной в той же транзакции; условный UPDATE по revision —
//     дополнительная защита, а не единственный механизм.
//   - PublishSnapshot берёт строку группы FOR SHARE, а Update/Deactivate — FOR UPDATE: публикация и изменение группы
//     взаимно исключаются, snapshot не может быть записан для уже устаревшей revision.
//   - Любой сбой БД (в том числе неподтверждённый COMMIT) — ErrUnavailable без текста драйвера: наружу не уходят DSN,
//     имена объектов и SQL. Ошибка COMMIT означает «исход неизвестен», вызывающий перечитывает состояние.
//   - Документ из БД проверяется (Validate) и сверяется с колонками (id, owner, state, revision): расхождение —
//     повреждение, ErrUnavailable, а не «нет такого».
//   - Backend не авторизует actor'а и не вычисляет ownership: Owner приходит из доверенного источника (Access).
type targetBackend struct{ s *Store }

var _ target.Backend = targetBackend{}

// TargetBackend возвращает PostgreSQL-реализацию target.Backend.
func (s *Store) TargetBackend() target.Backend { return targetBackend{s: s} }

// scopeKey — канонический ключ owner scope для индекса видимости. ID не содержат '|' (validID).
func scopeKey(o target.OwnerScope) string {
	if o.Kind == target.OwnerTeam {
		return "t|" + o.OrgID + "|" + o.TeamID
	}
	return "o|" + o.OrgID + "|"
}

func scopeKeys(scopes []target.OwnerScope) []string {
	out := make([]string, 0, len(scopes))
	for _, s := range scopes {
		out = append(out, scopeKey(s))
	}
	return out
}

func visibleKeys(g target.Group) []string {
	return scopeKeys(append([]target.OwnerScope{g.Owner}, g.Sharing.SharedWith...))
}

func ownerCols(o target.OwnerScope) (kind, org, team string) {
	if o.Kind == target.OwnerTeam {
		return "team", o.OrgID, o.TeamID
	}
	return "organization", o.OrgID, ""
}

// ownerMatches сверяет owner документа с колонками строки.
func ownerMatches(o target.OwnerScope, kind, org, team string) bool {
	k, od, t := ownerCols(o)
	return k == kind && od == org && t == team
}

func strictJSON(data []byte, v any) bool {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if dec.Decode(v) != nil {
		return false
	}
	var extra json.RawMessage
	return errors.Is(dec.Decode(&extra), io.EOF)
}

func decodeTargetGroup(doc []byte, id, kind, org, team, state string, revision int64) (target.Group, error) {
	var g target.Group
	if !strictJSON(doc, &g) || g.Validate() != nil {
		return target.Group{}, target.ErrUnavailable
	}
	if g.ID != id || g.Revision != uint64(revision) || string(g.State) != state || !ownerMatches(g.Owner, kind, org, team) {
		return target.Group{}, target.ErrUnavailable
	}
	return g.Canonical(), nil
}

// inTx выполняет fn в транзакции. Доменные ошибки возвращаются как есть (транзакция откатывается), всё
// остальное — ErrUnavailable.
func (b targetBackend) inTx(ctx context.Context, fn func(tx pgx.Tx) error) error {
	tx, err := b.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return target.ErrUnavailable
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if err := fn(tx); err != nil {
		var te *target.Error
		if errors.As(err, &te) {
			return err
		}
		return target.ErrUnavailable
	}
	if err := tx.Commit(ctx); err != nil {
		return target.ErrUnavailable
	}
	return nil
}

const targetGroupCols = `id, owner_kind, owner_org_id, owner_team_id, state, revision, doc`

type rowScanner interface{ Scan(dest ...any) error }

func targetGroupOrganizationID(ctx context.Context, tx pgx.Tx, id string) (string, error) {
	var organizationID string
	if err := tx.QueryRow(ctx, `SELECT owner_org_id FROM target_groups WHERE id=$1`, id).Scan(&organizationID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", target.ErrNotFound
		}
		return "", target.ErrUnavailable
	}
	return organizationID, nil
}

func scanTargetGroup(r rowScanner) (target.Group, error) {
	var (
		id, kind, org, team, state string
		revision                   int64
		doc                        []byte
	)
	if err := r.Scan(&id, &kind, &org, &team, &state, &revision, &doc); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return target.Group{}, target.ErrNotFound
		}
		return target.Group{}, target.ErrUnavailable
	}
	return decodeTargetGroup(doc, id, kind, org, team, state, revision)
}

// lockGroup читает и блокирует строку группы (mode — "FOR UPDATE" или "FOR SHARE").
func lockGroup(ctx context.Context, tx pgx.Tx, id, mode string) (target.Group, error) {
	return scanTargetGroup(tx.QueryRow(ctx, `SELECT `+targetGroupCols+` FROM target_groups WHERE id = $1 `+mode, id))
}

// CreateGroup реализует target.Backend.
func (b targetBackend) CreateGroup(ctx context.Context, in target.Group) (target.Group, error) {
	stored, err := in.Created()
	if err != nil {
		return target.Group{}, err
	}
	doc, err := json.Marshal(stored)
	if err != nil {
		return target.Group{}, target.ErrUnavailable
	}
	err = b.inTx(ctx, func(tx pgx.Tx) error {
		if err := lockOrganizationRevisionFence(ctx, tx, stored.Owner.OrgID, "FOR UPDATE"); err != nil {
			return target.ErrUnavailable
		}
		kind, org, team := ownerCols(stored.Owner)
		tag, err := tx.Exec(ctx, `
			INSERT INTO target_groups (id, owner_kind, owner_org_id, owner_team_id, state, revision, visible_to, doc)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8::jsonb)
			ON CONFLICT (id) DO NOTHING`,
			stored.ID, kind, org, team, string(stored.State), int64(stored.Revision), visibleKeys(stored), string(doc))
		if err != nil {
			return target.ErrUnavailable
		}
		if tag.RowsAffected() == 0 {
			return target.ErrAlreadyExists
		}
		return nil
	})
	if err != nil {
		return target.Group{}, err
	}
	return stored.Clone(), nil
}

// GetGroup реализует target.Backend.
func (b targetBackend) GetGroup(ctx context.Context, v target.Viewer, id string) (target.Group, error) {
	g, err := scanTargetGroup(b.s.pool.QueryRow(ctx,
		`SELECT `+targetGroupCols+` FROM target_groups WHERE id = $1 AND visible_to && $2::text[]`, id, scopeKeys(v.Scopes)))
	if err != nil {
		return target.Group{}, err
	}
	if !v.CanSee(g) {
		return target.Group{}, target.ErrNotFound
	}
	return g.Clone(), nil
}

func writeTargetGroup(ctx context.Context, tx pgx.Tx, expected uint64, next target.Group) error {
	doc, err := json.Marshal(next)
	if err != nil {
		return target.ErrUnavailable
	}
	tag, err := tx.Exec(ctx, `
		UPDATE target_groups SET state = $3, revision = $4, visible_to = $5, doc = $6::jsonb
		WHERE id = $1 AND revision = $2`,
		next.ID, int64(expected), string(next.State), int64(next.Revision), visibleKeys(next), string(doc))
	if err != nil {
		return target.ErrUnavailable
	}
	if tag.RowsAffected() != 1 {
		return target.ErrStaleRevision
	}
	return nil
}

// UpdateGroup реализует target.Backend.
func (b targetBackend) UpdateGroup(ctx context.Context, req target.UpdateGroupRequest) (target.Group, error) {
	var out target.Group
	err := b.inTx(ctx, func(tx pgx.Tx) error {
		orgID, err := targetGroupOrganizationID(ctx, tx, req.ID)
		if err != nil {
			return err
		}
		if err := lockOrganizationRevisionFence(ctx, tx, orgID, "FOR UPDATE"); err != nil {
			return target.ErrUnavailable
		}
		cur, err := lockGroup(ctx, tx, req.ID, "FOR UPDATE")
		if err != nil {
			return err
		}
		if cur.Owner.OrgID != orgID {
			return target.ErrStaleRevision
		}
		next, err := cur.ApplyUpdate(req)
		if err != nil {
			return err
		}
		if err := writeTargetGroup(ctx, tx, cur.Revision, next); err != nil {
			return err
		}
		out = next.Clone()
		return nil
	})
	if err != nil {
		return target.Group{}, err
	}
	return out, nil
}

// DeactivateGroup реализует target.Backend.
func (b targetBackend) DeactivateGroup(ctx context.Context, req target.DeactivateGroupRequest) (target.Group, error) {
	var out target.Group
	err := b.inTx(ctx, func(tx pgx.Tx) error {
		orgID, err := targetGroupOrganizationID(ctx, tx, req.ID)
		if err != nil {
			return err
		}
		if err := lockOrganizationRevisionFence(ctx, tx, orgID, "FOR UPDATE"); err != nil {
			return target.ErrUnavailable
		}
		cur, err := lockGroup(ctx, tx, req.ID, "FOR UPDATE")
		if err != nil {
			return err
		}
		if cur.Owner.OrgID != orgID {
			return target.ErrStaleRevision
		}
		next, err := cur.ApplyDeactivate(req)
		if err != nil {
			return err
		}
		if err := writeTargetGroup(ctx, tx, cur.Revision, next); err != nil {
			return err
		}
		out = next.Clone()
		return nil
	})
	if err != nil {
		return target.Group{}, err
	}
	return out, nil
}

// ListGroups реализует target.Backend: страница по ID (collation C), видимость и tombstone-фильтр — в SQL.
func (b targetBackend) ListGroups(ctx context.Context, v target.Viewer, opts target.ListOptions) (target.GroupPage, error) {
	if opts.Limit <= 0 {
		return target.GroupPage{}, &target.Error{Kind: target.KindInvalid, Reason: target.ReasonRequestInvalid, Field: "ListOptions.Limit"}
	}
	if len(v.Scopes) == 0 {
		return target.GroupPage{}, nil
	}
	rows, err := b.s.pool.Query(ctx, `
		SELECT `+targetGroupCols+` FROM target_groups
		WHERE visible_to && $1::text[] AND id > $2 AND ($3 OR state = 'active')
		ORDER BY id LIMIT $4`,
		scopeKeys(v.Scopes), opts.After, opts.IncludeDeactivated, opts.Limit+1)
	if err != nil {
		return target.GroupPage{}, target.ErrUnavailable
	}
	defer rows.Close()
	var page target.GroupPage
	for rows.Next() {
		g, err := scanTargetGroup(rows)
		if err != nil {
			return target.GroupPage{}, err
		}
		if !v.CanSee(g) {
			continue
		}
		if len(page.Groups) == opts.Limit {
			page.NextAfter = page.Groups[len(page.Groups)-1].ID
			break
		}
		page.Groups = append(page.Groups, g.Clone())
	}
	if rows.Err() != nil {
		return target.GroupPage{}, target.ErrUnavailable
	}
	return page, nil
}

// PublishSnapshot реализует target.Backend.
func (b targetBackend) PublishSnapshot(ctx context.Context, s target.TargetSnapshot) (target.TargetSnapshot, error) {
	canon := s.Clone()
	var out target.TargetSnapshot
	err := b.inTx(ctx, func(tx pgx.Tx) error {
		orgID, err := targetGroupOrganizationID(ctx, tx, s.GroupID)
		if err != nil {
			return err
		}
		if err := lockOrganizationRevisionFence(ctx, tx, orgID, "FOR SHARE"); err != nil {
			return target.ErrUnavailable
		}
		g, err := lockGroup(ctx, tx, s.GroupID, "FOR SHARE")
		if err != nil {
			return err
		}
		if g.Owner.OrgID != orgID {
			return target.ErrStaleRevision
		}
		if err := g.CheckSnapshotPublishable(s); err != nil {
			return err
		}
		doc, err := json.Marshal(canon)
		if err != nil {
			return target.ErrUnavailable
		}
		kind, org, team := ownerCols(canon.Owner)
		tag, err := tx.Exec(ctx, `
			INSERT INTO target_snapshots (id, group_id, group_revision, owner_kind, owner_org_id, owner_team_id, doc)
			VALUES ($1, $2, $3, $4, $5, $6, $7::jsonb)
			ON CONFLICT (id) DO NOTHING`,
			canon.ID, canon.GroupID, int64(canon.GroupRevision), kind, org, team, string(doc))
		if err != nil {
			return target.ErrUnavailable
		}
		if tag.RowsAffected() == 0 {
			return target.ErrAlreadyExists
		}
		out = canon.Clone()
		return nil
	})
	if err != nil {
		return target.TargetSnapshot{}, err
	}
	return out, nil
}

// GetSnapshot реализует target.Backend. Повреждённая строка — ErrUnavailable, чужой owner — как отсутствующий.
func (b targetBackend) GetSnapshot(ctx context.Context, v target.Viewer, id string) (target.TargetSnapshot, error) {
	var (
		gid, kind, org, team string
		rev                  int64
		doc                  []byte
	)
	err := b.s.pool.QueryRow(ctx,
		`SELECT group_id, group_revision, owner_kind, owner_org_id, owner_team_id, doc FROM target_snapshots WHERE id = $1`, id).
		Scan(&gid, &rev, &kind, &org, &team, &doc)
	if errors.Is(err, pgx.ErrNoRows) {
		return target.TargetSnapshot{}, target.ErrNotFound
	}
	if err != nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	var s target.TargetSnapshot
	if !strictJSON(doc, &s) || s.Validate() != nil || s.ID != id || s.GroupID != gid || s.GroupRevision != uint64(rev) ||
		!ownerMatches(s.Owner, kind, org, team) {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if !v.CanSeeOwner(s.Owner) {
		return target.TargetSnapshot{}, target.ErrNotFound
	}
	return s.Clone(), nil
}

// ResolveSnapshot is the process-worker read path for a committed Plan. It discovers the
// persisted owner, constrains it to this Store's tenant, then performs the ordinary Viewer-scoped
// read with exactly that owner. It never grants a cross-tenant or wildcard viewer.
func (s *Store) ResolveSnapshot(ctx context.Context, id string) (target.TargetSnapshot, error) {
	if s == nil || s.pool == nil || ctx.Err() != nil || id == "" || s.orgID == "" {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	var kind, org, team string
	err := s.pool.QueryRow(ctx, `SELECT owner_kind, owner_org_id, owner_team_id FROM target_snapshots WHERE id=$1`, id).
		Scan(&kind, &org, &team)
	if errors.Is(err, pgx.ErrNoRows) {
		return target.TargetSnapshot{}, target.ErrNotFound
	}
	if err != nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	if org != s.orgID {
		return target.TargetSnapshot{}, target.ErrNotFound
	}
	owner := target.OwnerScope{Kind: target.OwnerKind(kind), OrgID: org, TeamID: team}
	if owner.Validate() != nil {
		return target.TargetSnapshot{}, target.ErrUnavailable
	}
	return (targetBackend{s: s}).GetSnapshot(ctx, target.Viewer{Scopes: []target.OwnerScope{owner}}, id)
}
