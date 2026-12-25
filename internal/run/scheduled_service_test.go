// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/schedule"
)

func TestScheduledOccurrenceKeyMatchesDurableOccurrence(t *testing.T) {
	local := time.Date(2026, 11, 1, 1, 30, 0, 0, time.FixedZone("fold", -4*60*60))
	key, err := ScheduledOccurrenceKey("schedule-1", local)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(key), schedule.OccurrenceKey("schedule-1", local); got != want {
		t.Fatalf("Run idempotency key %q != occurrence key %q", got, want)
	}
	other, err := ScheduledOccurrenceKey("schedule-1", local.UTC())
	if err != nil {
		t.Fatal(err)
	}
	if key != other {
		t.Fatalf("same UTC instant produced different keys: %q != %q", key, other)
	}
}

type scheduledAllowAuthorizer struct{ err error }

func (a scheduledAllowAuthorizer) AuthorizeScheduledRun(context.Context, string, OwnerScope, string, Digest, bool) error {
	return a.err
}

func TestScheduledRunUsesCommittedPlanRunAndStepPipeline(t *testing.T) {
	owner := OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := validCommittedPlan(t, owner, 0)
	repo := &captureRunRepository{}
	id := 0
	svc, err := NewScheduledRunService(ScheduledRunServiceDeps{
		Plans: &testPlanReader{p: p}, Actions: &allowActionValidator{}, Runs: repo,
		Authorizer: scheduledAllowAuthorizer{}, SchedulerID: "desktop",
		Clock: func() time.Time { return testTime().Add(2 * time.Second) },
		NewID: func() (string, error) { id++; return fmt.Sprintf("scheduled-run-step-%d", id), nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	key, err := ScheduledOccurrenceKey("schedule-1", testTime().Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := svc.CreateScheduledRun(context.Background(), "schedule-1", owner, p.ID, Digest(p.Digest), key)
	if err != nil {
		t.Fatal(err)
	}
	rn := receipt.Run()
	if rn.PlanID() != p.ID || rn.RequestedBy() != (plan.ActorRef{Kind: "scheduler", ID: "desktop"}) || rn.CorrelationRef() != "schedule-1" {
		t.Fatalf("scheduled Run lost Plan/requester/schedule binding: %+v", rn)
	}
	steps := receipt.Steps()
	if len(steps) != 1 || steps[0].ActionID() != "action-1" || steps[0].TargetBindingRef() != "snapshot-1" || steps[0].IdentityBindingRef() != "credential-1" {
		t.Fatalf("scheduled Step manifest does not match committed Plan: %+v", steps)
	}
	if repo.calls != 1 {
		t.Fatalf("Run repository calls = %d, want 1", repo.calls)
	}

	// An unknown dispatch can be reconciled only by resolving the same idempotency key.
	replayed, found, err := svc.ResolveScheduledRun(context.Background(), "schedule-1", owner, p.ID, Digest(p.Digest), key)
	if err != nil || !found || replayed.Run().ID() != receipt.Run().ID() {
		t.Fatalf("same-key resolution = found %v receipt %+v err %v", found, replayed, err)
	}
	if _, err := svc.CreateScheduledRun(context.Background(), "schedule-1", owner, p.ID, Digest(p.Digest), "different-occurrence-key"); err != nil {
		t.Fatalf("a separately authorized occurrence should use the existing create pipeline: %v", err)
	}
	if repo.calls != 2 {
		t.Fatalf("distinct occurrence did not create its own Run: calls=%d", repo.calls)
	}
}

func TestScheduledRunFailsClosedWhenExecutionAuthorizationChanges(t *testing.T) {
	owner := OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := validCommittedPlan(t, owner, 0)
	repo := &captureRunRepository{}
	blocked := errors.New("technical execution identity revoked")
	svc, err := NewScheduledRunService(ScheduledRunServiceDeps{
		Plans: &testPlanReader{p: p}, Actions: &allowActionValidator{}, Runs: repo,
		Authorizer: scheduledAllowAuthorizer{err: blocked}, SchedulerID: "desktop",
	})
	if err != nil {
		t.Fatal(err)
	}
	key, _ := ScheduledOccurrenceKey("schedule-1", testTime().Add(time.Minute))
	if _, err := svc.CreateScheduledRun(context.Background(), "schedule-1", owner, p.ID, Digest(p.Digest), key); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("revoked Execution Identity did not block scheduled Run: %v", err)
	}
	if repo.calls != 0 {
		t.Fatalf("Run was persisted after authorization failure: calls=%d", repo.calls)
	}
}
