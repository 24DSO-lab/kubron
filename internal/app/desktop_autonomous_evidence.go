// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// desktopAutonomousEvidenceReader joins the durable File receipt readback with the
// independent processor/source verifier. Neither side accepts worker- or UI-supplied facts.
type desktopAutonomousEvidenceReader interface {
	GetReceiptByID(context.Context, string, string) (trigger.Receipt, error)
	VerifyProcessing(context.Context, run.OwnerScope, string) (run.AutonomousProcessingFacts, error)
}

type desktopAutonomousRolloutReader interface {
	StopState(context.Context, autonomy.RolloutScope, uint64) (autonomy.RolloutStopState, error)
}

type desktopAutonomousActionPreconditions struct {
	runner engine.Runner
	clock  func() time.Time
}

func newDesktopAutonomousActionPreconditions(runner engine.Runner, clock func() time.Time) (*desktopAutonomousActionPreconditions, error) {
	if runner == nil {
		return nil, trigger.ErrUnavailable
	}
	if clock == nil {
		clock = time.Now
	}
	return &desktopAutonomousActionPreconditions{runner: runner, clock: clock}, nil
}

func (v *desktopAutonomousActionPreconditions) VerifyAutonomousActionPreconditions(ctx context.Context, p plan.Plan,
	runID, stepID string, action plan.ActionRef) (time.Time, error) {
	if v == nil || v.runner == nil || v.clock == nil || ctx == nil || ctx.Err() != nil ||
		p.Validate() != nil || p.Payload.Autonomous == nil || p.ID == "" || p.Digest == "" ||
		runID == "" || stepID == "" || action.Validate() != nil || action != p.Payload.Autonomous.Action ||
		len(p.Payload.Operation.Actions) != 1 || p.Payload.Operation.Actions[0].Action != action {
		return time.Time{}, run.ErrForbidden
	}
	if action.ID != engine.KubernetesDeploymentScaleActionID || action.Version != engine.KubernetesDeploymentScaleActionVersion {
		return time.Time{}, trigger.ErrUnavailable
	}
	identity, ok := desktopAutonomousIdentityForCluster(p, p.Payload.Autonomous.Target.ClusterID)
	if !ok || identity.Kind == plan.IdentityBindingLocalUser || identity.Validate() != nil {
		return time.Time{}, run.ErrForbidden
	}
	input := p.Payload.Operation.Actions[0]
	call := engine.ActionCall{
		Owner: p.Owner, RunID: runID, StepID: stepID, Action: action,
		CanonicalInputs: append([]byte(nil), input.CanonicalInputs...), InputDigest: input.InputDigest,
		Target: p.Payload.Target, Identity: identity,
	}
	observed, err := v.runner.ObservePreconditions(ctx, call)
	if err != nil {
		return time.Time{}, trigger.ErrUnavailable
	}
	now := v.clock().UTC()
	if observed.ObservedAt.IsZero() || observed.ObservedAt.After(now.Add(time.Second)) ||
		now.Sub(observed.ObservedAt) > 15*time.Second || observed.TargetRevision == "" ||
		observed.SnapshotDigest != call.Target.SnapshotDigest {
		return time.Time{}, run.ErrForbidden
	}
	return observed.ObservedAt.UTC(), nil
}

// desktopAutonomousEvidenceSource resolves the complete production evidence contract from
// the Desktop File graph. Construction requires every dependency; no stub or degraded mode exists.
type desktopAutonomousEvidenceSource struct {
	receipts      desktopAutonomousEvidenceReader
	ingress       *trigger.Ingress
	targets       *desktopAutonomousTargetResolver
	facts         plan.AutonomousFactsResolver
	preconditions interface {
		VerifyAutonomousActionPreconditions(context.Context, plan.Plan, string, string, plan.ActionRef) (time.Time, error)
	}
	rollouts desktopAutonomousRolloutReader
	clock    func() time.Time
}

