// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package autonomy

import (
	"testing"
	"time"
)

func TestTimeWindowRuleValidatesIANAAndCrossMidnight(t *testing.T) {
	base := TimeWindowRule{SchemaVersion: 1, ID: "office-hours", Revision: 1, TimeZone: "Europe/Amsterdam", Days: []time.Weekday{time.Monday}, StartMinute: 22 * 60, EndMinute: 2 * 60, CrossMidnight: AllowCrossMidnight}
	if err := base.Validate(); err != nil {
		t.Fatalf("valid overnight rule: %v", err)
	}
	base.TimeZone = "Not/AZone"
	if err := base.Validate(); err == nil {
		t.Fatal("accepted unknown IANA timezone")
	}
	base.TimeZone = "Europe/Amsterdam"
	base.CrossMidnight = NoCrossMidnight
	if err := base.Validate(); err == nil {
		t.Fatal("accepted implicit overnight interval")
	}
}

func TestTimeWindowDSTGapAndFold(t *testing.T) {
	rule := TimeWindowRule{SchemaVersion: 1, ID: "dst", Revision: 3, TimeZone: "Europe/Amsterdam", StartMinute: 2 * 60, EndMinute: 4 * 60, CrossMidnight: NoCrossMidnight}
	// The spring-forward transition skips 02:xx; the first real instant after the
	// transition is 03:00 local and is allowed only because it is inside the rule.
	gapBoundary := time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC) // 03:00 CEST
	got, err := EvaluateTimeWindow(gapBoundary, rule, PinnedTimeZoneDatabaseID)
	if err != nil || !got.Allowed {
		t.Fatalf("post-gap real instant: %+v %v", got, err)
	}
	// Both occurrences of 02:30 during the autumn fold are represented by UTC
	// instants and must produce the same conservative decision.
	foldA := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)
	foldB := time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)
	for _, at := range []time.Time{foldA, foldB} {
		got, err = EvaluateTimeWindow(at, rule, PinnedTimeZoneDatabaseID)
		if err != nil || !got.Allowed {
			t.Fatalf("fold instant %s: %+v %v", at, got, err)
		}
	}
}

func TestTimeWindowFoldRequiresBothOffsetsInsideRule(t *testing.T) {
	// The interval starts at 02:45 local. At 02:30 both fold interpretations
	// are outside, while at 02:50 both are inside; no offset-specific widening.
	rule := TimeWindowRule{SchemaVersion: 1, ID: "fold-boundary", Revision: 1, TimeZone: "Europe/Amsterdam", StartMinute: 2*60 + 45, EndMinute: 3*60 + 15, CrossMidnight: NoCrossMidnight}
	for _, at := range []time.Time{time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC), time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)} {
		got, err := EvaluateTimeWindow(at, rule, PinnedTimeZoneDatabaseID)
		if err != nil || got.Allowed {
			t.Fatalf("outside fold interval was allowed: %+v %v", got, err)
		}
	}
}

func TestLocalCalendarBoundaryResolutionIsConservativeAcrossDST(t *testing.T) {
	loc, err := LoadTimeZone("Europe/Amsterdam")
	if err != nil {
		t.Fatal(err)
	}
	gapStart, err := ResolveLocalBoundary(2026, time.March, 29, 2, 30, loc, true)
	if err != nil || !gapStart.Equal(time.Date(2026, 3, 29, 1, 0, 0, 0, time.UTC)) {
		t.Fatalf("gap boundary should resolve to first real minute: %s %v", gapStart, err)
	}
	foldStart, err := ResolveLocalBoundary(2026, time.October, 25, 2, 30, loc, true)
	if err != nil || !foldStart.Equal(time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)) {
		t.Fatalf("fold start should choose later instant: %s %v", foldStart, err)
	}
	foldEnd, err := ResolveLocalBoundary(2026, time.October, 25, 2, 30, loc, false)
	if err != nil || !foldEnd.Equal(time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC)) {
		t.Fatalf("fold end should choose earlier instant: %s %v", foldEnd, err)
	}
}
