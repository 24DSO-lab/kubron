// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"crypto/ed25519"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type processingReceiptStub struct {
	receipt trigger.Receipt
	err     error
}

func (s processingReceiptStub) GetReceiptByID(context.Context, string, string) (trigger.Receipt, error) {
	return s.receipt, s.err
}

type processingSourceStub struct {
	source trigger.Source
	err    error
}

func (s processingSourceStub) GetSourceByKeyID(context.Context, string) (trigger.Source, error) {
	return s.source, s.err
}

type processingOutcomeStub struct {
	outcome audit.CriticalOutcome
	err     error
}

func (s processingOutcomeStub) GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error) {
	return s.outcome, s.err
}

type processingIdentityStub struct {
	identities map[identity.PrincipalRef]identity.Identity
	errs       map[identity.PrincipalRef]error
}

func (s processingIdentityStub) Resolve(_ context.Context, ref identity.PrincipalRef) (identity.Identity, error) {
	if err := s.errs[ref]; err != nil {
		return identity.Identity{}, err
	}
	got, ok := s.identities[ref]
	if !ok {
		return identity.Identity{}, identity.ErrNotFound
	}
	return got, nil
}

func autonomousProcessingIdentity(ref identity.PrincipalRef, revision uint64, auditID string) identity.Identity {
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	owner, _ := ref.Owner()
	return identity.Identity{
		Ref: ref, Owner: owner, DisplayName: "Phase 6 principal", State: identity.IdentityActive,
		Revision: revision, CreatedBy: identity.ActorRef{Kind: identity.ActorUser, ID: "admin-1"},
		CreatedAt: now, UpdatedAt: now, LastMutationID: "mutation-1", LastAuditEventID: auditID,
	}
}

func autonomousProcessingFixture(t *testing.T) (*PostgresAutonomousProcessingVerifier, run.OwnerScope) {
	t.Helper()
	now := time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC)
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	sourcePrincipal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "source-principal", OrgID: owner.OrganizationID}
	processorPrincipal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor-1", OrgID: owner.OrganizationID}
	source := trigger.Source{
		ID: "source-1", OrganizationID: owner.OrganizationID, SourceType: "webhook",
		Principal: sourcePrincipal, KeyID: "key-1", PublicKey: make(ed25519.PublicKey, ed25519.PublicKeySize),
		AllowedEvents:  []trigger.EventVersion{{Type: "alert_fired", Version: "1"}},
		Mappings:       map[string][]trigger.ActionCandidate{"alert_fired@1": {{CatalogID: "kubron.test", Version: 1}}},
		TargetBindings: map[string]trigger.TargetBinding{"production": {SnapshotRef: "snapshot-1"}},
		MaxEventAge:    time.Hour, RateLimitPerMinute: 10, State: trigger.SourceEnabled, Revision: 4,
		CreatedAt: now, UpdatedAt: now, MutationID: "source-mutation", LastAuditEventID: "source-audit",
	}
	mappingDigest, err := source.MappingDigest()
	if err != nil {
		t.Fatal(err)
	}
	receipt := trigger.Receipt{
		SourceType: source.SourceType, KeyID: source.KeyID, SourceRevision: source.Revision,
		MappingDigest: mappingDigest, SourcePrincipal: sourcePrincipal, SourceMutationID: source.MutationID,
		SourceAuditID: source.LastAuditEventID, SourcePrincipalAuditID: "source-principal-audit",
		EventType: "alert_fired", EventVersion: "1", ObservedAt: now,
		TargetReference: trigger.TargetReference{Reference: "production"}, CorrelationID: "correlation-1",
		OrganizationID: owner.OrganizationID, SourceID: source.ID, TriggerID: "trigger-1",
		PayloadDigest: "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		State:         trigger.ReceiptProcessing, CreatedAt: now, UpdatedAt: now, LeaseOwner: "worker-1",
		LeaseUntil: now.Add(time.Minute), FencingEpoch: 7,
	}
	receipt.ID = trigger.ReceiptID(receipt.OrganizationID, receipt.SourceID, receipt.TriggerID)
	identities := processingIdentityStub{identities: map[identity.PrincipalRef]identity.Identity{
		sourcePrincipal:    autonomousProcessingIdentity(sourcePrincipal, 2, receipt.SourcePrincipalAuditID),
		processorPrincipal: autonomousProcessingIdentity(processorPrincipal, 3, "processor-audit"),
	}}
	verifier := &PostgresAutonomousProcessingVerifier{
		receipts: processingReceiptStub{receipt: receipt}, sources: processingSourceStub{source: source},
		identities: identities,
		outcomes: processingOutcomeStub{outcome: audit.CriticalOutcome{EventID: "processor-audit", Result: audit.CriticalSucceeded,
			ResourceRevision: 3, CompletedAt: now}},
		processorPrincipals: map[string]string{owner.OrganizationID: processorPrincipal.ID},
	}
	return verifier, owner
}

func TestPostgresAutonomousProcessingVerifierReturnsCurrentTenantBoundFacts(t *testing.T) {
	verifier, owner := autonomousProcessingFixture(t)
	facts, err := verifier.VerifyProcessing(context.Background(), owner, trigger.ReceiptID(owner.OrganizationID, "source-1", "trigger-1"))
	if err != nil {
		t.Fatal(err)
	}
	if !facts.Owner.Equal(owner) || !facts.SourceEnabled || facts.SourceRevision != 4 ||
		facts.ReceiptState != string(trigger.ReceiptProcessing) || facts.FencingEpoch != 7 ||
		facts.Processor != (plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: "processor-1", Revision: 3}) ||
		!facts.ProcessorAuthorized || facts.ReceiptDigest == "" || facts.MappingDigest == "" {
		t.Fatalf("unexpected processing facts: %+v", facts)
	}
}

