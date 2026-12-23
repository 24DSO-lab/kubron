// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type receiptProcessorVerifierStub struct {
	called bool
	facts  run.AutonomousProcessingFacts
	err    error
}

func (s *receiptProcessorVerifierStub) VerifyProcessing(context.Context, run.OwnerScope, string) (run.AutonomousProcessingFacts, error) {
	s.called = true
	return s.facts, s.err
}

type processorPlanStub struct{}

func (processorPlanStub) CreateAutonomousPlan(context.Context, plan.AutonomousPlanCommand) (plan.Plan, error) {
	return plan.Plan{}, nil
}

type processorRunStub struct{}

func (processorRunStub) CreateAutonomousRun(context.Context, run.AutonomousRunCommand) (run.CreateRunReceipt, error) {
	return run.CreateRunReceipt{}, nil
}

func TestNewAutonomousReceiptProcessorRequiresEveryService(t *testing.T) {
	validVerifier := &receiptProcessorVerifierStub{}
	cases := []struct {
		name     string
		plans    autonomousPlanCreator
		runs     autonomousRunCreator
		verifier run.AutonomousProcessingVerifier
	}{
		{name: "plan service", runs: processorRunStub{}, verifier: validVerifier},
		{name: "run service", plans: processorPlanStub{}, verifier: validVerifier},
		{name: "processor verifier", plans: processorPlanStub{}, runs: processorRunStub{}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewAutonomousReceiptProcessor(tc.plans, tc.runs, tc.verifier); err == nil {
				t.Fatal("expected incomplete receipt processor dependencies to fail closed")
			}
		})
	}
}

func TestAutonomousReceiptProcessorRejectsUntrustedEmptyContextBeforeServices(t *testing.T) {
	verifier := &receiptProcessorVerifierStub{}
	processor, err := NewAutonomousReceiptProcessor(processorPlanStub{}, processorRunStub{}, verifier)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := processor.ProcessReceipt(context.Background(), trigger.ProcessingContext{}); err == nil {
		t.Fatal("expected empty processing context to be rejected")
	}
	if verifier.called {
		t.Fatal("verifier must not receive an invalid processing context")
	}
}

func TestAutonomousRunKeyIsStableAndTenantScoped(t *testing.T) {
	first := autonomousRunKey("org-a", "receipt-a")
	if first == "" || first != autonomousRunKey("org-a", "receipt-a") {
		t.Fatal("run idempotency key must be stable")
	}
	if first == autonomousRunKey("org-b", "receipt-a") || first == autonomousRunKey("org-a", "receipt-b") {
		t.Fatal("run idempotency key must bind Organization and receipt")
	}
}

type processorPlanCapture struct {
	plan    plan.Plan
	command plan.AutonomousPlanCommand
	calls   int
	err     error
}

func (s *processorPlanCapture) CreateAutonomousPlan(_ context.Context, command plan.AutonomousPlanCommand) (plan.Plan, error) {
	s.calls++
	s.command = command
	return s.plan, s.err
}

type processorRunCapture struct {
	receipt run.CreateRunReceipt
	command run.AutonomousRunCommand
	calls   int
}

func (s *processorRunCapture) CreateAutonomousRun(_ context.Context, command run.AutonomousRunCommand) (run.CreateRunReceipt, error) {
	s.calls++
	s.command = command
	return s.receipt, nil
}

