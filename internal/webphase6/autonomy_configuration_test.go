// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

func TestAutonomyConfigurationResponseBoundsAreAllOrError(t *testing.T) {
	within := autonomyConfigurationResponse{Policies: make([]autonomyPolicyDTO, maxAutonomyConfigurationObjects)}
	for i := range within.Policies {
		within.Policies[i].ID = "policy"
	}
	if _, err := encodeAutonomyConfiguration(within); err != nil {
		t.Fatalf("exact object limit rejected: %v", err)
	}
	within.Bindings = []autonomyBindingDTO{{ID: "binding"}}
	if data, err := encodeAutonomyConfiguration(within); len(data) != 0 || err != autonomy.ErrUnavailable {
		t.Fatalf("over object limit returned partial response (%d bytes, %v)", len(data), err)
	}

	oversized := autonomyConfigurationResponse{Profiles: []autonomyProfileDTO{{ID: strings.Repeat("x", maxAutonomyConfigurationBytes)}}}
	if data, err := encodeAutonomyConfiguration(oversized); len(data) != 0 || err != autonomy.ErrUnavailable {
		t.Fatalf("over byte limit returned partial response (%d bytes, %v)", len(data), err)
	}

	boundary := autonomyConfigurationResponse{Profiles: []autonomyProfileDTO{{ID: "profile-1"}}}
	data, err := encodeAutonomyConfiguration(boundary)
	if err != nil || len(data) == 0 || len(data) > maxAutonomyConfigurationBytes {
		t.Fatalf("valid response = %d bytes, %v", len(data), err)
	}
}

func TestAutonomyConfigurationDTOIncludesVersionedBudgetAndTimeWindowRules(t *testing.T) {
	value := autonomy.Constraints{
		ModeCeiling:    autonomy.Assisted,
		AllowedActions: []autonomy.ActionRef{{ID: "kubernetes.deployment.scale", Version: 1}},
		DeniedActions:  []autonomy.ActionRef{{ID: "kubernetes.deployment.delete", Version: 2}},
		MaxRisk:        80, RequiredApprovals: []string{"change-approval"},
		Budgets:             []autonomy.Budget{{MaxExecutions: 7, Period: 8 * time.Hour, MaxConcurrent: 2}},
		AllowedTimeWindows:  []autonomy.TimeWindow{{StartMinute: 60, EndMinute: 120, Days: []time.Weekday{time.Monday, time.Wednesday}}},
		RequireVerification: true, RequireRecovery: true, RequireAudit: true,
		BudgetRules: []autonomy.BudgetRule{{
			SchemaVersion: 1, ID: "budget-1",
			Owner:     autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"},
			Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeTargetGroup, OrganizationID: "org-1", TeamID: "team-1", ClusterID: "cluster-1", Namespace: "ns-1", Workload: "deploy-1", WorkloadUID: "uid-1", ObjectUID: "object-1", ActionID: "action-1", ActionVersion: 5, TargetGroupID: "group-1"},
			Dimension: autonomy.BudgetBlastRadius, Limit: 5,
			Window:   autonomy.BudgetWindow{Kind: autonomy.BudgetWindowNone},
			Revision: 2, PolicyRef: "policy-1", PolicyRevision: 4, ProfileRef: "profile-1", ProfileRevision: 3,
			ImpactContract: autonomy.ImpactContractRef{ActionID: "action-1", ActionVersion: 5, Revision: 6, Digest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", Unit: "replicas"}, Lifecycle: autonomy.Active,
			Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "private-user-id", UpdatedByKind: "user", UpdatedByID: "private-user-id", CreatedAt: time.Unix(1, 0), UpdatedAt: time.Unix(1, 0)},
		}, {
			SchemaVersion: 1, ID: "budget-calendar", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: "org-1"},
			Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: "org-1"},
			Dimension: autonomy.BudgetRunsPerWindow, Limit: 10,
			Window:   autonomy.BudgetWindow{Kind: autonomy.BudgetWindowCalendar, CalendarUnit: autonomy.BudgetCalendarDay, TimeZone: "UTC"},
			Revision: 7, ProfileRef: "profile-1", ProfileRevision: 3, Lifecycle: autonomy.Active,
		}},
		TimeWindowRules: []autonomy.TimeWindowRule{{
			SchemaVersion: 1, ID: "window-1", Revision: 4, TimeZone: "Europe/Amsterdam",
			Days: []time.Weekday{time.Monday, time.Wednesday}, StartMinute: 540, EndMinute: 1020,
			CrossMidnight: autonomy.NoCrossMidnight,
		}},
	}
	dto := autonomyConstraintsView(value)
	raw, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{
		"\"modeCeiling\":\"assisted\"",
		"\"dimension\":\"blast_radius\"",
		"\"calendarUnit\":\"day\"",
		"\"timeZone\":\"UTC\"",
		"\"impactContractDigest\":\"sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef\"",
		"\"policyRef\":\"policy-1\"",
		"\"allowedTimeWindows\":[{\"startMinute\":60,\"endMinute\":120,\"days\":[1,3]}]",
		"\"requiredApprovals\":[\"change-approval\"]",
		"\"requireVerification\":true",
		"\"requireRecovery\":true",
		"\"requireAudit\":true",
		"\"targetGroupId\":\"group-1\"",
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
	var roundTrip autonomyConstraintsDTO
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(roundTrip, dto) {
		t.Fatalf("configuration DTO JSON round-trip lost fields:\n got: %#v\nwant: %#v", roundTrip, dto)
	}
}

func TestAutonomyScopeDTOUsesStableLowerCamelCase(t *testing.T) {
	raw, err := json.Marshal(autonomyScopeView(autonomy.ScopeRef{
		Kind: autonomy.ScopeAction, OrganizationID: "org-1", TeamID: "team-1", ClusterID: "cluster-1",
		Namespace: "default", Workload: "deployment-1", WorkloadUID: "uid-1", ObjectUID: "object-1",
		ActionID: "scale", ActionVersion: 2, TargetGroupID: "group-1",
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{"\"organizationId\"", "\"teamId\"", "\"clusterId\"", "\"namespace\"", "\"workload\"", "\"workloadUid\"", "\"objectUid\"", "\"actionId\"", "\"actionVersion\":2", "\"targetGroupId\""} {
		if !strings.Contains(string(raw), expected) {
			t.Fatalf("scope DTO omitted %s: %s", expected, raw)
		}
	}
	owner, err := json.Marshal(autonomyOwnerView(autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: "org-1", TeamID: "team-1"}))
	if err != nil || !strings.Contains(string(owner), `"kind":"team"`) || !strings.Contains(string(owner), `"teamId":"team-1"`) {
		t.Fatalf("owner DTO lost fields: %s (%v)", owner, err)
	}
}

func TestAutonomyConfigurationPreservesNilAllowedActionsSemantics(t *testing.T) {
	unrestricted := autonomyConstraintsView(autonomy.Constraints{ModeCeiling: autonomy.Observe})
	if unrestricted.AllowedActions != nil {
		t.Fatalf("nil AllowedActions must remain nil (unrestricted), got %#v", unrestricted.AllowedActions)
	}
	restrictive := autonomyConstraintsView(autonomy.Constraints{ModeCeiling: autonomy.Observe, AllowedActions: []autonomy.ActionRef{}})
	if restrictive.AllowedActions == nil || len(restrictive.AllowedActions) != 0 {
		t.Fatalf("explicit empty allow-list must remain empty (restrictive), got %#v", restrictive.AllowedActions)
	}
}
