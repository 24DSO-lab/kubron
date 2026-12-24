// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package schedule

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

type testDispatcher struct {
	createCalls int
	found       bool
	createErr   error
}

func (d *testDispatcher) Resolve(context.Context, Schedule, Occurrence) (string, bool, error) {
	if d.found {
		return "run-1", true, nil
	}
	return "", false, nil
}
func (d *testDispatcher) Create(context.Context, Schedule, Occurrence) (string, error) {
	d.createCalls++
	if d.createErr != nil {
		return "", d.createErr
	}
	return "run-1", nil
}

func TestFilePersistsScheduleAndOccurrenceAndEnforcesCAS(t *testing.T) {
	root := t.TempDir()
	repo, err := OpenFile(root + "/schedule")
	if err != nil {
		t.Fatal(err)
	}
	s := testSchedule("0 9 * * *")
	ctx := context.Background()
	if err := repo.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := repo.Create(ctx, s); !errors.Is(err, ErrConflict) {
		t.Fatalf("duplicate create: %v", err)
	}
	changed := s
	changed.Enabled = false
	changed.Revision = 2
	if err := repo.Update(ctx, changed, 1); err != nil {
		t.Fatal(err)
	}
	if err := repo.Update(ctx, changed, 1); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale update: %v", err)
	}
	at := time.Date(2026, 6, 1, 13, 0, 0, 0, time.UTC)
	o := Occurrence{ScheduleID: s.ID, Key: OccurrenceKey(s.ID, at), Scheduled: at, State: OccurrencePending, UpdatedAt: at, Revision: 1}
	if got, created, err := repo.ReserveOccurrence(ctx, o); err != nil || !created || got.Key != o.Key {
		t.Fatalf("reserve = %+v, %v, %v", got, created, err)
	}
	if _, created, err := repo.ReserveOccurrence(ctx, o); err != nil || created {
		t.Fatalf("duplicate reserve = %v, %v", created, err)
	}
	dispatching := o
	dispatching.State = OccurrenceDispatching
	dispatching.Revision = 2
	if err := repo.UpdateOccurrence(ctx, dispatching, 1); err != nil {
		t.Fatal(err)
	}
	dispatched := dispatching
	dispatched.State = OccurrenceDispatched
	dispatched.RunID = "run-1"
	dispatched.Revision = 3
	if err := repo.UpdateOccurrence(ctx, dispatched, 2); err != nil {
		t.Fatal(err)
	}
	reopened, err := OpenFile(root + "/schedule")
	if err != nil {
		t.Fatal(err)
	}
	got, err := reopened.GetOccurrence(ctx, s.ID, o.Key)
	if err != nil || got.State != OccurrenceDispatched || got.RunID != "run-1" {
		t.Fatalf("reopened occurrence = %+v, %v", got, err)
	}
	gotSchedule, err := reopened.Get(ctx, s.ID)
	if err != nil || gotSchedule.Revision != 2 || gotSchedule.Enabled {
		t.Fatalf("reopened schedule = %+v, %v", gotSchedule, err)
	}
}

func TestScheduleValidationRequiresExplicitIANAZoneAndTenantOwner(t *testing.T) {
	s := testSchedule("0 9 * * *")
	s.TimeZone = "local"
	if s.Validate() == nil {
		t.Fatal("invalid IANA zone accepted")
	}
	s = testSchedule("0 9 * * *")
	s.Owner = plan.OwnerScope{Kind: "user", OrganizationID: "local"}
	if s.Validate() == nil {
		t.Fatal("user-owned Schedule accepted")
	}
}

func TestRuntimeReconcilesAmbiguousDispatchBeforeRetry(t *testing.T) {
	root := t.TempDir()
	repo, err := OpenFile(root + "/schedule")
	if err != nil {
		t.Fatal(err)
	}
	created := time.Date(2026, 6, 1, 11, 59, 30, 0, time.UTC)
	s := testSchedule("* * * * *")
	s.TimeZone = "UTC"
	s.CreatedAt = created
	s.Missed = MissedSkip
	if err := repo.Create(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 6, 1, 12, 0, 30, 0, time.UTC)
	dispatch := &testDispatcher{createErr: errors.New("commit acknowledgement lost")}
	rt, err := NewRuntime(repo, dispatch, time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, err := repo.ListOccurrences(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].State != OccurrenceUnknown || dispatch.createCalls != 1 {
		t.Fatalf("after ambiguous dispatch: %+v calls=%d", items, dispatch.createCalls)
	}
	dispatch.found = true
	if err := rt.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	items, err = repo.ListOccurrences(context.Background(), s.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].State != OccurrenceDispatched || items[0].RunID != "run-1" || dispatch.createCalls != 1 {
		t.Fatalf("after reconciliation: %+v calls=%d", items, dispatch.createCalls)
	}
}