func newDesktopAutonomousEvidenceSource(receipts desktopAutonomousEvidenceReader, ingress *trigger.Ingress,
	targets *desktopAutonomousTargetResolver, facts plan.AutonomousFactsResolver,
	preconditions interface {
		VerifyAutonomousActionPreconditions(context.Context, plan.Plan, string, string, plan.ActionRef) (time.Time, error)
	}, rollouts desktopAutonomousRolloutReader, clock func() time.Time) (*desktopAutonomousEvidenceSource, error) {
	if receipts == nil || ingress == nil || ingress.Registry == nil || ingress.Inbox == nil ||
		targets == nil || facts == nil || preconditions == nil || rollouts == nil {
		return nil, run.ErrUnavailable
	}
	if clock == nil {
		clock = time.Now
	}
	return &desktopAutonomousEvidenceSource{
		receipts: receipts, ingress: ingress, targets: targets, facts: facts,
		preconditions: preconditions, rollouts: rollouts, clock: clock,
	}, nil
}

// readConsistentDesktopReceiptEvidence joins two independent durable reads. The
// processor verifier reads the receipt again while checking Source, identities and Audit;
// if the Worker completes the handoff between those reads, retry the pair so both sides
// describe the same immutable receipt revision. Any persistent mismatch remains denied.
func readConsistentDesktopReceiptEvidence(ctx context.Context, reader desktopAutonomousEvidenceReader,
	owner run.OwnerScope, receiptID string, committed plan.Plan, runID string, now time.Time) (trigger.Receipt, run.AutonomousProcessingFacts, error) {
	const maxAttempts = 3
	for attempt := 0; attempt < maxAttempts; attempt++ {
		if ctx == nil || ctx.Err() != nil {
			if ctx == nil {
				return trigger.Receipt{}, run.AutonomousProcessingFacts{}, run.ErrForbidden
			}
			return trigger.Receipt{}, run.AutonomousProcessingFacts{}, ctx.Err()
		}
		receipt, err := reader.GetReceiptByID(ctx, owner.OrganizationID, receiptID)
		if err != nil {
			return trigger.Receipt{}, run.AutonomousProcessingFacts{}, err
		}
		facts, err := reader.VerifyProcessing(ctx, owner, receiptID)
		if err != nil {
			return trigger.Receipt{}, run.AutonomousProcessingFacts{}, err
		}
		digest, digestErr := trigger.ReceiptDigest(receipt)
		if digestErr == nil && receipt.ID == receiptID && desktopReceiptHandoffMatches(receipt, committed, runID, now) &&
			facts.Owner.Equal(owner) && facts.ReceiptID == receiptID && facts.ReceiptDigest == digest &&
			facts.FencingEpoch == receipt.FencingEpoch && facts.ReceiptState == string(receipt.State) &&
			facts.ReceiptPlanID == receipt.PlanID && facts.ReceiptPlanDigest == receipt.PlanDigest &&
			facts.ReceiptRunID == receipt.RunID && facts.ReceiptLeaseUntil.Equal(receipt.LeaseUntil) {
			return receipt, facts, nil
		}
		if attempt == maxAttempts-1 {
			return trigger.Receipt{}, run.AutonomousProcessingFacts{}, fmt.Errorf("%w: receipt snapshot differs: %s",
				run.ErrForbidden, desktopReceiptEvidenceMismatch(receipt, facts, owner, receiptID, digest, digestErr))
		}
	}
	return trigger.Receipt{}, run.AutonomousProcessingFacts{}, run.ErrForbidden
}

// desktopReceiptHandoffMatches prevents an otherwise valid receipt from being reused
// for a different committed Plan or Run. It accepts either the live fenced processing
// window (before terminal fields are written) or the exact completed handoff.
func desktopReceiptHandoffMatches(receipt trigger.Receipt, committed plan.Plan, runID string, now time.Time) bool {
	if receipt.ValidateSnapshot() != nil || committed.ID == "" || committed.Digest == "" || runID == "" || now.IsZero() {
		return false
	}
	switch receipt.State {
	case trigger.ReceiptProcessing:
		// The Plan and Run are already durable before the Worker can complete the receipt.
		// The SecurityGate separately binds the Run provenance to this Plan; while the
		// worker owns a live fenced lease, the receipt must not yet claim a handoff.
		return receipt.LeaseUntil.After(now) && receipt.PlanID == "" &&
			receipt.PlanDigest == "" && receipt.RunID == ""
	case trigger.ReceiptCompleted:
		return receipt.LeaseUntil.IsZero() && receipt.PlanID == committed.ID &&
			receipt.PlanDigest == committed.Digest && receipt.RunID == runID
	default:
		return false
	}
}

