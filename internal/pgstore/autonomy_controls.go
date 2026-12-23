// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
)

// Authoritative Kill Switch и rollout на PostgreSQL (ADR-0073 §4–5, контракт Phase 6 §10.10).
//
// Консистентность. Состояние живёт только в БД, общей для всех пользователей, веб-сессий и реплик; процессного
// кэша нет. Каждая запись и каждая проверка dispatch сначала берёт transaction-scoped advisory-блокировку точного
// канонического ключа scope — в том числе для scope, у которого строки ещё нет (SELECT FOR UPDATE по отсутствующей
// строке порядок не задаёт). Порядок захвата: deployment → Organization → Cluster → Action → rollout. Строка и её
// запись в неудаляемой истории пишутся в одной транзакции (head + history), ревизия растёт ровно на единицу.
//
// Линеаризация dispatch. GuardDispatchTx вызывается ВНУТРИ транзакции dispatch boundary (владелец — Lane D) до
// остальных классов блокировок и до fenced CAS Step marker; блокировки держатся до commit/rollback этой транзакции.
// Активация, получившая блокировку раньше, видна dispatch и запрещает его; dispatch, получивший её раньше, находится
// в порядке ДО активации и уже пересёк границу. Запрос, ушедший во внешний Kubernetes API, не отзывается.
//
// Ошибка, таймаут (в том числе lock_timeout), неподтверждённый commit и повреждённая строка — ErrUnavailable без
// текста драйвера. Схема активирована миграцией 0037_autonomy_controls; rollback отказывается удалять записанную историю.

// controlLockTimeout — предел ожидания блокировки scope; переменная только ради теста таймаута.
var controlLockTimeout = "10s"

// AutonomyControls — PostgreSQL-реализации хранилищ control-состояния.
type AutonomyControls struct {
	KillSwitches *KillSwitchRepository
	Rollouts     *RolloutRepository
	Reader       *ControlsObserver
}

// AutonomyControls возвращает репозитории Kill Switch и rollout поверх единственного пула Store.
func (s *Store) AutonomyControls() *AutonomyControls {
	return &AutonomyControls{
		KillSwitches: &KillSwitchRepository{s: s},
		Rollouts:     &RolloutRepository{s: s},
		Reader:       &ControlsObserver{s: s},
	}
}

// KillSwitchRepository реализует autonomy.KillSwitchStore.
type KillSwitchRepository struct{ s *Store }

// RolloutRepository реализует autonomy.RolloutStore.
type RolloutRepository struct{ s *Store }

// ControlsObserver реализует autonomy.ControlsReader.
type ControlsObserver struct{ s *Store }

var (
	_ autonomy.KillSwitchStore = (*KillSwitchRepository)(nil)
	_ autonomy.RolloutStore    = (*RolloutRepository)(nil)
	_ autonomy.ControlsReader  = (*ControlsObserver)(nil)
)

// lockTarget — одна advisory-блокировка: порядок захвата (rank, key) и 64-битный ключ.
type lockTarget struct {
	rank int
	key  string
}

// controlLockID выводит знаковый 64-битный ключ из domain-separated хэша канонического ключа. Коллизия приведёт
// лишь к лишней сериализации; обход невозможен: строка сверяется с каноническим ключом после захвата.
func controlLockID(key string) int64 {
	sum := sha256.Sum256([]byte("kubron/autonomy-control/v1\x00" + key))
	return int64(binary.BigEndian.Uint64(sum[:8]))
}

// beginControlTx настраивает транзакцию: ожидание блокировки ограничено, чтобы зависший конкурент приводил к
// запрету, а не к бесконечному ожиданию.
func setControlTimeouts(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `SELECT set_config('lock_timeout', $1, true)`, controlLockTimeout)
	return err
}

// lockControlScopes берёт advisory-блокировки в детерминированном порядке; одинаковые ключи — один раз.
func lockControlScopes(ctx context.Context, tx pgx.Tx, targets []lockTarget) error {
	sort.SliceStable(targets, func(i, j int) bool {
		if targets[i].rank != targets[j].rank {
			return targets[i].rank < targets[j].rank
		}
		return targets[i].key < targets[j].key
	})
	seen := map[int64]bool{}
	for _, t := range targets {
		id := controlLockID(t.key)
		if seen[id] {
			continue
		}
		seen[id] = true
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, id); err != nil {
			return autonomy.ErrUnavailable
		}
	}
	return nil
}

// controlErr сводит любую не доменную ошибку к ErrUnavailable.
func controlErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, autonomy.ErrConflict), errors.Is(err, autonomy.ErrNotFound), errors.Is(err, autonomy.ErrInvalid),
		errors.Is(err, autonomy.ErrKillSwitchActive), errors.Is(err, autonomy.ErrKillSwitchStale),
		errors.Is(err, autonomy.ErrControlsUnproven), errors.Is(err, autonomy.ErrRolloutDenied):
		return err
	default:
		return autonomy.ErrUnavailable
	}
}

func validControlDigest(value string) bool {
	if len(value) != len("sha256:")+64 || value[:len("sha256:")] != "sha256:" {
		return false
	}
	_, err := hex.DecodeString(value[len("sha256:"):])
	return err == nil
}

func controlsInTx(ctx context.Context, s *Store, fn func(tx pgx.Tx) error) error {
	if s == nil || s.pool == nil {
		return autonomy.ErrUnavailable
	}
	ctx, cancel := context.WithTimeout(ctx, opTimeout)
	defer cancel()
	err := autonomyInTx(ctx, s, func(tx pgx.Tx) error {
		if err := setControlTimeouts(ctx, tx); err != nil {
			return autonomy.ErrUnavailable
		}
		return controlErr(fn(tx))
	})
	return controlErr(err)
}

// ---- Kill Switch --------------------------------------------------------------------------------------------

const killSelect = `SELECT scope_kind, deployment_id, organization_id, cluster_id, action_id, action_version, active, revision,
	actor_kind, actor_id, reason_code, audit_event_id, updated_at FROM autonomy_kill_switches WHERE scope_key = $1`

const (
	killSelectShare  = killSelect + ` FOR SHARE`
	killSelectUpdate = killSelect + ` FOR UPDATE`
)

type rowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func scanKill(row pgx.Row, want autonomy.KillSwitchScope) (autonomy.KillSwitchRecord, error) {
	var (
		kind, dep, org, cluster, action, actorKind, actorID, reason, event string
		version, rev                                                       int64
		active                                                             bool
		at                                                                 time.Time
	)
	if err := row.Scan(&kind, &dep, &org, &cluster, &action, &version, &active, &rev, &actorKind, &actorID, &reason, &event, &at); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return autonomy.KillSwitchRecord{}, autonomy.ErrNotFound
		}
		return autonomy.KillSwitchRecord{}, autonomy.ErrUnavailable
	}
	rec := autonomy.KillSwitchRecord{
		Scope: autonomy.KillSwitchScope{Kind: autonomy.KillScopeKind(kind), DeploymentID: dep, OrganizationID: org,
			ClusterID: cluster, ActionID: action, ActionVersion: uint64(version)},
		Active: active, Revision: uint64(rev), Actor: autonomy.Actor{Kind: actorKind, ID: actorID},
		At: at.UTC(), ReasonCode: reason, AuditEventID: event,
	}
	// Строка обязана описывать ровно запрошенный scope: расхождение — повреждение, а не «нет записи».
	if version < 0 || rev < 0 || rec.Validate() != nil || rec.Scope != want {
		return autonomy.KillSwitchRecord{}, autonomy.ErrUnavailable
	}
	return rec, nil
}

func initialKill(scope autonomy.KillSwitchScope) autonomy.KillSwitchRecord {
	return autonomy.KillSwitchRecord{Scope: scope}
}

// readKillLocked читает состояние scope; вызывать только после захвата advisory-блокировки scope.
func readKillLocked(ctx context.Context, q rowQuerier, scope autonomy.KillSwitchScope, forUpdate bool) (autonomy.KillSwitchRecord, error) {
	query := killSelectShare
	if forUpdate {
		query = killSelectUpdate
	}
	rec, err := scanKill(q.QueryRow(ctx, query, scope.Key()), scope)
	if errors.Is(err, autonomy.ErrNotFound) {
		return initialKill(scope), nil // под блокировкой scope «нет строки» означает «ни разу не менялся»
	}
	return rec, err
}

// Apply реализует autonomy.KillSwitchStore.
func (r *KillSwitchRepository) Apply(ctx context.Context, cmd autonomy.KillSwitchCommand) (autonomy.KillSwitchRecord, error) {
	if err := cmd.Validate(); err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	var out autonomy.KillSwitchRecord
	err := controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		if err := lockControlScopes(ctx, tx, []lockTarget{{cmd.Scope.LockRank(), cmd.Scope.Key()}}); err != nil {
			return err
		}
		// Идемпотентность по EventID: повтор той же команды возвращает зафиксированную запись.
		var prevKey string
		var prevRev int64
		switch err := tx.QueryRow(ctx, `SELECT scope_key, revision FROM autonomy_kill_switch_history WHERE audit_event_id = $1`, cmd.EventID).Scan(&prevKey, &prevRev); {
		case err == nil:
			rec, err := historyKill(ctx, tx, cmd.Scope, uint64(prevRev))
			if err != nil {
				return err
			}
			if prevKey != cmd.Scope.Key() || rec.Active != cmd.Active || rec.Actor != cmd.Actor || rec.ReasonCode != cmd.ReasonCode {
				return autonomy.ErrConflict
			}
			out = rec
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return autonomy.ErrUnavailable
		}
		cur, err := readKillLocked(ctx, tx, cmd.Scope, true)
		if err != nil {
			return err
		}
		if cur.Revision != cmd.ExpectedRevision || cur.Active == cmd.Active {
			return autonomy.ErrConflict // устаревшая ревизия либо переход в то же состояние
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return autonomy.ErrUnavailable
		}
		next := cur.Revision + 1
		sc := cmd.Scope
		if cur.Revision == 0 {
			_, err = tx.Exec(ctx, `
				INSERT INTO autonomy_kill_switches (scope_key, scope_kind, deployment_id, organization_id, cluster_id, action_id,
					action_version, active, revision, actor_kind, actor_id, reason_code, audit_event_id, updated_at)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14)`,
				sc.Key(), string(sc.Kind), sc.DeploymentID, sc.OrganizationID, sc.ClusterID, sc.ActionID, int64(sc.ActionVersion),
				cmd.Active, int64(next), cmd.Actor.Kind, cmd.Actor.ID, cmd.ReasonCode, cmd.EventID, now)
		} else {
			_, err = tx.Exec(ctx, `
				UPDATE autonomy_kill_switches SET active = $2, revision = $3, actor_kind = $4, actor_id = $5,
					reason_code = $6, audit_event_id = $7, updated_at = $8
				WHERE scope_key = $1 AND revision = $9`,
				sc.Key(), cmd.Active, int64(next), cmd.Actor.Kind, cmd.Actor.ID, cmd.ReasonCode, cmd.EventID, now, int64(cur.Revision))
		}
		if err != nil {
			return autonomy.ErrUnavailable
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO autonomy_kill_switch_history (scope_key, revision, active, actor_kind, actor_id, reason_code, audit_event_id, recorded_at)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8)`,
			sc.Key(), int64(next), cmd.Active, cmd.Actor.Kind, cmd.Actor.ID, cmd.ReasonCode, cmd.EventID, now); err != nil {
			return autonomy.ErrUnavailable
		}
		out = autonomy.KillSwitchRecord{Scope: sc, Active: cmd.Active, Revision: next, Actor: cmd.Actor,
			At: now.UTC(), ReasonCode: cmd.ReasonCode, AuditEventID: cmd.EventID}
		return nil
	})
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	return out, nil
}

func historyKill(ctx context.Context, q rowQuerier, scope autonomy.KillSwitchScope, rev uint64) (autonomy.KillSwitchRecord, error) {
	var (
		active                         bool
		actorKind, actorID, reason, ev string
		at                             time.Time
	)
	err := q.QueryRow(ctx, `
		SELECT active, actor_kind, actor_id, reason_code, audit_event_id, recorded_at
		FROM autonomy_kill_switch_history WHERE scope_key = $1 AND revision = $2`, scope.Key(), int64(rev)).
		Scan(&active, &actorKind, &actorID, &reason, &ev, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return autonomy.KillSwitchRecord{}, autonomy.ErrNotFound
	}
	if err != nil {
		return autonomy.KillSwitchRecord{}, autonomy.ErrUnavailable
	}
	rec := autonomy.KillSwitchRecord{Scope: scope, Active: active, Revision: rev, Actor: autonomy.Actor{Kind: actorKind, ID: actorID},
		At: at.UTC(), ReasonCode: reason, AuditEventID: ev}
	if rec.Validate() != nil {
		return autonomy.KillSwitchRecord{}, autonomy.ErrUnavailable
	}
	return rec, nil
}

// Read реализует autonomy.KillSwitchStore: чтение под блокировкой scope (порядок относительно писателей определён).
func (r *KillSwitchRepository) Read(ctx context.Context, scope autonomy.KillSwitchScope) (autonomy.KillSwitchRecord, error) {
	if err := scope.Validate(); err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	var out autonomy.KillSwitchRecord
	err := controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		if err := lockControlScopes(ctx, tx, []lockTarget{{scope.LockRank(), scope.Key()}}); err != nil {
			return err
		}
		rec, err := readKillLocked(ctx, tx, scope, false)
		out = rec
		return err
	})
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	return out, nil
}

// ByEvent реализует autonomy.KillSwitchStore.
// ScopeByAuditEvent resolves the authoritative scope of a committed Kill Switch history row.
// The Critical Audit Organization filter prevents cross-tenant event probing.
func (r *KillSwitchRepository) ScopeByAuditEvent(ctx context.Context, eventID string) (autonomy.KillSwitchScope, error) {
	if r == nil || r.s == nil || r.s.pool == nil || !identity.ValidID(eventID) || ctx.Err() != nil {
		return autonomy.KillSwitchScope{}, autonomy.ErrInvalid
	}
	var scope autonomy.KillSwitchScope
	var kind string
	var version int64
	err := r.s.pool.QueryRow(ctx, `
		SELECT k.scope_kind, k.deployment_id, k.organization_id, k.cluster_id, k.action_id, k.action_version
		FROM autonomy_kill_switch_history h
		JOIN autonomy_kill_switches k ON k.scope_key = h.scope_key
		JOIN critical_intents i ON i.event_id = h.audit_event_id AND i.org_id = $1
		WHERE h.audit_event_id = $2`, r.s.orgID, eventID).Scan(
		&kind, &scope.DeploymentID, &scope.OrganizationID, &scope.ClusterID, &scope.ActionID, &version)
	if errors.Is(err, pgx.ErrNoRows) {
		return autonomy.KillSwitchScope{}, autonomy.ErrNotFound
	}
	if err != nil || version < 0 {
		return autonomy.KillSwitchScope{}, autonomy.ErrUnavailable
	}
	scope.Kind = autonomy.KillScopeKind(kind)
	scope.ActionVersion = uint64(version)
	if scope.OrganizationID != "" && scope.OrganizationID != r.s.orgID {
		return autonomy.KillSwitchScope{}, autonomy.ErrUnavailable
	}
	if scope.Validate() != nil {
		return autonomy.KillSwitchScope{}, autonomy.ErrUnavailable
	}
	return scope, nil
}

func (r *KillSwitchRepository) ByEvent(ctx context.Context, scope autonomy.KillSwitchScope, eventID string) (autonomy.KillSwitchRecord, error) {
	if err := scope.Validate(); err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	var out autonomy.KillSwitchRecord
	err := controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		var rev int64
		err := tx.QueryRow(ctx, `SELECT revision FROM autonomy_kill_switch_history WHERE scope_key = $1 AND audit_event_id = $2`,
			scope.Key(), eventID).Scan(&rev)
		if errors.Is(err, pgx.ErrNoRows) {
			return autonomy.ErrNotFound
		}
		if err != nil {
			return autonomy.ErrUnavailable
		}
		out, err = historyKill(ctx, tx, scope, uint64(rev))
		return err
	})
	if err != nil {
		return autonomy.KillSwitchRecord{}, err
	}
	return out, nil
}

// History реализует autonomy.KillSwitchStore.
func (r *KillSwitchRepository) History(ctx context.Context, scope autonomy.KillSwitchScope, after uint64, limit int) ([]autonomy.KillSwitchRecord, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 500 {
		return nil, autonomy.ErrInvalid
	}
	var out []autonomy.KillSwitchRecord
	err := controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT revision FROM autonomy_kill_switch_history
			WHERE scope_key = $1 AND revision > $2 ORDER BY revision LIMIT $3`, scope.Key(), int64(after), limit)
		if err != nil {
			return autonomy.ErrUnavailable
		}
		var revs []int64
		for rows.Next() {
			var v int64
			if rows.Scan(&v) != nil {
				rows.Close()
				return autonomy.ErrUnavailable
			}
			revs = append(revs, v)
		}
		rows.Close()
		if rows.Err() != nil {
			return autonomy.ErrUnavailable
		}
		for _, v := range revs {
			rec, err := historyKill(ctx, tx, scope, uint64(v))
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ---- Rollout ------------------------------------------------------------------------------------------------

type rolloutDoc struct {
	Stage           string      `json:"stage"`
	Actions         []actionDoc `json:"actions"`
	Targets         []targetDoc `json:"targets"`
	ProfileID       string      `json:"profile_id"`
	ProfileRevision uint64      `json:"profile_revision"`
	MaxFailedSteps  uint32      `json:"max_failed_steps"`
	MaxUnknown      uint32      `json:"max_unknown_outcomes"`
	WindowSeconds   uint32      `json:"window_seconds"`
}

type actionDoc struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}

