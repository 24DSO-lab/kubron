// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package guardrails

import (
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

func TestResolveBudgetWindowUsesUTCAndCalendarZone(t *testing.T) {
	at := time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)
	fixed := autonomy.BudgetRule{SchemaVersion: 1, ID: "fixed", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"}, Dimension: autonomy.BudgetRunsPerWindow, Limit: 4, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: validProvenance()}
	got, err := ResolveBudgetWindow(fixed, at)
	if err != nil {
		t.Fatal(err)
	}
	if got.StartUTC.Location() != time.UTC || got.EndUTC.Sub(got.StartUTC) != time.Hour {
		t.Fatalf("fixed bucket: %+v", got)
	}
	calendar := fixed
	calendar.Window = autonomy.BudgetWindow{Kind: autonomy.BudgetWindowCalendar, CalendarUnit: autonomy.BudgetCalendarDay, TimeZone: "Europe/Amsterdam"}
	got, err = ResolveBudgetWindow(calendar, at)
	if err != nil {
		t.Fatal(err)
	}
	if got.TimeZone != "Europe/Amsterdam" || got.EndUTC.Sub(got.StartUTC) != 25*time.Hour {
		t.Fatalf("DST calendar day should be 25 hours: %+v", got)
	}
}

func TestReservationKeyIncludesAttemptAndDimension(t *testing.T) {
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}
	key := ReservationKey{OrganizationID: "org-1", Owner: owner, RunOwner: owner, Action: autonomy.ActionRef{ID: "action.test", Version: 1}, TargetDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", PlanID: "plan-1", PlanDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RunID: "run-1", StepID: "step-1", AttemptID: "attempt-1", BudgetID: "budget-1", BudgetRevision: 2, Dimension: autonomy.BudgetActionAttempts}
	if err := key.Validate(); err != nil {
		t.Fatal(err)
	}
	other := key
	other.AttemptID = "attempt-2"
	if key.Digest() == other.Digest() {
		t.Fatal("distinct attempts shared a reservation key")
	}
	other = key
	other.Dimension = autonomy.BudgetRunsPerWindow
	if key.Digest() == other.Digest() {
		t.Fatal("distinct dimensions shared a reservation key")
	}
	other = key
	other.Action.Version++
	if key.Digest() == other.Digest() {
		t.Fatal("different Action version shared a reservation key")
	}
	other = key
	other.TargetDigest = "sha256:" + strings.Repeat("b", 64)
	if key.Digest() == other.Digest() {
		t.Fatal("different target identity shared a reservation key")
	}
	other = key
	other.RunOwner = autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}
	if key.Digest() == other.Digest() {
		t.Fatal("different Run owner shared a reservation key")
	}
}

func validProvenance() autonomy.Provenance {
	now := time.Now().UTC()
	return autonomy.Provenance{CreatedByKind: "user", CreatedByID: "user-1", UpdatedByKind: "user", UpdatedByID: "user-1", CreatedAt: now, UpdatedAt: now}
}

func TestResolveBudgetWindowCalendarBoundariesAcrossDST(t *testing.T) {
	// 2026-10-25 01:30 UTC is 02:30 CET, i.e. after Europe/Amsterdam fell back (01:00 UTC).
	at := time.Date(2026, 10, 25, 1, 30, 0, 0, time.UTC)
	base := autonomy.BudgetRule{SchemaVersion: 1, ID: "calendar", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"}, Dimension: autonomy.BudgetRunsPerWindow, Limit: 4, Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: validProvenance()}
	for _, tc := range []struct {
		name       string
		unit       autonomy.BudgetCalendarUnit
		start, end time.Time
	}{
		{"day", autonomy.BudgetCalendarDay, time.Date(2026, 10, 24, 22, 0, 0, 0, time.UTC), time.Date(2026, 10, 25, 23, 0, 0, 0, time.UTC)},
		{"week_monday_start", autonomy.BudgetCalendarWeek, time.Date(2026, 10, 18, 22, 0, 0, 0, time.UTC), time.Date(2026, 10, 25, 23, 0, 0, 0, time.UTC)},
		{"month", autonomy.BudgetCalendarMonth, time.Date(2026, 9, 30, 22, 0, 0, 0, time.UTC), time.Date(2026, 10, 31, 23, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rule := base
			rule.Window = autonomy.BudgetWindow{Kind: autonomy.BudgetWindowCalendar, CalendarUnit: tc.unit, TimeZone: "Europe/Amsterdam"}
			got, err := ResolveBudgetWindow(rule, at)
			if err != nil {
				t.Fatal(err)
			}
			if !got.StartUTC.Equal(tc.start) || !got.EndUTC.Equal(tc.end) {
				t.Fatalf("window = [%s, %s), want [%s, %s)", got.StartUTC, got.EndUTC, tc.start, tc.end)
			}
		})
	}
	rule := base
	rule.Window = autonomy.BudgetWindow{Kind: autonomy.BudgetWindowCalendar, CalendarUnit: "year", TimeZone: "Europe/Amsterdam"}
	if _, err := ResolveBudgetWindow(rule, at); err == nil {
		t.Fatal("unsupported calendar unit must be rejected")
	}
}
