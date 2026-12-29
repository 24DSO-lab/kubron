// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/24DSO-lab/kubron/internal/incident"
	"github.com/24DSO-lab/kubron/internal/migrate"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/target"
)

// DefaultName — имя организации и команды, создаваемых при первом запуске (задача 3.1d переносит в них данные десктопа).
const DefaultName = "Default"

// opTimeout — предел одной операции хранилища. Где интерфейс принимает context (веб-сессии, счётчики входа),
// таймаут накладывается поверх него; остальные интерфейсы ядра context пока не принимают.
const opTimeout = 15 * time.Second

// Store — хранилище сервиса на PostgreSQL.
type Store struct {
	pool                    *pgxpool.Pool
	keys                    *secretbox.Keyring
	dsn                     string // DSN, по которому открыт пул (для дополнительных соединений к той же БД в тестах)
	orgID                   string
	teamID                  string
	planCatalogVersion      string // server-owned immutable Action Catalog digest
	planActionFactsResolver func(operationID, actionID string) (bool, error)
	planActionValidator     PlanActionValidator
	planActionPermissions   PlanActionPermissions

	accessMu          sync.Mutex
	accessSnap        *accessSnap
	accessTTLOverride *time.Duration // тесты
	accessNotify      func()         // сообщает другим репликам об изменении прав (SetAccessNotifier)
}

// Open подключается к БД. Схему создаёт Migrate; без неё Open сразу создавать организацию не станет:
// это делает Init.
// OrgID возвращает идентификатор организации каталога (tenant.Scope операционных модулей, ADR-0026 §4).
func (s *Store) OrgID() string { return s.orgID }

// SetPlanCatalogVersion binds PostgreSQL CommitPlan validation to the server's immutable built-in catalog.
// It must be called during startup before Web session views are created.
func (s *Store) SetPlanCatalogVersion(version string) error {
	if s == nil || s.pool == nil || version == "" {
		return ErrNotInitialized
	}
	if s.planCatalogVersion != "" && s.planCatalogVersion != version {
		return ErrNotInitialized
	}
	s.planCatalogVersion = version
	return nil
}

// SetPlanActionFactsResolver supplies immutable catalog facts needed to revalidate grants inside CommitPlan.
func (s *Store) SetPlanActionFactsResolver(resolve func(operationID, actionID string) (bool, error)) error {
	if s == nil || s.pool == nil || resolve == nil {
		return ErrNotInitialized
	}
	s.planActionFactsResolver = resolve
	return nil
}

// PlanActionValidator independently re-validates one Plan Action against the trusted Action
// Catalog during CommitPlan: Phase 5 eligibility, strict Action Inputs, Target Snapshot facts and
// Approval requirements. Target Identity is supplied by the committed Snapshot, never by inputs.
type PlanActionValidator func(payload plan.OperationPayload, in plan.ActionInput,
	resolved target.ResolvedTarget, approvals plan.ApprovalRequirements, autonomous bool) error

// SetPlanActionValidator binds the trusted Action contract validator used by CommitPlan.
// CommitPlan fails closed while no validator is bound.
func (s *Store) SetPlanActionValidator(v PlanActionValidator) error {
	if s == nil || s.pool == nil || v == nil {
		return ErrNotInitialized
	}
	s.planActionValidator = v
	return nil
}

// PlanActionPermissions returns the Kubron permissions the Catalog requires of the local initiator
// for one exact Operation/Action. It introduces no permission: it only reads Catalog facts.
type PlanActionPermissions func(operationID string, operationVersion uint64, actionID string, actionVersion uint64) ([]string, error)

// SetPlanActionPermissions binds the Catalog permission source used to revalidate the local
// initiator at execution time. Execution validation fails closed while it is unbound.
func (s *Store) SetPlanActionPermissions(f PlanActionPermissions) error {
	if s == nil || s.pool == nil || f == nil {
		return ErrNotInitialized
	}
	s.planActionPermissions = f
	return nil
}

// Incidents — история расследований Kubron Intelligence (ADR-0024, миграция 0011).
func (s *Store) Incidents() incident.Backend { return newIncidentBackend(s) }

func Open(ctx context.Context, url string, keys *secretbox.Keyring) (*Store, error) {
	if keys == nil {
		return nil, secretbox.ErrNoKey
	}
	pool, err := pgxpool.New(ctx, url)
	if err != nil {
		return nil, fmt.Errorf("connect to the database: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("connect to the database: %w", err)
	}
	return &Store{pool: pool, keys: keys, dsn: url}, nil
}

// Close закрывает соединения.
func (s *Store) Close() { s.pool.Close() }

// Migrate применяет миграции схемы под блокировкой БД (безопасно при одновременном старте нескольких реплик).
func (s *Store) Migrate(ctx context.Context) (migrate.Result, error) {
	ms, err := Migrations()
	if err != nil {
		return migrate.Result{}, err
	}
	db := stdlib.OpenDBFromPool(s.pool)
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return migrate.Result{}, err
	}
	defer conn.Close()
	return (&migrate.Migrator{DB: migrate.Postgres{Conn: conn}, Migrations: ms}).Up(ctx)
}

