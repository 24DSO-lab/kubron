// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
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

func TestDesktopReceiptHandoffMustMatchCompletedPlanAndRun(t *testing.T) {
	planDigest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	receipt := trigger.Receipt{
		OrganizationID: "org-1", SourceID: "source-1", TriggerID: "trigger-1",
		PayloadDigest: planDigest, SourceType: "webhook", KeyID: "key-1",
		SourceRevision: 1, MappingDigest: planDigest,
		SourcePrincipal: identity.PrincipalRef{Kind: identity.PrincipalService, ID: "source-principal", OrgID: "org-1"},
		SourceMutationID: "source-mutation", SourceAuditID: "source-audit",
		SourcePrincipalAuditID: "principal-audit", EventType: "deployment.changed", EventVersion: "1",
		ObservedAt: time.Now().UTC(), TargetReference: trigger.TargetReference{Reference: "target-1"},
		CorrelationID: "correlation-1", State: trigger.ReceiptCompleted,
		PlanID: "plan-1", PlanDigest: planDigest, RunID: "run-1",
	}
	committed := plan.Plan{ID: "plan-1", Digest: planDigest}
	if !desktopReceiptHandoffMatches(receipt, committed, "run-1") {
		t.Fatal("the exact completed receipt handoff was rejected")
	}

	tests := map[string]func(*trigger.Receipt, *plan.Plan, *string){
		"receipt still processing": func(r *trigger.Receipt, _ *plan.Plan, _ *string) {
			r.State = trigger.ReceiptProcessing
			r.LeaseOwner = "worker-1"
			r.LeaseUntil = time.Now().UTC().Add(time.Minute)
			r.FencingEpoch = 1
		},
		"Plan ID mismatch": func(r *trigger.Receipt, p *plan.Plan, _ *string) { p.ID = "other-plan" },
		"Plan digest mismatch": func(r *trigger.Receipt, p *plan.Plan, _ *string) {
			p.Digest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		},
		"Run ID mismatch": func(r *trigger.Receipt, _ *plan.Plan, runID *string) { *runID = "other-run" },
		"receipt Plan mismatch": func(r *trigger.Receipt, _ *plan.Plan, _ *string) { r.PlanID = "other-plan" },
		"receipt digest mismatch": func(r *trigger.Receipt, _ *plan.Plan, _ *string) {
			r.PlanDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		},
		"receipt Run mismatch": func(r *trigger.Receipt, _ *plan.Plan, _ *string) { r.RunID = "other-run" },
		"missing Run": func(r *trigger.Receipt, _ *plan.Plan, _ *string) { r.RunID = "" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			gotReceipt := receipt
			gotPlan := committed
			gotRunID := "run-1"
			mutate(&gotReceipt, &gotPlan, &gotRunID)
			if desktopReceiptHandoffMatches(gotReceipt, gotPlan, gotRunID) {
				t.Fatal("mismatched or incomplete receipt handoff was accepted")
			}
		})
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
