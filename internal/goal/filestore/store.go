// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filestore persists Goal planning records in the Desktop File graph.
package filestore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/24DSO-lab/kubron/internal/goal"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
)

const maxRecordBytes = 4 << 20

type Store struct {
	root, dataRoot string
	lock           *fileprocesslock.Lock
	coord          *revisioncoord.Coordinator
	writer         atomicfile.Writer
}

type document struct {
	Format uint32
	Record goal.Record
}

var _ goal.Repository = (*Store)(nil)

// Open requires the same live process lock and coordinator as the Plan graph.
// The caller retains the lock for the entire lifetime of the repositories.
func Open(dataRoot string, lock *fileprocesslock.Lock, coord *revisioncoord.Coordinator) (*Store, error) {
	if !lock.Owns(dataRoot) || coord == nil {
		return nil, goal.ErrDependency
	}
	abs, err := filepath.Abs(dataRoot)
	if err != nil {
		return nil, goal.ErrDependency
	}
	root := filepath.Join(abs, "goals")
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, goal.ErrDependency
	}
	return &Store{root: root, dataRoot: abs, lock: lock, coord: coord, writer: atomicfile.Writer{FS: atomicfile.OS{}}}, nil
}

func (s *Store) path(owner plan.OwnerScope, id string) string {
	key := plan.Digest([]byte(string(owner.Kind) + "\x00" + owner.OrganizationID + "\x00" + owner.TeamID + "\x00" + id))
	return filepath.Join(s.root, key[len("sha256:"):]+".json")
}

func (s *Store) exclusive(ctx context.Context, fn func() error) error {
	if s == nil || !s.lock.Owns(s.dataRoot) || s.coord == nil {
		return goal.ErrDependency
	}
	return s.coord.WithExclusive(ctx, func(context.Context) error {
		if !s.lock.Owns(s.dataRoot) || s.writer.Poisoned() {
			return goal.ErrDependency
		}
		return fn()
	})
}

func (s *Store) read(owner plan.OwnerScope, id string) (goal.Record, error) {
	var doc document
	raw, err := (atomicfile.OS{}).ReadFile(s.path(owner, id), maxRecordBytes)
	if errors.Is(err, os.ErrNotExist) {
		return goal.Record{}, goal.ErrNotFound
	}
	if err != nil || !atomicfile.DecodeStrict(raw, &doc) || doc.Format != 1 ||
		doc.Record.Input.Owner != owner || doc.Record.Input.ID != id || goal.ValidateRecord(doc.Record) != nil {
		return goal.Record{}, goal.ErrDependency
	}
	return doc.Record, nil
}

func (s *Store) write(r goal.Record) error {
	// The encoding is bounded before any durable replacement.
	raw, err := json.Marshal(document{Format: 1, Record: r})
	if err != nil || len(raw) > maxRecordBytes {
		return goal.ErrDependency
	}
	if !s.writer.Replace(s.path(r.Input.Owner, r.Input.ID), raw) {
		return goal.ErrDependency
	}
	return nil
}

func (s *Store) Create(ctx context.Context, r goal.Record) error {
	if r.State != goal.Validating || r.Version != 1 || goal.ValidateRecord(r) != nil {
		return goal.ErrRejected
	}
	return s.exclusive(ctx, func() error {
		_, err := s.read(r.Input.Owner, r.Input.ID)
		if err == nil {
			return goal.ErrConflict
		}
		if !errors.Is(err, goal.ErrNotFound) {
			return err
		}
		return s.write(r)
	})
}

func (s *Store) Get(ctx context.Context, owner plan.OwnerScope, id string) (r goal.Record, err error) {
	if owner.Validate() != nil || id == "" {
		return r, goal.ErrRejected
	}
	err = s.exclusive(ctx, func() error { var e error; r, e = s.read(owner, id); return e })
	return
}

func (s *Store) Swap(ctx context.Context, expected uint64, next goal.Record) error {
	return s.exclusive(ctx, func() error {
		old, err := s.read(next.Input.Owner, next.Input.ID)
		if err != nil {
			return err
		}
		if old.Version != expected || goal.ValidateTransition(old, next) != nil {
			return goal.ErrConflict
		}
		return s.write(next)
	})
}