func TestPostgresAutonomousProcessingVerifierReturnsCompletedHandoffFacts(t *testing.T) {
	verifier, owner := autonomousProcessingFixture(t)
	receipt := verifier.receipts.(processingReceiptStub).receipt
	receipt.State = trigger.ReceiptCompleted
	receipt.LeaseOwner = ""
	receipt.LeaseUntil = time.Time{}
	receipt.PlanID = "plan-1"
	receipt.PlanDigest = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	receipt.RunID = "run-1"
	verifier.receipts = processingReceiptStub{receipt: receipt}

	facts, err := verifier.VerifyProcessing(context.Background(), owner, receipt.ID)
	if err != nil {
		t.Fatal(err)
	}
	if facts.ReceiptState != string(trigger.ReceiptCompleted) || facts.ReceiptLeaseUntil != (time.Time{}) ||
		facts.ReceiptPlanID != receipt.PlanID || facts.ReceiptPlanDigest != receipt.PlanDigest || facts.ReceiptRunID != receipt.RunID {
		t.Fatalf("completed receipt handoff facts were lost: %+v", facts)
	}
}

func TestPostgresAutonomousProcessingVerifierFailsClosed(t *testing.T) {
	tests := []struct {
		name string
		edit func(*PostgresAutonomousProcessingVerifier, run.OwnerScope)
		want error
	}{
		{name: "missing processor mapping", edit: func(v *PostgresAutonomousProcessingVerifier, owner run.OwnerScope) {
			delete(v.processorPrincipals, owner.OrganizationID)
		}, want: run.ErrForbidden},
		{name: "source unavailable", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			v.sources = processingSourceStub{err: trigger.ErrUnavailable}
		}, want: run.ErrUnavailable},
		{name: "source disabled", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			source := v.sources.(processingSourceStub).source
			source.State = trigger.SourceDisabled
			v.sources = processingSourceStub{source: source}
		}, want: run.ErrForbidden},
		{name: "stale source revision", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			source := v.sources.(processingSourceStub).source
			source.Revision++
			v.sources = processingSourceStub{source: source}
		}, want: run.ErrForbidden},
		{name: "completed receipt without handoff is invalid", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			receipt := v.receipts.(processingReceiptStub).receipt
			receipt.State = trigger.ReceiptCompleted
			v.receipts = processingReceiptStub{receipt: receipt}
		}, want: run.ErrForbidden},
		{name: "processor revoked", edit: func(v *PostgresAutonomousProcessingVerifier, owner run.OwnerScope) {
			identities := v.identities.(processingIdentityStub)
			ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor-1", OrgID: owner.OrganizationID}
			principal := identities.identities[ref]
			principal.State = identity.IdentityRevoked
			identities.identities[ref] = principal
			v.identities = identities
		}, want: run.ErrForbidden},
		{name: "identity store unavailable", edit: func(v *PostgresAutonomousProcessingVerifier, owner run.OwnerScope) {
			identities := v.identities.(processingIdentityStub)
			ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor-1", OrgID: owner.OrganizationID}
			identities.errs = map[identity.PrincipalRef]error{ref: identity.ErrUnavailable}
			v.identities = identities
		}, want: run.ErrUnavailable},
		{name: "processor missing last audit event", edit: func(v *PostgresAutonomousProcessingVerifier, owner run.OwnerScope) {
			identities := v.identities.(processingIdentityStub)
			ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor-1", OrgID: owner.OrganizationID}
			principal := identities.identities[ref]
			principal.LastAuditEventID = ""
			identities.identities[ref] = principal
			v.identities = identities
		}, want: run.ErrForbidden},
		{name: "processor critical audit missing", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			v.outcomes = processingOutcomeStub{err: audit.ErrCriticalNotFound}
		}, want: run.ErrForbidden},
		{name: "processor critical audit failed", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			v.outcomes = processingOutcomeStub{outcome: audit.CriticalOutcome{EventID: "processor-audit", Result: audit.CriticalFailed,
				ReasonCode: "denied", CompletedAt: time.Now().UTC()}}
		}, want: run.ErrForbidden},
		{name: "processor critical audit unavailable", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			v.outcomes = processingOutcomeStub{err: errors.New("audit unavailable")}
		}, want: run.ErrUnavailable},
		{name: "processor critical audit event mismatch", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			v.outcomes = processingOutcomeStub{outcome: audit.CriticalOutcome{EventID: "another-event", Result: audit.CriticalSucceeded,
				ResourceRevision: 3, CompletedAt: time.Now().UTC()}}
		}, want: run.ErrForbidden},
		{name: "processor critical audit stale revision", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			v.outcomes = processingOutcomeStub{outcome: audit.CriticalOutcome{EventID: "processor-audit", Result: audit.CriticalSucceeded,
				ResourceRevision: 2, CompletedAt: time.Now().UTC()}}
		}, want: run.ErrForbidden},
		{name: "processor critical audit malformed", edit: func(v *PostgresAutonomousProcessingVerifier, _ run.OwnerScope) {
			v.outcomes = processingOutcomeStub{outcome: audit.CriticalOutcome{EventID: "processor-audit", Result: audit.CriticalSucceeded,
				ResourceRevision: 3}}
		}, want: run.ErrForbidden},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			verifier, owner := autonomousProcessingFixture(t)
			tc.edit(verifier, owner)
			_, err := verifier.VerifyProcessing(context.Background(), owner, trigger.ReceiptID(owner.OrganizationID, "source-1", "trigger-1"))
			if !errors.Is(err, tc.want) {
				t.Fatalf("VerifyProcessing error = %v, want %v", err, tc.want)
			}
		})
	}
}