func (s *desktopAutonomousEvidenceSource) ResolveAutonomousEvidence(ctx context.Context,
	req securitygate.AutonomousEvidenceRequest) (securitygate.AutonomousEvidence, error) {
	deny := func(reason string) (securitygate.AutonomousEvidence, error) {
		return securitygate.AutonomousEvidence{}, fmt.Errorf("%w: autonomous evidence: %s", run.ErrForbidden, reason)
	}
	if s == nil || s.receipts == nil || s.ingress == nil || s.targets == nil || s.facts == nil ||
		s.preconditions == nil || s.rollouts == nil || s.clock == nil || ctx == nil || ctx.Err() != nil ||
		req.Owner.Validate() != nil || req.Plan.Validate() != nil || req.Plan.Payload.Autonomous == nil ||
		req.RunID == "" || req.StepID == "" || req.Action.Validate() != nil ||
		req.Action != req.Plan.Payload.Autonomous.Action || req.ClusterID != req.Plan.Payload.Autonomous.Target.ClusterID {
		return deny("invalid evidence request or unavailable dependency")
	}
	a := *req.Plan.Payload.Autonomous
	if a.Receipt.ID == "" || a.Source.OrganizationID != req.Owner.OrganizationID {
		return deny("receipt provenance is incomplete")
	}
	now := s.clock().UTC().Round(0)
	var err error
	var receipt trigger.Receipt
	var processingFacts run.AutonomousProcessingFacts
	var processing trigger.ProcessingContext
	consistentEvidence := false
	for attempt := 0; attempt < 3; attempt++ {
		receipt, processingFacts, err = readConsistentDesktopReceiptEvidence(
			ctx, s.receipts, req.Owner, a.Receipt.ID, req.Plan, req.RunID, now,
		)
		if err != nil {
			if errors.Is(err, run.ErrForbidden) {
				return deny(err.Error())
			}
			return securitygate.AutonomousEvidence{}, err
		}
		switch {
		case processingFacts.Processor != a.ProcessorPrincipal:
			return deny("processor principal mismatch")
		case !processingFacts.ProcessorAuthorized:
			return deny("processor is not authorized")
		case processingFacts.ReceiptDigest != a.Receipt.Digest:
			return deny("immutable receipt digest mismatch")
		case processingFacts.FencingEpoch < a.Receipt.FencingEpoch:
			return deny("receipt fencing epoch rolled back")
		case processingFacts.FencingEpoch == 0:
			return deny("receipt fencing epoch is missing")
		}
		processing, err = s.ingress.EvidenceContext(ctx, receipt)
		if err != nil {
			return deny("could not resolve verified processing context")
		}
		observedReceipt := processing.Receipt()
		if observedReceipt.SameProcessingSnapshot(receipt) {
			consistentEvidence = true
			break
		}
		// EvidenceContext can observe the Worker completing the handoff after our
		// paired read. Re-read both authorities against that completed snapshot.
		if receipt.State != trigger.ReceiptProcessing || observedReceipt.State != trigger.ReceiptCompleted ||
			!observedReceipt.SameAcceptedSnapshot(receipt) || observedReceipt.FencingEpoch != receipt.FencingEpoch {
			return deny("processing context does not match a consistent receipt snapshot")
		}
	}
	if !consistentEvidence {
		return deny("receipt evidence did not stabilize")
	}
	exact, err := s.targets.ResolveFresh(ctx, processing)
	if err != nil || exact.Validate() != nil || exact.SnapshotRef != req.Plan.Payload.Target.SnapshotRef ||
		desktopAutonomyTarget(exact) != a.Target {
		return deny("target identity, snapshot or ownership mismatch")
	}
	currentFacts, err := s.facts.ResolveAutonomousPlanFacts(ctx, plan.AutonomousFactsRequest{
		Owner: req.Owner, Processing: processing, Processor: a.ProcessorPrincipal, Target: exact,
	})
	if err != nil {
		return deny("current plan facts could not be resolved")
	}
	if differences := desktopAutonomousPlanFactsDiff(req.Plan, currentFacts); len(differences) != 0 {
		return deny("current plan facts differ:\n" + strings.Join(differences, "\n"))
	}
	preconditionsAt, err := s.preconditions.VerifyAutonomousActionPreconditions(ctx, req.Plan, req.RunID, req.StepID, req.Action)
	if err != nil {
		return deny("action preflight failed")
	}
	var rollout *securitygate.RolloutEvidence
	if a.Rollout != nil {
		scope := autonomy.RolloutScope{
			DeploymentID: a.DeploymentID, OrganizationID: req.Owner.OrganizationID, ClusterID: a.Target.ClusterID,
		}
		state, stateErr := s.rollouts.StopState(ctx, scope, a.Rollout.Revision)
		if stateErr != nil || state.Scope != scope || state.RolloutRevision != a.Rollout.Revision {
			return deny("rollout state unavailable or revision mismatch")
		}
		rollout = &securitygate.RolloutEvidence{RolloutProvenance: *a.Rollout, Stopped: state.Stopped}
	}
	if err := ctx.Err(); err != nil {
		return securitygate.AutonomousEvidence{}, err
	}
	var timeWindow *plan.TimeWindowProvenance
	if a.TimeWindow != nil {
		copy := *a.TimeWindow
		timeWindow = &copy
	}
	identity, ok := desktopAutonomousIdentityForCluster(req.Plan, a.Target.ClusterID)
	if !ok || identity.Kind == plan.IdentityBindingLocalUser {
		return deny("execution identity binding is missing or local-user based")
	}
	return securitygate.AutonomousEvidence{
		CheckedAt: now, DeploymentID: a.DeploymentID, ClusterOwned: true,
		SourceID: processingFacts.SourceID, SourceType: processingFacts.SourceType,
		SourceEnabled: processingFacts.SourceEnabled, SourceRevision: processingFacts.SourceRevision,
		MappingDigest: processingFacts.MappingDigest, ReceiptID: processingFacts.ReceiptID,
		ReceiptDigest: processingFacts.ReceiptDigest, ReceiptState: processingFacts.ReceiptState,
		ReceiptLeaseUntil: processingFacts.ReceiptLeaseUntil, ReceiptPlanID: processingFacts.ReceiptPlanID,
		ReceiptPlanDigest: processingFacts.ReceiptPlanDigest, ReceiptRunID: processingFacts.ReceiptRunID,
		FencingEpoch: processingFacts.FencingEpoch, Processor: processingFacts.Processor,
		ProcessorAuthorized: processingFacts.ProcessorAuthorized, Target: a.Target, TargetOwned: true,
		PreconditionsCheckedAt: preconditionsAt, Budgets: append([]plan.BudgetProvenance(nil), a.Budgets...),
		TimeWindow: timeWindow, Rollout: rollout, PrincipalRef: identity.PrincipalRef,
		PrincipalRevision: identity.PrincipalRevision, CredentialBindingRef: identity.CredentialBindingRef,
		CredentialBindingRevision: identity.CredentialBindingRevision,
	}, nil
}

