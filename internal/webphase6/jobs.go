// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"time"

	"github.com/24DSO-lab/kubron/internal/jobs"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const inboxWorkerInterval = 5 * time.Second

// NewInboxJob adapts the fenced receipt worker to the existing single-leader jobs runner.
// Pass the returned job as an extra to maintenanceJobs so it shares the PostgreSQL leader lock.
func NewInboxJob(worker *trigger.Worker, logf func(string, ...any)) *jobs.Job {
	if worker == nil {
		return nil
	}
	return &jobs.Job{
		Name:  "trigger inbox",
		Every: inboxWorkerInterval,
		Logf:  logf,
		Run:   worker.Tick,
	}
}
