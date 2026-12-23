// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"encoding/json"
	"net/http"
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
		_ = json.NewEncoder(w).Encode(AutonomyConfigurationResult{Policies: []AutonomyPolicyView{{ID: "policy-1", Scope: AutonomyScopeView{Kind: "organization", OrganizationID: "org-1"}, Constraints: AutonomyConstraintsView{ModeCeiling: "observe", AllowedActions: []AutonomyActionView{}, DeniedActions: []AutonomyActionView{}}, Revision: 1, Lifecycle: "active", CreatedAt: now.Format(time.RFC3339Nano), UpdatedAt: now.Format(time.RFC3339Nano)}}, Profiles: []AutonomyProfileView{}, Bindings: []AutonomyBindingView{}})
	}
	got, err := h.bridge.GetAutonomyConfiguration(true)
	if err != nil || got.Result != ResultOK || len(got.Policies) != 1 || got.Policies[0].ID != "policy-1" {
		t.Fatalf("GetAutonomyConfiguration = %+v, %v", got, err)
	}
	if h.posts != 0 {
		t.Fatalf("read-only call issued %d POST requests", h.posts)
	}
}

func TestAutonomyConfigurationRejectsMalformedProjection(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	h.api = func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(AutonomyConfigurationResult{Policies: []AutonomyPolicyView{{ID: "policy-1", Scope: AutonomyScopeView{Kind: "organization", OrganizationID: "org-1"}, Constraints: AutonomyConstraintsView{ModeCeiling: "unknown"}, Revision: 1, Lifecycle: "active", CreatedAt: time.Now().Format(time.RFC3339Nano), UpdatedAt: time.Now().Format(time.RFC3339Nano)}}, Profiles: []AutonomyProfileView{}, Bindings: []AutonomyBindingView{}})
	}
	got, err := h.bridge.GetAutonomyConfiguration(false)
	if err != nil || got.Result != ResultUnavailable || len(got.Policies) != 0 {
		t.Fatalf("malformed response accepted: %+v, %v", got, err)
	}
}