func desktopReceiptEvidenceMismatch(receipt trigger.Receipt, facts run.AutonomousProcessingFacts,
	owner run.OwnerScope, receiptID, digest string, digestErr error) string {
	var differences []string
	add := func(field string, expected, actual any) {
		if !reflect.DeepEqual(expected, actual) {
			differences = append(differences, fmt.Sprintf("%s: expected=%#v actual=%#v", field, expected, actual))
		}
	}
	add("receipt.id", receiptID, receipt.ID)
	add("receipt.digest", digest, facts.ReceiptDigest)
	if digestErr != nil {
		differences = append(differences, "receipt.digest_error: "+digestErr.Error())
	}
	add("owner", owner, facts.Owner)
	add("receipt_id", receiptID, facts.ReceiptID)
	add("fencing_epoch", receipt.FencingEpoch, facts.FencingEpoch)
	add("state", string(receipt.State), facts.ReceiptState)
	add("plan_id", receipt.PlanID, facts.ReceiptPlanID)
	add("plan_digest", receipt.PlanDigest, facts.ReceiptPlanDigest)
	add("run_id", receipt.RunID, facts.ReceiptRunID)
	add("lease_until", receipt.LeaseUntil, facts.ReceiptLeaseUntil)
	if len(differences) == 0 {
		differences = append(differences, "receipt handoff state or snapshot validation differs")
	}
	return strings.Join(differences, "; ")
}

