// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"
)

func TestAutonomyConfigurationUsesAuthenticatedReadOnlyRoute(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	h.api = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != pathAutonomyConfiguration || r.URL.Query().Get("includeDeactivated") != "true" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.String())
		}
		_ = json.NewEncoder(w).Encode(AutonomyConfigurationResult{Policies: []AutonomyPolicyView{{ID: "policy-1", Owner: AutonomyOwnerView{Kind: "organization", OrganizationID: "org-1"}, Scope: AutonomyScopeView{Kind: "organization", OrganizationID: "org-1"}, Constraints: AutonomyConstraintsView{ModeCeiling: "observe", AllowedActions: []AutonomyActionView{}, DeniedActions: []AutonomyActionView{}, RequiredApprovals: []string{}, Budgets: []AutonomyLegacyBudgetView{}, BudgetRules: []AutonomyBudgetRuleView{}, AllowedTimeWindows: []AutonomyLegacyTimeWindowView{}, TimeWindowRules: []AutonomyTimeWindowRuleView{}}, Revision: 1, Lifecycle: "active", CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano)}}, Profiles: []AutonomyProfileView{}, Bindings: []AutonomyBindingView{}})
	}
	got, err := h.bridge.GetAutonomyConfiguration(true)
	if err != nil || got.Result != ResultOK || len(got.Policies) != 1 || got.Policies[0].ID != "policy-1" {
		t.Fatalf("GetAutonomyConfiguration = %+v, %v", got, err)
	}
	if h.posts != 0 {
		t.Fatalf("read-only call issued %d POST requests", h.posts)
	}
}

func fullAutonomyConfiguration(now time.Time) AutonomyConfigurationResult {
	owner := AutonomyOwnerView{Kind: "organization", OrganizationID: "org-1"}
	scope := AutonomyScopeView{Kind: "target_group", OrganizationID: "org-1", TeamID: "team-2", ClusterID: "cluster-3", Namespace: "ns-4", Workload: "deploy-5", WorkloadUID: "uid-6", ObjectUID: "object-7", ActionID: "action-8", ActionVersion: 9, TargetGroupID: "group-10"}
	return AutonomyConfigurationResult{Result: ResultOK,
		Policies: []AutonomyPolicyView{{ID: "policy-1", Owner: owner, Scope: scope, Revision: 11, Lifecycle: "active", CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Add(time.Second).Format(time.RFC3339Nano), Constraints: AutonomyConstraintsView{
			ModeCeiling: "assisted", AllowedActions: []AutonomyActionView{{ID: "allow", Version: 12}}, DeniedActions: []AutonomyActionView{{ID: "deny", Version: 13}}, MaxRisk: 14,
			RequiredApprovals: []string{"security-review", "change-ticket"}, Budgets: []AutonomyLegacyBudgetView{{MaxExecutions: 15, Period: int64(16 * time.Second), MaxConcurrent: 17}},
			AllowedTimeWindows:  []AutonomyLegacyTimeWindowView{{StartMinute: 60, EndMinute: 120, Days: []int{1, 3}}},
			BudgetRules:         []AutonomyBudgetRuleView{{SchemaVersion: 1, ID: "budget-18", Owner: owner, Scope: scope, Dimension: "blast_radius", Limit: 19, Window: AutonomyBudgetWindowView{Kind: "none"}, Revision: 20, PolicyRef: "policy-1", PolicyRevision: 11, ProfileRef: "profile-21", ProfileRevision: 22, ImpactActionID: "scale", ImpactVersion: 23, ImpactRevision: 24, ImpactDigest: "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef", ImpactUnit: "replicas", Lifecycle: "active"}},
			TimeWindowRules:     []AutonomyTimeWindowRuleView{{SchemaVersion: 1, ID: "window-25", Revision: 26, TimeZone: "Europe/Amsterdam", Days: []int{2, 4}, StartMinute: 300, EndMinute: 900, CrossMidnight: "none"}},
			RequireVerification: true, RequireRecovery: true, RequireAudit: true,
		}}},
		Profiles: []AutonomyProfileView{{ID: "profile-21", Owner: owner, Constraints: AutonomyConstraintsView{ModeCeiling: "observe", AllowedActions: []AutonomyActionView{}, DeniedActions: []AutonomyActionView{}, RequiredApprovals: []string{}, Budgets: []AutonomyLegacyBudgetView{}, BudgetRules: []AutonomyBudgetRuleView{}, AllowedTimeWindows: []AutonomyLegacyTimeWindowView{}, TimeWindowRules: []AutonomyTimeWindowRuleView{}}, Revision: 22, Lifecycle: "active", CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano)}},
		Bindings: []AutonomyBindingView{{ID: "binding-27", ProfileID: "profile-21", Owner: owner, Scope: scope, Revision: 28, Lifecycle: "active", CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Add(time.Second).Format(time.RFC3339Nano)}},
	}
}

