// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

func TestDesktopAutonomousEvidenceCompositionFailsClosedWithoutPreflight(t *testing.T) {
	if _, err := newDesktopAutonomousActionPreconditions(nil, nil); !errors.Is(err, trigger.ErrUnavailable) {
		t.Fatalf("preconditions without production Scale preflight returned %v", err)
	}
	if _, err := newDesktopAutonomousEvidenceSource(nil, nil, nil, nil, nil, nil, nil); !errors.Is(err, run.ErrUnavailable) {
		t.Fatalf("evidence source without trusted providers returned %v", err)
	}
}

func TestSameCurrentDesktopAutonomousPlanFactsAcceptsOnlyMatchingCurrentProvenance(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	action := plan.ActionRef{ID: "action-1", Version: 1}
	exact := trigger.ExactTarget{SnapshotRef: "snapshot-1", ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1",
		Kind: "Deployment", Resource: "deployments", Namespace: "default", Name: "app", UID: "uid-1"}
	target := autonomy.TargetRef{ClusterID: exact.ClusterID, APIGroup: exact.APIGroup, APIVersion: exact.APIVersion,
		Kind: exact.Kind, APIResource: exact.Resource, Namespace: exact.Namespace, Name: exact.Name, UID: exact.UID}
	provenance := plan.Provenance{Initiator: plan.ActorRef{Kind: "service", ID: "processor-1"},
		TriggerKind: plan.TriggerKindAutonomous, TriggerRef: "trigger-1"}
	autonomous := &plan.AutonomousProvenance{
		Receipt: plan.ReceiptProvenance{ID: "receipt-1", State: string(trigger.ReceiptProcessing)},
		Target:  target, Action: action,
	}
	committed := plan.Plan{Owner: owner, Payload: plan.Payload{
		Target: plan.TargetBinding{}, Provenance: provenance, Autonomous: autonomous,
	}}
	currentAutonomous := *autonomous
	currentAutonomous.Receipt.State = string(trigger.ReceiptCompleted)
	current := plan.AutonomousPlanFacts{
		TrustedPlanFacts: plan.TrustedPlanFacts{Owner: owner, Provenance: provenance, Autonomous: &currentAutonomous},
		Target:           exact,
	}
	if !sameCurrentDesktopAutonomousPlanFacts(committed, current) {
		t.Fatal("matching current facts with completed receipt were rejected")
	}
	tests := map[string]func(*plan.AutonomousPlanFacts){
		"source revision": func(f *plan.AutonomousPlanFacts) { f.Autonomous.Source.Revision++ },
		"target uid":      func(f *plan.AutonomousPlanFacts) { f.Target.UID = "uid-2" },
		"policy":          func(f *plan.AutonomousPlanFacts) { f.Policy.Decision = "autonomous" },
		"operation action": func(f *plan.AutonomousPlanFacts) {
			f.Inputs = []plan.ActionInput{{Action: action, SchemaVersion: 1, CanonicalInputs: []byte("{}"),
				InputDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}}
		},
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			copy := current
			autonomousCopy := *current.Autonomous
			copy.Autonomous = &autonomousCopy
			mutate(&copy)
			if sameCurrentDesktopAutonomousPlanFacts(committed, copy) {
				t.Fatal("changed current facts matched the committed Plan")
			}
		})
	}
}