func desktopAutonomousPlanFactsDiff(committed plan.Plan, current plan.AutonomousPlanFacts) []string {
	var differences []string
	add := func(field string, expected, actual any) {
		if !reflect.DeepEqual(expected, actual) {
			differences = append(differences, fmt.Sprintf("%s: committed=%#v current=%#v", field, expected, actual))
		}
	}
	if current.Autonomous == nil || committed.Payload.Autonomous == nil {
		return []string{"autonomous provenance: missing on one side"}
	}
	add("owner", committed.Owner, current.Owner)
	add("target_binding", committed.Payload.Target, current.TrustedPlanFacts.Target)
	add("identities", committed.Payload.Identities, current.Identities)
	if !sameDesktopPolicyDecision(committed.Payload.Policy, current.Policy) {
		differences = append(differences, "policy decision differs after canonical nil/empty normalization")
	}
	add("approvals", committed.Payload.Approvals, current.Approvals)
	add("provenance.initiator", committed.Payload.Provenance.Initiator, current.Provenance.Initiator)
	add("provenance.trigger_kind", committed.Payload.Provenance.TriggerKind, current.Provenance.TriggerKind)
	add("provenance.trigger_ref", committed.Payload.Provenance.TriggerRef, current.Provenance.TriggerRef)
	add("operation", committed.Payload.Operation.Operation, current.Operation)
	add("action_input_digests", desktopActionInputDigests(committed.Payload.Operation.Actions),
		desktopActionInputDigests(current.Inputs))
	add("resolved_target", committed.Payload.Autonomous.Target, desktopAutonomyTarget(current.Target))
	add("autonomous_source", committed.Payload.Autonomous.Source, current.Autonomous.Source)
	add("autonomous_trigger", committed.Payload.Autonomous.Trigger, current.Autonomous.Trigger)
	add("autonomous_processor", committed.Payload.Autonomous.ProcessorPrincipal, current.Autonomous.ProcessorPrincipal)
	add("autonomous_deployment", committed.Payload.Autonomous.DeploymentID, current.Autonomous.DeploymentID)
	add("autonomous_action", committed.Payload.Autonomous.Action, current.Autonomous.Action)
	add("autonomous_action_input_digest", committed.Payload.Autonomous.ActionInputDigest, current.Autonomous.ActionInputDigest)
	add("autonomous_budgets", committed.Payload.Autonomous.Budgets, current.Autonomous.Budgets)
	add("autonomous_time_window", committed.Payload.Autonomous.TimeWindow, current.Autonomous.TimeWindow)
	add("autonomous_rollout", committed.Payload.Autonomous.Rollout, current.Autonomous.Rollout)
	currentProvenance := *current.Autonomous
	committedProvenance := *committed.Payload.Autonomous
	currentProvenance.Receipt.FencingEpoch = committedProvenance.Receipt.FencingEpoch
	currentProvenance.Receipt.State = committedProvenance.Receipt.State
	add("autonomous_provenance", committedProvenance, currentProvenance)
	add("revisions", desktopRevisionItems(committed.Payload.Revisions), desktopRevisionItems(current.Revisions))
	if committed.Payload.Revisions.FenceDomain != current.Revisions.FenceDomain {
		add("revision_fence_domain", committed.Payload.Revisions.FenceDomain, current.Revisions.FenceDomain)
	}
	return differences
}

func desktopActionInputDigests(inputs []plan.ActionInput) []string {
	out := make([]string, len(inputs))
	for i := range inputs {
		out[i] = inputs[i].InputDigest
	}
	return out
}

func desktopRevisionItems(vector plan.RevisionVector) []string {
	out := make([]string, 0, len(vector.Items))
	for _, item := range vector.Items {
		out = append(out, fmt.Sprintf("%s[%s]=%d", item.Domain, item.Ref, item.Value))
	}
	return out
}

func sameDesktopPolicyDecision(current, committed plan.PolicyDecision) bool {
	currentCanonical, currentErr := canonicalDesktopPolicyDecision(current)
	committedCanonical, committedErr := canonicalDesktopPolicyDecision(committed)
	return currentErr == nil && committedErr == nil && reflect.DeepEqual(currentCanonical, committedCanonical)
}

