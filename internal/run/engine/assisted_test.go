// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package engine

import (
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

func TestValidateAssistedRunRequiresExactAuthenticatedInitiator(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org"}
	actor := plan.ActorRef{Kind: "user", ID: "alice"}
	created := time.Now().UTC()
	p := plan.Plan{ID: "plan", Digest: "digest", Owner: owner}
	p.Payload.Provenance = plan.Provenance{Initiator: actor, TriggerKind: "user", CreatedAt: created.Add(-time.Minute)}
	run := Run{ID: "run", Owner: owner, PlanID: "plan", PlanDigest: "digest", Initiator: actor,
		Trigger: p.Payload.Provenance, RequestedBy: actor, CreatedAt: created}
	if err := ValidateAssistedRun(run, p); err != nil {
		t.Fatalf("explicit assisted provenance rejected: %v", err)
	}
	tests := map[string]func(*Run, *plan.Plan){
		"autonomous": func(r *Run, p *plan.Plan) {
			r.Trigger.TriggerKind = "autonomous"
			p.Payload.Provenance.TriggerKind = "autonomous"
		},
		"schedule": func(r *Run, p *plan.Plan) {
			r.Trigger.TriggerKind = "schedule"
			p.Payload.Provenance.TriggerKind = "schedule"
		},
		"actor mismatch": func(r *Run, _ *plan.Plan) { r.RequestedBy.ID = "other" },
		"plan mismatch":  func(r *Run, _ *plan.Plan) { r.PlanDigest = "other" },
		"future provenance": func(r *Run, p *plan.Plan) {
			r.Trigger.CreatedAt = created.Add(time.Minute)
			p.Payload.Provenance.CreatedAt = created.Add(time.Minute)
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			badPlan := p
			badRun := run
			mutate(&badRun, &badPlan)
			if err := ValidateAssistedRun(badRun, badPlan); err == nil {
				t.Fatal("invalid Assisted provenance accepted")
			}
		})
	}
}
