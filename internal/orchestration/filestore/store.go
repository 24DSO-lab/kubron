// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filestore provides durable Parent persistence under Kubron's shared File fence.
package filestore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/orchestration"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
)

const filename = "orchestration-parents.json"
const maxBytes = 16 << 20

type document struct {
	Version int                            `json:"version"`
	Parents []orchestration.ParentSnapshot `json:"parents"`
}
type Store struct {
	root     string
	coord    *revisioncoord.Coordinator
	lock     *fileprocesslock.Lock
	mu       sync.Mutex
	writer   atomicfile.Writer
	poisoned bool
}

// OpenWithLock uses the application's existing data-root lock and revision coordinator.
func OpenWithLock(root string, coord *revisioncoord.Coordinator, lock *fileprocesslock.Lock) (*Store, error) {
	abs, err := filepath.Abs(root)
	if err != nil || coord == nil || lock == nil || !lock.Owns(abs) {
		return nil, run.ErrUnavailable
	}
	return &Store{root: abs, coord: coord, lock: lock, writer: atomicfile.Writer{FS: atomicfile.OS{}}}, nil
}

var _ orchestration.Repository = (*Store)(nil)

func (s *Store) Create(ctx context.Context, c orchestration.CreateCommand) (out orchestration.ParentSnapshot, replay bool, err error) {
	if c.Validate() != nil {
		return out, false, orchestration.ErrInvalid
	}
	err = s.mutate(ctx, func(d *document) error {
		for _, p := range d.Parents {
			if p.Owner.Equal(c.Parent.Owner) && p.IdempotencyKey == c.Parent.IdempotencyKey {
				if p.RequestDigest != c.Parent.RequestDigest {
					return orchestration.ErrConflict
				}
				out = p
				replay = true
				return nil
			}
		}
		for _, p := range d.Parents {
			if p.ID == c.Parent.ID {
				return orchestration.ErrConflict
			}
		}
		d.Parents = append(d.Parents, c.Parent)
		out = c.Parent
		return nil
	})
	return
}

func (s *Store) Get(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID) (out orchestration.ParentSnapshot, err error) {
	if owner.Validate() != nil {
		return out, orchestration.ErrInvalid
	}
	err = s.read(ctx, func(d document) error {
		for _, p := range d.Parents {
			if p.Owner.Equal(owner) && p.ID == id {
				out = p
				return nil
			}
		}
		return run.ErrNotFound
	})
	return
}

func (s *Store) Claim(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, worker string, now time.Time, ttl time.Duration) (out orchestration.Lease, err error) {
	if owner.Validate() != nil || worker == "" || now.IsZero() || ttl <= 0 || ttl > 5*time.Minute {
		return out, orchestration.ErrInvalid
	}
	err = s.mutate(ctx, func(d *document) error {
		p, i, e := find(d, owner, id)
		if e != nil {
			return e
		}
		l, e := orchestration.ClaimLease(p.Lease, worker, now, ttl)
		if e != nil {
			return e
		}
		p.Lease = l
		p.Version++
		p.UpdatedAt = now.UTC()
		d.Parents[i] = p
		out = l
		return nil
	})
	return
}

func (s *Store) BindChild(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, slot orchestration.SlotID, lease orchestration.Lease, child run.RunID, state orchestration.State, now time.Time) (out orchestration.ParentSnapshot, err error) {
	if child == "" || !validState(state) || now.IsZero() {
		return out, orchestration.ErrInvalid
	}
	err = s.mutate(ctx, func(d *document) error {
		p, i, e := find(d, owner, id)
		if e != nil {
			return e
		}
		if !orchestration.LeaseValid(p.Lease, lease, now) {
			return orchestration.ErrFenced
		}
		found := false
		for _, s := range p.Manifest.Slots {
			if s.ID == slot {
				found = true
			}
		}
		if !found {
			return orchestration.ErrInvalid
		}
		reserved := false
		for _, intent := range p.Intents {
			if intent.SlotID == slot {
				reserved = true
				break
			}
		}
		if !reserved {
			return orchestration.ErrFenced
		}
		for _, l := range p.Links {
			if l.SlotID == slot {
				if l.RunID == child {
					out = p
					return nil
				}
				return orchestration.ErrConflict
			}
			if l.RunID == child {
				return orchestration.ErrConflict
			}
		}
		for _, other := range d.Parents {
			for _, l := range other.Links {
				if l.RunID == child {
					return orchestration.ErrConflict
				}
			}
		}
		p.Links = append(p.Links, orchestration.ChildLink{SlotID: slot, RunID: child, State: state, UpdatedAt: now.UTC()})
		if orchestration.RecomputeAggregateState(&p) != nil {
			return orchestration.ErrInvalid
		}
		p.Version++
		p.UpdatedAt = now.UTC()
		d.Parents[i] = p
		out = p
		return nil
	})
	return
}

