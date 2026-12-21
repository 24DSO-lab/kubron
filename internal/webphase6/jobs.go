// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"

	"github.com/24DSO-lab/kubron/internal/jobs"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const inboxWorkerInterval = 5 * time.Second

// NewInboxJob adapts the fenced receipt worker to the existing jobs runner. The caller
// supplies a dedicated PostgreSQL advisory lock (pgstore.TriggerInboxJobsKey); sharing the
// maintenance lock would let a long Plan/Run handoff stall unrelated retention jobs.
// Receipt-level leases and fencing remain authoritative if the leader connection is lost.
func NewInboxJob(worker *trigger.Worker, lock jobs.Locker, logf func(string, ...any)) *jobs.Job {
	if worker == nil || lock == nil {
		return nil
	}
	return &jobs.Job{
		Name:  "trigger inbox",
		Every: inboxWorkerInterval,
		Lock:  lock,
		Logf:  logf,
		Run:   worker.Tick,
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
