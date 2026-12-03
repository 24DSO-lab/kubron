// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package revisioncoord provides the process-local serialization boundary shared by
// security-sensitive File repositories and CommitPlan.
package revisioncoord

import (
	"context"
	"errors"
	"sync"
)

var (
	ErrUnavailable = errors.New("revision coordinator unavailable")
	ErrNested      = errors.New("nested revision coordinator acquisition")
)

type contextKey struct{}

// Coordinator serializes all operations that participate in a File store's revision
// fence. Construct exactly one Coordinator per File store and inject that same instance
// into every participating repository.
type Coordinator struct {
	once sync.Once
	gate chan struct{}
}

func New() *Coordinator {
	c := &Coordinator{}
	c.once.Do(func() {
		c.gate = make(chan struct{}, 1)
		c.gate <- struct{}{}
	})
	return c
}

func (c *Coordinator) valid() bool { return c != nil && c.gate != nil }

// WithExclusive executes fn while holding the store-wide revision fence. The callback
// receives a derived context; passing it to nested repository calls lets them detect
// accidental recursive acquisition. The fence is held until fn returns, including
// durable-write confirmation.
func (c *Coordinator) WithExclusive(ctx context.Context, fn func(context.Context) error) error {
	if !c.valid() || ctx == nil || fn == nil {
		return ErrUnavailable
	}
	if ctx.Value(contextKey{}) == c {
		return ErrNested
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-c.gate:
	}
	defer func() { c.gate <- struct{}{} }()
	if err := ctx.Err(); err != nil {
		return err
	}
	locked := context.WithValue(ctx, contextKey{}, c)
	return fn(locked)
}

// Held reports whether ctx was derived by WithExclusive for this exact coordinator.
func (c *Coordinator) Held(ctx context.Context) bool {
	return c.valid() && ctx != nil && ctx.Value(contextKey{}) == c
}

// RequireHeld fails closed when a security-sensitive read or write is attempted without
// the shared per-store fence.
func (c *Coordinator) RequireHeld(ctx context.Context) error {
	if !c.Held(ctx) {
		return ErrUnavailable
	}
	return nil
}
