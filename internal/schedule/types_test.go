// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package schedule

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

func testSchedule(spec string) Schedule {
	return Schedule{ID: "sched-1", Owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "local"},
		PlanID: "plan-1", PlanDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		Cron: spec, TimeZone: "America/New_York", Mode: ModeObserve, Missed: MissedSkip,
		Enabled: true, CreatedBy: plan.ActorRef{Kind: "user", ID: "creator"},
		CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Revision: 1}
}

func TestScheduleNextSkipsSpringGap(t *testing.T) {
	s := testSchedule("30 2 * * *")
	after := time.Date(2026, 3, 8, 1, 59, 0, 0, mustLocation(t, s.TimeZone))
	next, err := s.Next(after)
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 3, 9, 6, 30, 0, 0, time.UTC)
	if !next.Equal(want) {
		t.Fatalf("next = %s, want %s", next, want)
	}
}

func TestScheduleNextUsesFirstAutumnFold(t *testing.T) {
	s := testSchedule("30 1 * * *")
	loc := mustLocation(t, s.TimeZone)
	after := time.Date(2026, 11, 1, 0, 59, 0, 0, loc)
	first, err := s.Next(after)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 1, 5, 30, 0, 0, time.UTC); !first.Equal(want) {
		t.Fatalf("first fold = %s, want %s", first, want)
	}
	second, err := s.Next(first)
	if err != nil {
		t.Fatal(err)
	}
	if want := time.Date(2026, 11, 2, 6, 30, 0, 0, time.UTC); !second.Equal(want) {
		t.Fatalf("after first fold = %s, want %s", second, want)
	}
}

func TestScheduleNextDoesNotRepeatAutumnWallClockOccurrences(t *testing.T) {
	loc := mustLocation(t, "America/New_York")
	start := time.Date(2026, 11, 1, 0, 59, 0, 0, loc)
	end := time.Date(2026, 11, 1, 3, 0, 0, 0, loc)
	for _, spec := range []string{"* * * * *", "*/5 * * * *", "30 1 * * *"} {
		t.Run(spec, func(t *testing.T) {
			s := testSchedule(spec)
			seen := map[string]time.Time{}
			cursor := start
			for i := 0; i < 300; i++ {
				next, err := s.Next(cursor)
				if err != nil {
					t.Fatal(err)
				}
				local := next.In(loc)
				if !local.Before(end) {
					break
				}
				wall := local.Format("2006-01-02 15:04")
				if first, ok := seen[wall]; ok {
					t.Fatalf("wall-clock occurrence %s repeated at %s (first %s)", wall, next, first)
				}
				seen[wall] = next
				cursor = next
			}
			if len(seen) == 0 {
				t.Fatal("no occurrences generated")
			}
			if spec == "* * * * *" && len(seen) != 120 {
				t.Fatalf("minute cron generated %d unique wall minutes, want 120", len(seen))
			}
			if spec == "*/5 * * * *" && len(seen) != 24 {
				t.Fatalf("five-minute cron generated %d unique wall minutes, want 24", len(seen))
			}
			if spec == "30 1 * * *" && len(seen) != 1 {
				t.Fatalf("daily 1:30 cron generated %d occurrences before 3:00, want 1", len(seen))
			}
		})
	}
}

func TestOccurrenceKeyIsStableByUTCInstant(t *testing.T) {
	local := time.Date(2026, 6, 1, 9, 0, 0, 0, mustLocation(t, "America/New_York"))
	if a, b := OccurrenceKey("sched-1", local), OccurrenceKey("sched-1", local.UTC()); a != b {
		t.Fatalf("keys differ for same UTC instant: %q != %q", a, b)
	}
	if OccurrenceKey("sched-1", local) == OccurrenceKey("sched-2", local) {
		t.Fatal("schedule IDs must be in occurrence key")
	}
}

func TestCoalesceLimitedToObserve(t *testing.T) {
	s := testSchedule("* * * * *")
	s.Mode, s.Missed = ModeAssisted, MissedCoalesce
	if err := s.Validate(); err == nil {
		t.Fatal("assisted coalesce must be rejected")
	}
}

func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}
