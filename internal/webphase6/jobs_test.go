// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"testing"

	"github.com/24DSO-lab/kubron/internal/jobs"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type testInboxJobLocker struct{}

func (testInboxJobLocker) Acquire(context.Context) bool { return true }
func (testInboxJobLocker) Release()                     {}

var _ jobs.Locker = testInboxJobLocker{}

func TestNewInboxJobRequiresAndKeepsDedicatedLeaderLock(t *testing.T) {
	lock := testInboxJobLocker{}
	job := NewInboxJob(&trigger.Worker{}, lock, nil)
	if job == nil {
		t.Fatal("configured inbox worker must produce a job")
	}
	if job.Lock != lock {
		t.Fatal("inbox job must retain its dedicated leader lock")
	}
	if job.Name != "trigger inbox" || job.Every != inboxWorkerInterval {
		t.Fatalf("unexpected inbox job configuration: %#v", job)
	}
}

func TestNewInboxJobFailsClosedWithoutWorkerOrLeaderLock(t *testing.T) {
	if job := NewInboxJob(nil, testInboxJobLocker{}, nil); job != nil {
		t.Fatal("nil worker must not produce an active job")
	}
	if job := NewInboxJob(&trigger.Worker{}, nil, nil); job != nil {
		t.Fatal("missing leader lock must not produce an unsupervised job")
	}
}
