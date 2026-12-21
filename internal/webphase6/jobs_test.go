// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/trigger"
)

func TestNewInboxJobRequiresWorker(t *testing.T) {
	if job := NewInboxJob(nil, nil); job != nil {
		t.Fatalf("NewInboxJob(nil) = %+v, want nil", job)
	}
}

func TestNewInboxJobAdaptsWorkerToLeaderLockedScheduler(t *testing.T) {
	job := NewInboxJob(&trigger.Worker{}, nil)
	if job == nil || job.Name != "trigger inbox" || job.Every != 5*time.Second || job.Run == nil {
		t.Fatalf("NewInboxJob() = %+v", job)
	}
	processed, err := job.Run(context.Background())
	if processed != 0 || !errors.Is(err, trigger.ErrInvalid) {
		t.Fatalf("job.Run() = (%d, %v), want (0, ErrInvalid) for incomplete worker", processed, err)
	}
}
