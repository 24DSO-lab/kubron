// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/jobs"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type testInboxJobLocker struct {
	acquired int
	released int
}

func (l *testInboxJobLocker) Acquire(context.Context) bool {
	l.acquired++
	return true
}
func (l *testInboxJobLocker) Release() { l.released++ }

var _ jobs.Locker = (*testInboxJobLocker)(nil)

func TestNewInboxJobRequiresWorker(t *testing.T) {
	if job := NewInboxJob(nil, nil, nil); job != nil {
		t.Fatalf("NewInboxJob(nil) = %+v, want nil", job)
	}
}

func TestNewInboxJobUsesDedicatedLockOnlyForClaimPhase(t *testing.T) {
	lock := &testInboxJobLocker{}
	job := NewInboxJob(&trigger.Worker{}, lock, nil)
	if job == nil {
		t.Fatal("configured inbox worker must produce a job")
	}
	if job.Lock != nil || !job.NoDefaultLock {
		t.Fatal("inbox scanner must opt out of the jobs runner's persistent/shared leader lock")
	}
	if _, err := job.Run(context.Background()); err == nil {
		t.Fatal("incomplete worker must fail closed")
	}
	if lock.acquired != 1 || lock.released != 1 {
		t.Fatalf("scanner lock must be acquired and released within one claim phase: acquired=%d released=%d", lock.acquired, lock.released)
	}
	if job.Name != "trigger inbox" || job.Every != inboxWorkerInterval {
		t.Fatalf("unexpected inbox job configuration: %#v", job)
	}
}

func TestNewInboxJobFailsClosedWithoutWorkerOrLeaderLock(t *testing.T) {
	if job := NewInboxJob(nil, &testInboxJobLocker{}, nil); job != nil {
		t.Fatal("nil worker must not produce an active job")
	}
	if job := NewInboxJob(&trigger.Worker{}, nil, nil); job != nil {
		t.Fatal("missing leader lock must not produce an unsupervised job")
	}
}

func TestNewInboxJobAdaptsWorkerToLeaderLockedScheduler(t *testing.T) {
	job := NewInboxJob(&trigger.Worker{}, &testInboxJobLocker{}, nil)
	if job == nil || job.Name != "trigger inbox" || job.Every != 5*time.Second || job.Run == nil {
		t.Fatalf("NewInboxJob() = %+v", job)
	}
	processed, err := job.Run(context.Background())
	if processed != 0 || !errors.Is(err, trigger.ErrInvalid) {
		t.Fatalf("job.Run() = (%d, %v), want (0, ErrInvalid) for incomplete worker", processed, err)
	}
}
