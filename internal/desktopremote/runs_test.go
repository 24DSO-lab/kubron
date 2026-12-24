// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

func TestRunObservationUsesAuthenticatedReadOnlyRoutes(t *testing.T) {
	h := newHarness(t)
	h.signIn()
	now := time.Date(2026, 12, 23, 8, 0, 0, 0, time.UTC)
	h.api = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected mutating method %s", r.Method)
		}
		switch r.URL.Path {
		case pathRuns:
			if r.URL.Query().Get("limit") != "25" || r.URL.Query().Get("state") != "running,failed" {
				t.Errorf("unexpected Run query: %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []RunView{{
				Owner: AutonomyOwnerView{Kind: "organization", OrganizationID: "org-1"}, RunID: "run-1", PlanID: "plan-1", State: "running", Version: 2,
				CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour),
			}}, "nextCursor": "opaque-cursor"})
		case pathRuns + "/run-1":
			_ = json.NewEncoder(w).Encode(RunView{
				Owner: AutonomyOwnerView{Kind: "organization", OrganizationID: "org-1"}, RunID: "run-1", PlanID: "plan-1", State: "running", Version: 2,
				CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour),
			})
		case pathRuns + "/run-1/steps":
			if r.URL.Query().Get("limit") != "50" {
				t.Errorf("unexpected Step query: %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []StepView{{
				StepID: "step-1", RunID: "run-1", Ordinal: 0, ActionID: "kubernetes.deployment.scale",
				ActionVersion: 1, State: "pending", Version: 1, CreatedAt: now, UpdatedAt: now,
			}}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}
	list, err := h.bridge.ListRuns(25, "", "running,failed")
	if err != nil || list.Result != ResultOK || len(list.Items) != 1 || list.NextCursor != "opaque-cursor" {
		t.Fatalf("ListRuns = %+v, %v", list, err)
	}
	run, err := h.bridge.GetRun("run-1")
	if err != nil || run.Result != ResultOK || run.Run == nil || run.Run.RunID != "run-1" {
		t.Fatalf("GetRun = %+v, %v", run, err)
	}
	steps, err := h.bridge.ListRunSteps("run-1", 50, "")
	if err != nil || steps.Result != ResultOK || len(steps.Items) != 1 || steps.Items[0].StepID != "step-1" {
		t.Fatalf("ListRunSteps = %+v, %v", steps, err)
	}
	if h.posts != 0 {
		t.Fatalf("observation issued %d POST requests", h.posts)
	}
}

func TestRunObservationRejectsInvalidLimitsIDsAndMalformedServerData(t *testing.T) {
	h := newHarness(t)
	if result, err := h.bridge.ListRuns(101, "", ""); err != nil || result.Result != ResultInvalid {
		t.Fatalf("invalid limit: %+v %v", result, err)
	}
	if result, err := h.bridge.GetRun("../other"); err != nil || result.Result != ResultInvalid {
		t.Fatalf("invalid ID: %+v %v", result, err)
	}
	h.signIn()
	h.api = func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []RunView{{RunID: "not valid", State: "running"}}})
	}
	result, err := h.bridge.ListRuns(10, "", "")
	if err != nil || result.Result != ResultUnavailable || len(result.Items) != 0 {
		t.Fatalf("malformed response was accepted: %+v %v", result, err)
	}
}

func TestRunViewKeepsLegacyOrganizationOwnerCompatibility(t *testing.T) {
	now := time.Now().UTC()
	legacy := RunView{RunID: "legacy-run", PlanID: "plan-1", State: "running", Version: 1,
		CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if !validRunView(legacy) {
		t.Fatal("pre-owner-metadata Organization Run response must remain readable")
	}
	legacy.Owner = AutonomyOwnerView{Kind: "team", OrganizationID: "org-1"}
	if validRunView(legacy) {
		t.Fatal("incomplete Team owner metadata was accepted")
	}
}
