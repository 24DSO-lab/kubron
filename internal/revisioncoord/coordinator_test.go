// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package revisioncoord

import (
	"context"
	"errors"
	"os"
	"path/filepath"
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
		_ = c.WithExclusive(context.Background(), func(context.Context) error {
			close(entered)
			<-release
			return nil
		})
	}()
	<-entered
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.WithExclusive(ctx, func(context.Context) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("got %v", err)
	}
	close(release)
}

func TestDurableFenceAdvancesAndSurvivesReopen(t *testing.T) {
	root := t.TempDir()
	first, err := OpenFile(root)
	if err != nil {
		t.Fatalf("open fence: %v", err)
	}

	var revision uint64
	if err := first.WithExclusive(context.Background(), func(ctx context.Context) error {
		var err error
		revision, err = first.Advance(ctx)
		return err
	}); err != nil {
		t.Fatalf("advance fence: %v", err)
	}
	if revision != 2 {
		t.Fatalf("revision = %d, want 2", revision)
	}

	reopened, err := OpenFile(root)
	if err != nil {
		t.Fatalf("reopen fence: %v", err)
	}
	if err := reopened.WithExclusive(context.Background(), func(ctx context.Context) error {
		got, err := reopened.Current(ctx)
		if err != nil {
			return err
		}
		if got != 2 {
			t.Fatalf("reopened revision = %d, want 2", got)
		}
		next, err := reopened.Advance(ctx)
		if err != nil {
			return err
		}
		if next != 3 {
			t.Fatalf("next revision = %d, want 3", next)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDurableFenceRequiresCoordinatorAndRejectsCorruption(t *testing.T) {
	root := t.TempDir()
	c, err := OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Advance(context.Background()); err == nil {
		t.Fatal("Advance without the shared coordinator must fail")
	}
	if err := os.WriteFile(filepath.Join(root, "revision-fence.json"), []byte(`{"version":99,"domain":"local","revision":4}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(root); err == nil {
		t.Fatal("unsupported fence format must fail closed")
	}
	if err := os.WriteFile(filepath.Join(root, "revision-fence.json"), []byte(`{"version":1,"domain":"local","revision":0}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenFile(root); err == nil {
		t.Fatal("zero fence revision must fail closed")
	}
}
