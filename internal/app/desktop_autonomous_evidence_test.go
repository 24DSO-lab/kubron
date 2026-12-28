// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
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
		t.Fatalf("preconditions without production Scale observer returned %v", err)
	}
	if _, err := newDesktopAutonomousEvidenceSource(nil, nil, nil, nil, nil, nil, nil); !errors.Is(err, run.ErrUnavailable) {
		t.Fatalf("evidence source without trusted providers returned %v", err)
	}
}

func TestDesktopReceiptHandoffMustMatchCommittedPlanAndRun(t *testing.T) {
	now := time.Now().UTC()
	planDigest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	receipt := trigger.Receipt{
		OrganizationID: "org-1", SourceID: "source-1", TriggerID: "trigger-1",
		PayloadDigest: planDigest, SourceType: "webhook", KeyID: "key-1",
		SourceRevision: 1, MappingDigest: planDigest,
		SourcePrincipal:  identity.PrincipalRef{Kind: identity.PrincipalService, ID: "source-principal", OrgID: "org-1"},
		SourceMutationID: "source-mutation", SourceAuditID: "source-audit",
		SourcePrincipalAuditID: "principal-audit", EventType: "deployment.changed", EventVersion: "1",
		ObservedAt: now, TargetReference: trigger.TargetReference{Reference: "target-1"},
		CorrelationID: "correlation-1", State: trigger.ReceiptCompleted,
		PlanID: "plan-1", PlanDigest: planDigest, RunID: "run-1",
	}
	committed := plan.Plan{ID: "plan-1", Digest: planDigest}
	if !desktopReceiptHandoffMatches(receipt, committed, "run-1", now) {
		t.Fatal("the exact completed receipt handoff was rejected")
	}

	// A processing receipt is a valid transitional state only while its fenced lease
	// is live and before it records a terminal handoff. The SecurityGate independently
	// binds the already committed Run provenance to this exact Plan.
	processing := receipt
	processing.State = trigger.ReceiptProcessing
	processing.PlanID, processing.PlanDigest, processing.RunID = "", "", ""
	processing.LeaseOwner = "worker-1"
	processing.LeaseUntil = now.Add(time.Minute)
	processing.FencingEpoch = 1
	if !desktopReceiptHandoffMatches(processing, committed, "run-1", now) {
		t.Fatal("a live fenced processing receipt without a premature handoff was rejected")
	}

	tests := map[string]func(*trigger.Receipt, *plan.Plan, *string, *time.Time){
		"expired processing lease": func(r *trigger.Receipt, _ *plan.Plan, _ *string, n *time.Time) {
			r.State = trigger.ReceiptProcessing
			r.LeaseOwner, r.LeaseUntil, r.FencingEpoch = "worker-1", n.Add(-time.Second), 1
			r.PlanID, r.PlanDigest, r.RunID = "", "", ""
		},
		"processing receipt with premature handoff": func(r *trigger.Receipt, _ *plan.Plan, _ *string, _ *time.Time) {
			r.State = trigger.ReceiptProcessing
			r.LeaseOwner, r.LeaseUntil, r.FencingEpoch = "worker-1", time.Now().UTC().Add(time.Minute), 1
			r.PlanID, r.PlanDigest, r.RunID = "plan-1", planDigest, "run-1"
		},
		"Plan ID mismatch": func(_ *trigger.Receipt, p *plan.Plan, _ *string, _ *time.Time) { p.ID = "other-plan" },
		"Plan digest mismatch": func(_ *trigger.Receipt, p *plan.Plan, _ *string, _ *time.Time) {
			p.Digest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		},
		"Run ID mismatch":       func(_ *trigger.Receipt, _ *plan.Plan, runID *string, _ *time.Time) { *runID = "other-run" },
		"receipt Plan mismatch": func(r *trigger.Receipt, _ *plan.Plan, _ *string, _ *time.Time) { r.PlanID = "other-plan" },
		"receipt digest mismatch": func(r *trigger.Receipt, _ *plan.Plan, _ *string, _ *time.Time) {
			r.PlanDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		},
		"receipt Run mismatch": func(r *trigger.Receipt, _ *plan.Plan, _ *string, _ *time.Time) { r.RunID = "other-run" },
		"missing Run":          func(r *trigger.Receipt, _ *plan.Plan, _ *string, _ *time.Time) { r.RunID = "" },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			gotReceipt := receipt
			gotPlan := committed
			gotRunID := "run-1"
			gotNow := now
			mutate(&gotReceipt, &gotPlan, &gotRunID, &gotNow)
			if desktopReceiptHandoffMatches(gotReceipt, gotPlan, gotRunID, gotNow) {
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
		Receipt: plan.ReceiptProvenance{ID: "receipt-1", State: string(trigger.ReceiptProcessing), FencingEpoch: 1},
		Target:  target, Action: action,
	}
	targetBinding := plan.TargetBinding{
		SnapshotRef: "snapshot-1", SnapshotDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		TargetGroupID: "group-1", TargetGroupRevision: 1,
	}
	revisions := plan.RevisionVector{
		FenceDomain: "local", FenceRevision: 1,
		Items: []plan.Revision{{Domain: "target-group", Ref: "group-1", Value: 1}},
	}
	committed := plan.Plan{Owner: owner, Payload: plan.Payload{
		Target: targetBinding, Provenance: provenance, Autonomous: autonomous, Revisions: revisions,
	}}
	currentAutonomous := *autonomous
	currentAutonomous.Receipt.State = string(trigger.ReceiptCompleted)
	currentAutonomous.Receipt.FencingEpoch = 2
	current := plan.AutonomousPlanFacts{
		TrustedPlanFacts: plan.TrustedPlanFacts{
			Owner: owner, Target: targetBinding, Provenance: provenance,
			Autonomous: &currentAutonomous, Revisions: revisions,
		},
		Target: exact,
	}
	if !sameCurrentDesktopAutonomousPlanFacts(committed, current) {
		t.Fatal("matching current facts with completed receipt were rejected")
	}
	tests := map[string]func(*plan.AutonomousPlanFacts){
		"owner changed": func(f *plan.AutonomousPlanFacts) {
			f.Owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-2"}
		},
		"Target Group ownership changed": func(f *plan.AutonomousPlanFacts) {
			f.TrustedPlanFacts.Target.TargetGroupID = "foreign-group"
		},
		"source revision":        func(f *plan.AutonomousPlanFacts) { f.Autonomous.Source.Revision++ },
		"fencing epoch rollback": func(f *plan.AutonomousPlanFacts) { f.Autonomous.Receipt.FencingEpoch = 0 },
		"target uid":             func(f *plan.AutonomousPlanFacts) { f.Target.UID = "uid-2" },
		"policy":                 func(f *plan.AutonomousPlanFacts) { f.Policy.Decision = "autonomous" },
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

type desktopReceiptEvidenceSequence struct {
	receipts []trigger.Receipt
	facts    []run.AutonomousProcessingFacts
	reads    int
	checks   int
}

func (s *desktopReceiptEvidenceSequence) GetReceiptByID(_ context.Context, _, _ string) (trigger.Receipt, error) {
	index := s.reads
	s.reads++
	if index >= len(s.receipts) {
		index = len(s.receipts) - 1
	}
	return s.receipts[index], nil
}

func (s *desktopReceiptEvidenceSequence) VerifyProcessing(_ context.Context, _ run.OwnerScope, _ string) (run.AutonomousProcessingFacts, error) {
	index := s.checks
	s.checks++
	if index >= len(s.facts) {
		index = len(s.facts) - 1
	}
	return s.facts[index], nil
}

func TestReadConsistentDesktopReceiptEvidenceRetriesHandoffTransition(t *testing.T) {
	now := time.Now().UTC()
	digest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	completed := trigger.Receipt{
		ID: trigger.ReceiptID("org-1", "source-1", "trigger-1"), OrganizationID: "org-1", SourceID: "source-1", TriggerID: "trigger-1",
		PayloadDigest: digest, SourceType: "webhook", KeyID: "key-1",
		SourceRevision: 1, MappingDigest: digest,
		SourcePrincipal:  identity.PrincipalRef{Kind: identity.PrincipalService, ID: "source-principal", OrgID: "org-1"},
		SourceMutationID: "source-mutation", SourceAuditID: "source-audit",
		SourcePrincipalAuditID: "principal-audit", EventType: "deployment.changed", EventVersion: "1",
		ObservedAt: now, TargetReference: trigger.TargetReference{Reference: "target-1"},
		CorrelationID: "correlation-1", State: trigger.ReceiptCompleted,
		PlanID: "plan-1", PlanDigest: digest, RunID: "run-1", FencingEpoch: 1,
	}
	processing := completed
	processing.State = trigger.ReceiptProcessing
	processing.PlanID, processing.PlanDigest, processing.RunID = "", "", ""
	processing.LeaseOwner, processing.LeaseUntil = "worker-1", now.Add(time.Minute)
	receiptDigest, err := trigger.ReceiptDigest(completed)
	if err != nil {
		t.Fatalf("digest completed receipt: %v", err)
	}
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	facts := run.AutonomousProcessingFacts{
		Owner: owner, ReceiptID: completed.ID, ReceiptDigest: receiptDigest,
		ReceiptState: string(trigger.ReceiptCompleted), ReceiptPlanID: completed.PlanID,
		ReceiptPlanDigest: completed.PlanDigest, ReceiptRunID: completed.RunID,
		FencingEpoch: completed.FencingEpoch, ReceiptLeaseUntil: completed.LeaseUntil,
	}
	reader := &desktopReceiptEvidenceSequence{
		receipts: []trigger.Receipt{processing, completed},
		facts:    []run.AutonomousProcessingFacts{facts, facts},
	}
	committed := plan.Plan{ID: completed.PlanID, Digest: completed.PlanDigest}
	gotReceipt, gotFacts, err := readConsistentDesktopReceiptEvidence(
		context.Background(), reader, owner, completed.ID, committed, completed.RunID, now,
	)
	if err != nil {
		t.Fatalf("handoff transition should be retried against a consistent snapshot: %v", err)
	}
	if gotReceipt.State != trigger.ReceiptCompleted || gotFacts.ReceiptState != string(trigger.ReceiptCompleted) ||
		reader.reads != 2 || reader.checks != 2 {
		t.Fatalf("expected second consistent completed snapshot, receipt=%+v facts=%+v reads=%d checks=%d",
			gotReceipt, gotFacts, reader.reads, reader.checks)
	}

	mismatched := &desktopReceiptEvidenceSequence{
		receipts: []trigger.Receipt{processing, processing, processing},
		facts:    []run.AutonomousProcessingFacts{facts, facts, facts},
	}
	if _, _, err := readConsistentDesktopReceiptEvidence(
		context.Background(), mismatched, owner, completed.ID, committed, completed.RunID, now,
	); !errors.Is(err, run.ErrForbidden) || mismatched.reads != 3 || mismatched.checks != 3 {
		t.Fatalf("persistent receipt/facts mismatch was not bounded and denied: err=%v reads=%d checks=%d",
			err, mismatched.reads, mismatched.checks)
	}
}

func TestReadConsistentDesktopReceiptEvidenceRejectsMismatchedProcessorFacts(t *testing.T) {
	now := time.Now().UTC()
	digest := "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	receipt := trigger.Receipt{
		ID: trigger.ReceiptID("org-1", "source-1", "trigger-1"), OrganizationID: "org-1", SourceID: "source-1", TriggerID: "trigger-1",
		PayloadDigest: digest, SourceType: "webhook", KeyID: "key-1",
		SourceRevision: 1, MappingDigest: digest,
		SourcePrincipal:  identity.PrincipalRef{Kind: identity.PrincipalService, ID: "source-principal", OrgID: "org-1"},
		SourceMutationID: "source-mutation", SourceAuditID: "source-audit",
		SourcePrincipalAuditID: "principal-audit", EventType: "deployment.changed", EventVersion: "1",
		ObservedAt: now, TargetReference: trigger.TargetReference{Reference: "target-1"},
		CorrelationID: "correlation-1", State: trigger.ReceiptCompleted,
		PlanID: "plan-1", PlanDigest: digest, RunID: "run-1", FencingEpoch: 7,
	}
	receiptDigest, err := trigger.ReceiptDigest(receipt)
	if err != nil {
		t.Fatalf("digest completed receipt: %v", err)
	}
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	committed := plan.Plan{ID: receipt.PlanID, Digest: receipt.PlanDigest}
	baseFacts := run.AutonomousProcessingFacts{
		Owner: owner, ReceiptID: receipt.ID, ReceiptDigest: receiptDigest,
		ReceiptState: string(trigger.ReceiptCompleted), ReceiptPlanID: receipt.PlanID,
		ReceiptPlanDigest: receipt.PlanDigest, ReceiptRunID: receipt.RunID,
		FencingEpoch: receipt.FencingEpoch, ReceiptLeaseUntil: receipt.LeaseUntil,
	}
	tests := map[string]func(*run.AutonomousProcessingFacts){
		"foreign owner": func(f *run.AutonomousProcessingFacts) {
			f.Owner = run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-2"}
		},
		"receipt identity": func(f *run.AutonomousProcessingFacts) { f.ReceiptID = "other-receipt" },
		"receipt digest":   func(f *run.AutonomousProcessingFacts) { f.ReceiptDigest = digest },
		"fencing epoch":    func(f *run.AutonomousProcessingFacts) { f.FencingEpoch++ },
		"receipt state":    func(f *run.AutonomousProcessingFacts) { f.ReceiptState = string(trigger.ReceiptProcessing) },
		"Plan identity":    func(f *run.AutonomousProcessingFacts) { f.ReceiptPlanID = "other-plan" },
		"Plan digest": func(f *run.AutonomousProcessingFacts) {
			f.ReceiptPlanDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		},
		"Run identity":   func(f *run.AutonomousProcessingFacts) { f.ReceiptRunID = "other-run" },
		"lease snapshot": func(f *run.AutonomousProcessingFacts) { f.ReceiptLeaseUntil = now.Add(time.Second) },
	}
	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			facts := baseFacts
			mutate(&facts)
			reader := &desktopReceiptEvidenceSequence{
				receipts: []trigger.Receipt{receipt},
				facts:    []run.AutonomousProcessingFacts{facts},
			}
			if _, _, err := readConsistentDesktopReceiptEvidence(
				context.Background(), reader, owner, receipt.ID, committed, receipt.RunID, now,
			); !errors.Is(err, run.ErrForbidden) {
				t.Fatalf("mismatched processor facts were not denied: %v", err)
			}
			if reader.reads != 3 || reader.checks != 3 {
				t.Fatalf("mismatch retry was not bounded to three paired reads: reads=%d checks=%d", reader.reads, reader.checks)
			}
		})
	}
}
