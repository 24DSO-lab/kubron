// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"reflect"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type autonomousReceiptEvidenceReader interface {
	ReadReceiptForEvidence(context.Context, run.OwnerScope, string) (trigger.Receipt, error)
	VerifyProcessing(context.Context, run.OwnerScope, string) (run.AutonomousProcessingFacts, error)
}

type autonomousRolloutStopReader interface {
	StopState(context.Context, autonomy.RolloutScope, uint64) (autonomy.RolloutStopState, error)
}

// AutonomousActionPreconditionVerifier performs the Action's trusted, read-only precondition
// check for this exact committed Plan and Run step. It must not dispatch or mutate anything.
type AutonomousActionPreconditionVerifier interface {
	VerifyAutonomousActionPreconditions(context.Context, plan.Plan, string, string, plan.ActionRef) (time.Time, error)
}

// PlanBoundActionPreconditions uses the existing scale Action's typed read-only preflight.
// It supports only the Action for which the current Engine has an explicit preflight contract;
// all other Actions fail closed until they add their own reviewed contract.
type PlanBoundActionPreconditions struct {
	Preflight engine.ActionPreflight
	Clock     func() time.Time
}

func NewPlanBoundActionPreconditions(preflight engine.ActionPreflight, clock func() time.Time) (*PlanBoundActionPreconditions, error) {
	if preflight == nil {
		return nil, trigger.ErrUnavailable
	}
	if clock == nil {
		clock = time.Now
	}
	return &PlanBoundActionPreconditions{Preflight: preflight, Clock: clock}, nil
}

func (v *PlanBoundActionPreconditions) VerifyAutonomousActionPreconditions(ctx context.Context, p plan.Plan,
	runID, stepID string, action plan.ActionRef) (time.Time, error) {
	if v == nil || v.Preflight == nil || v.Clock == nil || ctx == nil || ctx.Err() != nil || p.Validate() != nil ||
		p.Payload.Autonomous == nil || p.ID == "" || p.Digest == "" || runID == "" || stepID == "" ||
		action.Validate() != nil || p.Payload.Autonomous.Action != action || len(p.Payload.Operation.Actions) != 1 ||
		p.Payload.Operation.Actions[0].Action != action {
		return time.Time{}, run.ErrForbidden
	}
	if action.ID != engine.KubernetesDeploymentScaleActionID || action.Version != engine.KubernetesDeploymentScaleActionVersion {
		return time.Time{}, trigger.ErrUnavailable
	}
	var executionIdentity *plan.IdentityBinding
	for i := range p.Payload.Identities {
		if p.Payload.Identities[i].ClusterID == p.Payload.Autonomous.Target.ClusterID {
			if executionIdentity != nil {
				return time.Time{}, trigger.ErrConflict
			}
			executionIdentity = &p.Payload.Identities[i]
		}
	}
	if executionIdentity == nil || executionIdentity.Validate() != nil {
		return time.Time{}, run.ErrForbidden
	}
	input := p.Payload.Operation.Actions[0]
	call := engine.ActionCall{Owner: p.Owner, RunID: runID, StepID: stepID, Action: action,
		CanonicalInputs: append([]byte(nil), input.CanonicalInputs...), InputDigest: input.InputDigest,
		Target: p.Payload.Target, Identity: *executionIdentity}
	observed, err := v.Preflight.PreflightDeploymentScale(ctx, call)
	if err != nil {
		return time.Time{}, trigger.ErrUnavailable
	}
	now := v.Clock().UTC()
	if engine.ValidateDeploymentScalePreflight(call, observed, now) != nil {
		return time.Time{}, run.ErrForbidden
	}
	return observed.ObservedAt.UTC(), nil
}

// PostgresAutonomousEvidenceSource resolves fresh, authoritative evidence for SecurityGate. Every
// dependency is required at construction; no field is derived from request payload or UI state.
type PostgresAutonomousEvidenceSource struct {
	receipts      autonomousReceiptEvidenceReader
	ingress       *trigger.Ingress
	targets       *AutonomousTargetResolver
	facts         plan.AutonomousFactsResolver
	preconditions AutonomousActionPreconditionVerifier
	rollouts      autonomousRolloutStopReader
	clock         func() time.Time
}

type PostgresAutonomousEvidenceDeps struct {
	Receipts      autonomousReceiptEvidenceReader
	Ingress       *trigger.Ingress
	Targets       *AutonomousTargetResolver
	Facts         plan.AutonomousFactsResolver
	Preconditions AutonomousActionPreconditionVerifier
	Rollouts      autonomousRolloutStopReader
	Clock         func() time.Time
}

