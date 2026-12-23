// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type autonomousReceiptReader interface {
	GetReceiptByID(context.Context, string, string) (trigger.Receipt, error)
}

type autonomousSourceReader interface {
	GetSourceByKeyID(context.Context, string) (trigger.Source, error)
}

type autonomousIdentityReader interface {
	Resolve(context.Context, identity.PrincipalRef) (identity.Identity, error)
}

type autonomousProcessingOutcomeReader interface {
	GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error)
}

// PostgresAutonomousProcessingVerifier performs a fresh, read-only preflight of the
// accepted receipt, its current Source, and the explicitly configured processor identity.
// RunRepository repeats the security-critical checks under its Organization fence and
// row locks in the same transaction that persists Run, Steps and Budget reservations.
type PostgresAutonomousProcessingVerifier struct {
	receipts            autonomousReceiptReader
	sources             autonomousSourceReader
	identities          autonomousIdentityReader
	outcomes            autonomousProcessingOutcomeReader
	processorPrincipals map[string]string
}

func NewPostgresAutonomousProcessingVerifier(pg *pgstore.Store, mappings map[string]string) (*PostgresAutonomousProcessingVerifier, error) {
	if pg == nil || pg.TriggerBackend() == nil || pg.IdentityBackend() == nil || pg.CriticalRecorder() == nil || len(mappings) == 0 {
		return nil, run.ErrUnavailable
	}
	identities, err := app.NewWebExecutionIdentityService(pg)
	if err != nil {
		return nil, run.ErrUnavailable
	}
	outcomes, ok := pg.CriticalRecorder().(authorization.OutcomeReader)
	if !ok || outcomes == nil {
		return nil, run.ErrUnavailable
	}
	processorPrincipals := make(map[string]string, len(mappings))
	seen := make(map[string]bool, len(mappings))
	for organizationID, principalID := range mappings {
		if !identity.ValidID(organizationID) || !identity.ValidID(principalID) || seen[principalID] {
			return nil, run.ErrInvalid
		}
		seen[principalID] = true
		processorPrincipals[organizationID] = principalID
	}
	backend := pg.TriggerBackend()
	return &PostgresAutonomousProcessingVerifier{
		receipts: backend, sources: backend, identities: identities, outcomes: outcomes, processorPrincipals: processorPrincipals,
	}, nil
}

func (v *PostgresAutonomousProcessingVerifier) VerifyProcessing(ctx context.Context, owner run.OwnerScope, receiptID string) (run.AutonomousProcessingFacts, error) {
	if v == nil || v.receipts == nil || v.sources == nil || v.identities == nil || v.outcomes == nil || ctx == nil || ctx.Err() != nil ||
		owner.Validate() != nil || owner.Kind != plan.OwnerOrganization || !identity.ValidID(receiptID) {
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

// ReadReceiptForEvidence returns the current durable receipt only after the same server-side
// Source, principal and processor checks used by Run creation have succeeded. Callers must still
// compare the returned receipt with the committed Plan and the current processing/evidence context.
func (v *PostgresAutonomousProcessingVerifier) ReadReceiptForEvidence(ctx context.Context, owner run.OwnerScope, receiptID string) (trigger.Receipt, error) {
	facts, err := v.VerifyProcessing(ctx, owner, receiptID)
	if err != nil {
		return trigger.Receipt{}, err
	}
	receipt, err := v.receipts.GetReceiptByID(ctx, owner.OrganizationID, receiptID)
	if err != nil {
		if errors.Is(err, trigger.ErrUnavailable) {
			return trigger.Receipt{}, run.ErrUnavailable
		}
		return trigger.Receipt{}, run.ErrForbidden
	}
	digest, digestErr := trigger.ReceiptDigest(receipt)
	if digestErr != nil || receipt.ID != facts.ReceiptID || digest != facts.ReceiptDigest ||
		receipt.State != trigger.ReceiptState(facts.ReceiptState) || receipt.FencingEpoch != facts.FencingEpoch ||
		receipt.PlanID != facts.ReceiptPlanID || receipt.PlanDigest != facts.ReceiptPlanDigest || receipt.RunID != facts.ReceiptRunID ||
		!receipt.LeaseUntil.Equal(facts.ReceiptLeaseUntil) {
		return trigger.Receipt{}, run.ErrPlanMismatch
	}
	return receipt, nil
}

var _ run.AutonomousProcessingVerifier = (*PostgresAutonomousProcessingVerifier)(nil)