type targetDoc struct {
	ClusterID   string `json:"cluster_id"`
	APIGroup    string `json:"api_group"`
	APIVersion  string `json:"api_version"`
	Kind        string `json:"kind"`
	APIResource string `json:"api_resource"`
	Namespace   string `json:"namespace"`
	Name        string `json:"name"`
	UID         string `json:"uid"`
}

func encodeRollout(c autonomy.RolloutConfig) rolloutDoc {
	d := rolloutDoc{Stage: string(c.Stage), Actions: []actionDoc{}, Targets: []targetDoc{}, ProfileID: c.Basis.ProfileID,
		ProfileRevision: c.Basis.ProfileRevision, MaxFailedSteps: c.Stop.MaxFailedSteps, MaxUnknown: c.Stop.MaxUnknownOutcomes,
		WindowSeconds: c.Stop.WindowSeconds}
	for _, a := range c.Actions {
		d.Actions = append(d.Actions, actionDoc{ID: a.ID, Version: a.Version})
	}
	for _, t := range c.Targets {
		d.Targets = append(d.Targets, targetDoc{ClusterID: t.ClusterID, APIGroup: t.APIGroup, APIVersion: t.APIVersion, Kind: t.Kind, APIResource: t.APIResource, Namespace: t.Namespace, Name: t.Name, UID: t.UID})
	}
	return d
}

