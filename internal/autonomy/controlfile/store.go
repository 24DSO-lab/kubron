// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package controlfile provides the single-process Desktop implementation of the
// durable Kill Switch and rollout stores. All reads and writes share the Phase 3
// Revision Coordinator; dispatch holds that same fence across fact validation and
// the Run/Budget/receipt journal commit.
package controlfile

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
)

const (
	fileVersion = 1
	maxFileSize = 32 << 20
	fileName = "controls.json"
)

type document struct {
	Version int `json:"version"`
	KillSwitches []autonomy.KillSwitchRecord `json:"kill_switches"`
	KillHistory []autonomy.KillSwitchRecord `json:"kill_history"`
	Rollouts []autonomy.RolloutRecord `json:"rollouts"`
	RolloutHistory []autonomy.RolloutRecord `json:"rollout_history"`
}

type Store struct {
	mu sync.Mutex
	coord *revisioncoord.Coordinator
	path string
	fs atomicfile.FS
	doc document
	poisoned bool
}

var (
	_ autonomy.KillSwitchStore = (*Store)(nil)
	_ autonomy.RolloutStore = (*Store)(nil)
	_ autonomy.ControlsReader = (*Store)(nil)
)

func Open(root string, coord *revisioncoord.Coordinator) (*Store, error) {
	if root == "" || coord == nil {
		return nil, autonomy.ErrUnavailable
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, autonomy.ErrUnavailable
	}
	s := &Store{coord: coord, path: filepath.Join(root, fileName), fs: atomicfile.OS{},
		doc: document{Version:fileVersion, KillSwitches:[]autonomy.KillSwitchRecord{}, KillHistory:[]autonomy.KillSwitchRecord{}, Rollouts:[]autonomy.RolloutRecord{}, RolloutHistory:[]autonomy.RolloutRecord{}}}
	err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		raw, err := s.fs.ReadFile(s.path, maxFileSize)
		if errors.Is(err, os.ErrNotExist) {
			return s.persist(ctx)
		}
		if err != nil || !atomicfile.DecodeStrict(raw, &s.doc) || s.validate() != nil {
			return autonomy.ErrUnavailable
		}
		return nil
	})
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	return s, nil
}

func (s *Store) validate() error {
	if s == nil || s.doc.Version != fileVersion || s.doc.KillSwitches == nil ||
		s.doc.KillHistory == nil || s.doc.Rollouts == nil || s.doc.RolloutHistory == nil {
		return autonomy.ErrUnavailable
	}
	killHeads := map[string]autonomy.KillSwitchRecord{}
	rolloutHeads := map[string]autonomy.RolloutRecord{}
	events := map[string]bool{}
	for _, rec := range s.doc.KillHistory {
		if rec.Validate() != nil || rec.Revision == 0 || events[rec.AuditEventID] {
			return autonomy.ErrUnavailable
		}
		events[rec.AuditEventID] = true
		key := rec.Scope.Key()
		prev, ok := killHeads[key]
		if (!ok && rec.Revision != 1) || (ok && rec.Revision != prev.Revision+1) {
			return autonomy.ErrUnavailable
		}
		killHeads[key] = rec
	}
	if len(killHeads) != len(s.doc.KillSwitches) {
		return autonomy.ErrUnavailable
	}
	for _, rec := range s.doc.KillSwitches {
		if rec.Validate() != nil || rec.Revision == 0 {
			return autonomy.ErrUnavailable
		}
		head, ok := killHeads[rec.Scope.Key()]
		if !ok || head != rec {
			return autonomy.ErrUnavailable
		}
	}
	for _, rec := range s.doc.RolloutHistory {
		if rec.Validate() != nil || rec.Revision == 0 || events[rec.AuditEventID] {
			return autonomy.ErrUnavailable
		}
		events[rec.AuditEventID] = true
		key := rec.Config.Scope.Key()
		prev, ok := rolloutHeads[key]
		if (!ok && rec.Revision != 1) || (ok && rec.Revision != prev.Revision+1) {
			return autonomy.ErrUnavailable
		}
		rolloutHeads[key] = rec
	}
	if len(rolloutHeads) != len(s.doc.Rollouts) {
		return autonomy.ErrUnavailable
	}
	for _, rec := range s.doc.Rollouts {
		if rec.Validate() != nil || rec.Revision == 0 {
			return autonomy.ErrUnavailable
		}
		head, ok := rolloutHeads[rec.Config.Scope.Key()]
		if !ok || !sameRollout(head, rec) {
			return autonomy.ErrUnavailable
		}
	}
	return nil
}

func sameRollout(a, b autonomy.RolloutRecord) bool {
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	return errX == nil && errY == nil && string(x) == string(y)
}

