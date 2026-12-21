// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package securitygate

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

const (
	defaultEvidenceAge = 15 * time.Second
	maxEvidenceAge     = 30 * time.Second
	// maxEvidenceSkew bounds how far in the future a provider timestamp may be.
	maxEvidenceSkew = 2 * time.Second
)

// AutonomousEvidenceRequest names exactly what the evidence must be about. Nothing in it is taken
// from a trigger payload or any mutable UI state.
type AutonomousEvidenceRequest struct {
	Owner          plan.OwnerScope
	Plan           plan.Plan
	RunID          string
	StepID         string
	Action         plan.ActionRef
	ClusterID      string
	BeforeDispatch bool
}

// AutonomousEvidence is the fresh, authoritative state of every Phase 6 fact outside the Plan. It is
// produced by server composition from the Trigger backend, the control/budget/rollout stores and the
// Kubernetes provider. It must be resolved immediately before it is returned (CheckedAt), because the
// external Kubernetes/RBAC state is not covered by any PostgreSQL fence: the gate enforces a bounded
// evidence age and an exact match against the immutable Plan provenance.
type AutonomousEvidence struct {
	CheckedAt time.Time

	DeploymentID string
	// ClusterOwned is true only if the cluster belongs to this tenant and deployment.
	ClusterOwned bool

	SourceID            string
	SourceType          string
	SourceEnabled       bool
	SourceRevision      uint64
	MappingDigest       string
	ReceiptID           string
	ReceiptDigest       string
	ReceiptState        string
	ReceiptLeaseUntil   time.Time
	ReceiptPlanID       string
	ReceiptPlanDigest   string
	ReceiptRunID        string
	FencingEpoch        uint64
	Processor           plan.PrincipalProvenance
	ProcessorAuthorized bool

	// Target is the server-resolved exact 8-field identity (including UID); TargetOwned is the
	// verified tenant/cluster ownership of that object.
	Target      autonomy.TargetRef
	TargetOwned bool
	// PreconditionsCheckedAt is when the Action-specific preconditions were freshly verified
	// against the resolved target.
	PreconditionsCheckedAt time.Time

	// Budgets are the currently effective rules; they must equal the Plan's exactly.
	Budgets    []plan.BudgetProvenance
	TimeWindow *plan.TimeWindowProvenance
	Rollout    *RolloutEvidence

	// Execution identity and credential binding currently in force for this Action.
	PrincipalRef              string
	PrincipalRevision         uint64
	CredentialBindingRef      string
	CredentialBindingRevision uint64
}

// RolloutEvidence is the current Rollout revision/stage/target and its StopCriteria status.
type RolloutEvidence struct {
	plan.RolloutProvenance
	// Stopped is true once StopCriteria tripped; a stopped rollout never dispatches.
	Stopped bool
}

// AutonomousEvidenceSource resolves AutonomousEvidence. Any error denies.
type AutonomousEvidenceSource interface {
	ResolveAutonomousEvidence(context.Context, AutonomousEvidenceRequest) (AutonomousEvidence, error)
}

// policyAllows is the explicit per-Action decision check for the given mode. A missing,
// no-applicable-policy or partial decision never allows (absence of Policy is Observe/deny).
func policyAllows(policy plan.PolicyDecision, action plan.ActionRef, mode autonomy.Mode) bool {
	if policy.Version != plan.PolicyDecisionVersion || autonomy.Mode(policy.Decision) != mode ||
		!policy.Allowed || !policy.MutatingAllowed || policy.NoApplicablePolicy ||
		policy.Effective == nil || policy.Effective.Mode != mode ||
		policy.Risk > policy.Effective.MaxRisk || len(policy.UnknownInputs) != 0 ||
		!effectiveConstraintsAllowAction(policy.Effective, action, mode) {
		return false
	}
	for _, decision := range policy.ActionDecisions {
		if decision.Action != action {
			continue
		}
		return autonomy.Mode(decision.Decision) == mode && decision.Allowed &&
			decision.MutatingAllowed && decision.Effective != nil &&
			decision.Effective.Mode == mode && decision.Risk <= decision.Effective.MaxRisk &&
			len(decision.UnknownInputs) == 0 && effectiveConstraintsAllowAction(decision.Effective, action, mode)
	}
	return false
}

// checkAutonomousRun binds the Run to the immutable Autonomous Plan: the trigger kind and the
// processing actor come from the Plan, never from the caller.
func checkAutonomousRun(p plan.Plan, run engine.Run) error {
	if p.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous || p.Payload.Autonomous == nil {
		return fmt.Errorf("%w: plan is not autonomous", engine.ErrIntegrity)
	}
	if run.Trigger != p.Payload.Provenance || run.Initiator != p.Payload.Provenance.Initiator || run.RequestedBy != run.Initiator {
		return fmt.Errorf("%w: run provenance differs from the autonomous plan", engine.ErrIntegrity)
	}
	return nil
}

