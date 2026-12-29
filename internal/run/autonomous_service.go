// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
)

// AutonomousProcessingFacts is the fresh, server-resolved state of the durable Trigger receipt,
// its Source and the processor principal. It is produced by the trusted Trigger backend (Lane A)
// by receipt ID; nothing in it comes from an event payload or a client.
type AutonomousProcessingFacts struct {
	Owner             OwnerScope
	TriggerID         string
	SourceID          string
	SourceType        string
	SourceEnabled     bool
	SourceRevision    uint64
	MappingDigest     string
	ReceiptID         string
	ReceiptDigest     string
	ReceiptState      string
	ReceiptLeaseUntil time.Time
	ReceiptPlanID     string
	ReceiptPlanDigest string
	ReceiptRunID      string
	FencingEpoch      uint64
	Processor         plan.PrincipalProvenance
	// ProcessorAuthorized is only the Trigger backend's identity/audit verification. It is
	// never sufficient authorization: AutonomousRunService independently requires the live
	// Organization Grant and, for Team-owned targets, the exact Team Delegation.
	ProcessorAuthorized bool
}

// AutonomousProcessingVerifier re-reads the receipt/Source/processor state at Run creation.
type AutonomousProcessingVerifier interface {
	VerifyProcessing(ctx context.Context, owner OwnerScope, receiptID string) (AutonomousProcessingFacts, error)
}

// AutonomousRunCommand is an internal server-side command. There is deliberately no RPC/API shape
// for it and no TriggerKind field: the kind is taken from the immutable committed Plan only.
// Processor is the trusted processor principal injected by server composition.
type AutonomousRunCommand struct {
	Owner          OwnerScope
	PlanID         string
	PlanDigest     Digest
	Processor      plan.PrincipalProvenance
	ReceiptID      string
	ReceiptDigest  string
	FencingEpoch   uint64
	IdempotencyKey IdempotencyKey
	CorrelationRef string
}

func (c AutonomousRunCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(c.PlanID) || !validDigest(c.PlanDigest) || !validKey(c.IdempotencyKey) ||
		c.Processor.Kind != string(identity.PrincipalService) || c.Processor.ID == "" || c.Processor.Revision == 0 ||
		!validOpaqueID(c.ReceiptID) || !validDigest(Digest(c.ReceiptDigest)) || c.FencingEpoch == 0 {
		return ErrInvalid
	}
	if c.CorrelationRef != "" && !validOpaqueID(c.CorrelationRef) {
		return ErrInvalid
	}
	return nil
}

// AutonomousRunBinding is the immutable receipt/Source/processor evidence the request digest
// covers. It is part of CreateRunRequest so every repository gets the same validation.
type AutonomousRunBinding struct {
	SourceID                string
	SourceRevision          uint64
	MappingDigest           string
	ReceiptID               string
	ReceiptDigest           string
	FencingEpoch            uint64
	Processor               plan.PrincipalProvenance
	ProcessingAuthorization plan.ProcessingAuthorizationProvenance
}

type autonomousRunDigestBinding struct {
	SourceID                string                                 `json:"source_id"`
	SourceRevision          uint64                                 `json:"source_revision"`
	MappingDigest           string                                 `json:"mapping_digest"`
	ReceiptID               string                                 `json:"receipt_id"`
	ReceiptDigest           string                                 `json:"receipt_digest"`
	Processor               plan.PrincipalProvenance               `json:"processor"`
	ProcessingAuthorization plan.ProcessingAuthorizationProvenance `json:"processing_authorization"`
}

type autonomousDigestEnvelope struct {
	Domain     string                     `json:"domain"`
	Version    uint32                     `json:"version"`
	Algorithm  string                     `json:"algorithm"`
	Owner      OwnerScope                 `json:"owner"`
	PlanID     string                     `json:"plan_id"`
	PlanDigest string                     `json:"plan_digest"`
	Initiator  plan.ActorRef              `json:"initiator"`
	TriggerRef string                     `json:"trigger_ref"`
	Binding    autonomousRunDigestBinding `json:"binding"`
	Requester  plan.PrincipalProvenance   `json:"requester"`
}

