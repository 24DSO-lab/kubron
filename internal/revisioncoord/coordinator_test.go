// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package revisioncoord

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
)

func TestWithExclusiveSerializesAndRejectsNestedAcquisition(t *testing.T) {
	c := New()
	var active atomic.Int32
	var overlap atomic.Bool
	const workers = 12
	done := make(chan error, workers)
	for i := 0; i < workers; i++ {
		go func() {
			done <- c.WithExclusive(context.Background(), func(ctx context.Context) error {
				if active.Add(1) != 1 {
					overlap.Store(true)
				}
				if err := c.RequireHeld(ctx); err != nil {
					return err
				}
				if err := c.WithExclusive(ctx, func(context.Context) error { return nil }); !errors.Is(err, ErrNested) {
					return errors.New("nested acquisition was not rejected")
				}
				active.Add(-1)
				return nil
			})
		}()
	}
	for i := 0; i < workers; i++ {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if overlap.Load() {
		t.Fatal("exclusive operations overlapped")
	}
}

func TestWithExclusiveHonorsCancellation(t *testing.T) {
	c := New()
	release := make(chan struct{})
	entered := make(chan struct{})
	go func() {
		_ = c.WithExclusive(context.Background(), func(context.Context) error { close(entered); <-release; return nil })
	}()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.WithExclusive(ctx, func(context.Context) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	close(release)
}