func TestAutonomousReceiptProcessorHandsVerifiedReceiptToPlanAndRun(t *testing.T) {
	processing := autonomousTargetProcessing(t, "production")
	receipt := processing.Receipt()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: receipt.OrganizationID}
	processor := plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: "processor-1", Revision: 3}
	planRecord := receiptProcessorPlan(t, receipt, processing.MappingDigest(), processor, owner)
	runRecord := receiptProcessorRun(t, planRecord, owner)
	facts := run.AutonomousProcessingFacts{
		Owner:     run.OwnerScope{Kind: owner.Kind, OrganizationID: owner.OrganizationID},
		TriggerID: receipt.TriggerID, SourceID: receipt.SourceID, SourceType: receipt.SourceType,
		SourceEnabled: true, SourceRevision: receipt.SourceRevision, MappingDigest: processing.MappingDigest(),
		ReceiptID: receipt.ID, ReceiptDigest: mustReceiptDigest(t, receipt), ReceiptState: string(trigger.ReceiptProcessing),
		FencingEpoch: receipt.FencingEpoch, Processor: processor, ProcessorAuthorized: true,
	}
	verifier := &receiptProcessorVerifierStub{facts: facts}
	plans := &processorPlanCapture{plan: planRecord}
	runs := &processorRunCapture{receipt: runRecord}
	processorService, err := NewAutonomousReceiptProcessor(plans, runs, verifier)
	if err != nil {
		t.Fatal(err)
	}
	handoff, err := processorService.ProcessReceipt(context.Background(), processing)
	if err != nil {
		t.Fatalf("ProcessReceipt: %v", err)
	}
	if err := handoff.Validate(); err != nil || handoff.PlanID != planRecord.ID || handoff.PlanDigest != planRecord.Digest || handoff.RunID != string(runRecord.Run().ID()) {
		t.Fatalf("handoff = %+v, %v", handoff, err)
	}
	if !verifier.called || plans.calls != 1 || runs.calls != 1 || plans.command.Processor != processor ||
		!plans.command.Owner.Equal(owner) || runs.command.ReceiptID != receipt.ID || runs.command.FencingEpoch != receipt.FencingEpoch ||
		runs.command.Processor != processor || runs.command.PlanID != planRecord.ID || runs.command.PlanDigest != run.Digest(planRecord.Digest) ||
		runs.command.IdempotencyKey != run.IdempotencyKey(autonomousRunKey(owner.OrganizationID, receipt.ID)) {
		t.Fatalf("handoff commands lost trusted receipt facts: verifier=%+v plan=%+v run=%+v", verifier, plans.command, runs.command)
	}
}

func TestAutonomousReceiptProcessorRejectsInvalidCommittedPlanBeforeRun(t *testing.T) {
	processing := autonomousTargetProcessing(t, "production")
	receipt := processing.Receipt()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: receipt.OrganizationID}
	processor := plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: "processor-1", Revision: 3}
	facts := run.AutonomousProcessingFacts{
		Owner:     run.OwnerScope{Kind: owner.Kind, OrganizationID: owner.OrganizationID},
		TriggerID: receipt.TriggerID, SourceID: receipt.SourceID, SourceType: receipt.SourceType,
		SourceEnabled: true, SourceRevision: receipt.SourceRevision, MappingDigest: processing.MappingDigest(),
		ReceiptID: receipt.ID, ReceiptDigest: mustReceiptDigest(t, receipt), ReceiptState: string(trigger.ReceiptProcessing),
		FencingEpoch: receipt.FencingEpoch, Processor: processor, ProcessorAuthorized: true,
	}
	verifier := &receiptProcessorVerifierStub{facts: facts}
	plans := &processorPlanCapture{}
	runs := &processorRunCapture{}
	service, err := NewAutonomousReceiptProcessor(plans, runs, verifier)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := service.ProcessReceipt(context.Background(), processing); err == nil {
		t.Fatal("expected invalid committed Plan to fail closed")
	}
	if !verifier.called || plans.calls != 1 || runs.calls != 0 {
		t.Fatalf("invalid Plan crossed Run boundary: verifier=%+v planCalls=%d runCalls=%d", verifier, plans.calls, runs.calls)
	}
}

