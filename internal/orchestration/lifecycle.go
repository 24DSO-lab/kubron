// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/24DSO-lab/kubron/internal/run"
)

func terminal(s State) bool {
	switch s {
	case Succeeded, PartiallySucceeded, Failed, Cancelled:
		return true
	}
	return false
}

// AggregateState keeps unresolved dispatches visible, including during cancellation.
func AggregateState(links []ChildLink, slotCount int, cancelRequested bool) (State, error) {
	if slotCount < 1 || len(links) > slotCount {
		return "", ErrInvalid
	}
	var success, partial, failed, blocked, unknown, active, cancelled int
	for _, l := range links {
		switch l.State {
		case Succeeded:
			success++
		case PartiallySucceeded:
			partial++
		case Failed:
			failed++
		case Blocked:
			blocked++
		case Unknown:
			unknown++
		case Pending, Ready, Running, CancelRequested:
			active++
		case Cancelled:
			cancelled++
		default:
			return "", ErrInvalid
		}
	}
	if cancelRequested {
		if active+unknown+blocked > 0 {
			return CancelRequested, nil
		}
		if success+partial > 0 {
			return PartiallySucceeded, nil
		}
		if failed > 0 {
			return Failed, nil
		}
		return Cancelled, nil
	}
	if unknown > 0 {
		return Unknown, nil
	}
	if active > 0 {
		return Running, nil
	}
	if blocked > 0 {
		return Blocked, nil
	}
	if len(links) < slotCount {
		if len(links) == 0 {
			return Pending, nil
		}
		return Running, nil
	}
	if partial > 0 || (success > 0 && failed+cancelled > 0) {
		return PartiallySucceeded, nil
	}
	if failed > 0 {
		return Failed, nil
	}
	if cancelled > 0 {
		return Cancelled, nil
	}
	return Succeeded, nil
}

// effectiveLinks includes slots that can no longer be scheduled under the manifest.
func effectiveLinks(p ParentSnapshot) []ChildLink {
	links := append([]ChildLink(nil), p.Links...)
	states := map[SlotID]State{}
	for _, l := range links {
		states[l.SlotID] = l.State
	}
	slots := append([]Slot(nil), p.Manifest.Slots...)
	sort.Slice(slots, func(i, j int) bool { return slots[i].Wave < slots[j].Wave })
	stop := false
	for _, l := range links {
		if l.State == Failed || l.State == PartiallySucceeded || l.State == Cancelled {
			stop = true
		}
	}
	for _, s := range slots {
		if _, ok := states[s.ID]; ok {
			continue
		}
		blocked := stop && p.Manifest.FailurePolicy == StopScheduling
		for _, dep := range s.DependsOn {
			d := states[dep]
			if d == Failed || d == PartiallySucceeded || d == Cancelled || d == Blocked {
				blocked = true
			}
		}
		if blocked {
			states[s.ID] = Blocked
			links = append(links, ChildLink{SlotID: s.ID, State: Blocked})
		}
	}
	return links
}

// ObservedSlotStates projects the coordinator's effective links onto every slot.
// An unresolved launch may already have created a Run, so it remains unknown
// until a link is persisted. Callers must verify linked Runs before exposing them.
func ObservedSlotStates(p ParentSnapshot) map[SlotID]State {
	states := make(map[SlotID]State, len(p.Manifest.Slots))
	for _, slot := range p.Manifest.Slots {
		states[slot.ID] = Pending
	}
	linked := make(map[SlotID]bool, len(p.Links))
	for _, link := range p.Links {
		linked[link.SlotID] = true
	}
	for _, link := range effectiveLinks(p) {
		states[link.SlotID] = link.State
	}
	for _, intent := range p.Intents {
		if !intent.Abandoned && !linked[intent.SlotID] {
			states[intent.SlotID] = Unknown
		}
	}
	return states
}