func NewPostgresAutonomousEvidenceSource(d PostgresAutonomousEvidenceDeps) (*PostgresAutonomousEvidenceSource, error) {
	if d.Receipts == nil || d.Ingress == nil || d.Ingress.Registry == nil || d.Ingress.Inbox == nil ||
		d.Targets == nil || d.Facts == nil || d.Preconditions == nil || d.Rollouts == nil {
		return nil, run.ErrUnavailable
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	return &PostgresAutonomousEvidenceSource{receipts: d.Receipts, ingress: d.Ingress, targets: d.Targets,
		facts: d.Facts, preconditions: d.Preconditions, rollouts: d.Rollouts, clock: d.Clock}, nil
}

func (s *PostgresAutonomousEvidenceSource) ResolveAutonomousEvidence(ctx context.Context,
	req securitygate.AutonomousEvidenceRequest) (securitygate.AutonomousEvidence, error) {
	deny := func() (securitygate.AutonomousEvidence, error) {
		return securitygate.AutonomousEvidence{}, run.ErrForbidden
	}
	if s == nil || s.receipts == nil || s.ingress == nil || s.targets == nil || s.facts == nil ||
		s.preconditions == nil || s.rollouts == nil || s.clock == nil || ctx == nil || ctx.Err() != nil ||
		req.Owner.Validate() != nil || req.Plan.Validate() != nil || req.Plan.Payload.Autonomous == nil ||
		req.RunID == "" || req.StepID == "" || req.Action.Validate() != nil || req.Action != req.Plan.Payload.Autonomous.Action ||
		req.ClusterID != req.Plan.Payload.Autonomous.Target.ClusterID {
		return deny()
	}
	a := *req.Plan.Payload.Autonomous
	if a.Receipt.ID == "" || a.Source.OrganizationID != req.Owner.OrganizationID || a.DeploymentID != req.Plan.Payload.Autonomous.DeploymentID {
		return deny()
	}
	receipt, err := s.receipts.ReadReceiptForEvidence(ctx, req.Owner, a.Receipt.ID)
	if err != nil {
		return securitygate.AutonomousEvidence{}, err
	}
	processingFacts, err := s.receipts.VerifyProcessing(ctx, req.Owner, a.Receipt.ID)
	if err != nil {
		return securitygate.AutonomousEvidence{}, err
	}
	receiptDigest, digestErr := trigger.ReceiptDigest(receipt)
	if digestErr != nil || !processingFacts.Owner.Equal(req.Owner) || processingFacts.ReceiptID != a.Receipt.ID ||
		processingFacts.Processor != a.ProcessorPrincipal || !processingFacts.ProcessorAuthorized ||
		processingFacts.ReceiptDigest != receiptDigest || receiptDigest != a.Receipt.Digest || processingFacts.FencingEpoch != receipt.FencingEpoch ||
		processingFacts.ReceiptState != string(receipt.State) || processingFacts.ReceiptPlanID != receipt.PlanID ||
		processingFacts.ReceiptPlanDigest != receipt.PlanDigest || processingFacts.ReceiptRunID != receipt.RunID ||
		!processingFacts.ReceiptLeaseUntil.Equal(receipt.LeaseUntil) {
		return deny()
	}
	processing, err := s.ingress.EvidenceContext(ctx, receipt)
	if err != nil {
		return deny()
	}
	exact, err := s.targets.ResolveFresh(ctx, processing)
	if err != nil || exact.Validate() != nil || exact.SnapshotRef != req.Plan.Payload.Target.SnapshotRef ||
		autonomyTarget(exact) != a.Target {
		return deny()
	}
	currentFacts, err := s.facts.ResolveAutonomousPlanFacts(ctx, plan.AutonomousFactsRequest{
		Owner: req.Owner, Processing: processing, Processor: a.ProcessorPrincipal, Target: exact,
	})
	if err != nil || !sameCurrentAutonomousPlanFacts(req.Plan, currentFacts) {
		return deny()
	}
	preconditionsAt, err := s.preconditions.VerifyAutonomousActionPreconditions(ctx, req.Plan, req.RunID, req.StepID, req.Action)
	if err != nil {
		return deny()
	}

	var rollout *securitygate.RolloutEvidence
	if a.Rollout != nil {
		scope := autonomy.RolloutScope{DeploymentID: a.DeploymentID, OrganizationID: req.Owner.OrganizationID, ClusterID: a.Target.ClusterID}
		state, stateErr := s.rollouts.StopState(ctx, scope, a.Rollout.Revision)
		if stateErr != nil || state.Scope != scope || state.RolloutRevision != a.Rollout.Revision {
			return deny()
		}
		rollout = &securitygate.RolloutEvidence{RolloutProvenance: *a.Rollout, Stopped: state.Stopped}
	}
	if err := ctx.Err(); err != nil {
		return securitygate.AutonomousEvidence{}, err
	}
	now := s.clock().UTC().Round(0)
	if now.IsZero() {
		return deny()
	}
	var timeWindow *plan.TimeWindowProvenance
	if a.TimeWindow != nil {
		copy := *a.TimeWindow
		timeWindow = &copy
	}
	identity, ok := planIdentityForCluster(req.Plan, a.Target.ClusterID)
	if !ok || identity.Kind == plan.IdentityBindingLocalUser {
		return deny()
	}
	return securitygate.AutonomousEvidence{
		CheckedAt: now, DeploymentID: a.DeploymentID, ClusterOwned: true,
		SourceID: processingFacts.SourceID, SourceType: processingFacts.SourceType, SourceEnabled: processingFacts.SourceEnabled,
		SourceRevision: processingFacts.SourceRevision, MappingDigest: processingFacts.MappingDigest,
		ReceiptID: processingFacts.ReceiptID, ReceiptDigest: processingFacts.ReceiptDigest, ReceiptState: processingFacts.ReceiptState,
		ReceiptLeaseUntil: processingFacts.ReceiptLeaseUntil, ReceiptPlanID: processingFacts.ReceiptPlanID,
		ReceiptPlanDigest: processingFacts.ReceiptPlanDigest, ReceiptRunID: processingFacts.ReceiptRunID,
		FencingEpoch: processingFacts.FencingEpoch, Processor: processingFacts.Processor,
		ProcessorAuthorized: processingFacts.ProcessorAuthorized,
		Target:              a.Target, TargetOwned: true, PreconditionsCheckedAt: preconditionsAt,
		Budgets: append([]plan.BudgetProvenance(nil), a.Budgets...), TimeWindow: timeWindow, Rollout: rollout,
		PrincipalRef: identity.PrincipalRef, PrincipalRevision: identity.PrincipalRevision,
		CredentialBindingRef: identity.CredentialBindingRef, CredentialBindingRevision: identity.CredentialBindingRevision,
	}, nil
}

func sameCurrentAutonomousPlanFacts(committed plan.Plan, current plan.AutonomousPlanFacts) bool {
	if current.Autonomous == nil || committed.Payload.Autonomous == nil ||
		!current.TrustedPlanFacts.Owner.Equal(committed.Owner) ||
		!reflect.DeepEqual(current.TrustedPlanFacts.Target, committed.Payload.Target) ||
		!reflect.DeepEqual(current.TrustedPlanFacts.Identities, committed.Payload.Identities) ||
		!reflect.DeepEqual(current.TrustedPlanFacts.Revisions, committed.Payload.Revisions) ||
		!reflect.DeepEqual(current.TrustedPlanFacts.Policy, committed.Payload.Policy) ||
		!reflect.DeepEqual(current.TrustedPlanFacts.Approvals, committed.Payload.Approvals) ||
		current.TrustedPlanFacts.Provenance.Initiator != committed.Payload.Provenance.Initiator ||
		current.TrustedPlanFacts.Provenance.TriggerKind != committed.Payload.Provenance.TriggerKind ||
		current.TrustedPlanFacts.Provenance.TriggerRef != committed.Payload.Provenance.TriggerRef ||
		current.Operation != committed.Payload.Operation.Operation ||
		!reflect.DeepEqual(current.Inputs, committed.Payload.Operation.Actions) ||
		current.Target.Validate() != nil || autonomyTarget(current.Target) != committed.Payload.Autonomous.Target {
		return false
	}
	currentProvenance := *current.Autonomous
	currentProvenance.Receipt.State = committed.Payload.Autonomous.Receipt.State
	return reflect.DeepEqual(currentProvenance, *committed.Payload.Autonomous)
}

func autonomyTarget(target trigger.ExactTarget) autonomy.TargetRef {
	return autonomy.TargetRef{ClusterID: target.ClusterID, APIGroup: target.APIGroup, APIVersion: target.APIVersion,
		Kind: target.Kind, APIResource: target.Resource, Namespace: target.Namespace, Name: target.Name, UID: target.UID}
}

func planIdentityForCluster(p plan.Plan, clusterID string) (plan.IdentityBinding, bool) {
	var found plan.IdentityBinding
	count := 0
	for _, identity := range p.Payload.Identities {
		if identity.ClusterID == clusterID {
			found = identity
			count++
		}
	}
	return found, count == 1
}

var _ securitygate.AutonomousEvidenceSource = (*PostgresAutonomousEvidenceSource)(nil)
var _ AutonomousActionPreconditionVerifier = (*PlanBoundActionPreconditions)(nil)
var _ autonomousRolloutStopReader = (*pgstore.RolloutRepository)(nil)
