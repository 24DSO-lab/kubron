// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package phase6handoff

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type ReceiptReader interface {
	GetReceiptByID(context.Context, string, string) (trigger.Receipt, error)
}

type SourceReader interface {
	GetSourceByKeyID(context.Context, string) (trigger.Source, error)
}

type IdentityReader interface {
	Resolve(context.Context, identity.PrincipalRef) (identity.Identity, error)
}

type ProcessingOutcomeReader interface {
	GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error)
}

// ProcessingVerifier performs a fresh read-only check of the receipt, Source, source principal,
// configured processor principal, and the processor's successful critical audit outcome.
type ProcessingVerifier struct {
	receipts            ReceiptReader
	sources             SourceReader
	identities          IdentityReader
	outcomes            ProcessingOutcomeReader
	processorPrincipals map[string]string
}

func NewProcessingVerifier(receipts ReceiptReader, sources SourceReader, identities IdentityReader,
	outcomes ProcessingOutcomeReader, principals map[string]string) (*ProcessingVerifier, error) {
	if nilDependency(receipts) || nilDependency(sources) || nilDependency(identities) || nilDependency(outcomes) || len(principals) == 0 {
		return nil, run.ErrUnavailable
	}
	copyPrincipals := make(map[string]string, len(principals))
	seen := make(map[string]bool, len(principals))
	for organizationID, principalID := range principals {
		if !identity.ValidID(organizationID) || !identity.ValidID(principalID) || seen[principalID] {
			return nil, run.ErrInvalid
		}
		seen[principalID] = true
		copyPrincipals[organizationID] = principalID
	}
	return &ProcessingVerifier{receipts: receipts, sources: sources, identities: identities, outcomes: outcomes,
		processorPrincipals: copyPrincipals}, nil
}

func (v *ProcessingVerifier) VerifyProcessing(ctx context.Context, owner run.OwnerScope, receiptID string) (run.AutonomousProcessingFacts, error) {
	if v == nil || nilDependency(v.receipts) || nilDependency(v.sources) || nilDependency(v.identities) || nilDependency(v.outcomes) ||
		ctx == nil || ctx.Err() != nil || owner.Validate() != nil || owner.Kind != plan.OwnerOrganization || !identity.ValidID(receiptID) {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	processorID, ok := v.processorPrincipals[owner.OrganizationID]
	if !ok || !identity.ValidID(processorID) {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}

	receipt, err := v.receipts.GetReceiptByID(ctx, owner.OrganizationID, receiptID)
	if err != nil {
		if errors.Is(err, trigger.ErrUnavailable) {
			return run.AutonomousProcessingFacts{}, run.ErrUnavailable
		}
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	if receipt.ValidateSnapshot() != nil || receipt.ID != receiptID ||
		receipt.ID != trigger.ReceiptID(owner.OrganizationID, receipt.SourceID, receipt.TriggerID) ||
		receipt.OrganizationID != owner.OrganizationID ||
		(receipt.State != trigger.ReceiptProcessing && receipt.State != trigger.ReceiptCompleted) || receipt.FencingEpoch == 0 {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	if receipt.State == trigger.ReceiptCompleted &&
		(!identity.ValidID(receipt.PlanID) || receipt.PlanDigest == "" || !identity.ValidID(receipt.RunID) || !receipt.LeaseUntil.IsZero()) {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	receiptDigest, err := trigger.ReceiptDigest(receipt)
	if err != nil {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}

	source, err := v.sources.GetSourceByKeyID(ctx, receipt.KeyID)
	if err != nil {
		if errors.Is(err, trigger.ErrUnavailable) {
			return run.AutonomousProcessingFacts{}, run.ErrUnavailable
		}
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	mappingDigest, err := source.MappingDigest()
	if err != nil || source.State != trigger.SourceEnabled || source.ID != receipt.SourceID ||
		source.OrganizationID != owner.OrganizationID || source.SourceType != receipt.SourceType ||
		source.KeyID != receipt.KeyID || source.Revision != receipt.SourceRevision ||
		source.Principal != receipt.SourcePrincipal || source.MutationID != receipt.SourceMutationID ||
		source.LastAuditEventID != receipt.SourceAuditID || mappingDigest != receipt.MappingDigest ||
		receipt.SourcePrincipalAuditID == "" {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	if len(source.Mappings[receipt.EventType+"@"+receipt.EventVersion]) == 0 {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	if binding, exists := source.TargetBindings[receipt.TargetReference.Reference]; !exists || !identity.ValidID(binding.SnapshotRef) {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}

	sourceIdentity, err := v.identities.Resolve(ctx, source.Principal)
	if err != nil {
		if errors.Is(err, identity.ErrUnavailable) {
			return run.AutonomousProcessingFacts{}, run.ErrUnavailable
		}
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	if sourceIdentity.Validate() != nil || sourceIdentity.Ref != source.Principal ||
		sourceIdentity.State != identity.IdentityActive || sourceIdentity.Owner.Kind != identity.OwnerOrganization ||
		sourceIdentity.Owner.OrgID != owner.OrganizationID || sourceIdentity.Owner.TeamID != "" ||
		sourceIdentity.LastAuditEventID != receipt.SourcePrincipalAuditID {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}

	processorRef := identity.PrincipalRef{Kind: identity.PrincipalService, ID: processorID, OrgID: owner.OrganizationID}
	processor, err := v.identities.Resolve(ctx, processorRef)
	if err != nil {
		if errors.Is(err, identity.ErrUnavailable) {
			return run.AutonomousProcessingFacts{}, run.ErrUnavailable
		}
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	if processor.Validate() != nil || processor.Ref != processorRef ||
		processor.State != identity.IdentityActive || processor.Owner.Kind != identity.OwnerOrganization ||
		processor.Owner.OrgID != owner.OrganizationID || processor.Owner.TeamID != "" || processor.Revision == 0 ||
		processor.LastAuditEventID == "" {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	processorOutcome, err := v.outcomes.GetOutcome(ctx, owner.OrganizationID, processor.LastAuditEventID)
	if err != nil {
		if errors.Is(err, audit.ErrCriticalNotFound) {
			return run.AutonomousProcessingFacts{}, run.ErrForbidden
		}
		return run.AutonomousProcessingFacts{}, run.ErrUnavailable
	}
	if processorOutcome.EventID != processor.LastAuditEventID || processorOutcome.Result != audit.CriticalSucceeded ||
		processorOutcome.ResourceRevision != processor.Revision || processorOutcome.Validate() != nil {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}

	return run.AutonomousProcessingFacts{
		Owner: owner, TriggerID: receipt.TriggerID, SourceID: source.ID, SourceType: source.SourceType,
		SourceEnabled: true, SourceRevision: source.Revision, MappingDigest: mappingDigest,
		ReceiptID: receipt.ID, ReceiptDigest: receiptDigest, ReceiptState: string(receipt.State),
		ReceiptLeaseUntil: receipt.LeaseUntil, ReceiptPlanID: receipt.PlanID,
		ReceiptPlanDigest: receipt.PlanDigest, ReceiptRunID: receipt.RunID,
		FencingEpoch:        receipt.FencingEpoch,
		Processor:           plan.PrincipalProvenance{Kind: string(processor.Ref.Kind), ID: processor.Ref.ID, Revision: processor.Revision},
		ProcessorAuthorized: true,
	}, nil
}