// autonomousRunRequestDigest is domain-separated from the manual create-run digest, so the same
// idempotency key can never be replayed across the two paths.
func autonomousRunRequestDigest(p plan.Plan, b AutonomousRunBinding) (Digest, error) {
	body, err := json.Marshal(autonomousDigestEnvelope{Domain: "kubron.run.create.autonomous", Version: CanonicalizationVersion,
		Algorithm: DigestAlgorithm, Owner: p.Owner, PlanID: p.ID, PlanDigest: p.Digest, Initiator: p.Payload.Provenance.Initiator,
		TriggerRef: p.Payload.Provenance.TriggerRef, Binding: autonomousRunDigestBinding{
			SourceID: b.SourceID, SourceRevision: b.SourceRevision, MappingDigest: b.MappingDigest,
			ReceiptID: b.ReceiptID, ReceiptDigest: b.ReceiptDigest, Processor: b.Processor,
			ProcessingAuthorization: b.ProcessingAuthorization,
		}, Requester: b.Processor})
	if err != nil {
		return "", ErrInvalid
	}
	sum := sha256.Sum256(append([]byte("kubron.run.create.autonomous.v1\x00"), body...))
	return Digest("sha256:" + hex.EncodeToString(sum[:])), nil
}

// AutonomousRunService is the only way to create a Run for an Autonomous Plan. The manual
// CreateRunService keeps refusing the autonomous trigger kind.
type AutonomousRunService struct {
	plans               PlanReader
	actions             ActionCatalogValidator
	runs                RunRepository
	verifier            AutonomousProcessingVerifier
	processingAuthz     authorization.Evaluator
	processorPrincipals map[string]string
	clock               ServiceClock
	newID               IDGenerator
}

type AutonomousRunServiceDeps struct {
	Plans                   PlanReader
	Actions                 ActionCatalogValidator
	Runs                    RunRepository
	Verifier                AutonomousProcessingVerifier
	ProcessingAuthorization authorization.Evaluator
	ProcessorPrincipals     map[string]string
	Clock                   ServiceClock
	NewID                   IDGenerator
}

