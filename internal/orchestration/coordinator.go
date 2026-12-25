// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/run"
)

// GateVerifier supplies durable evidence for a named manifest gate. An unavailable or
// unrecognized gate must return an error or false.
type GateVerifier interface {
	Allows(context.Context, ParentSnapshot, Slot) (bool, error)
}

// Coordinator advances at most one new child per pass. The ordinary Run Engine owns
// execution of every child. Repeating a pass recovers a lost create response by key.
type Coordinator struct {
	Parents       Repository
	Children      ChildRunCreator
	Runs          run.RunReader
	Gates         GateVerifier
	Canceller     ChildCanceller
	Audit         LifecycleAudit
	Clock         func() time.Time
	Worker        string
	LeaseDuration time.Duration
}

func (c *Coordinator) Reconcile(ctx context.Context, owner run.OwnerScope, id ParentID) error {
	if c == nil || c.Parents == nil || c.Children == nil || c.Runs == nil || c.Clock == nil || c.Worker == "" {
		return ErrInvalid
	}
	lease, err := c.Parents.Claim(ctx, owner, id, c.Worker, c.Clock().UTC(), c.LeaseDuration)
	if err != nil {
		return err
	}
	p, err := c.Parents.Get(ctx, owner, id)
	if err != nil {
		return err
	}
	if p.Validate() != nil {
		return run.ErrUnavailable
	}
	if p.Cancellation != nil && !p.Cancellation.AuditConfirmed {
		repo, ok := c.Parents.(LifecycleRepository)
		if !ok {
			return run.ErrUnavailable
		}
		p, err = confirmCancellationAudit(ctx, repo, c.Audit, p, c.Clock)
		if err != nil {
			return err
		}
	}
	// Refresh only through the child owner scope in the immutable manifest.
	var failures []error
	for _, link := range p.Links {
		var slot Slot
		for _, s := range p.Manifest.Slots {
			if s.ID == link.SlotID {
				slot = s
				break
			}
		}
		r, readErr := c.Runs.GetRun(ctx, slot.Owner, link.RunID)
		if readErr != nil {
			failures = append(failures, fmt.Errorf("read child %s: %w", link.RunID, readErr))
			continue
		}
		if r.ID() != link.RunID || !matchesChild(p, slot, r) {
			failures = append(failures, run.ErrPlanMismatch)
			continue
		}
		if p.Cancellation != nil && r.CancelRequestedAt().IsZero() && !r.State().Terminal() &&
			r.State() != run.RunUnknown && r.State() != run.RunInterrupted {
			if c.Canceller == nil {
				failures = append(failures, run.ErrUnavailable)
				continue
			}
			if err := c.Canceller.CancelChild(ctx, r, *p.Cancellation); err != nil {
				failures = append(failures, fmt.Errorf("cancel child %s: %w", link.RunID, err))
				continue
			}
			r, readErr = c.Runs.GetRun(ctx, slot.Owner, link.RunID)
			if readErr != nil {
				failures = append(failures, readErr)
				continue
			}
			if r.ID() != link.RunID || !matchesChild(p, slot, r) {
				failures = append(failures, run.ErrPlanMismatch)
				continue
			}
		}
		state := observedChildState(r)
		if state == "" {
			failures = append(failures, run.ErrUnavailable)
			continue
		}
		if state != link.State {
			next, updateErr := c.Parents.UpdateChild(ctx, owner, id, slot.ID, lease, link.RunID, state, c.Clock().UTC())
			err = updateErr
			if err != nil {
				failures = append(failures, err)
				continue
			}
			p = next
		}
	}
	if len(failures) > 0 {
		return errors.Join(failures...)
	}
	// Recover a create that committed before its response or link was persisted, even
	// if a gate has since closed. The existing child must remain observable.
	for _, intent := range p.Intents {
		if intent.Abandoned {
			continue
		}
		var slot Slot
		for _, s := range p.Manifest.Slots {
			if s.ID == intent.SlotID {
				slot = s
				break
			}
		}
		linked := false
		for _, l := range p.Links {
			if l.SlotID == slot.ID {
				linked = true
				break
			}
		}
		if linked {
			continue
		}
		child, found, findErr := c.Children.FindChildRun(ctx, ChildRunRequest{ParentID: p.ID, ParentOwner: p.Owner, ManifestDigest: p.ManifestDigest, Slot: slot, IdempotencyKey: intent.Key})
		if findErr != nil {
			return findErr
		}
		if !found {
			if p.Cancellation != nil || PermanentlyStopped(p, slot.ID) {
				repo, ok := c.Parents.(LifecycleRepository)
				if !ok {
					return run.ErrUnavailable
				}
				_, err = repo.AbandonIntent(ctx, owner, id, slot.ID, lease, c.Clock().UTC())
				return err
			}
			continue
		}
		return c.bind(ctx, p, slot, lease, child)
	}
	if p.Cancellation != nil || p.State == CancelRequested || terminal(p.State) {
		return nil
	}
	for _, slot := range p.Manifest.Slots {
		if !eligible(p, slot) {
			continue
		}
		allowed, gateErr := checkGate(ctx, c.Gates, c.Runs, p, slot)
		if gateErr != nil {
			return gateErr
		}
		if !allowed {
			continue
		}
		key, err := ChildIdempotencyKey(p.Owner, p.ID, p.ManifestDigest, slot.ID)
		if err != nil {
			return err
		}
		request := ChildRunRequest{ParentID: p.ID, ParentOwner: p.Owner, ManifestDigest: p.ManifestDigest, Slot: slot, IdempotencyKey: key, Lease: lease}
		// Persist the launch decision under the current fence before creating a Run.
		if _, err = c.Parents.ReserveChild(ctx, owner, id, slot.ID, lease, c.Clock().UTC()); err != nil {
			return err
		}
		child, found, err := c.Children.FindChildRun(ctx, request)
		if err != nil {
			return err
		}
		if !found {
			// Check the lease immediately before invoking the idempotent creation boundary.
			current, readErr := c.Parents.Get(ctx, owner, id)
			if readErr != nil {
				return readErr
			}
			if current.Lease != lease || !c.Clock().Before(lease.ExpiresAt) || current.State == CancelRequested {
				return ErrFenced
			}
			child, err = c.Children.CreateChildRun(ctx, request)
			if err != nil {
				return err
			}
		}
		return c.bind(ctx, p, slot, lease, child)
	}
	return nil
}

