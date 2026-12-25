// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/plan"
	"testing"
)

func TestChildGrantIsolation(t *testing.T) {
	v := plan.RevisionVector{Items: []plan.Revision{
		{Domain: "grant", Ref: "grant-a", Value: 2},
		{Domain: "delegation", Ref: "team-a", Value: 3},
	}}
	good := authorization.GrantDecision{Granted: true, GrantIDs: []string{"grant-a"}, GrantRevisions: []uint64{2}, DelegationID: "team-a", DelegationRevision: 3}
	if !childGrantMatches(good, v) {
		t.Fatal("matching grant rejected")
	}
	for _, mutate := range []func(*authorization.GrantDecision){
		func(g *authorization.GrantDecision) { g.DelegationID = "team-b" },
		func(g *authorization.GrantDecision) { g.DelegationRevision = 4 },
		func(g *authorization.GrantDecision) { g.DelegationID = ""; g.DelegationRevision = 0 },
		func(g *authorization.GrantDecision) { g.GrantRevisions = []uint64{3} },
		func(g *authorization.GrantDecision) { g.GrantIDs = []string{"grant-b"} },
	} {
		changed := good
		mutate(&changed)
		if childGrantMatches(changed, v) {
			t.Fatal("changed authorization accepted")
		}
	}
}