func decodeRollout(raw []byte, scope autonomy.RolloutScope) (autonomy.RolloutConfig, bool) {
	var d rolloutDoc
	if !atomicfile.DecodeStrict(raw, &d) {
		return autonomy.RolloutConfig{}, false
	}
	c := autonomy.RolloutConfig{Scope: scope, Stage: autonomy.RolloutStage(d.Stage),
		Basis: autonomy.Basis{ProfileID: d.ProfileID, ProfileRevision: d.ProfileRevision},
		Stop:  autonomy.StopCriteria{MaxFailedSteps: d.MaxFailedSteps, MaxUnknownOutcomes: d.MaxUnknown, WindowSeconds: d.WindowSeconds}}
	if len(d.Actions) > 0 {
		c.Actions = make([]autonomy.ActionRef, 0, len(d.Actions))
	}
	if len(d.Targets) > 0 {
		c.Targets = make([]autonomy.TargetRef, 0, len(d.Targets))
	}
	for _, a := range d.Actions {
		c.Actions = append(c.Actions, autonomy.ActionRef{ID: a.ID, Version: a.Version})
	}
	for _, t := range d.Targets {
		c.Targets = append(c.Targets, autonomy.TargetRef{ClusterID: t.ClusterID, APIGroup: t.APIGroup, APIVersion: t.APIVersion, Kind: t.Kind, APIResource: t.APIResource, Namespace: t.Namespace, Name: t.Name, UID: t.UID})
	}
	return c, true
}

func marshalRollout(c autonomy.RolloutConfig) ([]byte, error) {
	b, err := json.Marshal(encodeRollout(c))
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	return b, nil
}

func initialRollout(scope autonomy.RolloutScope) autonomy.RolloutRecord {
	return autonomy.RolloutRecord{Config: autonomy.RolloutConfig{Scope: scope}}
}

const rolloutSelect = `SELECT deployment_id, organization_id, cluster_id, stage, config, revision, actor_kind, actor_id, reason_code,
	audit_event_id, updated_at FROM autonomy_rollouts WHERE scope_key = $1`

const (
	rolloutSelectShare  = rolloutSelect + ` FOR SHARE`
	rolloutSelectUpdate = rolloutSelect + ` FOR UPDATE`
)

func readRolloutLocked(ctx context.Context, q rowQuerier, scope autonomy.RolloutScope, forUpdate bool) (autonomy.RolloutRecord, error) {
	query := rolloutSelectShare
	if forUpdate {
		query = rolloutSelectUpdate
	}
	var (
		dep, org, cluster, stage, actorKind, actorID, reason, ev string
		raw                                                      []byte
		rev                                                      int64
		at                                                       time.Time
	)
	err := q.QueryRow(ctx, query, scope.Key()).
		Scan(&dep, &org, &cluster, &stage, &raw, &rev, &actorKind, &actorID, &reason, &ev, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return initialRollout(scope), nil
	}
	if err != nil {
		return autonomy.RolloutRecord{}, autonomy.ErrUnavailable
	}
	cfg, ok := decodeRollout(raw, scope)
	rec := autonomy.RolloutRecord{Config: cfg, Revision: uint64(rev), Actor: autonomy.Actor{Kind: actorKind, ID: actorID},
		At: at.UTC(), ReasonCode: reason, AuditEventID: ev}
	if !ok || rev < 0 || dep != scope.DeploymentID || org != scope.OrganizationID || cluster != scope.ClusterID ||
		string(cfg.Stage) != stage || rec.Validate() != nil {
		return autonomy.RolloutRecord{}, autonomy.ErrUnavailable
	}
	return rec, nil
}

func historyRollout(ctx context.Context, q rowQuerier, scope autonomy.RolloutScope, rev uint64) (autonomy.RolloutRecord, error) {
	var (
		stage, actorKind, actorID, reason, ev string
		raw                                   []byte
		at                                    time.Time
	)
	err := q.QueryRow(ctx, `
		SELECT stage, config, actor_kind, actor_id, reason_code, audit_event_id, recorded_at
		FROM autonomy_rollout_history WHERE scope_key = $1 AND revision = $2`, scope.Key(), int64(rev)).
		Scan(&stage, &raw, &actorKind, &actorID, &reason, &ev, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return autonomy.RolloutRecord{}, autonomy.ErrNotFound
	}
	if err != nil {
		return autonomy.RolloutRecord{}, autonomy.ErrUnavailable
	}
	cfg, ok := decodeRollout(raw, scope)
	rec := autonomy.RolloutRecord{Config: cfg, Revision: rev, Actor: autonomy.Actor{Kind: actorKind, ID: actorID},
		At: at.UTC(), ReasonCode: reason, AuditEventID: ev}
	if !ok || string(cfg.Stage) != stage || rec.Validate() != nil {
		return autonomy.RolloutRecord{}, autonomy.ErrUnavailable
	}
	return rec, nil
}

// Apply реализует autonomy.RolloutStore.
func (r *RolloutRepository) Apply(ctx context.Context, cmd autonomy.RolloutCommand) (autonomy.RolloutRecord, error) {
	if err := cmd.Validate(); err != nil {
		return autonomy.RolloutRecord{}, err
	}
	cmd.Config = cmd.Config.Canonical()
	doc, err := marshalRollout(cmd.Config)
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	scope := cmd.Config.Scope
	var out autonomy.RolloutRecord
	err = controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		if err := lockControlScopes(ctx, tx, []lockTarget{{4, scope.Key()}}); err != nil {
			return err
		}
		var prevRev int64
		switch err := tx.QueryRow(ctx, `SELECT revision FROM autonomy_rollout_history WHERE scope_key = $1 AND audit_event_id = $2`,
			scope.Key(), cmd.EventID).Scan(&prevRev); {
		case err == nil:
			rec, err := historyRollout(ctx, tx, scope, uint64(prevRev))
			if err != nil {
				return err
			}
			if !sameRolloutConfig(rec.Config, cmd.Config) || rec.Actor != cmd.Actor || rec.ReasonCode != cmd.ReasonCode {
				return autonomy.ErrConflict
			}
			out = rec
			return nil
		case !errors.Is(err, pgx.ErrNoRows):
			return autonomy.ErrUnavailable
		}
		var taken int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM autonomy_rollout_history WHERE audit_event_id = $1`, cmd.EventID).Scan(&taken); err != nil || taken != 0 {
			if err != nil {
				return autonomy.ErrUnavailable
			}
			return autonomy.ErrConflict
		}
		cur, err := readRolloutLocked(ctx, tx, scope, true)
		if err != nil {
			return err
		}
		if cur.Revision != cmd.ExpectedRevision || (cur.Revision > 0 && sameRolloutConfig(cur.Config, cmd.Config)) {
			return autonomy.ErrConflict
		}
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return autonomy.ErrUnavailable
		}
		next := cur.Revision + 1
		if cur.Revision == 0 {
			_, err = tx.Exec(ctx, `
				INSERT INTO autonomy_rollouts (scope_key, deployment_id, organization_id, cluster_id, stage, config, revision,
					actor_kind, actor_id, reason_code, audit_event_id, updated_at)
				VALUES ($1,$2,$3,$4,$5,$6::jsonb,$7,$8,$9,$10,$11,$12)`,
				scope.Key(), scope.DeploymentID, scope.OrganizationID, scope.ClusterID, string(cmd.Config.Stage), string(doc),
				int64(next), cmd.Actor.Kind, cmd.Actor.ID, cmd.ReasonCode, cmd.EventID, now)
		} else {
			_, err = tx.Exec(ctx, `
				UPDATE autonomy_rollouts SET stage = $2, config = $3::jsonb, revision = $4, actor_kind = $5, actor_id = $6,
					reason_code = $7, audit_event_id = $8, updated_at = $9
				WHERE scope_key = $1 AND revision = $10`,
				scope.Key(), string(cmd.Config.Stage), string(doc), int64(next), cmd.Actor.Kind, cmd.Actor.ID, cmd.ReasonCode,
				cmd.EventID, now, int64(cur.Revision))
		}
		if err != nil {
			return autonomy.ErrUnavailable
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO autonomy_rollout_history (scope_key, revision, stage, config, actor_kind, actor_id, reason_code, audit_event_id, recorded_at)
			VALUES ($1,$2,$3,$4::jsonb,$5,$6,$7,$8,$9)`,
			scope.Key(), int64(next), string(cmd.Config.Stage), string(doc), cmd.Actor.Kind, cmd.Actor.ID, cmd.ReasonCode, cmd.EventID, now); err != nil {
			return autonomy.ErrUnavailable
		}
		out = autonomy.RolloutRecord{Config: cmd.Config, Revision: next, Actor: cmd.Actor, At: now.UTC(), ReasonCode: cmd.ReasonCode, AuditEventID: cmd.EventID}
		return nil
	})
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	return out, nil
}