func (c *Coordinator) bind(ctx context.Context, p ParentSnapshot, slot Slot, lease Lease, child run.RunID) error {
	if child == "" {
		return run.ErrUnavailable
	}
	r, err := c.Runs.GetRun(ctx, slot.Owner, child)
	if err != nil {
		return err
	}
	if r.ID() != child || !matchesChild(p, slot, r) {
		return run.ErrPlanMismatch
	}
	state := observedChildState(r)
	if state == "" {
		return run.ErrUnavailable
	}
	_, err = c.Parents.BindChild(ctx, p.Owner, p.ID, slot.ID, lease, child, state, c.Clock().UTC())
	return err
}

func matchesChild(p ParentSnapshot, slot Slot, child run.Run) bool {
	key, err := ChildIdempotencyKey(p.Owner, p.ID, p.ManifestDigest, slot.ID)
	return err == nil && child.Owner().Equal(slot.Owner) && child.IdempotencyKey() == run.IdempotencyKey(key)
}

// MatchesChild verifies the durable per-slot identity before exposing a linked Run.
func MatchesChild(p ParentSnapshot, slot Slot, child run.Run) bool {
	return matchesChild(p, slot, child)
}

// ObservedChildState applies the same success evidence checks as the coordinator.
func ObservedChildState(child run.Run) State { return observedChildState(child) }

func childState(s run.RunState) State {
	switch s {
	case run.RunDraft, run.RunPlanned, run.RunAwaitingApproval, run.RunApproved, run.RunQueued:
		return Ready
	case run.RunRunning, run.RunVerifying:
		return Running
	case run.RunSucceeded:
		return Succeeded
	case run.RunPartiallySucceeded:
		return PartiallySucceeded
	case run.RunFailed, run.RunExpired:
		return Failed
	case run.RunBlocked:
		return Blocked
	case run.RunInterrupted, run.RunUnknown:
		return Unknown
	case run.RunCancelRequested:
		return CancelRequested
	case run.RunCancelled:
		return Cancelled
	}
	return ""
}

// A damaged or incomplete success snapshot cannot release a dependency.
func observedChildState(child run.Run) State {
	if child.State() == run.RunSucceeded && !verifiedSuccess(child) {
		return Unknown
	}
	return childState(child.State())
}

func verifiedSuccess(child run.Run) bool {
	outcome := child.Outcome()
	return child.State() == run.RunSucceeded && len(child.StepIDs()) > 0 &&
		outcome.Succeeded() == len(child.StepIDs()) && outcome.Failed() == 0 &&
		outcome.Blocked() == 0 && !outcome.HasUnknownOutcome()
}

// eligible checks durable reservations, outcomes, dependencies and wave barriers.
// The repository repeats this check while holding its write lock.
func eligible(p ParentSnapshot, slot Slot) bool {
	links := make(map[SlotID]ChildLink, len(p.Links))
	active, teamActive := 0, 0
	for _, l := range p.Links {
		links[l.SlotID] = l
		if l.State == Unknown {
			return false
		}
		if l.State == Ready || l.State == Running || l.State == Pending || l.State == Blocked || l.State == CancelRequested {
			active++
			for _, s := range p.Manifest.Slots {
				if s.ID == l.SlotID && s.Owner.Equal(slot.Owner) {
					teamActive++
					break
				}
			}
		}
		if p.Manifest.FailurePolicy == StopScheduling && (l.State == Failed || l.State == Blocked || l.State == Cancelled || l.State == PartiallySucceeded || l.State == Unknown) {
			return false
		}
	}
	for _, intent := range p.Intents {
		if intent.Abandoned {
			continue
		}
		if intent.SlotID == slot.ID {
			continue
		}
		if _, linked := links[intent.SlotID]; linked {
			continue
		}
		active++
		for _, s := range p.Manifest.Slots {
			if s.ID == intent.SlotID && s.Owner.Equal(slot.Owner) {
				teamActive++
				break
			}
		}
	}
	if _, exists := links[slot.ID]; exists || active >= int(p.Manifest.MaxConcurrency) || teamActive >= int(p.Manifest.MaxConcurrentPerTeam) {
		return false
	}
	for _, dep := range slot.DependsOn {
		if l, ok := links[dep]; !ok || l.State != Succeeded {
			return false
		}
	}
	effective := map[SlotID]State{}
	for _, l := range effectiveLinks(p) {
		effective[l.SlotID] = l.State
	}
	for _, earlier := range p.Manifest.Slots {
		if earlier.Wave < slot.Wave {
			state := effective[earlier.ID]
			_, real := links[earlier.ID]
			if (state == Blocked && real) || (state != Succeeded && state != Failed && state != Blocked && state != Cancelled && state != PartiallySucceeded) {
				return false
			}
		}
	}
	return true
}
