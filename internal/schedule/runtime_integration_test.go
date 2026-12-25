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

type integrationDispatcher struct {
	creates    int
	runs       map[string]string
	resolveErr error
	createErr  error
	keys       []string
}

func (d *integrationDispatcher) Resolve(_ context.Context, _ Schedule, o Occurrence) (string, bool, error) {
	d.keys = append(d.keys, o.Key)
	if d.resolveErr != nil {
		return "", false, d.resolveErr
	}
	runID, ok := d.runs[o.Key]
	return runID, ok, nil
}

func (d *integrationDispatcher) Create(_ context.Context, _ Schedule, o Occurrence) (string, error) {
	d.creates++
	d.keys = append(d.keys, o.Key)
	if d.createErr != nil {
		return "", d.createErr
	}
	runID := "run-" + o.Key[len(o.Key)-8:]
	d.runs[o.Key] = runID
	return runID, nil
}

func TestDesktopRuntimeDoesNotRepeatUnknownDispatchWithoutSameKeyResolution(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	at := time.Date(2026, 1, 2, 3, 4, 1, 0, time.UTC)
	repo, err := OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	s := integrationSchedule(at)
	if err := repo.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	dispatch := &integrationDispatcher{runs: map[string]string{}, createErr: errors.New("dispatch result unknown")}
	now := at.Add(69 * time.Second)
	rt, err := NewRuntime(repo, dispatch, 15*time.Second, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := repo.ListOccurrences(ctx, s.ID)
	if err != nil || len(items) != 1 || items[0].State != OccurrenceUnknown {
		t.Fatalf("first ambiguous dispatch = %+v, %v; want Unknown", items, err)
	}
	dispatch.resolveErr = errors.New("idempotency result unavailable")
	if err := rt.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	items, err = repo.ListOccurrences(ctx, s.ID)
	if err != nil || len(items) != 1 || items[0].State != OccurrenceUnknown || dispatch.creates != 1 {
		t.Fatalf("unresolved dispatch was repeated: occurrences=%+v creates=%d err=%v", items, dispatch.creates, err)
	}
	if len(dispatch.keys) != 2 || dispatch.keys[0] != dispatch.keys[1] {
		t.Fatalf("dispatch and resolution did not use the same idempotency key: %v", dispatch.keys)
	}
}

func TestDesktopRuntimeRequeuesAfterConfirmedAbsenceAndDispatchesSameKey(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	at := time.Date(2026, 1, 2, 3, 4, 1, 0, time.UTC)
	repo, err := OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	s := integrationSchedule(at)
	if err := repo.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	dispatch := &integrationDispatcher{runs: map[string]string{}, createErr: errors.New("dispatch result unknown")}
	now := at.Add(69 * time.Second)
	rt, err := NewRuntime(repo, dispatch, 15*time.Second, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := repo.ListOccurrences(ctx, s.ID)
	if err != nil || len(items) != 1 || items[0].State != OccurrenceUnknown {
		t.Fatalf("first ambiguous dispatch = %+v, %v; want Unknown", items, err)
	}
	occurrenceKey := items[0].Key
	unsupported := items[0]
	unsupported.State = OccurrencePending
	unsupported.Revision++
	unsupported.UpdatedAt = now.UTC()
	if err := repo.UpdateOccurrence(ctx, unsupported, items[0].Revision); !errors.Is(err, ErrConflict) {
		t.Fatalf("generic UpdateOccurrence allowed Unknown -> Pending without Resolve proof: %v", err)
	}

	// Resolve now proves that the Run does not exist. Runtime may requeue only this
	// same occurrence and retries Create with the original idempotency key.
	dispatch.createErr = nil
	if err := rt.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	items, err = repo.ListOccurrences(ctx, s.ID)
	if err != nil || len(items) != 1 || items[0].State != OccurrenceDispatched || items[0].Key != occurrenceKey {
		t.Fatalf("confirmed-absent retry = %+v, %v; want Dispatched with original key", items, err)
	}
	if dispatch.creates != 2 || len(dispatch.keys) != 3 || dispatch.keys[0] != occurrenceKey || dispatch.keys[1] != occurrenceKey || dispatch.keys[2] != occurrenceKey {
		t.Fatalf("Create/Resolve keys = %v, creates=%d; all calls must use original key %q", dispatch.keys, dispatch.creates, occurrenceKey)
	}
	if items[0].RunID == "" {
		t.Fatal("confirmed retry did not persist the created Run ID")
	}
}

func integrationSchedule(at time.Time) Schedule {
	s := testSchedule("* * * * *")
	s.TimeZone = "UTC"
	s.CreatedAt = at
	s.Missed = MissedSkip
	return s
}

func TestDesktopLocalRuntimeRestoresAfterRestartWithoutWebServer(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	at := time.Date(2026, 1, 2, 3, 4, 1, 0, time.UTC)
	repo, err := OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	s := integrationSchedule(at)
	if err := repo.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	dispatch := &integrationDispatcher{runs: map[string]string{}}
	now := at.Add(69 * time.Second) // occurrence at 03:05 is inside the 15 second dispatch window.
	rt, err := NewRuntime(repo, dispatch, 15*time.Second, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if dispatch.creates != 1 {
		t.Fatalf("first desktop tick created %d Runs, want 1", dispatch.creates)
	}

	// Reopen the durable repository as a new Desktop process. No HTTP or Web Server
	// is constructed in this test; the local runtime resumes from File state alone.
	reopened, err := OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	restarted, err := NewRuntime(reopened, dispatch, 15*time.Second, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := restarted.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if dispatch.creates != 1 {
		t.Fatalf("restart repeated dispatch: create calls = %d, want 1", dispatch.creates)
	}
	items, err := reopened.ListOccurrences(ctx, s.ID)
	if err != nil || len(items) != 1 || items[0].State != OccurrenceDispatched {
		t.Fatalf("restored occurrences = %+v, %v", items, err)
	}
}

func TestDesktopRuntimeWakeReconcilesAndDisabledScheduleDoesNotDispatch(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	at := time.Date(2026, 1, 2, 3, 4, 1, 0, time.UTC)
	repo, err := OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	s := integrationSchedule(at)
	if err := repo.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	dispatch := &integrationDispatcher{runs: map[string]string{}}
	now := at.Add(90 * time.Second) // simulates sleep past 03:05; missed policy skips it.
	rt, err := NewRuntime(repo, dispatch, 15*time.Second, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	items, err := repo.ListOccurrences(ctx, s.ID)
	if err != nil || len(items) != 1 || items[0].State != OccurrenceSkipped {
		t.Fatalf("wake reconciliation = %+v, %v; want one skipped occurrence", items, err)
	}

	// Disable by CAS, then advance across another due minute. The durable schedule
	// remains present, but a wake or later tick must not dispatch new occurrences.
	s.Enabled = false
	s.Revision++
	if err := repo.Update(ctx, s, s.Revision-1); err != nil {
		t.Fatal(err)
	}
	now = at.Add(2*time.Minute + 10*time.Second)
	if err := rt.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	items, err = repo.ListOccurrences(ctx, s.ID)
	if err != nil || len(items) != 1 || dispatch.creates != 0 {
		t.Fatalf("disabled schedule changed occurrences=%+v creates=%d err=%v", items, dispatch.creates, err)
	}
	if _, err := repo.Get(ctx, s.ID); err != nil {
		t.Fatalf("disabled schedule was lost: %v", err)
	}
}

func TestDesktopRuntimeUsesOrganizationOwnedDurableSchedule(t *testing.T) {
	s := integrationSchedule(time.Date(2026, 1, 2, 3, 4, 1, 0, time.UTC))
	if s.Owner != (plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "local"}) {
		t.Fatalf("schedule owner = %+v, want local organization", s.Owner)
	}
}
