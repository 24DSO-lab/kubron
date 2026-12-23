// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

func TestAutonomyConfigurationDTOIncludesVersionedBudgetAndTimeWindowRules(t *testing.T) {
	value := autonomy.Constraints{
		ModeCeiling:    autonomy.Assisted,
		AllowedActions: []autonomy.ActionRef{{ID: "kubernetes.deployment.scale", Version: 1}},
		BudgetRules: []autonomy.BudgetRule{{
			SchemaVersion: 1, ID: "budget-1",
			Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
			Dimension: autonomy.BudgetRunsPerWindow, Limit: 5,
			Window:   autonomy.BudgetWindow{Kind: autonomy.BudgetWindowCalendar, CalendarUnit: autonomy.BudgetCalendarDay, TimeZone: "UTC"},
			Revision: 2, ProfileRef: "profile-1", ProfileRevision: 3, Lifecycle: autonomy.Active,
			Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "private-user-id", UpdatedByKind: "user", UpdatedByID: "private-user-id", CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0)},
		}},
		TimeWindowRules: []autonomy.TimeWindowRule{{
			SchemaVersion: 1, ID: "window-1", Revision: 4, TimeZone: "Europe/Amsterdam",
			Days: []time.Weekday{time.Monday, time.Wednesday}, StartMinute: 540, EndMinute: 1020,
			CrossMidnight: autonomy.NoCrossMidnight,
		}},
	}
	raw, err := json.Marshal(autonomyConstraintsView(value))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"\"modeCeiling\":\"assisted\"",
		"\"dimension\":\"runs_per_window\"",
		"\"calendarUnit\":\"day\"",
		"\"timeZone\":\"UTC\"",
		"\"crossMidnight\":\"none\"",
		"\"startMinute\":540",
	} {
		if !strings.Contains(string(raw), expected) {
			t.Fatalf("configuration DTO omitted %s: %s", expected, raw)
		}
	}
	if strings.Contains(string(raw), "private-user-id") || strings.Contains(string(raw), "createdById") {
		t.Fatalf("configuration DTO exposed mutation actor provenance: %s", raw)
	}
}

func TestAutonomyScopeDTOUsesStableLowerCamelCase(t *testing.T) {
	raw, err := json.Marshal(autonomyScopeView(autonomy.ScopeRef{
		Kind: autonomy.ScopeWorkload, OrganizationID: "org-1", ClusterID: "cluster-1",
		Namespace: "default", WorkloadUID: "uid-1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"\"organizationId\"", "\"clusterId\"", "\"workloadUid\""} {
		if !strings.Contains(string(raw), expected) {
			t.Fatalf("scope DTO omitted %s: %s", expected, raw)
		}
	}
}