func TestAutonomyConfigurationPreservesCompleteDTOAndJSONRoundTrip(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	want := fullAutonomyConfiguration(time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC))
	h.api = func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(want) }
	got, err := h.bridge.GetAutonomyConfiguration(false)
	if err != nil || got.Result != ResultOK {
		t.Fatalf("GetAutonomyConfiguration = %+v, %v", got, err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Bridge projection lost fields:\n got: %#v\nwant: %#v", got, want)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var roundTrip AutonomyConfigurationResult
	if err := json.Unmarshal(raw, &roundTrip); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(roundTrip, want) {
		t.Fatalf("JSON round-trip lost fields:\n got: %#v\nwant: %#v", roundTrip, want)
	}
}

func TestAutonomyConfigurationRejectsInvalidConstraintValues(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*AutonomyConstraintsView)
	}{
		{"required approval", func(c *AutonomyConstraintsView) { c.RequiredApprovals = []string{"bad approval"} }},
		{"missing legacy budgets", func(c *AutonomyConstraintsView) { c.Budgets = nil }},
		{"legacy budget", func(c *AutonomyConstraintsView) { c.Budgets[0].Period = -1 }},
		{"legacy time window", func(c *AutonomyConstraintsView) { c.AllowedTimeWindows[0].Days = []int{1, 1} }},
		{"unknown budget dimension", func(c *AutonomyConstraintsView) { c.BudgetRules[0].Dimension = "unknown" }},
		{"unknown budget window", func(c *AutonomyConstraintsView) { c.BudgetRules[0].Window.Kind = "unknown" }},
		{"bad impact digest", func(c *AutonomyConstraintsView) { c.BudgetRules[0].ImpactDigest = "sha256:bad" }},
		{"unknown time window policy", func(c *AutonomyConstraintsView) { c.TimeWindowRules[0].CrossMidnight = "unknown" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			value := fullAutonomyConfiguration(time.Now().UTC())
			tc.mutate(&value.Policies[0].Constraints)
			h := newHarness(t)
			h.signIn()
			h.api = func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(value) }
			got, err := h.bridge.GetAutonomyConfiguration(false)
			if err != nil || got.Result != ResultUnavailable || len(got.Policies) != 0 {
				t.Fatalf("invalid configuration accepted: result=%s policies=%d err=%v", got.Result, len(got.Policies), err)
			}
		})
	}
}

func TestAutonomyConfigurationPreservesUnrestrictedNilAllowList(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	value := fullAutonomyConfiguration(time.Now().UTC())
	value.Policies[0].Constraints.AllowedActions = nil
	h.api = func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(value)
	}
	got, err := h.bridge.GetAutonomyConfiguration(false)
	if err != nil || got.Result != ResultOK || got.Policies[0].Constraints.AllowedActions != nil {
		t.Fatalf("nil allow-list semantics were not preserved: %+v, %v", got, err)
	}
}

func TestAutonomyConfigurationRejectsMalformedProjection(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	value := fullAutonomyConfiguration(time.Now().UTC())
	value.Policies[0].Constraints.ModeCeiling = "unknown"
	h.api = func(w http.ResponseWriter, _ *http.Request) { _ = json.NewEncoder(w).Encode(value) }
	got, err := h.bridge.GetAutonomyConfiguration(false)
	if err != nil || got.Result != ResultUnavailable || len(got.Policies) != 0 {
		t.Fatalf("malformed response accepted: %+v, %v", got, err)
	}
}


func TestAutonomyMutationRetainsSameKeyUntilUnknownOutcomeIsResolved(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	input := AutonomyMutationInput{
		Operation: "update", Resource: "policy", ID: "policy-1", ExpectedRevision: 7,
		Scope: AutonomyScopeView{Kind: "organization", OrganizationID: "org-1"},
		Constraints: AutonomyConstraintsView{
			ModeCeiling: "observe", AllowedActions: []AutonomyActionView{}, DeniedActions: []AutonomyActionView{},
			RequiredApprovals: []string{}, Budgets: []AutonomyLegacyBudgetView{}, BudgetRules: []AutonomyBudgetRuleView{},
			AllowedTimeWindows: []AutonomyLegacyTimeWindowView{}, TimeWindowRules: []AutonomyTimeWindowRuleView{},
		},
	}
	attempt := 0
	h.api = func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			_ = json.NewEncoder(w).Encode(AutonomyConfigurationResult{Policies: []AutonomyPolicyView{}, Profiles: []AutonomyProfileView{}, Bindings: []AutonomyBindingView{}})
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != pathAutonomyConfiguration || r.Header.Get("Idempotency-Key") == "" {
			t.Errorf("unexpected mutation request: %s %s", r.Method, r.URL.String())
		}
		attempt++
		if attempt == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(AutonomyMutationResult{Result: ResultOK, Resource: "policy", ID: "policy-1", Revision: 8})
	}
	if got, err := h.bridge.GetAutonomyConfiguration(false); err != nil || got.Result != ResultOK {
		t.Fatalf("initial configuration read = %+v, %v", got, err)
	}
	first, err := h.bridge.MutateAutonomyConfiguration(input)
	if err != nil || first.Result != ResultUnknown || h.lastIdempotencyKey == "" {
		t.Fatalf("first mutation = %+v, %v", first, err)
	}
	firstKey := h.lastIdempotencyKey
	changed := input
	changed.ExpectedRevision++
	blocked, err := h.bridge.MutateAutonomyConfiguration(changed)
	if err != nil || blocked.Result != ResultUnknown || h.posts != 1 {
		t.Fatalf("different command bypassed unresolved key: %+v, %v; posts=%d", blocked, err, h.posts)
	}
	second, err := h.bridge.MutateAutonomyConfiguration(input)
	if err != nil || second.Result != ResultOK || h.lastIdempotencyKey != firstKey || h.posts != 2 {
		t.Fatalf("retry = %+v, %v; key %q != %q; posts=%d", second, err, h.lastIdempotencyKey, firstKey, h.posts)
	}
}
