// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// validateAutonomousRunReceiptTx is the final PostgreSQL fence between the verified
// AutonomousRunCommand and durable Run creation. It holds the Organization, Source,
// principal and receipt rows through the Run/Step/Budget commit so a source revocation
// or receipt takeover cannot race Run creation.
func validateAutonomousRunReceiptTx(ctx context.Context, tx pgx.Tx, s *Store, req run.CreateRunRequest) error {
	auto := req.Plan.Payload.Autonomous
	if auto == nil {
		if req.Autonomous != nil {
			return run.ErrPlanMismatch
		}
		return nil
	}
	binding := req.Autonomous
	owner := req.Plan.Owner
	if s == nil || tx == nil || binding == nil || owner.Validate() != nil || owner.OrganizationID != s.orgID ||
		auto.Source.OrganizationID != owner.OrganizationID || !owner.Equal(req.Run.Owner()) ||
		req.Plan.ID == "" || req.Run.PlanID() != req.Plan.ID ||
		auto.Receipt.State != string(trigger.ReceiptProcessing) || auto.Receipt.FencingEpoch == 0 ||
		binding.FencingEpoch < auto.Receipt.FencingEpoch || binding.FencingEpoch == 0 ||
		binding.ReceiptID != auto.Receipt.ID || binding.ReceiptDigest != auto.Receipt.Digest ||
		binding.SourceID != auto.Source.ID || binding.SourceRevision != auto.Source.Revision ||
		binding.MappingDigest != auto.Source.MappingDigest || binding.Processor != auto.ProcessorPrincipal {
		return run.ErrPlanMismatch
	}
	if err := lockOrganizationRevisionFence(ctx, tx, owner.OrganizationID, "FOR SHARE"); err != nil {
		return run.ErrUnavailable
	}

	var sourceRaw []byte
	if err := tx.QueryRow(ctx, "SELECT document FROM trigger_sources WHERE organization_id=$1 AND source_id=$2 FOR SHARE",
		owner.OrganizationID, auto.Source.ID).Scan(&sourceRaw); err != nil {
		return run.ErrPlanMismatch
	}
	var source trigger.Source
	if json.Unmarshal(sourceRaw, &source) != nil || source.Validate() != nil || source.State != trigger.SourceEnabled ||
		source.OrganizationID != owner.OrganizationID || source.ID != auto.Source.ID || source.SourceType != auto.Source.Type ||
		source.Revision != auto.Source.Revision || source.KeyID == "" {
		return run.ErrPlanMismatch
	}
	mappingDigest, err := source.MappingDigest()
	if err != nil || mappingDigest != auto.Source.MappingDigest {
		return run.ErrPlanMismatch
	}

	// Source and processor identities are independently pinned to their current active
	// revisions and successful Critical Audit outcomes.
	sourceRevision, sourceAuditID, err := lockActiveServicePrincipalTx(ctx, tx, owner.OrganizationID, source.Principal.ID)
	if err != nil || sourceRevision != auto.SourcePrincipal.Revision ||
		auto.SourcePrincipal.Kind != string(identity.PrincipalService) || auto.SourcePrincipal.ID != source.Principal.ID {
		return run.ErrPlanMismatch
	}
	if err := requireCriticalOutcomeTx(ctx, tx, owner.OrganizationID, source.LastAuditEventID); err != nil {
		return run.ErrUnavailable
	}
	if err := requireCriticalOutcomeTx(ctx, tx, owner.OrganizationID, sourceAuditID); err != nil {
		return run.ErrUnavailable
	}
	if auto.ProcessorPrincipal.Kind != string(identity.PrincipalService) || auto.ProcessorPrincipal.ID == "" {
		return run.ErrPlanMismatch
	}
	processorRevision, processorAuditID, err := lockActiveServicePrincipalTx(ctx, tx, owner.OrganizationID, auto.ProcessorPrincipal.ID)
	if err != nil || processorRevision != auto.ProcessorPrincipal.Revision {
		return run.ErrPlanMismatch
	}
	if err := requireCriticalOutcomeTx(ctx, tx, owner.OrganizationID, processorAuditID); err != nil {
		return run.ErrUnavailable
	}

	receipt, err := scanTriggerReceipt(tx.QueryRow(ctx, "SELECT document FROM trigger_inbox WHERE organization_id=$1 AND source_id=$2 AND trigger_id=$3 FOR SHARE",
		owner.OrganizationID, auto.Source.ID, auto.Trigger.ID))
	if err != nil || receipt.ValidateSnapshot() != nil || receipt.State != trigger.ReceiptProcessing ||
		receipt.FencingEpoch != binding.FencingEpoch || receipt.OrganizationID != owner.OrganizationID ||
		receipt.SourceID != auto.Source.ID || receipt.TriggerID != auto.Trigger.ID ||
		receipt.ID != auto.Receipt.ID || receipt.ID != trigger.ReceiptID(owner.OrganizationID, auto.Source.ID, auto.Trigger.ID) ||
		receipt.KeyID != source.KeyID || receipt.SourceRevision != auto.Source.Revision ||
		receipt.MappingDigest != auto.Source.MappingDigest || receipt.SourcePrincipal != source.Principal ||
		receipt.SourceMutationID != source.MutationID || receipt.SourceAuditID != source.LastAuditEventID ||
		receipt.SourcePrincipalAuditID != sourceAuditID || receipt.SourceType != auto.Source.Type ||
		receipt.EventType != auto.Trigger.EventType || receipt.TriggerID != auto.Trigger.ID ||
		receipt.CorrelationID != auto.Trigger.CorrelationID || receipt.PayloadDigest != auto.Trigger.PayloadDigest ||
		!receipt.ObservedAt.Equal(auto.Trigger.ObservedAt) || receipt.PlanID != "" || receipt.PlanDigest != "" || receipt.RunID != "" {
		return run.ErrPlanMismatch
	}
	version, parseErr := strconv.ParseUint(receipt.EventVersion, 10, 32)
	if parseErr != nil || uint32(version) != auto.Trigger.EventVersion {
		return run.ErrPlanMismatch
	}
	digest, digestErr := trigger.ReceiptDigest(receipt)
	if digestErr != nil || digest != auto.Receipt.Digest || digest != binding.ReceiptDigest {
		return run.ErrPlanMismatch
	}
	var dbNow time.Time
	if err := tx.QueryRow(ctx, "SELECT clock_timestamp()").Scan(&dbNow); err != nil {
		return run.ErrUnavailable
	}
	if !receipt.LeaseUntil.After(dbNow) {
		return run.ErrPlanMismatch
	}
	return nil
}