func TestAutonomousReceiptProcessorStopsWhenVerifierOrPlanFails(t *testing.T) {
	processing := autonomousTargetProcessing(t, "production")
	receipt := processing.Receipt()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: receipt.OrganizationID}
	processor := plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: "processor-1", Revision: 3}
	facts := run.AutonomousProcessingFacts{
		Owner:     run.OwnerScope{Kind: owner.Kind, OrganizationID: owner.OrganizationID},
		TriggerID: receipt.TriggerID, SourceID: receipt.SourceID, SourceType: receipt.SourceType,
		SourceEnabled: true, SourceRevision: receipt.SourceRevision, MappingDigest: processing.MappingDigest(),
		ReceiptID: receipt.ID, ReceiptDigest: mustReceiptDigest(t, receipt), ReceiptState: string(trigger.ReceiptProcessing),
		FencingEpoch: receipt.FencingEpoch, Processor: processor, ProcessorAuthorized: true,
	}
	validPlan := receiptProcessorPlan(t, receipt, processing.MappingDigest(), processor, owner)
	validRun := receiptProcessorRun(t, validPlan, owner)
	cases := []struct {
		name          string
		verifierError error
		planError     error
		wantPlanCalls int
	}{
		{name: "verifier failure", verifierError: errors.New("verification unavailable")},
		{name: "plan failure", planError: errors.New("plan commit unavailable"), wantPlanCalls: 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			verifier := &receiptProcessorVerifierStub{facts: facts, err: tc.verifierError}
			plans := &processorPlanCapture{plan: validPlan, err: tc.planError}
			runs := &processorRunCapture{receipt: validRun}
			service, err := NewAutonomousReceiptProcessor(plans, runs, verifier)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := service.ProcessReceipt(context.Background(), processing); err == nil {
				t.Fatal("expected dependency failure to stop handoff")
			}
			if plans.calls != tc.wantPlanCalls || runs.calls != 0 {
				t.Fatalf("dependency failure crossed a boundary: planCalls=%d runCalls=%d", plans.calls, runs.calls)
			}
		})
	}
}

func mustReceiptDigest(t *testing.T, receipt trigger.Receipt) string {
	t.Helper()
	digest, err := trigger.ReceiptDigest(receipt)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

func receiptProcessorPlan(t *testing.T, receipt trigger.Receipt, mappingDigest string, processor plan.PrincipalProvenance, owner plan.OwnerScope) plan.Plan {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	target := autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
		APIResource: "deployments", Namespace: "default", Name: "workload", UID: "uid-1"}
	action := plan.ActionRef{ID: "observe", Version: 1}
	input := json.RawMessage(`{}`)
	inputDigest := plan.Digest(input)
	sourcePrincipal := plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: receipt.SourcePrincipal.ID, Revision: 1}
	receiptDigest := mustReceiptDigest(t, receipt)
	budgetRule := autonomy.BudgetRule{
		SchemaVersion: 1, ID: "budget-1", Owner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID},
		Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: owner.OrganizationID},
		Dimension: autonomy.BudgetActionAttempts, Limit: 5, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour},
		Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active,
		Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "admin-1", UpdatedByKind: "user", UpdatedByID: "admin-1",
			CreatedAt: now, UpdatedAt: now},
	}
	effective := &autonomy.EffectiveConstraints{Mode: autonomy.Autonomous, MaxRisk: 100, BudgetRules: []autonomy.BudgetRule{budgetRule}}
	policyRef := []plan.PolicyFactRef{{Ref: "policy-1", Revision: 1}}
	autonomous := &plan.AutonomousProvenance{
		SchemaVersion: plan.AutonomousProvenanceVersion,
		Source: plan.SourceProvenance{ID: receipt.SourceID, Type: receipt.SourceType, OrganizationID: receipt.OrganizationID,
			Revision: receipt.SourceRevision, MappingDigest: mappingDigest},
		Trigger: plan.TriggerProvenance{ID: receipt.TriggerID, EventType: receipt.EventType, EventVersion: 1,
			ObservedAt: receipt.ObservedAt, CorrelationID: receipt.CorrelationID, PayloadDigest: receipt.PayloadDigest},
		SourcePrincipal: sourcePrincipal, ProcessorPrincipal: processor,
		Receipt:      plan.ReceiptProvenance{ID: receipt.ID, Digest: receiptDigest, State: string(receipt.State), FencingEpoch: receipt.FencingEpoch},
		DeploymentID: "deployment-1", Target: target, Action: action, ActionInputDigest: inputDigest,
		ProcessingAuthorization: plan.ProcessingAuthorizationProvenance{OperationID: authorization.ProcessingOperationID,
			ActionID: authorization.ProcessingActionID, PrincipalRevision: processor.Revision,
			Grants: []plan.AuthorizationRevision{{ID: "processing-grant", Revision: 1}}},
		Budgets: []plan.BudgetProvenance{{RuleID: budgetRule.ID, Revision: budgetRule.Revision, Dimension: string(budgetRule.Dimension), Limit: budgetRule.Limit}},
	}
	principalRef := base64.RawStdEncoding.EncodeToString([]byte(sourcePrincipal.Kind + "\x00" + sourcePrincipal.ID))
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "operation-1", Version: 1}, Actions: []plan.ActionInput{{
			Action: action, SchemaVersion: 1, CanonicalInputs: input, InputDigest: inputDigest,
		}}},
		CatalogVersion: plan.Digest([]byte("catalog-1")),
		Target:         plan.TargetBinding{SnapshotRef: "snapshot-1", SnapshotDigest: plan.Digest([]byte("snapshot"))},
		Identities: []plan.IdentityBinding{{Kind: plan.IdentityBindingTechnical, PrincipalRef: principalRef, PrincipalRevision: sourcePrincipal.Revision,
			CredentialBindingRef: "binding-1", CredentialBindingRevision: 1, CredentialVersion: 1, ClusterID: target.ClusterID}},
		Provenance: plan.Provenance{Initiator: plan.ActorRef{Kind: processor.Kind, ID: processor.ID}, TriggerKind: plan.TriggerKindAutonomous,
			TriggerRef: receipt.TriggerID, CreatedAt: now},
		Revisions: plan.RevisionVector{FenceDomain: "organization", FenceRevision: 1,
			Items: []plan.Revision{{Domain: "identity", Ref: sourcePrincipal.ID, Value: sourcePrincipal.Revision}}},
		Policy: plan.PolicyDecision{Version: plan.PolicyDecisionVersion, Policies: policyRef, Decision: string(autonomy.Autonomous),
			Allowed: true, MutatingAllowed: true, Risk: 1, Effective: effective,
			ActionDecisions: []plan.ActionPolicyDecision{{Action: action, Decision: string(autonomy.Autonomous), Allowed: true,
				MutatingAllowed: true, Risk: 1, Effective: effective, Policies: policyRef}}},
		Approvals: plan.ApprovalRequirements{}, Expiry: plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour)}, Autonomous: autonomous,
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatalf("PayloadDigest: %v", err)
	}
	result := plan.Plan{ID: "plan-1", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now, AuditEventID: "audit-plan-1"}
	if err := result.Validate(); err != nil {
		t.Fatalf("fixture Plan invalid: %v", err)
	}
	return result
}