func sameRolloutConfig(a, b autonomy.RolloutConfig) bool {
	x, err1 := json.Marshal(encodeRollout(a.Canonical()))
	y, err2 := json.Marshal(encodeRollout(b.Canonical()))
	return err1 == nil && err2 == nil && a.Scope == b.Scope && string(x) == string(y)
}

// Read реализует autonomy.RolloutStore.
func (r *RolloutRepository) Read(ctx context.Context, scope autonomy.RolloutScope) (autonomy.RolloutRecord, error) {
	if err := scope.Validate(); err != nil {
		return autonomy.RolloutRecord{}, err
	}
	var out autonomy.RolloutRecord
	err := controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		if err := lockControlScopes(ctx, tx, []lockTarget{{4, scope.Key()}}); err != nil {
			return err
		}
		rec, err := readRolloutLocked(ctx, tx, scope, false)
		out = rec
		return err
	})
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	return out, nil
}

// StopState reads the durable monotonic StopCriteria latch for the exact current rollout
// revision. It takes the rollout advisory lock so the returned config revision and stop row
// are observed consistently with terminal outcome writers and dispatch admission.
func (r *RolloutRepository) StopState(ctx context.Context, scope autonomy.RolloutScope, revision uint64) (autonomy.RolloutStopState, error) {
	if r == nil || r.s == nil || scope.Validate() != nil || revision == 0 || revision > uint64(^uint64(0)>>1) {
		return autonomy.RolloutStopState{}, autonomy.ErrInvalid
	}
	var out autonomy.RolloutStopState
	err := controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		if err := lockControlScopes(ctx, tx, []lockTarget{{4, scope.Key()}}); err != nil {
			return err
		}
		record, err := readRolloutLocked(ctx, tx, scope, false)
		if err != nil {
			return err
		}
		if record.Revision != revision || record.Config.Validate() != nil {
			return autonomy.ErrConflict
		}
		out = autonomy.RolloutStopState{Scope: scope, RolloutRevision: revision}
		var stopped bool
		var reason string
		var failed, unknown int64
		var at time.Time
		err = tx.QueryRow(ctx, `SELECT stopped,reason_code,failed_steps,unknown_outcomes,stopped_at
			FROM autonomy_rollout_stop_state WHERE scope_key=$1 AND rollout_revision=$2`, scope.Key(), int64(revision)).
			Scan(&stopped, &reason, &failed, &unknown, &at)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil || failed < 0 || unknown < 0 || stopped && (reason == "" || at.IsZero()) || !stopped && (reason != "" || !at.IsZero()) {
			return autonomy.ErrUnavailable
		}
		out.Stopped, out.ReasonCode, out.FailedSteps, out.UnknownOutcomes, out.At = stopped, reason, uint64(failed), uint64(unknown), at.UTC()
		return nil
	})
	if err != nil {
		return autonomy.RolloutStopState{}, err
	}
	return out, nil
}

// ByEvent реализует autonomy.RolloutStore.
func (r *RolloutRepository) ByEvent(ctx context.Context, scope autonomy.RolloutScope, eventID string) (autonomy.RolloutRecord, error) {
	if err := scope.Validate(); err != nil {
		return autonomy.RolloutRecord{}, err
	}
	var out autonomy.RolloutRecord
	err := controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		var rev int64
		err := tx.QueryRow(ctx, `SELECT revision FROM autonomy_rollout_history WHERE scope_key = $1 AND audit_event_id = $2`,
			scope.Key(), eventID).Scan(&rev)
		if errors.Is(err, pgx.ErrNoRows) {
			return autonomy.ErrNotFound
		}
		if err != nil {
			return autonomy.ErrUnavailable
		}
		out, err = historyRollout(ctx, tx, scope, uint64(rev))
		return err
	})
	if err != nil {
		return autonomy.RolloutRecord{}, err
	}
	return out, nil
}