func canonicalDesktopPolicyDecision(decision plan.PolicyDecision) (plan.PolicyDecision, error) {
	encoded, err := json.Marshal(decision)
	if err != nil {
		return plan.PolicyDecision{}, err
	}
	var canonical plan.PolicyDecision
	if err := json.Unmarshal(encoded, &canonical); err != nil {
		return plan.PolicyDecision{}, err
	}
	normalizeDesktopNilSlices(reflect.ValueOf(&canonical).Elem())
	return canonical, nil
}

// normalizeDesktopNilSlices removes serialization-only nil-versus-empty slice differences
// throughout the policy graph, including nested EffectiveConstraints and ActionDecisions.
func normalizeDesktopNilSlices(value reflect.Value) {
	if !value.IsValid() {
		return
	}
	switch value.Kind() {
	case reflect.Pointer:
		if !value.IsNil() {
			normalizeDesktopNilSlices(value.Elem())
		}
	case reflect.Interface:
		if !value.IsNil() {
			normalizeDesktopNilSlices(value.Elem())
		}
	case reflect.Struct:
		for i := 0; i < value.NumField(); i++ {
			if value.Field(i).CanSet() {
				normalizeDesktopNilSlices(value.Field(i))
			}
		}
	case reflect.Slice:
		if value.IsNil() && value.CanSet() {
			value.Set(reflect.MakeSlice(value.Type(), 0, 0))
		}
		for i := 0; i < value.Len(); i++ {
			normalizeDesktopNilSlices(value.Index(i))
		}
	case reflect.Array:
		for i := 0; i < value.Len(); i++ {
			normalizeDesktopNilSlices(value.Index(i))
		}
	}
}

func sameCurrentDesktopAutonomousPlanFacts(committed plan.Plan, current plan.AutonomousPlanFacts) bool {
	return desktopAutonomousPlanFactsMismatch(committed, current) == ""
}

func desktopAutonomousPlanFactsMismatch(committed plan.Plan, current plan.AutonomousPlanFacts) string {
	if current.Autonomous == nil || committed.Payload.Autonomous == nil {
		return "autonomous provenance is missing"
	}
	switch {
	case !current.Owner.Equal(committed.Owner):
		return "owner changed"
	case !reflect.DeepEqual(current.TrustedPlanFacts.Target, committed.Payload.Target):
		return "target binding changed"
	case !reflect.DeepEqual(current.Identities, committed.Payload.Identities):
		return "execution identity changed"
	case !sameDesktopAutonomousRevisionVector(current.Revisions, committed.Payload.Revisions):
		return "security revision vector changed"
	case !sameDesktopPolicyDecision(current.Policy, committed.Payload.Policy):
		return "policy decision changed"
	case !reflect.DeepEqual(current.Approvals, committed.Payload.Approvals):
		return "approval requirements changed"
	case current.Provenance.Initiator != committed.Payload.Provenance.Initiator:
		return "initiator changed"
	case current.Provenance.TriggerKind != committed.Payload.Provenance.TriggerKind:
		return "trigger kind changed"
	case current.Provenance.TriggerRef != committed.Payload.Provenance.TriggerRef:
		return "trigger reference changed"
	case current.Operation != committed.Payload.Operation.Operation:
		return "operation changed"
	case !reflect.DeepEqual(current.Inputs, committed.Payload.Operation.Actions):
		return "action inputs changed"
	case current.Target.Validate() != nil || desktopAutonomyTarget(current.Target) != committed.Payload.Autonomous.Target:
		return "resolved target changed"
	}
	currentProvenance := *current.Autonomous
	committedEpoch := committed.Payload.Autonomous.Receipt.FencingEpoch
	if committedEpoch == 0 || currentProvenance.Receipt.FencingEpoch < committedEpoch {
		return "receipt fencing epoch rolled back"
	}
	// Receipt leases may be reclaimed after a crash. The Plan remains immutable and
	// retains its original epoch; current evidence may advance monotonically, never roll back.
	currentProvenance.Receipt.FencingEpoch = committedEpoch
	currentProvenance.Receipt.State = committed.Payload.Autonomous.Receipt.State
	if !reflect.DeepEqual(currentProvenance, *committed.Payload.Autonomous) {
		return "autonomous provenance changed"
	}
	return ""
}

