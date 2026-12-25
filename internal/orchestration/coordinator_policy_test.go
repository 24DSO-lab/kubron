// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

func TestEligibleFailurePolicies(t *testing.T) {
	owner := run.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: "org-a", TeamID: "team-a"}
	slots := []Slot{
		{ID: "a", Owner: owner, ClusterID: "cluster-a", Wave: 1},
		{ID: "b", Owner: owner, ClusterID: "cluster-b", Wave: 1},
		{ID: "dependent", Owner: owner, ClusterID: "cluster-c", Wave: 2, DependsOn: []SlotID{"a"}},
		{ID: "independent", Owner: owner, ClusterID: "cluster-d", Wave: 2},
	}
	for _, policy := range []FailurePolicy{ContinueIndependent, StopScheduling} {
		for _, state := range []State{Blocked, Failed, Unknown} {
			t.Run(string(policy)+"/"+string(state), func(t *testing.T) {
				p := ParentSnapshot{Manifest: Manifest{Version: 1, Slots: slots, MaxConcurrency: 2, MaxConcurrentPerTeam: 1, FailurePolicy: policy},
					Links: []ChildLink{{SlotID: "a", State: state}}}
				allow := policy == ContinueIndependent && state != Unknown && state != Blocked
				if got := eligible(p, slots[1]); got != allow {
					t.Fatalf("same wave independent: got %v want %v", got, allow)
				}
				p.Links = append(p.Links, ChildLink{SlotID: "b", State: Succeeded})
				if eligible(p, slots[2]) {
					t.Fatal("dependent slot started without successful dependency")
				}
				if got := eligible(p, slots[3]); got != allow {
					t.Fatalf("next wave independent: got %v want %v", got, allow)
				}
			})
		}
	}
}