// History реализует autonomy.RolloutStore.
func (r *RolloutRepository) History(ctx context.Context, scope autonomy.RolloutScope, after uint64, limit int) ([]autonomy.RolloutRecord, error) {
	if err := scope.Validate(); err != nil {
		return nil, err
	}
	if limit < 1 || limit > 500 {
		return nil, autonomy.ErrInvalid
	}
	var out []autonomy.RolloutRecord
	err := controlsInTx(ctx, r.s, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `SELECT revision FROM autonomy_rollout_history WHERE scope_key = $1 AND revision > $2 ORDER BY revision LIMIT $3`,
			scope.Key(), int64(after), limit)
		if err != nil {
			return autonomy.ErrUnavailable
		}
		var revs []int64
		for rows.Next() {
			var v int64
			if rows.Scan(&v) != nil {
				rows.Close()
				return autonomy.ErrUnavailable
			}
			revs = append(revs, v)
		}
		rows.Close()
		if rows.Err() != nil {
			return autonomy.ErrUnavailable
		}
		for _, v := range revs {
			rec, err := historyRollout(ctx, tx, scope, uint64(v))
			if err != nil {
				return err
			}
			out = append(out, rec)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

// ---- Чтение для dispatch ------------------------------------------------------------------------------------

// observeControlsTx берёт блокировки всех scope (Kill Switch и rollout) в каноническом порядке и читает снимок.
// Вызывать внутри транзакции; блокировки держатся до её завершения.
func observeControlsTx(ctx context.Context, tx pgx.Tx, scopes []autonomy.KillSwitchScope, rollout autonomy.RolloutScope) (autonomy.ControlsSnapshot, error) {
	targets := make([]lockTarget, 0, len(scopes)+1)
	for _, sc := range scopes {
		if sc.Validate() != nil {
			return autonomy.ControlsSnapshot{}, autonomy.ErrControlsUnproven
		}
		targets = append(targets, lockTarget{sc.LockRank(), sc.Key()})
	}
	if rollout.Validate() != nil {
		return autonomy.ControlsSnapshot{}, autonomy.ErrControlsUnproven
	}
	targets = append(targets, lockTarget{4, rollout.Key()})
	if err := lockControlScopes(ctx, tx, targets); err != nil {
		return autonomy.ControlsSnapshot{}, err
	}
	snap := autonomy.ControlsSnapshot{Switches: make([]autonomy.KillSwitchRecord, 0, len(scopes))}
	for _, sc := range scopes {
		rec, err := readKillLocked(ctx, tx, sc, false)
		if err != nil {
			return autonomy.ControlsSnapshot{}, err
		}
		snap.Switches = append(snap.Switches, rec)
	}
	ro, err := readRolloutLocked(ctx, tx, rollout, false)
	if err != nil {
		return autonomy.ControlsSnapshot{}, err
	}
	snap.Rollout = ro
	return snap, nil
}

// Observe реализует autonomy.ControlsReader (preflight в собственной короткой транзакции). Это НЕ линеаризация
// dispatch: после commit блокировки отпускаются. Граница dispatch обязана вызвать GuardDispatchTx в своей транзакции.
func (o *ControlsObserver) Observe(ctx context.Context, scopes []autonomy.KillSwitchScope, rollout autonomy.RolloutScope) (autonomy.ControlsSnapshot, error) {
	var out autonomy.ControlsSnapshot
	err := controlsInTx(ctx, o.s, func(tx pgx.Tx) error {
		snap, err := observeControlsTx(ctx, tx, scopes, rollout)
		out = snap
		return err
	})
	if err != nil {
		return autonomy.ControlsSnapshot{}, err
	}
	return out, nil
}

// LockRolloutOutcomeTx сериализует durable terminal outcome с dispatch admission
// для одного rollout scope. Вызывающий владеет tx; метод не читает/evaluates Kill
// Switch, не открывает транзакцию и не запрещает запись outcome при активном switch.
// Вызывать до любых Run/Step/Attempt row locks, соблюдая общий advisory lock order.
func LockRolloutOutcomeTx(ctx context.Context, tx pgx.Tx, scope autonomy.RolloutScope) error {
	if tx == nil || scope.Validate() != nil {
		return autonomy.ErrInvalid
	}
	if err := lockControlScopes(ctx, tx, []lockTarget{{rank: 4, key: scope.Key()}}); err != nil {
		return controlErr(err)
	}
	return nil
}

// RecordRolloutStepOutcomeTx records one terminal Step (not an Attempt) and updates
// the durable stop state. The caller must first call LockRolloutOutcomeTx in this
// same transaction, before acquiring Run/Step/Attempt row locks, then commit this
// record with the terminal Step outcome. This method deliberately does not acquire
// the advisory lock itself, because doing so after row locks would invert lock order.
// Duplicate Step versions are idempotent; conflicting or stale versions fail closed.
func RecordRolloutStepOutcomeTx(ctx context.Context, tx pgx.Tx, scope autonomy.RolloutScope,
	expectedRevision, stepVersion uint64, runID, stepID, planDigest string, outcome autonomy.RolloutTerminalOutcome) (autonomy.RolloutStopState, error) {
	if tx == nil || scope.Validate() != nil || expectedRevision == 0 || stepVersion == 0 ||
		expectedRevision > uint64(^uint64(0)>>1) || stepVersion > uint64(^uint64(0)>>1) || !identity.ValidID(runID) ||
		!identity.ValidID(stepID) || !validControlDigest(planDigest) ||
		(outcome != autonomy.RolloutStepFailed && outcome != autonomy.RolloutStepUnknown && outcome != autonomy.RolloutStepResolved) {
		return autonomy.RolloutStopState{}, autonomy.ErrInvalid
	}
	record, err := readRolloutLocked(ctx, tx, scope, false)
	if err != nil {
		return autonomy.RolloutStopState{}, err
	}
	if record.Revision != expectedRevision || record.Config.Stage == autonomy.RolloutObserveOnly || record.Config.Validate() != nil {
		return autonomy.RolloutStopState{}, autonomy.ErrControlsUnproven
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return autonomy.RolloutStopState{}, autonomy.ErrUnavailable
	}
	var priorRun, priorDigest string
	var priorVersion, runCount, digestCount int64
	priorErr := tx.QueryRow(ctx, `SELECT COALESCE(min(run_id),''),COALESCE(min(plan_digest),''),COALESCE(max(outcome_version),0),
		count(DISTINCT run_id),count(DISTINCT plan_digest) FROM autonomy_rollout_step_outcomes
		WHERE scope_key=$1 AND rollout_revision=$2 AND step_id=$3`,
		scope.Key(), int64(expectedRevision), stepID).Scan(&priorRun, &priorDigest, &priorVersion, &runCount, &digestCount)
	if priorErr != nil {
		return autonomy.RolloutStopState{}, autonomy.ErrUnavailable
	}
	if priorVersion > 0 && (runCount != 1 || digestCount != 1 || priorRun != runID || priorDigest != planDigest || int64(stepVersion) < priorVersion) {
		return autonomy.RolloutStopState{}, autonomy.ErrConflict
	}
	var inserted string
	err = tx.QueryRow(ctx, `INSERT INTO autonomy_rollout_step_outcomes(scope_key,rollout_revision,run_id,step_id,outcome_version,plan_digest,outcome,recorded_at)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(scope_key,rollout_revision,step_id,outcome_version) DO NOTHING RETURNING step_id`,
		scope.Key(), int64(expectedRevision), runID, stepID, int64(stepVersion), planDigest, string(outcome), now).Scan(&inserted)
	if errors.Is(err, pgx.ErrNoRows) {
		var oldRun, oldDigest, oldOutcome string
		if err := tx.QueryRow(ctx, `SELECT run_id,plan_digest,outcome FROM autonomy_rollout_step_outcomes WHERE scope_key=$1 AND rollout_revision=$2 AND step_id=$3 AND outcome_version=$4`,
			scope.Key(), int64(expectedRevision), stepID, int64(stepVersion)).Scan(&oldRun, &oldDigest, &oldOutcome); err != nil {
			return autonomy.RolloutStopState{}, autonomy.ErrUnavailable
		}
		if oldRun != runID || oldDigest != planDigest || oldOutcome != string(outcome) {
			return autonomy.RolloutStopState{}, autonomy.ErrConflict
		}
	} else if err != nil {
		return autonomy.RolloutStopState{}, autonomy.ErrUnavailable
	}
	var latestVersion int64
	if err := tx.QueryRow(ctx, `SELECT max(outcome_version) FROM autonomy_rollout_step_outcomes WHERE scope_key=$1 AND rollout_revision=$2 AND step_id=$3`,
		scope.Key(), int64(expectedRevision), stepID).Scan(&latestVersion); err != nil || latestVersion != int64(stepVersion) {
		return autonomy.RolloutStopState{}, autonomy.ErrConflict
	}
	var failed, unknown int64
	if err := tx.QueryRow(ctx, `WITH latest AS (
			SELECT DISTINCT ON(step_id) step_id,outcome,recorded_at FROM autonomy_rollout_step_outcomes
			WHERE scope_key=$1 AND rollout_revision=$2 ORDER BY step_id,outcome_version DESC)
		SELECT count(*) FILTER (WHERE outcome='failed'), count(*) FILTER (WHERE outcome='unknown')
		FROM latest WHERE recorded_at > ($3::timestamptz - make_interval(secs => $4::double precision)) AND recorded_at <= $3::timestamptz`,
		scope.Key(), int64(expectedRevision), now, float64(record.Config.Stop.WindowSeconds)).Scan(&failed, &unknown); err != nil {
		return autonomy.RolloutStopState{}, autonomy.ErrUnavailable
	}
	stopped := uint64(failed) >= uint64(record.Config.Stop.MaxFailedSteps) || uint64(unknown) >= uint64(record.Config.Stop.MaxUnknownOutcomes)
	reason := ""
	if uint64(failed) >= uint64(record.Config.Stop.MaxFailedSteps) {
		reason = "max_failed_steps"
	}
	if uint64(unknown) >= uint64(record.Config.Stop.MaxUnknownOutcomes) {
		reason = "max_unknown_outcomes"
	}
	if stopped {
		if _, err := tx.Exec(ctx, `INSERT INTO autonomy_rollout_stop_state(scope_key,rollout_revision,stopped,reason_code,failed_steps,unknown_outcomes,stopped_at)
			VALUES($1,$2,true,$3,$4,$5,$6) ON CONFLICT(scope_key,rollout_revision) DO UPDATE SET
			stopped=true,reason_code=CASE WHEN autonomy_rollout_stop_state.stopped THEN autonomy_rollout_stop_state.reason_code ELSE EXCLUDED.reason_code END,
			failed_steps=GREATEST(autonomy_rollout_stop_state.failed_steps,EXCLUDED.failed_steps),
			unknown_outcomes=GREATEST(autonomy_rollout_stop_state.unknown_outcomes,EXCLUDED.unknown_outcomes),
			stopped_at=LEAST(autonomy_rollout_stop_state.stopped_at,EXCLUDED.stopped_at)`,
			scope.Key(), int64(expectedRevision), reason, failed, unknown, now); err != nil {
			return autonomy.RolloutStopState{}, autonomy.ErrUnavailable
		}
	}
	// Once tripped, the latch remains stopped for this rollout revision even after
	// the rolling observation window later expires.
	var latchedReason string
	var latchedFailed, latchedUnknown int64
	var latchedAt time.Time
	latched := false
	err = tx.QueryRow(ctx, `SELECT stopped,reason_code,failed_steps,unknown_outcomes,stopped_at FROM autonomy_rollout_stop_state
		WHERE scope_key=$1 AND rollout_revision=$2`, scope.Key(), int64(expectedRevision)).Scan(&latched, &latchedReason, &latchedFailed, &latchedUnknown, &latchedAt)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return autonomy.RolloutStopState{}, autonomy.ErrUnavailable
	}
	if latched {
		stopped, reason, failed, unknown, now = true, latchedReason, latchedFailed, latchedUnknown, latchedAt
	}
	return autonomy.RolloutStopState{Scope: scope, RolloutRevision: expectedRevision, Stopped: stopped, ReasonCode: reason,
		FailedSteps: uint64(failed), UnknownOutcomes: uint64(unknown), At: now.UTC()}, nil
}

// GuardDispatchTx — контракт Lane C для транзакции dispatch boundary (владелец dispatch — Lane D).
//
// Вызывается ВНУТРИ транзакции, которая затем в этой же транзакции выполняет fenced CAS Step marker и commit:
//
//  1. Первым классом блокировок: GuardDispatchTx берёт advisory-блокировки всех применимых Kill Switch scope
//     (deployment → Organization → Cluster → Action, включая scope без строки) и rollout, читает их и решает.
//  2. Любая ошибка — запрет: транзакция обязана откатиться, Step marker не коммитится, Runner не вызывается.
//  3. expected — ревизии, наблюдавшиеся ранее (preflight/SecurityGate). nil допустим только если вызывающий не
//     опирается на прежнее решение; иначе любое расхождение — autonomy.ErrKillSwitchStale.
//  4. Возвращаемый proof нужно записать в dispatch marker/audit. Он не bearer-capability.
//
// Facts обязаны быть собраны из committed Plan и серверной записи Run/Step, а не из trigger payload.
//
// trust — серверная привязка Critical Audit (см. DispatchAuditTrust). Она берётся из конфигурации deployment, той же,
// что ControlsDeps.DeploymentAuditOrganizationID, и никогда не выводится из facts, trigger payload, запроса клиента
// или Organization оператора.
func GuardDispatchTx(ctx context.Context, tx pgx.Tx, f autonomy.DispatchFacts, expected *autonomy.ControlsProof,
	trust DispatchAuditTrust) (autonomy.ControlsProof, error) {
	return guardDispatchTx(ctx, tx, f, expected, trust, true)
}

// guardDispatchTx is shared by direct guard checks and the dispatch boundary. The boundary
// defers only StopCriteria evaluation until its Run/Step/Attempt locks are held; all controls
// locks and Kill Switch/audit checks still happen here.
func guardDispatchTx(ctx context.Context, tx pgx.Tx, f autonomy.DispatchFacts, expected *autonomy.ControlsProof,
	trust DispatchAuditTrust, checkStop bool) (autonomy.ControlsProof, error) {
	scopes, err := f.KillScopes()
	if err != nil {
		return autonomy.ControlsProof{}, err
	}
	snap, err := observeControlsTx(ctx, tx, scopes, autonomy.RolloutScope{
		DeploymentID: f.DeploymentID, OrganizationID: f.Organization, ClusterID: f.Cluster})
	if err != nil {
		return autonomy.ControlsProof{}, controlErr(err)
	}
	if checkStop {
		if err := CheckRolloutStopCriteriaTx(ctx, tx, snap.Rollout.Config.Scope, snap.Rollout.Revision); err != nil {
			return autonomy.ControlsProof{}, err
		}
	}
	// Неактивный switch не считается подтверждённым, пока outcome Critical Audit не durable.
	// Проверка использует ту же транзакцию и блокировки scope, поэтому неподтверждённый disable
	// не может открыть границу dispatch.
	for _, rec := range snap.Switches {
		if rec.Revision == 0 || rec.Active {
			continue
		}
		if err := verifyKillSwitchDisableAuditTx(ctx, tx, rec, trust); err != nil {
			return autonomy.ControlsProof{}, err
		}
	}
	return autonomy.EvaluateDispatchControls(f, snap, expected)
}

// CheckRolloutStopCriteriaTx reads the durable latch for an exact rollout revision.
// Callers in a dispatch transaction must already hold that scope's rollout advisory lock.
func CheckRolloutStopCriteriaTx(ctx context.Context, tx pgx.Tx, scope autonomy.RolloutScope, revision uint64) error {
	if tx == nil || scope.Validate() != nil {
		return autonomy.ErrInvalid
	}
	if revision == 0 {
		return nil
	}
	if revision > uint64(^uint64(0)>>1) {
		return autonomy.ErrControlsUnproven
	}
	var stopped bool
	err := tx.QueryRow(ctx, `SELECT stopped FROM autonomy_rollout_stop_state WHERE scope_key=$1 AND rollout_revision=$2`,
		scope.Key(), int64(revision)).Scan(&stopped)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return autonomy.ErrUnavailable
	}
	if stopped {
		return autonomy.ErrRolloutDenied
	}
	return nil
}

