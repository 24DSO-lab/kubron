// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package phase3file composes the Phase 3 File-backed repositories around one shared
// per-store Revision Coordinator. The application must inject a trusted facts resolver
// before constructing plan.Service; this package intentionally does not invent one.
package phase3file

import (
	"context"
	"path/filepath"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/credential/filestore"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	planfile "github.com/24DSO-lab/kubron/internal/plan/filestore"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/store/autonomyrepo"
	"github.com/24DSO-lab/kubron/internal/store/filetarget"
	"github.com/24DSO-lab/kubron/internal/target"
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
}

// Open constructs the complete File persistence graph. The revision validator is
// mandatory: Plan commits fail closed if the complete trusted revision vector cannot
// be validated while Coord is held.
func Open(root string, sealer *credential.Sealer, revisions interface {
	ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error
}, clock func() time.Time) (*Store, error) {
	if sealer == nil || revisions == nil {
		return nil, revisioncoord.ErrUnavailable
	}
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
	validator := localFenceValidator{coord: coord, delegate: revisions}
	plans, err := planfile.Open(filepath.Join(root, "plans"), coord, validator, planfile.Options{Clock: clock})
	if err != nil {
		return nil, err
	}
	return &Store{root: root, Coord: coord, Target: t, Autonomy: a, Identity: i, Authorization: authz, Credentials: creds, Plans: plans}, nil
}

var _ target.Backend = (*filetarget.Backend)(nil)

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
