// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package securitygate

import (
	"testing"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

func TestAssistedMutationPolicyRequiresExplicitPerActionDecision(t *testing.T) {
	action := plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion}
	effective := &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 20}
	policy := plan.PolicyDecision{
		Version: plan.PolicyDecisionVersion, Decision: string(autonomy.Assisted), Allowed: true, MutatingAllowed: true, Risk: 10,
		Effective: effective,
		ActionDecisions: []plan.ActionPolicyDecision{{
			Action: action, Decision: string(autonomy.Assisted), Allowed: true, MutatingAllowed: true, Risk: 10,
			Effective: &autonomy.EffectiveConstraints{Mode: autonomy.Assisted, MaxRisk: 20},
		}},
	}
	if !assistedMutationPolicyAllows(policy, action) {
		t.Fatal("explicit Assisted policy should allow the exact Action")
	}
	cases := map[string]func(*plan.PolicyDecision){
		"observe": func(p *plan.PolicyDecision) {
			p.Decision = string(autonomy.Observe)
			p.Effective.Mode = autonomy.Observe
			p.MutatingAllowed = false
			p.ActionDecisions[0].Decision = string(autonomy.Observe)
			p.ActionDecisions[0].Effective.Mode = autonomy.Observe
			p.ActionDecisions[0].MutatingAllowed = false
		},
		"autonomous": func(p *plan.PolicyDecision) {
			p.Decision = string(autonomy.Autonomous)
			p.Effective.Mode = autonomy.Autonomous
			p.ActionDecisions[0].Decision = string(autonomy.Autonomous)
			p.ActionDecisions[0].Effective.Mode = autonomy.Autonomous
		},
		"missing per-action decision": func(p *plan.PolicyDecision) { p.ActionDecisions = nil },
		"risk exceeds maximum":        func(p *plan.PolicyDecision) { p.ActionDecisions[0].Risk = 21 },
		"unknown inputs":              func(p *plan.PolicyDecision) { p.UnknownInputs = []string{"target"} },
		"action denied": func(p *plan.PolicyDecision) {
			p.ActionDecisions[0].Effective.DeniedActions = []autonomy.ActionRef{{ID: action.ID, Version: action.Version}}
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			bad := policy
			bad.ActionDecisions = append([]plan.ActionPolicyDecision(nil), policy.ActionDecisions...)
			if len(bad.ActionDecisions) > 0 && bad.ActionDecisions[0].Effective != nil {
				eff := *bad.ActionDecisions[0].Effective
				eff.DeniedActions = append([]autonomy.ActionRef(nil), eff.DeniedActions...)
				bad.ActionDecisions[0].Effective = &eff
			}
			if bad.Effective != nil {
				eff := *bad.Effective
				eff.DeniedActions = append([]autonomy.ActionRef(nil), eff.DeniedActions...)
				bad.Effective = &eff
			}
			mutate(&bad)
			if assistedMutationPolicyAllows(bad, action) {
				t.Fatal("non-Assisted or incomplete policy decision was accepted")
			}
		})
	}
}