// DispatchAuditTrust — доверенная серверная конфигурация привязки Critical Audit для dispatch boundary.
//
// DeploymentOrganizationID — Organization, под которой ControlsService пишет в Critical Audit мутации Kill Switch
// без собственной Organization: Global и серверный Action (ControlsDeps.DeploymentAuditOrganizationID). Значение
// задаёт композиция сервера. Пустое значение не означает «любая Organization»: подтвердить disable таких scope
// нельзя, и dispatch запрещён (fail closed).
type DispatchAuditTrust struct {
	DeploymentOrganizationID string
}

// auditOrganizationFor возвращает единственную Organization, в которой должен лежать Critical Audit disable-перехода.
// Для scope с Organization (Organization, Cluster, tenant-owned Action) это Organization самого scope; для Global и
// серверного Action — доверенная DeploymentOrganizationID. Fallback на Organization оператора и подстановка из
// intent исключены: ожидаемое значение определяется только scope и серверной конфигурацией.
func (t DispatchAuditTrust) auditOrganizationFor(scope autonomy.KillSwitchScope) (string, error) {
	if scope.OrganizationID != "" {
		return scope.OrganizationID, nil
	}
	if t.DeploymentOrganizationID == "" {
		return "", autonomy.ErrControlsUnproven
	}
	return t.DeploymentOrganizationID, nil
}