func RecomputeAggregateState(p *ParentSnapshot) error {
	if p == nil {
		return ErrInvalid
	}
	links := effectiveLinks(*p)
	// Synthetic blocked slots are settled for aggregation. Real blocked Runs can resume.
	for i := range links {
		if links[i].State == Blocked {
			real := false
			for _, l := range p.Links {
				if l.SlotID == links[i].SlotID {
					real = true
					break
				}
			}
			if !real {
				links[i].State = Cancelled
			}
		}
	}
	cancelling := p.Cancellation != nil || p.State == CancelRequested
	state, err := AggregateState(links, len(p.Manifest.Slots), cancelling)
	if err != nil {
		return err
	}
	linked := map[SlotID]bool{}
	for _, l := range p.Links {
		linked[l.SlotID] = true
	}
	for _, intent := range p.Intents {
		if !linked[intent.SlotID] && !intent.Abandoned {
			if cancelling {
				state = CancelRequested
			} else if state != Unknown {
				state = Running
			}
			break
		}
	}
	if !cancelling {
		for _, l := range p.Links {
			if l.State == Blocked && state != Unknown {
				state = Blocked
				break
			}
		}
	}
	if !CanTransition(p.State, state) {
		return ErrInvalid
	}
	p.State = state
	return nil
}

// CanTransition permits reconciliation of nonterminal states and freezes final outcomes.
func CanTransition(from, to State) bool {
	if !validState(from) || !validState(to) {
		return false
	}
	if from == to {
		return true
	}
	if terminal(from) {
		return false
	}
	if from == CancelRequested {
		return to == Cancelled || to == PartiallySucceeded || to == Failed
	}
	if to == Pending || to == Ready {
		return false
	}
	return true
}

// RequestCancellation applies an audited cancellation under the repository lock.
// Replays preserve the original actor and audit reference.
func RequestCancellation(p *ParentSnapshot, c Cancellation, now time.Time) (bool, error) {
	if p == nil || c.Actor.Validate() != nil || !opaque(c.AuditEventID) || !opaque(c.Reason) ||
		c.RequestedAt.IsZero() || now.IsZero() || now.Before(p.UpdatedAt) {
		return false, ErrInvalid
	}
	if p.Cancellation != nil {
		if p.Cancellation.AuditEventID == c.AuditEventID && p.Cancellation.Actor == c.Actor && p.Cancellation.Reason == c.Reason {
			return false, nil
		}
		return false, ErrConflict
	}
	if terminal(p.State) {
		return false, ErrFenced
	}
	c.RequestedAt = c.RequestedAt.UTC()
	c.AuditConfirmed = false
	p.Cancellation = &c
	p.State = CancelRequested
	if err := RecomputeAggregateState(p); err != nil {
		return false, err
	}
	p.Version++
	p.UpdatedAt = now.UTC()
	return true, nil
}

// AbandonIntent closes an uncreated reservation after a fenced lookup following cancellation.
// The caller must first establish that no child exists through the ordinary Run service.
func AbandonIntent(p *ParentSnapshot, slot SlotID, lease Lease, now time.Time) (bool, error) {
	if p == nil || (p.Cancellation == nil && !PermanentlyStopped(*p, slot)) || !LeaseValid(p.Lease, lease, now) {
		return false, ErrFenced
	}
	for _, l := range p.Links {
		if l.SlotID == slot {
			return false, ErrConflict
		}
	}
	for i := range p.Intents {
		if p.Intents[i].SlotID == slot {
			if p.Intents[i].Abandoned {
				return false, nil
			}
			p.Intents[i].Abandoned = true
			if err := RecomputeAggregateState(p); err != nil {
				return false, err
			}
			p.Version++
			p.UpdatedAt = now.UTC()
			return true, nil
		}
	}
	return false, run.ErrNotFound
}

// PermanentlyStopped identifies reservations whose scheduling gate cannot reopen.
func PermanentlyStopped(p ParentSnapshot, slot SlotID) bool {
	stopped := map[SlotID]bool{}
	anyFailure := false
	for _, l := range p.Links {
		if l.State == Failed || l.State == PartiallySucceeded || l.State == Cancelled {
			stopped[l.SlotID], anyFailure = true, true
		}
	}
	slots := append([]Slot(nil), p.Manifest.Slots...)
	sort.Slice(slots, func(i, j int) bool { return slots[i].Wave < slots[j].Wave })
	for _, s := range slots {
		if anyFailure && p.Manifest.FailurePolicy == StopScheduling {
			stopped[s.ID] = true
		}
		for _, dep := range s.DependsOn {
			if stopped[dep] {
				stopped[s.ID] = true
			}
		}
	}
	return stopped[slot]
}

