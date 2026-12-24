// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type autonomousPlanCreator interface {
	CreateAutonomousPlan(context.Context, plan.AutonomousPlanCommand) (plan.Plan, error)
}

type autonomousRunCreator interface {
	CreateAutonomousRun(context.Context, run.AutonomousRunCommand) (run.CreateRunReceipt, error)
}

// AutonomousReceiptProcessor performs only the durable receipt-to-Plan/Run handoff.
// It has no Runner or Action adapter capability. Plan and Run services independently
// recheck authorization, provenance, source revisions and idempotency.
type AutonomousReceiptProcessor struct {
	plans    autonomousPlanCreator
	runs     autonomousRunCreator
	verifier run.AutonomousProcessingVerifier
}

// NewAutonomousReceiptProcessor builds a handoff-only processor from the trusted Plan,
// Run and receipt verification services. Missing dependencies are rejected.
func NewAutonomousReceiptProcessor(plans autonomousPlanCreator, runs autonomousRunCreator, verifier run.AutonomousProcessingVerifier) (*AutonomousReceiptProcessor, error) {
	if plans == nil || runs == nil || verifier == nil {
		return nil, trigger.ErrInvalid
	}
	return &AutonomousReceiptProcessor{plans: plans, runs: runs, verifier: verifier}, nil
}

var _ trigger.ReceiptProcessor = (*AutonomousReceiptProcessor)(nil)

func (p *AutonomousReceiptProcessor) ProcessReceipt(ctx context.Context, processing trigger.ProcessingContext) (trigger.Handoff, error) {
	if p == nil || p.plans == nil || p.runs == nil || p.verifier == nil || ctx == nil || ctx.Err() != nil {
		return trigger.Handoff{}, trigger.ErrUnavailable
	}
	receipt := processing.Receipt()
	if receipt.ValidateSnapshot() != nil || receipt.State != trigger.ReceiptProcessing ||
		receipt.FencingEpoch == 0 || processing.FencingEpoch() != receipt.FencingEpoch ||
		receipt.ID != trigger.ReceiptID(receipt.OrganizationID, receipt.SourceID, receipt.TriggerID) ||
		processing.MappingDigest() == "" {
		return trigger.Handoff{}, trigger.ErrInvalid
	}

	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: receipt.OrganizationID}
	facts, err := p.verifier.VerifyProcessing(ctx, owner, receipt.ID)
	if err != nil {
		return trigger.Handoff{}, classifyReceiptProcessingError(err)
	}
	if facts.FencingEpoch != receipt.FencingEpoch || facts.ReceiptState != string(trigger.ReceiptProcessing) {
		return trigger.Handoff{}, trigger.ErrConflict
	}
	if !facts.Owner.Equal(owner) || facts.ReceiptID != receipt.ID || facts.TriggerID != receipt.TriggerID ||
		facts.SourceID != receipt.SourceID || facts.SourceType != receipt.SourceType || !facts.SourceEnabled ||
		facts.SourceRevision != receipt.SourceRevision || facts.MappingDigest != processing.MappingDigest() ||
		facts.ReceiptDigest == "" || !facts.ProcessorAuthorized ||
		facts.Processor.Kind != string(identity.PrincipalService) || facts.Processor.ID == "" || facts.Processor.Revision == 0 {
		return trigger.Handoff{}, &trigger.PermanentError{ReasonCode: "autonomous_handoff_rejected", Cause: trigger.ErrConflict}
	}
	receiptDigest, err := trigger.ReceiptDigest(receipt)
	if err != nil || facts.ReceiptDigest != receiptDigest {
		return trigger.Handoff{}, &trigger.PermanentError{ReasonCode: "autonomous_handoff_rejected", Cause: trigger.ErrConflict}
	}

	processor := plan.PrincipalProvenance{Kind: facts.Processor.Kind, ID: facts.Processor.ID, Revision: facts.Processor.Revision}
	committed, err := p.plans.CreateAutonomousPlan(ctx, plan.AutonomousPlanCommand{
		Owner: owner, Processing: processing, Processor: processor,
	})
	if err != nil {
		return trigger.Handoff{}, classifyReceiptProcessingError(err)
	}
	if committed.Validate() != nil || !committed.Owner.Equal(owner) || committed.Payload.Autonomous == nil ||
		committed.Payload.Autonomous.Receipt.ID != receipt.ID || committed.Payload.Autonomous.ProcessorPrincipal != processor {
		return trigger.Handoff{}, trigger.ErrConflict
	}

	key := autonomousRunKey(owner.OrganizationID, receipt.ID)
	runReceipt, err := p.runs.CreateAutonomousRun(ctx, run.AutonomousRunCommand{
		Owner: owner, PlanID: committed.ID, PlanDigest: run.Digest(committed.Digest), Processor: processor,
		ReceiptID: receipt.ID, ReceiptDigest: facts.ReceiptDigest, FencingEpoch: receipt.FencingEpoch,
		IdempotencyKey: run.IdempotencyKey(key),
	})
	if err != nil {
		return trigger.Handoff{}, classifyReceiptProcessingError(err)
	}
	runID := string(runReceipt.Run().ID())
	handoff := trigger.Handoff{PlanID: committed.ID, PlanDigest: committed.Digest, RunID: runID}
	if handoff.Validate() != nil {
		return trigger.Handoff{}, trigger.ErrUnavailable
	}
	return handoff, nil
}

func classifyReceiptProcessingError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, trigger.ErrConflict) || errors.Is(err, trigger.ErrUnavailable) ||
		errors.Is(err, plan.ErrUnavailable) || errors.Is(err, run.ErrUnavailable) ||
		errors.Is(err, run.ErrAuditUnavailable) {
		return err
	}
	if errors.Is(err, plan.ErrForbidden) || errors.Is(err, plan.ErrInvalid) || errors.Is(err, plan.ErrNotFound) ||
		errors.Is(err, run.ErrForbidden) || errors.Is(err, run.ErrInvalid) ||
		errors.Is(err, run.ErrPlanMismatch) || errors.Is(err, run.ErrIdempotencyConflict) {
		return &trigger.PermanentError{ReasonCode: "autonomous_handoff_rejected", Cause: err}
	}
	return err
}

func autonomousRunKey(organizationID, receiptID string) string {
	sum := sha256.Sum256([]byte(organizationID + "\x00" + receiptID))
	return "autonomous-" + hex.EncodeToString(sum[:])
}
