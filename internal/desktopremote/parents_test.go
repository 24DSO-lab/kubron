// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package desktopremote

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestParentObservationReadOnlyAndValidation(t *testing.T) {
	h := newHarness(t)
	if r, err := h.bridge.ListParentChildren("../secret", 10, ""); err != nil || r.Result != ResultInvalid {
		t.Fatalf("invalid parent: %+v %v", r, err)
	}
	h.signIn()
	owner := AutonomyOwnerView{Kind: "team", OrganizationID: "org-1", TeamID: "team-a"}
	h.api = func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected method %s", r.Method)
		}
		switch r.URL.Path {
		case "/api/parents":
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []ParentView{{ParentID: "parent-a", Owner: owner, State: "partially_succeeded"}}, "nextCursor": "page-2"})
		case "/api/parents/parent-a/children":
			if r.URL.Query().Get("cursor") != "page-2" {
				t.Errorf("missing cursor")
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"items": []ChildView{{SlotID: "slot-a", ClusterID: "cluster-a", Wave: 1, Owner: owner, State: "unknown"}}})
		case "/api/parents/parent-a/evidence":
			if r.URL.Query().Get("slot") != "slot-a" {
				t.Errorf("missing slot")
			}
			_ = json.NewEncoder(w).Encode(ParentEvidence{PlanID: "plan-a", RunID: "run-a", PlanAuditID: "audit-a", StepAuditIDs: []string{"audit-step"}})
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}
	list, err := h.bridge.ListParents(10, "")
	if err != nil || list.Result != ResultOK || len(list.Items) != 1 || list.NextCursor != "page-2" {
		t.Fatalf("list: %+v %v", list, err)
	}
	children, err := h.bridge.ListParentChildren("parent-a", 10, "page-2")
	if err != nil || children.Result != ResultOK || len(children.Items) != 1 || children.Items[0].State != "unknown" {
		t.Fatalf("children: %+v %v", children, err)
	}
	evidence, err := h.bridge.GetParentEvidence("parent-a", "slot-a", "")
	if err != nil || evidence.Result != ResultOK || evidence.Evidence == nil || len(evidence.Evidence.StepAuditIDs) != 1 {
		t.Fatalf("evidence: %+v %v", evidence, err)
	}
	if h.posts != 0 {
		t.Fatalf("unexpected writes: %d", h.posts)
	}
	h.api = func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"items": []ChildView{{SlotID: "slot-a", ClusterID: "cluster-a", Wave: 1, Owner: owner, State: "succeeded", Run: &RunView{Owner: AutonomyOwnerView{Kind: "team", OrganizationID: "org-1", TeamID: "team-b"}}}}})
	}
	children, err = h.bridge.ListParentChildren("parent-a", 10, "")
	if err != nil || children.Result != ResultUnavailable || len(children.Items) != 0 {
		t.Fatalf("invalid response: %+v %v", children, err)
	}
}
