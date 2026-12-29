// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package phase3file composes the Phase 3 File-backed repositories around one shared
// per-store Revision Coordinator. The application must inject a trusted facts resolver
// before constructing plan.Service; this package intentionally does not invent one.
package phase3file

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy/controlfile"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/credential/filestore"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	planfile "github.com/24DSO-lab/kubron/internal/plan/filestore"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run"
	runfile "github.com/24DSO-lab/kubron/internal/run/filestore"
	budgetfile "github.com/24DSO-lab/kubron/internal/run/guardrails/filestore"
	"github.com/24DSO-lab/kubron/internal/schedule"
	"github.com/24DSO-lab/kubron/internal/store/autonomyrepo"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
	"github.com/24DSO-lab/kubron/internal/store/filetarget"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
	triggerfile "github.com/24DSO-lab/kubron/internal/trigger/filestore"
)

// Store is the single-process Phase 3 File persistence graph. All components below
// share Coord; callers must not replace it or open a second coordinator for this root.
type Store struct {
	root          string
	Coord         *revisioncoord.Coordinator
	Target        *filetarget.Backend
	Autonomy      *autonomyrepo.File
	Identity      *identity.FileBackend
	Authorization *authorization.FileBackend
	Credentials   *filestore.Store
	Plans         *planfile.Store
	Runs          *runfile.Store
	Budgets       *budgetfile.Store
	Controls      *controlfile.Store
	Triggers      *triggerfile.Store
	Schedules     *schedule.File
	processLock   *fileprocesslock.Lock
	closeMu       sync.Mutex
}

// OpenRepositories opens all domain repositories around one durable coordinator.
// Plan persistence is deliberately staged: the trusted facts resolver needs these
// repositories, while Plan Commit validation must be configured before Plans open.
func OpenRepositories(root string, sealer *credential.Sealer) (*Store, error) {
	if root == "" || sealer == nil {
		return nil, revisioncoord.ErrUnavailable
	}
	processLock, err := fileprocesslock.Open(root)
	if err != nil {
		return nil, err
	}
	return openRepositories(root, sealer, processLock, true)
}

// OpenRepositoriesWithLock composes repositories under an already-held root lock.
// The caller retains lock ownership and must release it only after the App runtime stops.
func OpenRepositoriesWithLock(root string, sealer *credential.Sealer, processLock *fileprocesslock.Lock) (*Store, error) {
	if root == "" || sealer == nil || processLock == nil || !processLock.Owns(root) {
		return nil, revisioncoord.ErrUnavailable
	}
	return openRepositories(root, sealer, processLock, false)
}

func openRepositories(root string, sealer *credential.Sealer, processLock *fileprocesslock.Lock, ownLock bool) (*Store, error) {
	cleanup := true
	defer func() {
		if cleanup && ownLock {
			_ = processLock.Close()
		}
	}()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		return nil, err
	}
	t, err := filetarget.Open(filepath.Join(root, "target"), filetarget.WithRevisionCoordinator(coord))
	if err != nil {
		return nil, err
	}
	a, err := autonomyrepo.OpenFile(filepath.Join(root, "autonomy"), autonomyrepo.WithRevisionCoordinator(coord))
	if err != nil {
		return nil, err
	}
	i, err := identity.OpenFile(filepath.Join(root, "identity"), identity.WithRevisionCoordinator(coord))
	if err != nil {
		return nil, err
	}
	authz, err := authorization.OpenFile(filepath.Join(root, "authorization"), authorization.WithRevisionCoordinator(coord))
	if err != nil {
		return nil, err
	}
	creds, err := filestore.New(filepath.Join(root, "credentials.json"), sealer, filestore.WithRevisionCoordinator(coord))
	if err != nil {
		return nil, err
	}
	runs, err := runfile.OpenWithLock(root, coord, runfile.Options{}, processLock)
	if err != nil {
		return nil, err
	}
	budgets, err := budgetfile.Open(filepath.Join(root, "budgets"), coord, budgetfile.Options{JournalRoot: root})
	if err != nil {
		_ = runs.Close()
		return nil, err
	}
	controls, err := controlfile.OpenWithJournal(filepath.Join(root, "autonomy-controls"), root, coord)
	if err != nil {
		_ = runs.Close()
		return nil, err
	}
	if err := runs.SetStepOutcomeHook(controls); err != nil {
		_ = runs.Close()
		return nil, err
	}
	if err := runs.SetStopStateReader(controls); err != nil {
		_ = runs.Close()
		return nil, err
	}
	schedules, err := schedule.OpenFile(filepath.Join(root, "schedule"))
	if err != nil {
		_ = runs.Close()
		return nil, err
	}
	cleanup = false
	return &Store{
		root: root, Coord: coord, Target: t, Autonomy: a, Identity: i, Authorization: authz, Credentials: creds, Runs: runs, Budgets: budgets, Controls: controls, Schedules: schedules,
		processLock: func() *fileprocesslock.Lock {
			if ownLock {
				return processLock
			}
			return nil
		}(),
	}, nil
}