// Init создаёт организацию и команду «Default», если их нет, и запоминает их идентификаторы.
// Вызывается после Migrate; повторный вызов безопасен.
func (s *Store) Init(ctx context.Context) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(0x6B756273)); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `
			INSERT INTO organizations (name) VALUES ($1)
			ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, DefaultName).Scan(&s.orgID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO organization_revision_fences (organization_id, revision)
			VALUES ($1, 1) ON CONFLICT (organization_id) DO NOTHING`, s.orgID); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			INSERT INTO teams (org_id, name) VALUES ($1, $2)
			ON CONFLICT (org_id, name) DO UPDATE SET name = EXCLUDED.name RETURNING id`, s.orgID, DefaultName).Scan(&s.teamID)
	})
}

// OrganizationRevision reads the current PostgreSQL consistency fence for trusted-facts discovery.
// It is a read-only snapshot; CommitPlan obtains the same row FOR UPDATE and validates it transactionally.
func (s *Store) OrganizationRevision(ctx context.Context, orgID string) (uint64, error) {
	if s == nil || s.pool == nil || orgID == "" || orgID != s.orgID || ctx.Err() != nil {
		return 0, ErrNotInitialized
	}
	var revision uint64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, orgID).Scan(&revision); err != nil {
		return 0, ErrNotInitialized
	}
	if revision == 0 {
		return 0, ErrNotInitialized
	}
	return revision, nil
}

func (s *Store) ready() error {
	if s.orgID == "" {
		return ErrNotInitialized
	}
	return nil
}

// Ошибки хранилища.
var (
	ErrNotInitialized  = errors.New("database store is not initialized")
	ErrClusterNotFound = errors.New("cluster not found")
	ErrConflict        = errors.New("a record with this name already exists")
	ErrTeamNotEmpty    = errors.New("the team still has clusters: move or delete them first")
	ErrDefaultTeam     = errors.New("the default team cannot be deleted")
)

func opCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), opTimeout)
}

// pgCode возвращает SQLSTATE ошибки PostgreSQL или "".
func pgCode(err error) string {
	var pe *pgconn.PgError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return ""
}

func isUnique(err error) bool { return pgCode(err) == "23505" }

// lockOrganizationRevisionFence serializes Plan-vector mutations with final Plan
// revalidation. Call it before acquiring domain row locks; mode is one of the two
// literal PostgreSQL lock clauses to keep query construction closed.
func lockOrganizationRevisionFence(ctx context.Context, tx pgx.Tx, organizationID, mode string) error {
	if tx == nil || organizationID == "" || (mode != "FOR SHARE" && mode != "FOR UPDATE") {
		return ErrNotInitialized
	}
	var revision int64
	if err := tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1 `+mode, organizationID).Scan(&revision); err != nil || revision <= 0 {
		return ErrNotInitialized
	}
	return nil
}

// teamOrganizationID is a discovery read only. The caller must acquire the
// organization fence and then revalidate the team row before mutating it.
func teamOrganizationID(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, teamID string) (string, error) {
	var organizationID string
	if err := q.QueryRow(ctx, `SELECT org_id FROM teams WHERE id=$1`, teamID).Scan(&organizationID); err != nil {
		return "", err
	}
	if organizationID == "" {
		return "", ErrNotInitialized
	}
	return organizationID, nil
}

// lockTeamOrganizationFence resolves a team's tenant, acquires that tenant fence,
// and revalidates the team owner so a concurrent ownership transfer cannot redirect
// a mutation to a different tenant after the fence was selected.
func lockTeamOrganizationFence(ctx context.Context, tx pgx.Tx, teamID, mode string) error {
	organizationID, err := teamOrganizationID(ctx, tx, teamID)
	if err != nil {
		return err
	}
	if err := lockOrganizationRevisionFence(ctx, tx, organizationID, mode); err != nil {
		return err
	}
	current, err := teamOrganizationID(ctx, tx, teamID)
	if err != nil || current != organizationID {
		return ErrConflict
	}
	return nil
}

type RevisionFenceMode string

const (
	RevisionFenceShare  RevisionFenceMode = "share"
	RevisionFenceUpdate RevisionFenceMode = "update"
)

// LockOrganizationRevisionFenceTx exposes the shared Plan-vector fence to the
// dispatch transaction. Lane D must call it with RevisionFenceShare after control
// advisory locks and before reading any revisioned Plan fact.
func LockOrganizationRevisionFenceTx(ctx context.Context, tx pgx.Tx, organizationID string, mode RevisionFenceMode) error {
	clause := ""
	switch mode {
	case RevisionFenceShare:
		clause = "FOR SHARE"
	case RevisionFenceUpdate:
		clause = "FOR UPDATE"
	default:
		return ErrNotInitialized
	}
	return lockOrganizationRevisionFence(ctx, tx, organizationID, clause)
}
