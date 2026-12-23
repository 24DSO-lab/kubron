// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"testing"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type receiptProcessorVerifierStub struct{ called bool }

func (s *receiptProcessorVerifierStub) VerifyProcessing(context.Context, run.OwnerScope, string) (run.AutonomousProcessingFacts, error) {
	s.called = true
	return run.AutonomousProcessingFacts{}, nil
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