// Close releases the process-wide ownership guard after all repositories stop being used.
// It is idempotent and must be called only from the owning application process shutdown.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.Triggers != nil {
		if err := s.Triggers.Close(); err != nil {
			return err
		}
	}
	if s.Runs != nil {
		if err := s.Runs.Close(); err != nil {
			return err
		}
	}
	if s.processLock == nil {
		return nil
	}
	lock := s.processLock
	s.processLock = nil
	return lock.Close()
}

// OpenPlans attaches Plan persistence after the trusted source validator has been built.
// It is a one-time startup operation; missing dependencies and duplicate attachment fail closed.
// OpenTriggers attaches the standalone Desktop Trigger registry/inbox to the same
// Revision Coordinator and data-root journal as Run, Budget and Controls.
func (s *Store) OpenTriggers(outcomes interface {
	GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error)
}) error {
	if s == nil || s.root == "" || s.Coord == nil || s.Identity == nil || s.Triggers != nil || outcomes == nil {
		return trigger.ErrUnavailable
	}
	intents, ok := outcomes.(audit.CriticalIntentReader)
	if !ok {
		return trigger.ErrUnavailable
	}
	triggers, err := triggerfile.Open(filepath.Join(s.root, "triggers"), s.root, s.Coord, s.Identity, outcomes, intents)
	if err != nil {
		return err
	}
	s.Triggers = triggers
	return nil
}

func (s *Store) OpenPlans(revisions interface {
	ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error
}, clock func() time.Time) error {
	if s == nil || s.Coord == nil || s.Plans != nil || revisions == nil || s.root == "" {
		return plan.ErrUnavailable
	}
	validator := localFenceValidator{coord: s.Coord, delegate: revisions}
	plans, err := planfile.Open(filepath.Join(s.root, "plans"), s.Coord, validator, planfile.Options{Clock: clock})
	if err != nil {
		return err
	}
	s.Plans = plans
	return nil
}

// Open preserves the one-step API for callers that already have a trusted validator.
func Open(root string, sealer *credential.Sealer, revisions interface {
	ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error
}, clock func() time.Time) (*Store, error) {
	s, err := OpenRepositories(root, sealer)
	if err != nil {
		return nil, err
	}
	if err := s.OpenPlans(revisions, clock); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

var _ target.Backend = (*filetarget.Backend)(nil)
var _ run.RunRepository = (*runfile.Store)(nil)
var _ run.StepRepository = (*runfile.Store)(nil)
var _ run.RecoveryRepository = (*runfile.Store)(nil)

type localFenceValidator struct {
	coord    *revisioncoord.Coordinator
	delegate interface {
		ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error
	}
}

func (v localFenceValidator) ValidateRevisionVector(ctx context.Context, owner plan.OwnerScope, expected plan.RevisionVector) error {
	if v.coord == nil || v.delegate == nil || expected.FenceDomain != "local" {
		return plan.ErrUnavailable
	}
	current, err := v.coord.Current(ctx)
	if err != nil {
		return plan.ErrUnavailable
	}
	if expected.FenceRevision != current {
		return plan.ErrConflict
	}
	return v.delegate.ValidateRevisionVector(ctx, owner, expected)
}
