// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package schedule

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
)

type Repository interface {
	Create(context.Context, Schedule) error
	Get(context.Context, string) (Schedule, error)
	List(context.Context) ([]Schedule, error)
	Update(context.Context, Schedule, uint64) error
	Delete(context.Context, string, uint64) error
	ReserveOccurrence(context.Context, Occurrence) (Occurrence, bool, error)
	UpdateOccurrence(context.Context, Occurrence, uint64) error
	requeueOccurrenceAfterAbsent(context.Context, Occurrence, uint64) error
	GetOccurrence(context.Context, string, string) (Occurrence, error)
	ListOccurrences(context.Context, string) ([]Occurrence, error)
}

type fileDoc struct {
	Version     int          `json:"version"`
	Schedules   []Schedule   `json:"schedules"`
	Occurrences []Occurrence `json:"occurrences"`
}

const maxScheduleStateBytes = 64 << 20

// File is a small durable store for the single Desktop process. All writes are atomic
// replacements under the Desktop process lock. It deliberately does not advance the Plan
// revision fence: changing Schedule state must not invalidate an immutable Plan.
type File struct {
	path   string
	mu     sync.Mutex
	writer atomicfile.Writer
}

func OpenFile(root string) (*File, error) {
	if root == "" {
		return nil, ErrInvalid
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, ErrUnavailable
	}
	path := filepath.Join(root, "schedules.json")
	f := &File{path: path, writer: atomicfile.Writer{FS: atomicfile.OS{}}}
	data, e := readState(path)
	var err error
	if errors.Is(e, os.ErrNotExist) {
		err = f.write(fileDoc{Version: 1, Schedules: []Schedule{}, Occurrences: []Occurrence{}})
	} else if e != nil {
		err = ErrUnavailable
	} else {
		var doc fileDoc
		if !atomicfile.DecodeStrict(data, &doc) || validateFileDoc(doc) != nil {
			err = ErrUnavailable
		}
	}
	if err != nil {
		return nil, ErrUnavailable
	}
	return f, nil
}

func (f *File) read() (fileDoc, error) {
	data, err := readState(f.path)
	if err != nil {
		return fileDoc{}, ErrUnavailable
	}
	var doc fileDoc
	if !atomicfile.DecodeStrict(data, &doc) || validateFileDoc(doc) != nil {
		return fileDoc{}, ErrUnavailable
	}
	return doc, nil
}

func (f *File) write(doc fileDoc) error {
	data, err := json.Marshal(doc)
	if err != nil {
		return ErrUnavailable
	}
	if !f.writer.Replace(f.path, data) {
		return ErrUnavailable
	}
	return nil
}

func (f *File) withDoc(ctx context.Context, mutate func(*fileDoc) error) error {
	if f == nil {
		return ErrUnavailable
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return ErrUnavailable
	}
	doc, err := f.read()
	if err != nil {
		return err
	}
	if err := mutate(&doc); err != nil {
		return err
	}
	return f.write(doc)
}

func (f *File) Create(ctx context.Context, s Schedule) error {
	if s.Validate() != nil {
		return ErrInvalid
	}
	return f.withDoc(ctx, func(d *fileDoc) error {
		for _, current := range d.Schedules {
			if current.ID == s.ID {
				return ErrConflict
			}
		}
		for _, current := range d.Occurrences {
			if current.ScheduleID == s.ID {
				return ErrConflict
			}
		}
		d.Schedules = append(d.Schedules, s)
		return nil
	})
}

func (f *File) Get(ctx context.Context, id string) (Schedule, error) {
	var result Schedule
	err := f.withRead(ctx, func(d fileDoc) error {
		for _, s := range d.Schedules {
			if s.ID == id {
				result = s
				return nil
			}
		}
		return ErrNotFound
	})
	return result, err
}

func (f *File) List(ctx context.Context) ([]Schedule, error) {
	var out []Schedule
	err := f.withRead(ctx, func(d fileDoc) error { out = append(out, d.Schedules...); return nil })
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, err
}

func (f *File) Update(ctx context.Context, s Schedule, expected uint64) error {
	if s.Validate() != nil || expected == 0 || s.Revision != expected+1 {
		return ErrInvalid
	}
	return f.withDoc(ctx, func(d *fileDoc) error {
		for i, old := range d.Schedules {
			if old.ID == s.ID {
				if old.Revision != expected || old.Owner != s.Owner || old.PlanID != s.PlanID || old.PlanDigest != s.PlanDigest ||
					old.Cron != s.Cron || old.TimeZone != s.TimeZone || old.Mode != s.Mode || old.Missed != s.Missed || old.CreatedBy != s.CreatedBy || !old.CreatedAt.Equal(s.CreatedAt) {
					return ErrConflict
				}
				d.Schedules[i] = s
				return nil
			}
		}
		return ErrNotFound
	})
}

func readState(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxScheduleStateBytes {
		return nil, ErrUnavailable
	}
	return os.ReadFile(path)
}

