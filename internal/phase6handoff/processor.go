// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package phase6handoff composes trusted trigger receipts into durable Autonomous Plans and Runs.
package phase6handoff

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"strconv"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// PlanCreator is the durable Autonomous Plan boundary consumed by the processor.
type PlanCreator interface {
	CreateAutonomousPlan(context.Context, plan.AutonomousPlanCommand) (plan.Plan, error)
}

// RunCreator is the durable Autonomous Run boundary consumed by the processor.
type RunCreator interface {
	CreateAutonomousRun(context.Context, run.AutonomousRunCommand) (run.CreateRunReceipt, error)
}

// Processor performs only the durable receipt-to-Plan/Run handoff. It has no Runner or Action adapter capability.
type Processor struct {
	plans    PlanCreator
	runs     RunCreator
	verifier run.AutonomousProcessingVerifier
}

// New builds a handoff processor only when every trusted service dependency is present.
func New(plans PlanCreator, runs RunCreator, verifier run.AutonomousProcessingVerifier) (*Processor, error) {
	if nilDependency(plans) || nilDependency(runs) || nilDependency(verifier) {
		return nil, trigger.ErrInvalid
	}
	return &Processor{plans: plans, runs: runs, verifier: verifier}, nil
}

var _ trigger.ReceiptProcessor = (*Processor)(nil)

func (p *Processor) ProcessReceipt(ctx context.Context, processing trigger.ProcessingContext) (trigger.Handoff, error) {
	if p == nil || nilDependency(p.plans) || nilDependency(p.runs) || nilDependency(p.verifier) || ctx == nil || ctx.Err() != nil {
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
		return trigger.Handoff{}, processorFailure(trigger.ProcessorStageVerifyProcessing, err)
	}
	if facts.FencingEpoch != receipt.FencingEpoch || facts.ReceiptState != string(trigger.ReceiptProcessing) {
		return trigger.Handoff{}, trigger.ErrConflict
	}
	if !facts.Owner.Equal(owner) || facts.ReceiptID != receipt.ID || facts.TriggerID != receipt.TriggerID ||
		facts.SourceID != receipt.SourceID || facts.SourceType != receipt.SourceType || !facts.SourceEnabled ||
		facts.SourceRevision != receipt.SourceRevision || facts.MappingDigest != processing.MappingDigest() ||
		facts.ReceiptDigest == "" || !facts.ProcessorAuthorized ||
		facts.Processor.Kind != string(identity.PrincipalService) || facts.Processor.ID == "" || facts.Processor.Revision == 0 {
		return trigger.Handoff{}, permanentHandoffRejection(trigger.ErrConflict)
	}
	receiptDigest, err := trigger.ReceiptDigest(receipt)
	if err != nil || facts.ReceiptDigest != receiptDigest {
		return trigger.Handoff{}, permanentHandoffRejection(trigger.ErrConflict)
	}

	processor := plan.PrincipalProvenance{Kind: facts.Processor.Kind, ID: facts.Processor.ID, Revision: facts.Processor.Revision}
	committed, err := p.plans.CreateAutonomousPlan(ctx, plan.AutonomousPlanCommand{
		Owner: owner, Processing: processing, Processor: processor,
	})
	if err != nil {
		return trigger.Handoff{}, processorFailure(trigger.ProcessorStageCreatePlan, err)
	}
	if committed.Validate() != nil || !committed.Owner.Equal(owner) || !committedPlanMatchesReceipt(committed, receipt, processing.MappingDigest(), facts, processor) {
		return trigger.Handoff{}, permanentHandoffRejection(trigger.ErrConflict)
	}

	key := RunIdempotencyKey(owner.OrganizationID, receipt.ID)
	runReceipt, err := p.runs.CreateAutonomousRun(ctx, run.AutonomousRunCommand{
		Owner: owner, PlanID: committed.ID, PlanDigest: run.Digest(committed.Digest), Processor: processor,
		ReceiptID: receipt.ID, ReceiptDigest: facts.ReceiptDigest, FencingEpoch: receipt.FencingEpoch,
		IdempotencyKey: run.IdempotencyKey(key),
	})
	if err != nil {
		return trigger.Handoff{}, processorFailure(trigger.ProcessorStageCreateRun, err)
	}
	handoff := trigger.Handoff{PlanID: committed.ID, PlanDigest: committed.Digest, RunID: string(runReceipt.Run().ID())}
	if handoff.Validate() != nil {
		return trigger.Handoff{}, permanentHandoffRejection(trigger.ErrInvalid)
	}
	return handoff, nil
}

