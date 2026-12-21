// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"
)

// leaseHeartbeat owns the renewal goroutine for exactly one claimed Step. Every
// fenced repository mutation is serialized with renewal so it uses the current
// LeaseRevision. Close cancels and joins the goroutine deterministically.
type leaseHeartbeat struct {
	mu     sync.Mutex
	lease  Lease
	lost   error
	cancel context.CancelFunc
	done   chan struct{}
}

func (e *Engine) startLeaseHeartbeat(parent context.Context, req Request, step Step) (*leaseHeartbeat, context.Context) {
	ctx, cancel := context.WithCancel(parent)
	h := &leaseHeartbeat{lease: step.Lease, cancel: cancel, done: make(chan struct{})}
	interval := e.deps.HeartbeatInterval
	if interval <= 0 {
		interval = req.LeaseDuration / 3
	}
	if interval <= 0 {
		interval = time.Millisecond
	}
	go func() {
		defer close(h.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				h.mu.Lock()
				if h.lost != nil {
					h.mu.Unlock()
					return
				}
				current := h.lease
				// Use the remaining lease window rather than an arbitrary fraction of the
				// configured duration. File-backed repositories can need longer fsyncs under
				// CI load; leave one heartbeat interval as a safety margin before expiry.
				remaining := current.ExpiresAt.Sub(e.deps.Clock())
				renewTimeout := remaining - interval
				if renewTimeout <= 0 {
					h.lost = ErrFenced
					h.mu.Unlock()
					cancel()
					return
				}
				renewCtx, renewCancel := context.WithTimeout(ctx, renewTimeout)
				next, err := e.deps.Repository.RenewLease(renewCtx, LeaseRenewalRequest{
					Owner: req.Owner, RunID: req.RunID, StepID: step.ID, WorkerID: req.WorkerID,
					FencingToken: current.FencingToken, LeaseRevision: current.Revision,
					LeaseDuration: req.LeaseDuration,
					CommandID:     stableID("lease", step.ID, strconv.FormatUint(current.FencingToken, 10), strconv.FormatUint(current.Revision, 10)),
				})
				renewCancel()
				if err != nil || next.Owner != current.Owner || next.FencingToken != current.FencingToken ||
					next.Revision != current.Revision+1 || !next.ExpiresAt.After(current.ExpiresAt) || !next.ExpiresAt.After(e.deps.Clock()) {
					if err == nil {
						h.lost = ErrFenced
					} else {
						h.lost = errors.Join(ErrFenced, err)
					}
					h.mu.Unlock()
					cancel()
					return
				}
				h.lease = next
				h.mu.Unlock()
			}
		}
	}()
	return h, ctx
}

func (h *leaseHeartbeat) withLease(fn func(Lease) error) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.lost != nil {
		return h.lost
	}
	return fn(h.lease)
}

func (h *leaseHeartbeat) current() Lease {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lease
}

func (h *leaseHeartbeat) err() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.lost
}

func (h *leaseHeartbeat) close() {
	if h == nil {
		return
	}
	h.cancel()
	<-h.done
}