func (f *File) Delete(ctx context.Context, id string, expected uint64) error {
	if expected == 0 {
		return ErrInvalid
	}
	return f.withDoc(ctx, func(d *fileDoc) error {
		for i, s := range d.Schedules {
			if s.ID != id {
				continue
			}
			if s.Revision != expected {
				return ErrConflict
			}
			for _, o := range d.Occurrences {
				if o.ScheduleID == id && (o.State == OccurrenceDispatching || o.State == OccurrenceUnknown) {
					return ErrConflict
				}
			}
			d.Schedules = append(d.Schedules[:i], d.Schedules[i+1:]...)
			return nil
		}
		return ErrNotFound
	})
}

func (f *File) ReserveOccurrence(ctx context.Context, o Occurrence) (Occurrence, bool, error) {
	if o.Validate() != nil || (o.State != OccurrencePending && o.State != OccurrenceSkipped) {
		return Occurrence{}, false, ErrInvalid
	}
	var result Occurrence
	created := false
	err := f.withDoc(ctx, func(d *fileDoc) error {
		found := false
		for _, s := range d.Schedules {
			if s.ID == o.ScheduleID {
				found = true
				break
			}
		}
		if !found {
			return ErrNotFound
		}
		for _, current := range d.Occurrences {
			if current.ScheduleID == o.ScheduleID && current.Key == o.Key {
				if !current.Scheduled.Equal(o.Scheduled) {
					return ErrConflict
				}
				result = current
				return nil
			}
		}
		d.Occurrences = append(d.Occurrences, o)
		result, created = o, true
		return nil
	})
	return result, created, err
}

func (f *File) UpdateOccurrence(ctx context.Context, o Occurrence, expected uint64) error {
	if o.Validate() != nil || expected == 0 || o.Revision != expected+1 {
		return ErrInvalid
	}
	return f.withDoc(ctx, func(d *fileDoc) error {
		for i, old := range d.Occurrences {
			if old.ScheduleID == o.ScheduleID && old.Key == o.Key {
				if old.Revision != expected || !validOccurrenceTransition(old.State, o.State) {
					return ErrConflict
				}
				d.Occurrences[i] = o
				return nil
			}
		}
		return ErrNotFound
	})
}

// requeueOccurrenceAfterAbsent is intentionally separate from UpdateOccurrence:
// Unknown -> Pending is valid only after Runtime.Resolve proves this exact key absent.
func (f *File) requeueOccurrenceAfterAbsent(ctx context.Context, next Occurrence, expected uint64) error {
	if next.Validate() != nil || next.State != OccurrencePending || expected == 0 || next.Revision != expected+1 {
		return ErrInvalid
	}
	return f.withDoc(ctx, func(d *fileDoc) error {
		for i, old := range d.Occurrences {
			if old.ScheduleID != next.ScheduleID || old.Key != next.Key {
				continue
			}
			if old.Revision != expected || old.State != OccurrenceUnknown || !old.Scheduled.Equal(next.Scheduled) || next.RunID != "" {
				return ErrConflict
			}
			d.Occurrences[i] = next
			return nil
		}
		return ErrNotFound
	})
}

func (f *File) GetOccurrence(ctx context.Context, scheduleID, key string) (Occurrence, error) {
	var result Occurrence
	err := f.withRead(ctx, func(d fileDoc) error {
		for _, o := range d.Occurrences {
			if o.ScheduleID == scheduleID && o.Key == key {
				result = o
				return nil
			}
		}
		return ErrNotFound
	})
	return result, err
}

func (f *File) ListOccurrences(ctx context.Context, scheduleID string) ([]Occurrence, error) {
	var out []Occurrence
	err := f.withRead(ctx, func(d fileDoc) error {
		for _, o := range d.Occurrences {
			if o.ScheduleID == scheduleID {
				out = append(out, o)
			}
		}
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Scheduled.Before(out[j].Scheduled) })
	return out, err
}

func (f *File) withRead(ctx context.Context, read func(fileDoc) error) error {
	if f == nil {
		return ErrUnavailable
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return ErrUnavailable
	}
	d, err := f.read()
	if err != nil {
		return err
	}
	return read(d)
}

func validateFileDoc(d fileDoc) error {
	if d.Version != 1 {
		return ErrUnavailable
	}
	seenSchedules, seenOccurrences := map[string]bool{}, map[string]bool{}
	for _, s := range d.Schedules {
		if s.Validate() != nil || seenSchedules[s.ID] {
			return ErrUnavailable
		}
		seenSchedules[s.ID] = true
	}
	for _, o := range d.Occurrences {
		key := o.ScheduleID + "\x00" + o.Key
		if o.Validate() != nil || seenOccurrences[key] {
			return ErrUnavailable
		}
		seenOccurrences[key] = true
	}
	return nil
}

func validOccurrenceTransition(old, next OccurrenceState) bool {
	if old == next {
		return true
	}
	switch old {
	case OccurrencePending:
		return next == OccurrenceDispatching || next == OccurrenceSkipped
	case OccurrenceDispatching:
		return next == OccurrenceDispatched || next == OccurrenceUnknown || next == OccurrenceBlocked
	case OccurrenceUnknown:
		return next == OccurrenceDispatched || next == OccurrenceBlocked
	default:
		return false
	}
}