func committedPlanMatchesReceipt(committed plan.Plan, receipt trigger.Receipt, mappingDigest string,
	facts run.AutonomousProcessingFacts, processor plan.PrincipalProvenance) bool {
	autonomous := committed.Payload.Autonomous
	eventVersion, err := strconv.ParseUint(receipt.EventVersion, 10, 32)
	if err != nil || eventVersion == 0 {
		return false
	}
	return autonomous != nil && autonomous.Source.ID == receipt.SourceID &&
		autonomous.Source.Type == receipt.SourceType && autonomous.Source.OrganizationID == receipt.OrganizationID &&
		autonomous.Source.Revision == receipt.SourceRevision && autonomous.Source.MappingDigest == mappingDigest &&
		autonomous.Trigger.ID == receipt.TriggerID && autonomous.Trigger.EventType == receipt.EventType &&
		autonomous.Trigger.EventVersion == uint32(eventVersion) && autonomous.Trigger.ObservedAt.Equal(receipt.ObservedAt) &&
		autonomous.Trigger.CorrelationID == receipt.CorrelationID && autonomous.Trigger.PayloadDigest == receipt.PayloadDigest &&
		autonomous.Receipt.ID == receipt.ID && autonomous.Receipt.Digest == facts.ReceiptDigest &&
		autonomous.Receipt.State == string(trigger.ReceiptProcessing) && autonomous.Receipt.FencingEpoch <= receipt.FencingEpoch &&
		autonomous.SourcePrincipal.Kind == string(receipt.SourcePrincipal.Kind) && autonomous.SourcePrincipal.ID == receipt.SourcePrincipal.ID &&
		autonomous.ProcessorPrincipal == processor && committed.Payload.Provenance.TriggerRef == receipt.TriggerID
}

// ClassifyError marks known authorization and integrity denials as permanent worker rejections.
func ClassifyError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, trigger.ErrConflict) || errors.Is(err, trigger.ErrUnavailable) ||
		errors.Is(err, plan.ErrUnavailable) || errors.Is(err, run.ErrUnavailable) ||
		errors.Is(err, run.ErrAuditUnavailable) || errors.Is(err, run.ErrApprovalPending) {
		return err
	}
	if errors.Is(err, plan.ErrForbidden) || errors.Is(err, plan.ErrInvalid) || errors.Is(err, plan.ErrNotFound) ||
		errors.Is(err, run.ErrForbidden) || errors.Is(err, run.ErrInvalid) ||
		errors.Is(err, run.ErrPlanMismatch) || errors.Is(err, run.ErrIdempotencyConflict) {
		return permanentHandoffRejection(err)
	}
	return err
}

func processorFailure(stage trigger.ProcessorStage, cause error) error {
	reason := trigger.ProcessorFailureUnknown
	switch {
	case errors.Is(cause, plan.ErrConflict), errors.Is(cause, run.ErrIdempotencyConflict), errors.Is(cause, trigger.ErrConflict),
		errors.Is(cause, autonomy.ErrConflict), errors.Is(cause, authorization.ErrConflict), errors.Is(cause, identity.ErrConflict),
		errors.Is(cause, target.ErrConflict), errors.Is(cause, audit.ErrCriticalConflict), errors.Is(cause, credential.ErrVersionConflict):
		reason = trigger.ProcessorFailureConflict
	case errors.Is(cause, plan.ErrUnavailable), errors.Is(cause, run.ErrUnavailable), errors.Is(cause, trigger.ErrUnavailable),
		errors.Is(cause, autonomy.ErrUnavailable), errors.Is(cause, authorization.ErrUnavailable), errors.Is(cause, target.ErrUnavailable),
		errors.Is(cause, audit.ErrCriticalDurability), errors.Is(cause, audit.ErrOutcomeUnknown):
		reason = trigger.ProcessorFailureUnavailable
	case errors.Is(cause, plan.ErrForbidden), errors.Is(cause, run.ErrForbidden), errors.Is(cause, autonomy.ErrForbidden),
		errors.Is(cause, authorization.ErrForbidden), errors.Is(cause, target.ErrForbidden):
		reason = trigger.ProcessorFailureForbidden
	case errors.Is(cause, plan.ErrInvalid), errors.Is(cause, plan.ErrNotFound), errors.Is(cause, run.ErrInvalid),
		errors.Is(cause, trigger.ErrInvalid), errors.Is(cause, autonomy.ErrInvalid), errors.Is(cause, authorization.ErrInvalid),
		errors.Is(cause, target.ErrInvalid):
		reason = trigger.ProcessorFailureInvalid
	}
	return &trigger.ProcessorFailure{Stage: stage, Reason: reason, ReasonCode: processorFailureReasonCode(cause), CauseType: processorErrorType(cause), Cause: ClassifyError(cause)}
}

func processorErrorType(err error) string {
	for err != nil {
		next := errors.Unwrap(err)
		if next == nil {
			break
		}
		err = next
	}
	if err == nil {
		return ""
	}
	return reflect.TypeOf(err).String()
}

func permanentHandoffRejection(cause error) error {
	return &trigger.PermanentError{ReasonCode: "autonomous_handoff_rejected", Cause: cause}
}

// RunIdempotencyKey binds one durable Run to the exact Organization and receipt.
func RunIdempotencyKey(organizationID, receiptID string) string {
	sum := sha256.Sum256([]byte(organizationID + "\x00" + receiptID))
	return "autonomous-" + hex.EncodeToString(sum[:])
}

func nilDependency(dependency any) bool {
	if dependency == nil {
		return true
	}
	value := reflect.ValueOf(dependency)
	return (value.Kind() == reflect.Pointer || value.Kind() == reflect.Interface) && value.IsNil()
}

func processorFailureReasonCode(err error) string {
	var coded interface{ SafeReasonCode() string }
	if errors.As(err, &coded) && coded != nil {
		code := coded.SafeReasonCode()
		if code == "" || len(code) > 64 {
			return ""
		}
		for _, r := range code {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
				return ""
			}
		}
		return code
	}
	return ""
}