func (s *Store) persist(ctx context.Context) error {
	if s == nil || s.coord == nil || s.coord.RequireHeld(ctx) != nil || s.poisoned {
		return autonomy.ErrUnavailable
	}
	raw, err := json.Marshal(s.doc)
	if err != nil || len(raw) > maxFileSize || !s.fs.Replace(s.path, raw) {
		s.poisoned = true
		return autonomy.ErrUnavailable
	}
	if _, err := s.coord.Advance(ctx); err != nil {
		s.poisoned = true
		return autonomy.ErrUnavailable
	}
	return nil
}

func (s *Store) with(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.coord == nil || ctx == nil || ctx.Err() != nil {
		return autonomy.ErrUnavailable
	}
	if s.coord.Held(ctx) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.poisoned || s.validate() != nil {
			return autonomy.ErrUnavailable
		}
		return fn(ctx)
	}
	err := s.coord.WithExclusive(ctx, func(locked context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.poisoned || s.validate() != nil {
			return autonomy.ErrUnavailable
		}
		return fn(locked)
	})
	if err != nil {
		if errors.Is(err, autonomy.ErrInvalid) || errors.Is(err, autonomy.ErrConflict) ||
			errors.Is(err, autonomy.ErrNotFound) || errors.Is(err, autonomy.ErrForbidden) {
			return err
		}
		return autonomy.ErrUnavailable
	}
	return nil
}

func (s *Store) Apply(ctx context.Context, cmd autonomy.KillSwitchCommand) (out autonomy.KillSwitchRecord, err error) {
	if cmd.Validate() != nil { return out, autonomy.ErrInvalid }
	err = s.with(ctx, func(locked context.Context) error {
		for _, prev := range s.doc.KillHistory {
			if prev.AuditEventID == cmd.EventID {
				if prev.Scope != cmd.Scope || prev.Active != cmd.Active || prev.Actor != cmd.Actor || prev.ReasonCode != cmd.ReasonCode { return autonomy.ErrConflict }
				out = prev; return nil
			}
		}
		for _, prev := range s.doc.RolloutHistory { if prev.AuditEventID == cmd.EventID { return autonomy.ErrConflict } }
		cur := autonomy.KillSwitchRecord{Scope:cmd.Scope}
		for _, prev := range s.doc.KillSwitches { if prev.Scope == cmd.Scope { cur = prev; break } }
		if cur.Revision != cmd.ExpectedRevision || cur.Active == cmd.Active || cur.Revision == ^uint64(0) { return autonomy.ErrConflict }
		now := timeNowUTC()
		out = autonomy.KillSwitchRecord{Scope:cmd.Scope, Active:cmd.Active, Revision:cur.Revision+1, Actor:cmd.Actor, At:now, ReasonCode:cmd.ReasonCode, AuditEventID:cmd.EventID}
		s.doc.KillHistory = append(s.doc.KillHistory, out)
		s.doc.KillSwitches = upsertKill(s.doc.KillSwitches, out)
		return s.persist(locked)
	})
	return out, err
}

func (s *Store) Read(ctx context.Context, scope autonomy.KillSwitchScope) (out autonomy.KillSwitchRecord, err error) {
	if scope.Validate() != nil { return out, autonomy.ErrInvalid }
	err = s.with(ctx, func(context.Context) error { out = autonomy.KillSwitchRecord{Scope:scope}; for _, r := range s.doc.KillSwitches { if r.Scope == scope { out = r; break } }; return nil })
	return out, err
}

func (s *Store) ByEvent(ctx context.Context, scope autonomy.KillSwitchScope, id string) (out autonomy.KillSwitchRecord, err error) {
	err = s.with(ctx, func(context.Context) error { for _, r := range s.doc.KillHistory { if r.Scope == scope && r.AuditEventID == id { out = r; return nil } }; return autonomy.ErrNotFound })
	return out, err
}

func (s *Store) History(ctx context.Context, scope autonomy.KillSwitchScope, after uint64, limit int) (out []autonomy.KillSwitchRecord, err error) {
	if scope.Validate() != nil || limit < 1 || limit > 500 { return nil, autonomy.ErrInvalid }
	err = s.with(ctx, func(context.Context) error { for _, r := range s.doc.KillHistory { if r.Scope == scope && r.Revision > after { out = append(out,r); if len(out)==limit { break } } }; return nil })
	return out, err
}

func (s *Store) ApplyRollout(ctx context.Context, cmd autonomy.RolloutCommand) (out autonomy.RolloutRecord, err error) {
	if cmd.Validate() != nil { return out, autonomy.ErrInvalid }
	err = s.with(ctx, func(locked context.Context) error {
		for _, prev := range s.doc.RolloutHistory {
			if prev.AuditEventID == cmd.EventID {
				if !sameRolloutCommand(prev, cmd) { return autonomy.ErrConflict }
				out = prev; return nil
			}
		}
		for _, prev := range s.doc.KillHistory { if prev.AuditEventID == cmd.EventID { return autonomy.ErrConflict } }
		cur := autonomy.RolloutRecord{Config:autonomy.RolloutConfig{Scope:cmd.Config.Scope}}
		for _, prev := range s.doc.Rollouts { if prev.Config.Scope == cmd.Config.Scope { cur = prev; break } }
		if cur.Revision != cmd.ExpectedRevision || cur.Revision == ^uint64(0) { return autonomy.ErrConflict }
		out = autonomy.RolloutRecord{Config:cmd.Config.Canonical(), Revision:cur.Revision+1, Actor:cmd.Actor, At:timeNowUTC(), ReasonCode:cmd.ReasonCode, AuditEventID:cmd.EventID}
		s.doc.RolloutHistory = append(s.doc.RolloutHistory, out)
		s.doc.Rollouts = upsertRollout(s.doc.Rollouts, out)
		return s.persist(locked)
	})
	return out, err
}