func receiptProcessorRun(t *testing.T, committed plan.Plan, owner plan.OwnerScope) run.CreateRunReceipt {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	initiator := committed.Payload.Provenance.Initiator
	triggerProvenance := committed.Payload.Provenance
	snapshot := run.RunSnapshot{
		ID: "run-1", Owner: run.OwnerScope{Kind: owner.Kind, OrganizationID: owner.OrganizationID}, PlanID: committed.ID,
		PlanDigest: run.Digest(committed.Digest), PlanSchemaVersion: committed.Payload.CanonicalizationVersion,
		Initiator: initiator, Trigger: triggerProvenance, RequestedBy: initiator,
		IdempotencyKey: run.IdempotencyKey("run-key"), RequestDigest: run.Digest(plan.Digest([]byte("request"))),
		RequestCanonicalizationVersion: run.CanonicalizationVersion, RequestDigestAlgorithm: run.DigestAlgorithm,
		State: run.RunQueued, Version: 1, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour),
		StepIDs: []run.StepID{"step-1"}, ManifestDigest: run.Digest(plan.Digest([]byte("manifest"))),
	}
	runRecord, err := run.RestoreRun(snapshot)
	if err != nil {
		t.Fatalf("RestoreRun: %v", err)
	}
	receipt, err := run.NewCreateRunReceipt(runRecord, []run.Step{{}}, false)
	if err != nil {
		t.Fatalf("NewCreateRunReceipt: %v", err)
	}
	return receipt
}