// validateAutonomousExecutionFactsTx applies the dispatch-time Plan revalidation at Run creation.
// The caller holds the Organization revision fence.
func (s *Store) validateAutonomousExecutionFactsTx(ctx context.Context, tx pgx.Tx, p plan.Plan) error {
	plans, err := s.PlanRepository()
	if err != nil {
		return run.ErrUnavailable
	}
	if err := plans.ValidateForExecutionTx(ctx, tx, p.Owner, p); err != nil {
		if errors.Is(err, plan.ErrUnavailable) {
			return run.ErrUnavailable
		}
		return run.ErrPlanMismatch
	}
	return nil
}

func lockActiveServicePrincipalTx(ctx context.Context, tx pgx.Tx, orgID, principalID string) (uint64, string, error) {
	var state, auditID string
	var revision int64
	err := tx.QueryRow(ctx, "SELECT state,revision,document->>'LastAuditEventID' FROM technical_identities WHERE principal_kind='service' AND principal_id=$1 AND org_id=$2 AND team_id='' FOR SHARE", principalID, orgID).
		Scan(&state, &revision, &auditID)
	if err != nil || state != string(identity.IdentityActive) || revision <= 0 || !identity.ValidID(auditID) {
		return 0, "", run.ErrPlanMismatch
	}
	return uint64(revision), auditID, nil
}

func requireCriticalOutcomeTx(ctx context.Context, tx pgx.Tx, orgID, eventID string) error {
	if !identity.ValidID(eventID) {
		return run.ErrUnavailable
	}
	var result string
	if err := tx.QueryRow(ctx, "SELECT o.result FROM critical_outcomes o JOIN critical_intents i ON i.event_id=o.event_id WHERE i.org_id=$1 AND o.event_id=$2", orgID, eventID).Scan(&result); err != nil || result != string(audit.CriticalSucceeded) {
		return run.ErrUnavailable
	}
	return nil
}