func (s *Store) Apply(ctx context.Context, cmd autonomy.RolloutCommand) (autonomy.RolloutRecord, error) {
	return s.ApplyRollout(ctx, cmd)
}

func sameRolloutCommand(prev autonomy.RolloutRecord, cmd autonomy.RolloutCommand) bool {
	return prev.Config.Scope == cmd.Config.Scope && prev.Config.Stage == cmd.Config.Stage &&
		prev.Actor == cmd.Actor && prev.ReasonCode == cmd.ReasonCode && sameRollout(prev.ConfigRecord(), cmd.ConfigRecord())
}

func (r autonomy.RolloutRecord) ConfigRecord() autonomy.RolloutRecord { return r }

func (s *Store) ReadRollout(ctx context.Context, scope autonomy.RolloutScope) (out autonomy.RolloutRecord, err error) {
	err = s.with(ctx, func(context.Context) error { out = autonomy.RolloutRecord{Config:autonomy.RolloutConfig{Scope:scope}}; for _, r := range s.doc.Rollouts { if r.Config.Scope == scope { out = r; break } }; return nil })
	return out, err
}

func (s *Store) Read(ctx context.Context, scope autonomy.RolloutScope) (autonomy.RolloutRecord, error) {
	return s.ReadRollout(ctx, scope)
}

func (s *Store) ByEventRollout(ctx context.Context, scope autonomy.RolloutScope, id string) (out autonomy.RolloutRecord, err error) {
	err = s.with(ctx, func(context.Context) error { for _, r := range s.doc.RolloutHistory { if r.Config.Scope == scope && r.AuditEventID == id { out = r; return nil } }; return autonomy.ErrNotFound })
	return out, err
}

func (s *Store) ByEvent(ctx context.Context, scope autonomy.RolloutScope, id string) (autonomy.RolloutRecord, error) {
	return s.ByEventRollout(ctx, scope, id)
}

func (s *Store) HistoryRollout(ctx context.Context, scope autonomy.RolloutScope, after uint64, limit int) (out []autonomy.RolloutRecord, err error) {
	if scope.Validate() != nil || limit < 1 || limit > 500 { return nil, autonomy.ErrInvalid }
	err = s.with(ctx, func(context.Context) error { for _, r := range s.doc.RolloutHistory { if r.Config.Scope == scope && r.Revision > after { out = append(out,r); if len(out)==limit { break } } }; return nil })
	return out, err
}

func (s *Store) History(ctx context.Context, scope autonomy.RolloutScope, after uint64, limit int) ([]autonomy.RolloutRecord, error) {
	return s.HistoryRollout(ctx, scope, after, limit)
}

func (s *Store) Observe(ctx context.Context, scopes []autonomy.KillSwitchScope, rollout autonomy.RolloutScope) (out autonomy.ControlsSnapshot, err error) {
	if len(scopes) == 0 || rollout.Validate() != nil { return out, autonomy.ErrInvalid }
	err = s.with(ctx, func(context.Context) error {
		out.Switches = make([]autonomy.KillSwitchRecord,0,len(scopes))
		for _, scope := range scopes {
			if scope.Validate() != nil { return autonomy.ErrInvalid }
			rec := autonomy.KillSwitchRecord{Scope:scope}
			for _, stored := range s.doc.KillSwitches { if stored.Scope == scope { rec = stored; break } }
			out.Switches = append(out.Switches,rec)
		}
		out.Rollout = autonomy.RolloutRecord{Config:autonomy.RolloutConfig{Scope:rollout}}
		for _, stored := range s.doc.Rollouts { if stored.Config.Scope == rollout { out.Rollout = stored; break } }
		return nil
	})
	return out, err
}

func upsertKill(all []autonomy.KillSwitchRecord, next autonomy.KillSwitchRecord) []autonomy.KillSwitchRecord {
	for i := range all { if all[i].Scope == next.Scope { all[i] = next; return all } }
	return append(all,next)
}
func upsertRollout(all []autonomy.RolloutRecord, next autonomy.RolloutRecord) []autonomy.RolloutRecord {
	for i := range all { if all[i].Config.Scope == next.Config.Scope { all[i] = next; return all } }
	return append(all,next)
}
func timeNowUTC() time.Time { return time.Now().UTC() }

var _ = sort.Slice