// SetChildState enforces immutable terminal child outcomes in both repositories.
func SetChildState(p *ParentSnapshot, slot SlotID, child run.RunID, state State, now time.Time) (bool, error) {
	if p == nil || !validState(state) || now.IsZero() || now.Before(p.UpdatedAt) {
		return false, ErrInvalid
	}
	for i, l := range p.Links {
		if l.SlotID != slot || l.RunID != child {
			continue
		}
		if l.State == state {
			return false, nil
		}
		if terminal(l.State) || terminal(p.State) {
			return false, ErrFenced
		}
		p.Links[i].State = state
		p.Links[i].UpdatedAt = now.UTC()
		if err := RecomputeAggregateState(p); err != nil {
			return false, err
		}
		p.Version++
		p.UpdatedAt = now.UTC()
		return true, nil
	}
	return false, run.ErrNotFound
}

// LifecycleRepository adds cancellation and recovery transactions to parent persistence.
type LifecycleRepository interface {
	Repository
	RequestCancellation(context.Context, run.OwnerScope, ParentID, Cancellation, time.Time) (ParentSnapshot, error)
	AbandonIntent(context.Context, run.OwnerScope, ParentID, SlotID, Lease, time.Time) (ParentSnapshot, error)
	ConfirmCancellationAudit(context.Context, run.OwnerScope, ParentID, string, time.Time) (ParentSnapshot, error)
}

// ConfirmCancellationAudit records the durable audit outcome without changing lifecycle state.
func ConfirmCancellationAudit(p *ParentSnapshot, eventID string, now time.Time) (bool, error) {
	if p == nil || p.Cancellation == nil || p.Cancellation.AuditEventID != eventID || now.IsZero() || now.Before(p.UpdatedAt) {
		return false, ErrInvalid
	}
	if p.Cancellation.AuditConfirmed {
		return false, nil
	}
	p.Cancellation.AuditConfirmed = true
	p.Version++
	p.UpdatedAt = now.UTC()
	return true, nil
}

// ParentWork identifies an aggregate for recovery without exposing its contents.
type ParentWork struct {
	Owner run.OwnerScope
	ID    ParentID
}

// RecoverySource pages nonterminal parents by their globally unique ID.
type RecoverySource interface {
	ListParentWork(context.Context, ParentID, int) ([]ParentWork, error)
}

// RecoverPage re-reads durable evidence under a new lease for each parent.
// The caller resumes at the returned cursor and starts a new sweep at the end.
func (c *Coordinator) RecoverPage(ctx context.Context, source RecoverySource, after ParentID, limit int) (ParentID, error) {
	if source == nil || limit < 1 || limit > 1000 {
		return "", ErrInvalid
	}
	work, err := source.ListParentWork(ctx, after, limit)
	if err != nil {
		return after, err
	}
	var failures []error
	for _, w := range work {
		if err := c.Reconcile(ctx, w.Owner, w.ID); err != nil && !errors.Is(err, ErrFenced) {
			failures = append(failures, fmt.Errorf("recover parent %s: %w", w.ID, err))
		}
	}
	var next ParentID
	if len(work) == limit {
		next = work[len(work)-1].ID
	}
	return next, errors.Join(failures...)
}

// RunRecovery performs an immediate restart sweep and then polls until the
// owning application runtime stops. Each pass uses the same fenced coordinator.
func (c *Coordinator) RunRecovery(ctx context.Context, source RecoverySource, interval time.Duration, report func(error)) error {
	if c == nil || source == nil || ctx == nil || interval <= 0 || report == nil {
		return ErrInvalid
	}
	for {
		var cursor ParentID
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			next, err := c.RecoverPage(ctx, source, cursor, 100)
			if err != nil {
				report(err)
			}
			if next == "" || next == cursor {
				break
			}
			cursor = next
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}
