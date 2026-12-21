// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package revisioncoord provides the process-local serialization boundary shared by
// security-sensitive File repositories and CommitPlan.
package revisioncoord

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
)

var (
	ErrUnavailable  = errors.New("revision coordinator unavailable")
	ErrNested       = errors.New("nested revision coordinator acquisition")
	ErrFenceCorrupt = errors.New("revision fence is unavailable")
)

type contextKey struct{}

type fenceDocument struct {
	Version  int    `json:"version"`
	Domain   string `json:"domain"`
	Revision uint64 `json:"revision"`
}

// Coordinator serializes all operations that participate in a File store's revision
// fence. Construct exactly one Coordinator per File store and inject that same instance
// into every participating repository.
type Coordinator struct {
	once          sync.Once
	gate          chan struct{}
	mu            sync.Mutex
	fencePath     string
	fenceRevision uint64
	writer        atomicfile.Writer
	poisoned      bool
}

func New() *Coordinator {
	c := &Coordinator{writer: atomicfile.Writer{FS: atomicfile.OS{}}}
	c.once.Do(func() {
		c.gate = make(chan struct{}, 1)
		c.gate <- struct{}{}
	})
	return c
}

// OpenFile opens the durable, process-local fence for one Desktop File graph.
// The fence is stored beside the repositories and is advanced before every
// security-relevant domain mutation. A missing file is initialized durably;
// malformed or unsupported state fails closed.
func OpenFile(root string) (*Coordinator, error) {
	if root == "" {
		return nil, ErrUnavailable
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, ErrUnavailable
	}

	path := filepath.Join(root, "revision-fence.json")
	c := New()
	c.fencePath = path

	raw, err := (atomicfile.OS{}).ReadFile(path, 4096)
	if errors.Is(err, os.ErrNotExist) {
		// Revision 1 establishes a new local epoch. It prevents pre-fence
		// Plans (which could not have observed a durable fence) from being accepted.
		if !c.persistFence(1) {
			return nil, ErrFenceCorrupt
		}
		c.fenceRevision = 1
		return c, nil
	}
	if err != nil {
		return nil, ErrFenceCorrupt
	}

	var doc fenceDocument
	if !atomicfile.DecodeStrict(raw, &doc) || doc.Version != 1 || doc.Domain != "local" || doc.Revision == 0 {
		return nil, ErrFenceCorrupt
	}
	c.fenceRevision = doc.Revision
	return c, nil
}

// Advance durably advances the local fence. Call it while holding this exact
// coordinator and before changing a protected domain file. A crash after the
// advance only creates a conservative revision gap.
func (c *Coordinator) Advance(ctx context.Context) (uint64, error) {
	if !c.Held(ctx) {
		return 0, ErrUnavailable
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.poisoned || c.fenceRevision == ^uint64(0) {
		return 0, ErrFenceCorrupt
	}
	next := c.fenceRevision + 1
	if c.fencePath != "" && !c.persistFence(next) {
		c.poisoned = true
		return 0, ErrFenceCorrupt
	}
	c.fenceRevision = next
	return next, nil
}

// Current returns the current fence while the shared boundary is held.
func (c *Coordinator) Current(ctx context.Context) (uint64, error) {
	if !c.Held(ctx) {
		return 0, ErrUnavailable
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	if c.poisoned {
		return 0, ErrFenceCorrupt
	}
	return c.fenceRevision, nil
}

func (c *Coordinator) persistFence(revision uint64) bool {
	raw, err := json.Marshal(fenceDocument{Version: 1, Domain: "local", Revision: revision})
	if err != nil {
		return false
	}
	return c.writer.Replace(c.fencePath, raw)
}

func (c *Coordinator) valid() bool {
	return c != nil && c.gate != nil
}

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
