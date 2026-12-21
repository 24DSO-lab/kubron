// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/baseline"
	"github.com/24DSO-lab/kubron/internal/jobs"
)

func TestBaselineRetentionFromEnv(t *testing.T) {
	t.Parallel()
	get := func(m map[string]string) func(string) string { return func(k string) string { return m[k] } }

	r, err := baselineRetentionFromEnv(get(nil))
	if err != nil || r.Results != 90*24*time.Hour || r.MinVersions != baseline.MinVersionsKept {
		t.Fatalf("defaults: %+v %v", r, err)
	}
	r, err = baselineRetentionFromEnv(get(map[string]string{"KUBRON_BASELINE_RESULTS_RETENTION_DAYS": "30", "KUBRON_BASELINE_MIN_VERSIONS": "50"}))
	if err != nil || r.Results != 30*24*time.Hour || r.MinVersions != 50 {
		t.Fatalf("custom: %+v %v", r, err)
	}
	for name, env := range map[string]map[string]string{
		"days zero":        {"KUBRON_BASELINE_RESULTS_RETENTION_DAYS": "0"},
		"days text":        {"KUBRON_BASELINE_RESULTS_RETENTION_DAYS": "90d"},
		"versions too low": {"KUBRON_BASELINE_MIN_VERSIONS": "5"},
		"versions text":    {"KUBRON_BASELINE_MIN_VERSIONS": "many"},
	} {
		if _, err := baselineRetentionFromEnv(get(env)); err == nil {
			t.Errorf("%s: a wrong value must be an error, not a silent default", name)
		}
	}
}

type testMaintenanceJobLocker struct{ id string }

func (testMaintenanceJobLocker) Acquire(context.Context) bool { return true }
func (testMaintenanceJobLocker) Release()                     {}

var _ jobs.Locker = testMaintenanceJobLocker{}

func TestAppendExtraJobsRespectsExplicitAndOptOutLocks(t *testing.T) {
	maintenance := testMaintenanceJobLocker{id: "maintenance"}
	dedicated := testMaintenanceJobLocker{id: "dedicated"}
	defaultJob := &jobs.Job{Name: "default"}
	dedicatedJob := &jobs.Job{Name: "dedicated", Lock: dedicated}
	shortLockJob := &jobs.Job{Name: "short-lock", NoDefaultLock: true}

	got := appendExtraJobs(nil, []*jobs.Job{nil, defaultJob, dedicatedJob, shortLockJob}, maintenance)
	if len(got) != 3 {
		t.Fatalf("got %d jobs, want 3", len(got))
	}
	if defaultJob.Lock != maintenance {
		t.Fatal("job without an explicit lock must inherit the maintenance lock")
	}
	if dedicatedJob.Lock != dedicated {
		t.Fatal("explicit job lock must be preserved")
	}
	if shortLockJob.Lock != nil {
		t.Fatal("job with a short-lived internal lock must not inherit the maintenance lock")
	}
}
