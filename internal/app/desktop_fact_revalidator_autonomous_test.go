// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/plan"
)

func TestDesktopProcessingAuthorizationMatchesExactCurrentDecision(t *testing.T) {
	decision := authorization.GrantDecision{
		Granted: true, PrincipalRevision: 7,
		GrantIDs: []string{"grant-b", "grant-a"}, GrantRevisions: []uint64{3, 2},
		DelegationID: "delegation-a", DelegationRevision: 4,
	}
	expected := plan.ProcessingAuthorizationProvenance{
		OperationID:       authorization.ProcessingOperationID,
		ActionID:          authorization.ProcessingActionID,
		PrincipalRevision: 7,
		Grants: []plan.AuthorizationRevision{
			{ID: "grant-a", Revision: 2},
			{ID: "grant-b", Revision: 3},
		},
		Delegation: &plan.AuthorizationRevision{ID: "delegation-a", Revision: 4},
	}
	if !desktopProcessingAuthorizationMatches(decision, expected) {
		t.Fatal("the same processing Grant/Delegation set must match regardless of evaluator ordering")
	}
	tests := map[string]func(*authorization.GrantDecision){
		"principal revision": func(d *authorization.GrantDecision) { d.PrincipalRevision++ },
		"grant revision":     func(d *authorization.GrantDecision) { d.GrantRevisions[0]++ },
		"grant identity":     func(d *authorization.GrantDecision) { d.GrantIDs[0] = "foreign-grant" },
		"missing delegation": func(d *authorization.GrantDecision) { d.DelegationID, d.DelegationRevision = "", 0 },
		"ungranted":          func(d *authorization.GrantDecision) { d.Granted = false },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			got := decision
			got.GrantIDs = append([]string(nil), decision.GrantIDs...)
			got.GrantRevisions = append([]uint64(nil), decision.GrantRevisions...)
			mutate(&got)
			if desktopProcessingAuthorizationMatches(got, expected) {
				t.Fatal("changed processing authorization was accepted")
			}
		})
	}
}