func NewAutonomousRunService(d AutonomousRunServiceDeps) (*AutonomousRunService, error) {
	if d.Plans == nil || d.Actions == nil || d.Runs == nil || d.Verifier == nil ||
		d.ProcessingAuthorization == nil || len(d.ProcessorPrincipals) == 0 {
		return nil, ErrInvalid
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	if d.NewID == nil {
		d.NewID = NewID
	}
	principals := make(map[string]string, len(d.ProcessorPrincipals))
	seenProcessorIDs := make(map[string]bool, len(d.ProcessorPrincipals))
	for organizationID, principalID := range d.ProcessorPrincipals {
		if !identity.ValidID(organizationID) || !identity.ValidID(principalID) || seenProcessorIDs[principalID] {
			return nil, ErrInvalid
		}
		seenProcessorIDs[principalID] = true
		principals[organizationID] = principalID
	}
	return &AutonomousRunService{
		plans: d.Plans, actions: d.Actions, runs: d.Runs, verifier: d.Verifier,
		processingAuthz: d.ProcessingAuthorization, processorPrincipals: principals, clock: d.Clock, newID: d.NewID,
	}, nil
}

// CreateAutonomousRun re-verifies receipt, Source/mapping revision, Plan digest, tenant, expiry,
// approvals and Action Catalog, then persists Run + complete Step manifest + idempotency receipt
// through the same factory and RunRepository transaction as manual CreateRun. The same key and
// digest returns the existing Run; the same key with another digest is a security conflict. An
// ambiguous outcome is resolved by readback on the same key, never by generating a new one.
func (s *AutonomousRunService) CreateAutonomousRun(ctx context.Context, c AutonomousRunCommand) (CreateRunReceipt, error) {
	if err := c.Validate(); err != nil {
		return CreateRunReceipt{}, err
	}
	if s == nil {
		return CreateRunReceipt{}, ErrInvalid
	}
	p, err := s.loadAutonomousPlan(ctx, c)
	if err != nil {
		return CreateRunReceipt{}, err
	}
	if s == nil || s.processorPrincipals[c.Owner.OrganizationID] == "" ||
		s.processorPrincipals[c.Owner.OrganizationID] != c.Processor.ID {
		return CreateRunReceipt{}, autonomousRunAuthorizationError{reasonCode: "processor_principal_mismatch"}
	}
	a := *p.Payload.Autonomous
	if err = s.verifyProcessing(ctx, c, a); err != nil {
		return CreateRunReceipt{}, err
	}
	processor := identity.PrincipalRef{Kind: identity.PrincipalService, ID: c.Processor.ID, OrgID: c.Owner.OrganizationID}
	target := authorization.TargetRef{
		ClusterID: a.Target.ClusterID, Group: a.Target.APIGroup, Version: a.Target.APIVersion,
		Resource: a.Target.APIResource, Namespace: a.Target.Namespace, Name: a.Target.Name, UID: a.Target.UID,
	}
	decision, authzErr := authorization.EvaluatePhase6ProcessingGrant(ctx, s.processingAuthz, processor, c.Owner.OrganizationID, target)
	if authzErr != nil || decision.PrincipalRevision != c.Processor.Revision ||
		len(decision.GrantIDs) == 0 || len(decision.GrantIDs) != len(decision.GrantRevisions) {
		if errors.Is(authzErr, authorization.ErrUnavailable) {
			return CreateRunReceipt{}, ErrUnavailable
		}
		return CreateRunReceipt{}, autonomousRunAuthorizationError{reasonCode: "processing_grant_denied"}
	}
	processingAuthorization := plan.ProcessingAuthorizationProvenance{
		OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID,
		PrincipalRevision: decision.PrincipalRevision,
	}
	for i, grantID := range decision.GrantIDs {
		processingAuthorization.Grants = append(processingAuthorization.Grants, plan.AuthorizationRevision{ID: grantID, Revision: decision.GrantRevisions[i]})
	}
	if decision.DelegationID != "" || decision.DelegationRevision != 0 {
		if decision.DelegationID == "" || decision.DelegationRevision == 0 {
			return CreateRunReceipt{}, autonomousRunAuthorizationError{reasonCode: "delegation_evidence_invalid"}
		}
		processingAuthorization.Delegation = &plan.AuthorizationRevision{ID: decision.DelegationID, Revision: decision.DelegationRevision}
	}
	processingAuthorization = processingAuthorization.Canonical()
	// Run creation cannot silently rebind an immutable Plan to a later Grant or Delegation.
	// The exact authorization proof captured at Plan commit must still be the current one.
	if !reflect.DeepEqual(processingAuthorization, a.ProcessingAuthorization) {
		return CreateRunReceipt{}, autonomousRunAuthorizationError{reasonCode: "processing_authorization_changed"}
	}
	binding := AutonomousRunBinding{SourceID: a.Source.ID, SourceRevision: a.Source.Revision, MappingDigest: a.Source.MappingDigest,
		ReceiptID: c.ReceiptID, ReceiptDigest: c.ReceiptDigest, FencingEpoch: c.FencingEpoch, Processor: c.Processor,
		ProcessingAuthorization: processingAuthorization}
	digest, err := autonomousRunRequestDigest(p, binding)
	if err != nil {
		return CreateRunReceipt{}, err
	}
	if receipt, lookupErr := s.runs.ResolveCreateRunIdempotency(ctx, c.Owner, c.IdempotencyKey, digest); lookupErr == nil {
		return receipt, nil
	} else if !errors.Is(lookupErr, ErrNotFound) {
		if errors.Is(lookupErr, ErrForbidden) {
			return CreateRunReceipt{}, autonomousRunAuthorizationError{reasonCode: "run_idempotency_lookup_denied"}
		}
		return CreateRunReceipt{}, lookupErr
	}
	now := utc(s.clock())
	if !now.Before(p.Payload.Expiry.CommitExpiresAt) {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	approvals, err := s.plans.ListApprovals(ctx, c.Owner, p.ID)
	if err != nil {
		return CreateRunReceipt{}, mapPlanError(err)
	}
	effective, err := plan.EffectiveApproval(p, approvals, now)
	if err != nil {
		return CreateRunReceipt{}, ErrUnavailable
	}
	if effective.State == plan.ApprovalPending {
		return CreateRunReceipt{}, ErrApprovalPending
	}
	if effective.State != plan.ApprovalNotRequired && effective.State != plan.ApprovalApproved {
		return CreateRunReceipt{}, ErrPlanMismatch
	}
	for _, action := range p.Payload.Operation.Actions {
		if err := s.actions.ValidateAction(ctx, p.Payload.CatalogVersion, p.Payload.Operation.Operation, action.Action); err != nil {
			return CreateRunReceipt{}, ErrPlanMismatch
		}
	}
	requestedBy := plan.ActorRef{Kind: c.Processor.Kind, ID: c.Processor.ID}
	run, steps, manifest, err := buildRunManifest(p, now, s.newID, requestedBy, c.CorrelationRef, c.IdempotencyKey, digest)
	if err != nil {
		return CreateRunReceipt{}, err
	}
	if a.Rollout != nil {
		if run, steps, manifest, err = bindAutonomousRollout(run, steps, p, a); err != nil {
			return CreateRunReceipt{}, err
		}
	}
	request := CreateRunRequest{Plan: p, RequestedBy: requestedBy, IdempotencyKey: c.IdempotencyKey, CorrelationRef: c.CorrelationRef,
		RequestDigest: digest, Run: run, Steps: steps, ManifestDigest: manifest, Autonomous: &binding}
	if err := request.Validate(); err != nil {
		return CreateRunReceipt{}, err
	}
	receipt, err := s.runs.CreateRun(ctx, request)
	if errors.Is(err, ErrForbidden) {
		var coded interface{ SafeReasonCode() string }
		if errors.As(err, &coded) && coded != nil && safeAutonomousReasonCode(coded.SafeReasonCode()) {
			return CreateRunReceipt{}, err
		}
		return CreateRunReceipt{}, autonomousRunAuthorizationError{reasonCode: "run_repository_create_denied"}
	}
	if err != nil && (errors.Is(err, ErrOutcomeUnknown) || errors.Is(err, ErrUnavailable)) {
		// Resolve only by readback on the same key/digest; a new key is never generated.
		if rb, rbErr := s.runs.ResolveCreateRunIdempotency(context.WithoutCancel(ctx), c.Owner, c.IdempotencyKey, digest); rbErr == nil {
			return rb, nil
		}
	}
	return receipt, err
}

func (s *AutonomousRunService) loadAutonomousPlan(ctx context.Context, c AutonomousRunCommand) (plan.Plan, error) {
	p, err := s.plans.GetPlan(ctx, c.Owner, c.PlanID)
	if err != nil {
		if errors.Is(err, plan.ErrForbidden) {
			return plan.Plan{}, autonomousRunAuthorizationError{reasonCode: "plan_read_denied"}
		}
		return plan.Plan{}, mapPlanError(err)
	}
	if p, err = cloneCommittedPlan(p); err != nil {
		return plan.Plan{}, ErrPlanMismatch
	}
	if !p.Owner.Equal(c.Owner) || p.ID != c.PlanID || Digest(p.Digest) != c.PlanDigest || p.Validate() != nil ||
		p.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous || p.Payload.Autonomous == nil {
		return plan.Plan{}, ErrPlanMismatch
	}
	a := p.Payload.Autonomous
	// The command can only restate what the immutable Plan already carries.
	if a.Receipt.ID != c.ReceiptID || a.Receipt.Digest != c.ReceiptDigest || a.Receipt.FencingEpoch > c.FencingEpoch ||
		a.ProcessorPrincipal != c.Processor || a.Source.OrganizationID != c.Owner.OrganizationID {
		return plan.Plan{}, ErrPlanMismatch
	}
	return p, nil
}

func (s *AutonomousRunService) verifyProcessing(ctx context.Context, c AutonomousRunCommand, a plan.AutonomousProvenance) error {
	f, err := s.verifier.VerifyProcessing(ctx, c.Owner, c.ReceiptID)
	if err != nil {
		if errors.Is(err, ErrForbidden) || errors.Is(err, plan.ErrForbidden) {
			return autonomousRunAuthorizationError{reasonCode: "processing_receipt_verification_denied"}
		}
		return ErrUnavailable
	}
	if !f.Owner.Equal(c.Owner) || f.ReceiptID != c.ReceiptID || f.TriggerID != a.Trigger.ID {
		return ErrPlanMismatch
	}
	if !f.SourceEnabled || !f.ProcessorAuthorized {
		return autonomousRunAuthorizationError{reasonCode: "processor_not_authorized"}
	}
	// Source/mapping must still be at exactly the revision the Plan was built from, and the
	// receipt must still be the live processing claim at the same fencing epoch.
	if f.SourceID != a.Source.ID || f.SourceType != a.Source.Type || f.SourceRevision != a.Source.Revision ||
		f.MappingDigest != a.Source.MappingDigest || f.ReceiptDigest != c.ReceiptDigest || f.ReceiptState != a.Receipt.State ||
		f.FencingEpoch != c.FencingEpoch || f.Processor != c.Processor {
		return ErrPlanMismatch
	}
	return nil
}

// bindAutonomousRollout binds the Run and its single Step to the Rollout revision recorded in the
// Plan provenance and recomputes the manifest digest, which covers the rollout binding.
func bindAutonomousRollout(run Run, steps []Step, p plan.Plan, a plan.AutonomousProvenance) (Run, []Step, Digest, error) {
	if len(steps) != 1 {
		return Run{}, nil, "", ErrPlanMismatch
	}
	scope := autonomy.RolloutScope{DeploymentID: a.DeploymentID, OrganizationID: p.Owner.OrganizationID, ClusterID: a.Target.ClusterID}
	bound, err := run.WithRolloutBinding(scope, a.Rollout.Revision)
	if err != nil {
		return Run{}, nil, "", ErrPlanMismatch
	}
	st := steps[0]
	binding := autonomy.RolloutBinding{Scope: scope, Revision: a.Rollout.Revision, PlanDigest: p.Digest, StepID: string(st.ID()),
		Action: autonomy.ActionRef{ID: st.ActionID(), Version: st.ActionVersion()}, Target: a.Target,
		TargetBindingRef: st.TargetBindingRef(), TargetBindingDigest: string(st.TargetBindingDigest()),
		IdentityBindingRef: st.IdentityBindingRef(), IdentityBindingDigest: string(st.IdentityBindingDigest())}
	if st, err = st.WithRolloutBinding(binding); err != nil {
		return Run{}, nil, "", ErrPlanMismatch
	}
	steps = []Step{st}
	manifest, err := stepManifestDigest(steps)
	if err != nil {
		return Run{}, nil, "", err
	}
	bound.manifestDigest = manifest
	return bound, steps, manifest, nil
}

// autonomousRunAuthorizationError retains the public forbidden classification while exposing
// only a bounded reason code to trusted internal diagnostics.
type autonomousRunAuthorizationError struct {
	reasonCode string
}

func (e autonomousRunAuthorizationError) Error() string {
	return "run: autonomous authorization denied"
}
func (e autonomousRunAuthorizationError) Unwrap() error          { return ErrForbidden }
func (e autonomousRunAuthorizationError) SafeReasonCode() string { return e.reasonCode }

func safeAutonomousReasonCode(code string) bool {
	if code == "" || len(code) > 64 {
		return false
	}
	for _, r := range code {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '_' {
			return false
		}
	}
	return true
}