// sameDesktopAutonomousRevisionVector compares the durable security facts while treating
// the shared fence as snapshot metadata. The fence is required and domain-bound, but its
// revision advances on unrelated File-graph writes after Plan commit. Every item remains exact.
func sameDesktopAutonomousRevisionVector(current, committed plan.RevisionVector) bool {
	if current.Validate() != nil || committed.Validate() != nil ||
		current.FenceDomain != committed.FenceDomain ||
		current.FenceRevision == 0 || committed.FenceRevision == 0 {
		return false
	}
	return reflect.DeepEqual(current.Items, committed.Items)
}

func desktopAutonomyTarget(target trigger.ExactTarget) autonomy.TargetRef {
	return autonomy.TargetRef{
		ClusterID: target.ClusterID, APIGroup: target.APIGroup, APIVersion: target.APIVersion,
		Kind: target.Kind, APIResource: target.Resource, Namespace: target.Namespace, Name: target.Name, UID: target.UID,
	}
}

func desktopAutonomousIdentityForCluster(p plan.Plan, clusterID string) (plan.IdentityBinding, bool) {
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

var _ securitygate.AutonomousEvidenceSource = (*desktopAutonomousEvidenceSource)(nil)

// desktopAutonomousEvidenceReaderAdapter combines the independent File receipt readback
// and processor verifier without weakening either source's contract.
type desktopAutonomousEvidenceReaderAdapter struct {
	receipts interface {
		GetReceiptByID(context.Context, string, string) (trigger.Receipt, error)
	}
	verifier interface {
		VerifyProcessing(context.Context, run.OwnerScope, string) (run.AutonomousProcessingFacts, error)
	}
}

func (r desktopAutonomousEvidenceReaderAdapter) GetReceiptByID(ctx context.Context, organizationID, receiptID string) (trigger.Receipt, error) {
	if r.receipts == nil {
		return trigger.Receipt{}, run.ErrUnavailable
	}
	return r.receipts.GetReceiptByID(ctx, organizationID, receiptID)
}

func (r desktopAutonomousEvidenceReaderAdapter) VerifyProcessing(ctx context.Context, owner run.OwnerScope, receiptID string) (run.AutonomousProcessingFacts, error) {
	if r.verifier == nil {
		return run.AutonomousProcessingFacts{}, run.ErrUnavailable
	}
	return r.verifier.VerifyProcessing(ctx, owner, receiptID)
}

// newDesktopAutonomousEvidence composes only the existing File-backed authorities and the
// production registry's Plan-bound Scale observer. The Engine owns the single typed preflight;
// evidence independently re-observes the target without consuming that one-shot preflight API.
func (a *App) newDesktopAutonomousEvidence(graph *phase3file.Store, recorder audit.CriticalRecorder,
	runner engine.Runner) (securitygate.AutonomousEvidenceSource, error) {
	if a == nil || graph == nil || graph.Triggers == nil || graph.Controls == nil ||
		graph.Identity == nil || recorder == nil || a.store == nil || a.broker == nil ||
		a.k8sMgr == nil || a.planCatalog == nil || a.planGrantEvaluator == nil {
		return nil, run.ErrUnavailable
	}
	processorID, err := desktopTriggerProcessorPrincipalID()
	if err != nil {
		return nil, err
	}
	ids, err := a.newDesktopIdentityService(graph, recorder)
	if err != nil {
		return nil, run.ErrUnavailable
	}
	outcomes, ok := recorder.(authorization.OutcomeReader)
	if !ok || outcomes == nil {
		return nil, run.ErrUnavailable
	}
	verifier, err := phase6handoff.NewProcessingVerifier(graph.Triggers, graph.Triggers, ids, outcomes,
		map[string]string{target.LocalOrgID: processorID})
	if err != nil {
		return nil, err
	}
	targets, err := a.newDesktopAutonomousTargetResolver(graph, recorder)
	if err != nil {
		return nil, err
	}
	facts, err := a.newDesktopAutonomousFactsResolver(graph, recorder)
	if err != nil {
		return nil, err
	}
	preconditions, err := newDesktopAutonomousActionPreconditions(runner, time.Now)
	if err != nil {
		return nil, err
	}
	return newDesktopAutonomousEvidenceSource(
		desktopAutonomousEvidenceReaderAdapter{receipts: graph.Triggers, verifier: verifier},
		&trigger.Ingress{Registry: graph.Triggers, Inbox: graph.Triggers},
		targets, facts, preconditions, graph.Controls, time.Now,
	)
}