// verifyAutonomousEvidence compares fresh evidence with the immutable Plan provenance. Anything
// unknown, stale, partial or different is a denial.
func verifyAutonomousEvidence(now time.Time, maxAge time.Duration, p plan.Plan, runID string, ev AutonomousEvidence, review *engine.PlanBoundKubernetesRBACReview) error {
	a := *p.Payload.Autonomous
	deny := func(reason string) error { return fmt.Errorf("%w: autonomous evidence: %s", engine.ErrBlocked, reason) }
	fresh := func(at time.Time) bool {
		return !at.IsZero() && !at.After(now.Add(maxEvidenceSkew)) && now.Sub(at) <= maxAge
	}
	if !fresh(ev.CheckedAt) {
		return deny("stale or missing evidence timestamp")
	}
	if ev.DeploymentID != a.DeploymentID || !ev.ClusterOwned {
		return deny("deployment/cluster ownership")
	}
	if !ev.SourceEnabled || ev.SourceID != a.Source.ID || ev.SourceType != a.Source.Type ||
		ev.SourceRevision != a.Source.Revision || ev.MappingDigest != a.Source.MappingDigest {
		return deny("source state or revision")
	}
	if ev.ReceiptID != a.Receipt.ID || ev.ReceiptDigest != a.Receipt.Digest || ev.FencingEpoch < a.Receipt.FencingEpoch {
		return deny("receipt identity or fencing epoch")
	}
	switch ev.ReceiptState {
	case "processing":
		if !ev.ReceiptLeaseUntil.After(now) || ev.ReceiptPlanID != "" || ev.ReceiptPlanDigest != "" || ev.ReceiptRunID != "" {
			return deny("processing receipt lease or handoff")
		}
	case "completed":
		if ev.ReceiptPlanID != p.ID || ev.ReceiptPlanDigest != p.Digest || ev.ReceiptRunID != runID ||
			!ev.ReceiptLeaseUntil.IsZero() {
			return deny("completed receipt handoff")
		}
	default:
		return deny("receipt state")
	}
	if !ev.ProcessorAuthorized || ev.Processor != a.ProcessorPrincipal {
		return deny("processor principal")
	}
	if ev.Target != a.Target || !ev.TargetOwned || !fresh(ev.PreconditionsCheckedAt) {
		return deny("target identity, ownership or preconditions")
	}
	if !sameBudgets(ev.Budgets, a.Budgets) {
		return deny("budget rules")
	}
	if (ev.TimeWindow == nil) != (a.TimeWindow == nil) || (a.TimeWindow != nil && *ev.TimeWindow != *a.TimeWindow) {
		return deny("time window rule")
	}
	if (ev.Rollout == nil) != (a.Rollout == nil) {
		return deny("rollout presence")
	}
	if a.Rollout != nil && (ev.Rollout.RolloutProvenance != *a.Rollout || ev.Rollout.Stopped) {
		return deny("rollout revision, stage, target or stop criteria")
	}
	identity, ok := identityForCluster(p, a.Target.ClusterID)
	if !ok || ev.PrincipalRef != identity.PrincipalRef || ev.PrincipalRevision != identity.PrincipalRevision ||
		ev.CredentialBindingRef != identity.CredentialBindingRef || ev.CredentialBindingRevision != identity.CredentialBindingRevision {
		return deny("execution identity or credential binding")
	}
	if review != nil {
		t := review.Target
		if t.Group != a.Target.APIGroup || t.Version != a.Target.APIVersion || t.Kind != a.Target.Kind ||
			t.Resource != a.Target.APIResource || t.Namespace != a.Target.Namespace || t.Name != a.Target.Name || t.UID != a.Target.UID {
			return deny("RBAC review target differs from the Plan target")
		}
	}
	return nil
}

func identityForCluster(p plan.Plan, clusterID string) (plan.IdentityBinding, bool) {
	for _, identity := range p.Payload.Identities {
		if identity.ClusterID == clusterID && identity.Kind != plan.IdentityBindingLocalUser {
			return identity, true
		}
	}
	return plan.IdentityBinding{}, false
}

func sameBudgets(got, want []plan.BudgetProvenance) bool {
	if len(got) != len(want) {
		return false
	}
	g := append([]plan.BudgetProvenance(nil), got...)
	w := append([]plan.BudgetProvenance(nil), want...)
	less := func(s []plan.BudgetProvenance) func(i, j int) bool {
		return func(i, j int) bool {
			if s[i].RuleID != s[j].RuleID {
				return s[i].RuleID < s[j].RuleID
			}
			return s[i].Dimension < s[j].Dimension
		}
	}
	sort.Slice(g, less(g))
	sort.Slice(w, less(w))
	for i := range g {
		if g[i] != w[i] {
			return false
		}
	}
	return true
}

var errAutonomousUnconfigured = errors.New("autonomous evidence source not configured")
