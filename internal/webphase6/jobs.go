// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/jobs"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const inboxWorkerInterval = 5 * time.Second

// NewInboxJob adapts the fenced receipt worker to the existing jobs runner. The
// dedicated PostgreSQL advisory lock protects only the short candidate-scan/claim phase;
// it is released before Plan/Run processing starts. Receipt leases and fencing remain
// authoritative if a worker or its scanner leader loses the database connection.
func NewInboxJob(worker *trigger.Worker, lock jobs.Locker, logf func(string, ...any)) *jobs.Job {
	if worker == nil || lock == nil || worker.Ingress == nil || worker.Ingress.Inbox == nil ||
		worker.Ingress.Registry == nil || worker.Pending == nil || worker.Processor == nil ||
		!identity.ValidID(worker.WorkerID) || worker.Lease <= 0 || worker.Lease > 5*time.Minute ||
		worker.BatchSize < 1 || worker.BatchSize > 100 {
		return nil
	}
	return &jobs.Job{
		Name:  "trigger inbox",
		Every:         inboxWorkerInterval,
		NoDefaultLock: true,
		Logf:          logf,
		Run: func(ctx context.Context) (int, error) {
			if !lock.Acquire(ctx) {
				return 0, nil
			}
			// internal/jobs holds Job.Lock for the lifetime of the periodic task. Do
			// not attach this lock to Job.Lock: the receipt handoff can outlive a tick.
			var batch trigger.ClaimBatch
			var err error
			func() {
				defer lock.Release()
				batch, err = worker.ClaimPending(ctx)
			}()
			if err != nil {
				return 0, err
			}
			return worker.ProcessClaimed(ctx, batch)
		},
	}
}

// NewCriticalAuditJob reconciles ambiguous Kill Switch disable outcomes using only durable
// control history and the original Critical Audit intent. It never mutates the control state.
func NewCriticalAuditJob(controls *autonomy.ControlsService, logf func(string, ...any)) *jobs.Job {
	if controls == nil {
		return nil
	}
	return &jobs.Job{
		Name:  "autonomy critical audit reconciliation",
		Every: 15 * time.Second,
		Logf:  logf,
		Run: func(ctx context.Context) (int, error) {
			return controls.ReconcilePendingKillSwitchDisables(ctx, audit.CriticalDefaultPending)
		},
	}
}
