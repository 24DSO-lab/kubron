// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package schedule

import (
	"context"
	"errors"
	"time"
)

const defaultPoll = 15 * time.Second

// Dispatcher must resolve a possibly committed Run before attempting dispatch again.
// Create must use Occurrence.Key as its Run idempotency key.
type Dispatcher interface {
	Resolve(context.Context, Schedule, Occurrence) (runID string, found bool, err error)
	Create(context.Context, Schedule, Occurrence) (runID string, err error)
}

type Runtime struct {
	repo     Repository
	dispatch Dispatcher
	now      func() time.Time
	poll     time.Duration
}

func NewRuntime(repo Repository, dispatch Dispatcher, poll time.Duration, now func() time.Time) (*Runtime, error) {
	if repo == nil || dispatch == nil {
		return nil, ErrInvalid
	}
	if poll <= 0 {
		poll = defaultPoll
	}
	if now == nil {
		now = time.Now
	}
	return &Runtime{repo: repo, dispatch: dispatch, poll: poll, now: now}, nil
}

// Start runs in the owning Desktop process and returns when that process context ends.
func (r *Runtime) Start(ctx context.Context) {
	if r == nil {
		return
	}
	_ = r.Tick(ctx)
	t := time.NewTicker(r.poll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			_ = r.Tick(ctx)
		}
	}
}

// Tick reserves due occurrences durably before dispatch. Unknown results are read back by
// the same occurrence key; only a proven absence permits a new idempotent create attempt.
func (r *Runtime) Tick(ctx context.Context) error {
	if r == nil {
		return ErrUnavailable
	}
	schedules, err := r.repo.List(ctx)
	if err != nil {
		return err
	}
	now := r.now().UTC()
	for _, s := range schedules {
		if err := r.reconcile(ctx, s); err != nil {
			return err
		}
		if !s.Enabled {
			continue
		}
		if err := r.reserveDue(ctx, s, now); err != nil {
			return err
		}
		occurrences, err := r.repo.ListOccurrences(ctx, s.ID)
		if err != nil {
			return err
		}
		for _, o := range occurrences {
			if o.State == OccurrencePending {
				if err := r.dispatchOne(ctx, s, o); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (r *Runtime) reconcile(ctx context.Context, s Schedule) error {
	occurrences, err := r.repo.ListOccurrences(ctx, s.ID)
	if err != nil {
		return err
	}
	for _, o := range occurrences {
		if o.State != OccurrenceUnknown && o.State != OccurrenceDispatching {
			continue
		}
		if o.State == OccurrenceDispatching {
			next := o
			next.State = OccurrenceUnknown
			next.Revision++
			next.UpdatedAt = r.now().UTC()
			if err := r.repo.UpdateOccurrence(ctx, next, o.Revision); err != nil {
				return err
			}
			o = next
		}
		runID, found, resolveErr := r.dispatch.Resolve(ctx, s, o)
		if resolveErr != nil {
			if errors.Is(resolveErr, ErrRejected) {
				next := o
				next.State = OccurrenceBlocked
				next.Revision++
				next.UpdatedAt = r.now().UTC()
				if err := r.repo.UpdateOccurrence(ctx, next, o.Revision); err != nil {
					return err
				}
			}
			continue
		}
		if found {
			if !opaqueID(runID) {
				continue
			}
			next := o
			next.State = OccurrenceDispatched
			next.RunID = runID
			next.Revision++
			next.UpdatedAt = r.now().UTC()
			if err := r.repo.UpdateOccurrence(ctx, next, o.Revision); err != nil {
				return err
			}
			continue
		}
		// Resolve returning (false, nil) proves absence for this exact occurrence key.
		// Only this path may requeue Unknown for a same-key idempotent Create retry.
		next := o
		next.State = OccurrencePending
		next.Revision++
		next.UpdatedAt = r.now().UTC()
		if err := r.repo.requeueOccurrenceAfterAbsent(ctx, next, o.Revision); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) reserveDue(ctx context.Context, s Schedule, now time.Time) error {
	occurrences, err := r.repo.ListOccurrences(ctx, s.ID)
	if err != nil {
		return err
	}
	anchor := s.CreatedAt
	for _, o := range occurrences {
		if o.Scheduled.After(anchor) {
			anchor = o.Scheduled
		}
	}
	var due []time.Time
	limitHit := false
	for i := 0; i < 1000; i++ {
		next, err := s.Next(anchor)
		if err != nil {
			return err
		}
		if next.After(now) {
			break
		}
		due = append(due, next)
		anchor = next
		if i == 999 {
			limitHit = true
		}
	}
	if limitHit {
		next, err := s.Next(anchor)
		if err != nil {
			return err
		}
		if !next.After(now) {
			return ErrUnavailable
		}
	}
	if len(due) == 0 {
		return nil
	}
	for i, at := range due {
		state := OccurrencePending
		if s.Missed == MissedSkip && at.Before(now.Add(-r.poll)) {
			state = OccurrenceSkipped
		}
		if s.Missed == MissedCoalesce && i != len(due)-1 {
			state = OccurrenceSkipped
		}
		o := Occurrence{ScheduleID: s.ID, Key: OccurrenceKey(s.ID, at), Scheduled: at.UTC(), State: state,
			UpdatedAt: now, Revision: 1}
		if _, _, err := r.repo.ReserveOccurrence(ctx, o); err != nil {
			return err
		}
	}
	return nil
}

func (r *Runtime) dispatchOne(ctx context.Context, s Schedule, o Occurrence) error {
	dispatching := o
	dispatching.State = OccurrenceDispatching
	dispatching.Revision++
	dispatching.UpdatedAt = r.now().UTC()
	if err := r.repo.UpdateOccurrence(ctx, dispatching, o.Revision); err != nil {
		return err
	}
	runID, err := r.dispatch.Create(ctx, s, dispatching)
	if err != nil {
		if errors.Is(err, ErrRejected) {
			blocked := dispatching
			blocked.State = OccurrenceBlocked
			blocked.Revision++
			blocked.UpdatedAt = r.now().UTC()
			return r.repo.UpdateOccurrence(ctx, blocked, dispatching.Revision)
		}
		unknown := dispatching
		unknown.State = OccurrenceUnknown
		unknown.Revision++
		unknown.UpdatedAt = r.now().UTC()
		return r.repo.UpdateOccurrence(ctx, unknown, dispatching.Revision)
	}
	if !opaqueID(runID) {
		return ErrUnavailable
	}
	done := dispatching
	done.State = OccurrenceDispatched
	done.RunID = runID
	done.Revision++
	done.UpdatedAt = r.now().UTC()
	return r.repo.UpdateOccurrence(ctx, done, dispatching.Revision)
}