func (s *Store) ReserveChild(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, slot orchestration.SlotID, lease orchestration.Lease, now time.Time) (out orchestration.ParentSnapshot, err error) {
	err = s.mutate(ctx, func(d *document) error {
		p, i, e := find(d, owner, id)
		if e != nil {
			return e
		}
		_, e = orchestration.ReserveIntent(&p, slot, lease, now)
		if e != nil {
			return e
		}
		d.Parents[i] = p
		out = p
		return nil
	})
	return
}

func (s *Store) UpdateChild(ctx context.Context, owner run.OwnerScope, id orchestration.ParentID, slot orchestration.SlotID, lease orchestration.Lease, child run.RunID, state orchestration.State, now time.Time) (out orchestration.ParentSnapshot, err error) {
	if !validState(state) || now.IsZero() {
		return out, orchestration.ErrInvalid
	}
	err = s.mutate(ctx, func(d *document) error {
		p, i, e := find(d, owner, id)
		if e != nil {
			return e
		}
		if !orchestration.LeaseValid(p.Lease, lease, now) {
			return orchestration.ErrFenced
		}
		for j, l := range p.Links {
			if l.SlotID == slot && l.RunID == child {
				p.Links[j].State = state
				p.Links[j].UpdatedAt = now.UTC()
				if orchestration.RecomputeAggregateState(&p) != nil {
					return orchestration.ErrInvalid
				}
				p.Version++
				p.UpdatedAt = now.UTC()
				d.Parents[i] = p
				out = p
				return nil
			}
		}
		return run.ErrNotFound
	})
	return
}

func validState(s orchestration.State) bool {
	switch s {
	case orchestration.Pending, orchestration.Ready, orchestration.Running, orchestration.Succeeded, orchestration.PartiallySucceeded, orchestration.Failed, orchestration.Blocked, orchestration.Unknown, orchestration.CancelRequested, orchestration.Cancelled:
		return true
	}
	return false
}

func find(d *document, owner run.OwnerScope, id orchestration.ParentID) (orchestration.ParentSnapshot, int, error) {
	for i, p := range d.Parents {
		if p.Owner.Equal(owner) && p.ID == id {
			return p, i, nil
		}
	}
	return orchestration.ParentSnapshot{}, 0, run.ErrNotFound
}
func (s *Store) mutate(ctx context.Context, fn func(*document) error) error {
	if ctx == nil || fn == nil || !s.lock.Owns(s.root) {
		return run.ErrUnavailable
	}
	return s.coord.WithExclusive(ctx, func(locked context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.poisoned || s.writer.Poisoned() {
			return run.ErrUnavailable
		}
		d, e := s.load()
		if e != nil {
			return e
		}
		if e = fn(&d); e != nil {
			return e
		}
		for _, p := range d.Parents {
			if p.Validate() != nil {
				return run.ErrUnavailable
			}
		}
		raw, e := json.Marshal(d)
		if e != nil || len(raw) > maxBytes {
			return run.ErrUnavailable
		}
		if _, e = s.coord.Advance(locked); e != nil {
			return run.ErrUnavailable
		}
		if !s.writer.Replace(filepath.Join(s.root, filename), raw) {
			if s.writer.Poisoned() {
				s.poisoned = true
			}
			return run.ErrUnavailable
		}
		return nil
	})
}
func (s *Store) read(ctx context.Context, fn func(document) error) error {
	if ctx == nil || fn == nil || !s.lock.Owns(s.root) {
		return run.ErrUnavailable
	}
	return s.coord.WithExclusive(ctx, func(context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.poisoned {
			return run.ErrUnavailable
		}
		d, e := s.load()
		if e != nil {
			return e
		}
		return fn(d)
	})
}
func (s *Store) load() (document, error) {
	raw, e := (atomicfile.OS{}).ReadFile(filepath.Join(s.root, filename), maxBytes)
	if errors.Is(e, os.ErrNotExist) {
		return document{Version: 1}, nil
	}
	if e != nil {
		return document{}, run.ErrUnavailable
	}
	var d document
	if !atomicfile.DecodeStrict(raw, &d) || d.Version != 1 {
		return document{}, run.ErrUnavailable
	}
	for _, p := range d.Parents {
		if p.Validate() != nil {
			return document{}, run.ErrUnavailable
		}
	}
	return d, nil
}
