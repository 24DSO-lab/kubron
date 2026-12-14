// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package guardrails

import (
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
	key := ReservationKey{OrganizationID: "org-1", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"}, PlanID: "plan-1", PlanDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", RunID: "run-1", StepID: "step-1", AttemptID: "attempt-1", BudgetID: "budget-1", BudgetRevision: 2, Dimension: autonomy.BudgetActionAttempts}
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
}

func validProvenance() autonomy.Provenance {
	now := time.Now().UTC()
	return autonomy.Provenance{CreatedByKind: "user", CreatedByID: "user-1", UpdatedByKind: "user", UpdatedByID: "user-1", CreatedAt: now, UpdatedAt: now}
}
