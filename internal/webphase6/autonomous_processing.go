// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type autonomousReceiptReader = phase6handoff.ReceiptReader
type autonomousSourceReader = phase6handoff.SourceReader
type autonomousIdentityReader = phase6handoff.IdentityReader
type autonomousProcessingOutcomeReader = phase6handoff.ProcessingOutcomeReader

// PostgresAutonomousProcessingVerifier performs a fresh read-only preflight of the
// accepted receipt, its current Source, and explicitly configured processor identity.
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
	backend := pg.TriggerBackend()
	if _, err := phase6handoff.NewProcessingVerifier(backend, backend, identities, outcomes, mappings); err != nil {
		return nil, err
	}
	principals := make(map[string]string, len(mappings))
	for organizationID, principalID := range mappings {
		principals[organizationID] = principalID
	}
	return &PostgresAutonomousProcessingVerifier{
		receipts: backend, sources: backend, identities: identities, outcomes: outcomes, processorPrincipals: principals,
	}, nil
}

func (v *PostgresAutonomousProcessingVerifier) VerifyProcessing(ctx context.Context, owner run.OwnerScope, receiptID string) (run.AutonomousProcessingFacts, error) {
	if v == nil || v.receipts == nil || v.sources == nil || v.identities == nil || v.outcomes == nil {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	if _, ok := v.processorPrincipals[owner.OrganizationID]; !ok {
		return run.AutonomousProcessingFacts{}, run.ErrForbidden
	}
	inner, err := phase6handoff.NewProcessingVerifier(v.receipts, v.sources, v.identities, v.outcomes, v.processorPrincipals)
	if err != nil {
		if errors.Is(err, run.ErrInvalid) {
			return run.AutonomousProcessingFacts{}, run.ErrForbidden
		}
		return run.AutonomousProcessingFacts{}, err
	}
	return inner.VerifyProcessing(ctx, owner, receiptID)
}

// ReadReceiptForEvidence returns the current durable receipt only after the same server-side
// Source, principal and processor checks used by Run creation have succeeded.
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