// digestAuditParts повторяет length-prefixed digest из autonomy для проверки привязки Critical Audit.
func digestAuditParts(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = h.Write([]byte(strconv.Itoa(len(part)) + ":" + part))
	}
	return hex.EncodeToString(h.Sum(nil))
}

func digestScopeKey(key string) string { return digestAuditParts(key) }

// verifyKillSwitchDisableAuditTx проверяет, что последний переход в inactive подтверждён Critical Audit.
// Отсутствующее, failed, unknown или противоречивое свидетельство запрещает dispatch; ошибка БД — deny.
//
// Organization intent обязана совпасть с ожидаемой для scope (DispatchAuditTrust.auditOrganizationFor): у Global и
// серверного Action это доверенная Organization deployment. У critical_outcomes собственной Organization нет: она
// определяется неизменяемым intent по event_id (FK, immutable-триггеры), поэтому outcome из другой Organization
// недостижим через intent ожидаемой Organization и считается неподтверждённым.
func verifyKillSwitchDisableAuditTx(ctx context.Context, tx pgx.Tx, rec autonomy.KillSwitchRecord, trust DispatchAuditTrust) error {
	wantOrg, err := trust.auditOrganizationFor(rec.Scope)
	if err != nil {
		return err
	}
	var mutationID, requestDigest, actorKind, actorID string
	var action, resourceType, resourceID, orgID, clusterID, result string
	var expectedRevision, resourceRevision string
	err = tx.QueryRow(ctx, `
		SELECT i.mutation_id, i.request_digest, i.actor_kind, i.actor_id, i.action, i.resource_type,
		       i.resource_id, i.org_id, i.cluster_id, i.expected_revision::text,
		       COALESCE(o.result, ''), COALESCE(o.resource_revision::text, '')
		FROM critical_intents i
		LEFT JOIN critical_outcomes o ON o.event_id = i.event_id
		WHERE i.event_id = $1`, rec.AuditEventID).Scan(
		&mutationID, &requestDigest, &actorKind, &actorID, &action, &resourceType, &resourceID,
		&orgID, &clusterID, &expectedRevision, &result, &resourceRevision)
	if errors.Is(err, pgx.ErrNoRows) {
		return autonomy.ErrControlsUnproven
	}
	if err != nil {
		return autonomy.ErrUnavailable
	}
	if orgID != wantOrg {
		return autonomy.ErrControlsUnproven
	}
	wantRevision := strconv.FormatUint(rec.Revision-1, 10)
	wantResourceID := "ks-" + digestScopeKey(rec.Scope.Key())[:32]
	wantDigest := digestAuditParts(rec.Scope.Key(), "false", wantRevision, rec.ReasonCode)
	if mutationID != rec.AuditEventID || requestDigest != wantDigest || actorKind != rec.Actor.Kind || actorID != rec.Actor.ID ||
		action != "autonomy.killswitch.disable" || resourceType != "autonomy_kill_switch" || resourceID != wantResourceID ||
		clusterID != rec.Scope.ClusterID || expectedRevision != wantRevision ||
		result != string(audit.CriticalSucceeded) || resourceRevision != strconv.FormatUint(rec.Revision, 10) {
		return autonomy.ErrControlsUnproven
	}
	return nil
}
