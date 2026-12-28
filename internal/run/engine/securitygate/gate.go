// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package securitygate is the production engine.SecurityGate (ADR-0047 §2). It revalidates,
// before a pending Step is advanced and again after its audit intent immediately before the
// dispatch boundary, that the committed Plan is still intact and approved, owned by the Run's tenant,
// allowlisted for Phase 4, and that every durable fact it was bound to is still current.
//
// The gate holds no permissive fallback: it never consults a browser session, the logged-in
// initiator or ambient Desktop identity, and it has no "allow" configuration. A missing
// dependency makes New fail (an explicit integration blocker); any failed or unavailable check
// yields no decision.
package securitygate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

const (
	defaultDecisionTTL = 30 * time.Second
	maxDecisionTTL     = time.Minute
)

// FactKind identifies a durable fact kind for revalidation.
type FactKind string

const (
	FactLocalUser          FactKind = "local-user"
	FactLocalUserRBAC      FactKind = "local-user-rbac"
	FactPlan               FactKind = "plan"
	FactPlanBinding        FactKind = "plan-binding"
	FactPlanRevisionFence  FactKind = "plan-revision-fence"
	FactCatalog            FactKind = "catalog"
	FactCluster            FactKind = "cluster"
	FactClusterCredentials FactKind = "cluster-credentials"
	FactAutonomyPolicy     FactKind = "autonomy-policy"
	FactAutonomyProfile    FactKind = "autonomy-profile"
	FactAutonomyBinding    FactKind = "autonomy-binding"
)

// Fact is a durable fact that can be revalidated against the authoritative state.
type Fact interface {
	Kind() FactKind
	Key() string
}

// LocalUserFact represents a local user fact.
type LocalUserFact struct {
	UserID string
}

func (f LocalUserFact) Kind() FactKind { return FactLocalUser }
func (f LocalUserFact) Key() string    { return "local-user/" + f.UserID }

// LocalUserRBACFact represents a local user RBAC digest fact. ExpectedDigest is the digest the
// Plan was bound to; an empty value is never accepted.
type LocalUserRBACFact struct {
	UserID         string
	ExpectedDigest string
}

func (f LocalUserRBACFact) Kind() FactKind { return FactLocalUserRBAC }
func (f LocalUserRBACFact) Key() string {
	return "local-user-rbac/" + f.UserID + "/" + f.ExpectedDigest
}

// PlanFact represents a plan fact.
type PlanFact struct {
	PlanID string
}

func (f PlanFact) Kind() FactKind { return FactPlan }
func (f PlanFact) Key() string    { return "plan/" + f.PlanID }

// PlanBindingFact represents the exact local-user identity binding of one cluster in a Plan
// (ADR-0064): LocalUserID, ClusterID and the credential-store record version. All fields are required.
type PlanBindingFact struct {
	PlanID            string
	LocalUserID       string
	ClusterID         string
	CredentialVersion uint64
}

func (f PlanBindingFact) Kind() FactKind { return FactPlanBinding }
func (f PlanBindingFact) Key() string {
	return "plan-binding/" + f.PlanID + "/" + f.LocalUserID + "/" + f.ClusterID + "/" + strconv.FormatUint(f.CredentialVersion, 10)
}

// PlanRevisionFenceFact represents a plan revision fence fact.
type PlanRevisionFenceFact struct {
	PlanID   string
	Revision uint64
}

func (f PlanRevisionFenceFact) Kind() FactKind { return FactPlanRevisionFence }
func (f PlanRevisionFenceFact) Key() string {
	return "plan-revision-fence/" + f.PlanID + "/" + strconv.FormatUint(f.Revision, 10)
}

// CatalogFact represents a catalog fact.
type CatalogFact struct {
	CatalogVersion string
}

func (f CatalogFact) Kind() FactKind { return FactCatalog }
func (f CatalogFact) Key() string    { return "catalog/" + f.CatalogVersion }

// ClusterFact represents a cluster fact.
type ClusterFact struct {
	ClusterID string
	Revision  uint64
}

func (f ClusterFact) Kind() FactKind { return FactCluster }
func (f ClusterFact) Key() string {
	return "cluster/" + f.ClusterID + "/" + strconv.FormatUint(f.Revision, 10)
}

// ClusterCredentialsFact names one exact user-scoped credential record: the cluster, the local user
// that owns it and its record version. Any other record, however valid, is not evidence.
type ClusterCredentialsFact struct {
	ClusterID         string
	LocalUserID       string
	CredentialVersion uint64
}

func (f ClusterCredentialsFact) Kind() FactKind { return FactClusterCredentials }
func (f ClusterCredentialsFact) Key() string {
	return "cluster-credentials/" + f.ClusterID + "/" + f.LocalUserID + "/" + strconv.FormatUint(f.CredentialVersion, 10)
}

// AutonomyPolicyFact represents an autonomy policy fact.
type AutonomyPolicyFact struct {
	PolicyID string
	Revision uint64
}

func (f AutonomyPolicyFact) Kind() FactKind { return FactAutonomyPolicy }
func (f AutonomyPolicyFact) Key() string {
	return "autonomy-policy/" + f.PolicyID + "/" + strconv.FormatUint(f.Revision, 10)
}

// AutonomyProfileFact represents an autonomy profile fact.
type AutonomyProfileFact struct {
	ProfileID string
	Revision  uint64
}

func (f AutonomyProfileFact) Kind() FactKind { return FactAutonomyProfile }
func (f AutonomyProfileFact) Key() string {
	return "autonomy-profile/" + f.ProfileID + "/" + strconv.FormatUint(f.Revision, 10)
}

// AutonomyBindingFact represents an autonomy binding fact.
type AutonomyBindingFact struct {
	BindingID string
	Revision  uint64
}

func (f AutonomyBindingFact) Kind() FactKind { return FactAutonomyBinding }
func (f AutonomyBindingFact) Key() string {
	return "autonomy-binding/" + f.BindingID + "/" + strconv.FormatUint(f.Revision, 10)
}

// Facts revalidates the durable facts a committed Plan was bound to (revisions of policy,
// profile, bindings, identity, credential binding, grants, delegation, target and catalog).
type Facts interface {
	ValidateExecutionFacts(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error
}

// ScheduledFacts is required for scheduler-requested Runs. It rechecks Schedule ownership
// and the explicit technical identity binding without treating the Plan creator as authority.
type ScheduledFacts interface {
	ValidateScheduledExecutionFacts(ctx context.Context, owner plan.OwnerScope, p plan.Plan, run engine.Run) error
}

// FactsFunc adapts a function to Facts.
type FactsFunc func(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error

func (f FactsFunc) ValidateExecutionFacts(ctx context.Context, o plan.OwnerScope, p plan.Plan) error {
	return f(ctx, o, p)
}

// WebFacts binds the gate to the PostgreSQL revision sources (pgstore.PlanRepository).
func WebFacts(v interface {
	ValidateForExecution(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error
}) (Facts, error) {
	if v == nil {
		return nil, errors.New("run engine security gate: nil Web facts source")
	}
	return FactsFunc(v.ValidateForExecution), nil
}

// DesktopFacts binds the gate to the Desktop/File fence validator, which rechecks the shared
// fence, the local user, its RBAC digest and the catalog version.
func DesktopFacts(v plan.RevisionValidator) (Facts, error) {
	if v == nil {
		return nil, errors.New("run engine security gate: nil Desktop revision validator")
	}
	return FactsFunc(func(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error {
		return v.ValidateRevisionVector(ctx, owner, p.Payload.Revisions)
	}), nil
}

// FactRevalidator performs per-fact validation against durable state.
// It is implemented by the Desktop runtime (internal/app) and the Web runtime (internal/pgstore).
type FactRevalidator interface {
	ValidateForExecution(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error
}

// DesktopFactsWithRevalidator binds the gate to both the fence validator and the per-fact
// revalidator. The fence validator checks the shared fence + local-user binding; the revalidator
// performs full per-fact validation (target-group, credential-user, local-user, local-user-rbac,
// autonomy-*, catalog) against durable state. Both must pass (fail-closed).
func DesktopFactsWithRevalidator(fenceValidator plan.RevisionValidator, revalidator FactRevalidator) (Facts, error) {
	if fenceValidator == nil {
		return nil, errors.New("run engine security gate: nil Desktop fence validator")
	}
	if revalidator == nil {
		return nil, errors.New("run engine security gate: nil Desktop fact revalidator")
	}
	return FactsFunc(func(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error {
		// First: fence validation (shared fence + local-user binding)
		if err := fenceValidator.ValidateRevisionVector(ctx, owner, p.Payload.Revisions); err != nil {
			return fmt.Errorf("fence validation: %w", err)
		}
		// Second: per-fact revalidation against durable state
		if err := revalidator.ValidateForExecution(ctx, owner, p); err != nil {
			return fmt.Errorf("fact revalidation: %w", err)
		}
		return nil
	}), nil
}

// Approvals reads the append-only approval events for a Plan.
type Approvals interface {
	ListApprovals(ctx context.Context, owner plan.OwnerScope, planID string) ([]plan.ApprovalEvent, error)
}

// Allowlist is the Phase 4 execution allowlist (production.Registry).
type Allowlist interface {
	Allowed(plan.ActionRef) bool
}

type Config struct {
	Facts          Facts
	Approvals      Approvals
	Allowlist      Allowlist
	KubernetesRBAC engine.PlanBoundKubernetesRBACReviewer
	Clock          engine.Clock
	DecisionTTL    time.Duration // zero selects 30s; values above one minute are rejected
	// Autonomous is mandatory for Autonomous Plans: without it every Autonomous Plan is blocked.
	// It has no effect on Plans of any other trigger kind.
	Autonomous AutonomousEvidenceSource
	// MaxEvidenceAge bounds the age of external (Kubernetes/provider) evidence. Zero selects 15s;
	// values above 30s are rejected.
	MaxEvidenceAge time.Duration
}

type Gate struct{ c Config }

var _ engine.SecurityGate = (*Gate)(nil)

// New fails if any required production dependency is missing: there is no degraded mode.
func New(c Config) (*Gate, error) {
	switch {
	case c.Facts == nil:
		return nil, errors.New("run engine security gate: missing durable facts validator")
	case c.Approvals == nil:
		return nil, errors.New("run engine security gate: missing approval reader")
	case c.Allowlist == nil:
		return nil, errors.New("run engine security gate: missing execution allowlist")
	case c.Clock == nil:
		return nil, errors.New("run engine security gate: missing clock")
	}
	if c.DecisionTTL == 0 {
		c.DecisionTTL = defaultDecisionTTL
	}
	if c.DecisionTTL < 0 || c.DecisionTTL > maxDecisionTTL {
		return nil, errors.New("run engine security gate: decision TTL out of range")
	}
	if c.MaxEvidenceAge == 0 {
		c.MaxEvidenceAge = defaultEvidenceAge
	}
	if c.MaxEvidenceAge < 0 || c.MaxEvidenceAge > maxEvidenceAge {
		return nil, errors.New("run engine security gate: evidence age out of range")
	}
	return &Gate{c: c}, nil
}

func (g *Gate) Revalidate(ctx context.Context, req engine.SecurityRequest) (decision engine.SecurityDecision, retErr error) {
	autonomousRequest := req.Plan.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous || req.Plan.Payload.Autonomous != nil
	if autonomousRequest {
		defer func() {
			if retErr != nil {
				slog.Warn("Autonomous security revalidation denied",
					"plan", req.Plan.ID, "run", req.Run.ID,
					"before_dispatch", req.BeforeDispatch, "error", retErr)
			}
		}()
	}
	if g == nil || ctx.Err() != nil {
		return engine.SecurityDecision{}, engine.ErrBlocked
	}
	now := g.c.Clock().UTC()
	p, run, step := req.Plan, req.Run, req.Step

	// Plan integrity and exact binding to the Run/Step. Never trust the Run's own copy.
	if err := p.Validate(); err != nil {
		return engine.SecurityDecision{}, fmt.Errorf("%w: plan integrity", engine.ErrIntegrity)
	}
	if p.ID != run.PlanID || p.Digest != run.PlanDigest || run.ID != step.RunID {
		return engine.SecurityDecision{}, fmt.Errorf("%w: run is not bound to this plan", engine.ErrIntegrity)
	}
	if !p.Owner.Equal(run.Owner) || !p.Owner.Equal(step.Owner) {
		return engine.SecurityDecision{}, fmt.Errorf("%w: tenant ownership", engine.ErrIntegrity)
	}
	if !now.Before(p.Payload.Expiry.CommitExpiresAt) {
		return engine.SecurityDecision{}, fmt.Errorf("%w: plan expired", engine.ErrBlocked)
	}

	// Execution permission is independent from catalog membership. The allowlist is checked
	// on every Revalidate call, including the final BeforeDispatch check.
	if step.Action != req.Action.Action || !g.c.Allowlist.Allowed(step.Action) {
		return engine.SecurityDecision{}, engine.ErrUnsafeAction
	}
	scaleAction := plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion}
	isScale := step.Action == scaleAction
	isAutonomous := p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous || p.Payload.Autonomous != nil
	if isAutonomous {
		// Autonomous never falls back to Assisted: it needs its own explicit per-Action decision,
		// a configured evidence source and a Run bound to the immutable Plan.
		if g.c.Autonomous == nil {
			return engine.SecurityDecision{}, fmt.Errorf("%w: %v", engine.ErrBlocked, errAutonomousUnconfigured)
		}
		if err := checkAutonomousRun(p, run); err != nil {
			return engine.SecurityDecision{}, err
		}
		if !policyAllows(p.Payload.Policy, step.Action, autonomy.Autonomous) {
			return engine.SecurityDecision{}, fmt.Errorf("%w: explicit Autonomous policy decision required", engine.ErrBlocked)
		}
	} else if isScale {
		if !assistedMutationPolicyAllows(p.Payload.Policy, step.Action) {
			return engine.SecurityDecision{}, fmt.Errorf("%w: mutating Action requires explicit Assisted policy decision", engine.ErrBlocked)
		}
		if err := engine.ValidateAssistedRun(run, p); err != nil {
			return engine.SecurityDecision{}, fmt.Errorf("%w: explicit Assisted request provenance", engine.ErrBlocked)
		}
	}
	if req.Action.ReadOnly {
		if !req.Action.SideEffectFree || req.Action.RequiresPreflight {
			return engine.SecurityDecision{}, engine.ErrUnsafeAction
		}
	} else if !isScale || req.Action.SideEffectFree || !req.Action.RequiresPreflight {
		return engine.SecurityDecision{}, engine.ErrUnsafeAction
	}

	// Approval is evaluated from append-only events bound to this exact Plan. It is a
	// precondition, never a grant.
	events, err := g.c.Approvals.ListApprovals(ctx, p.Owner, p.ID)
	if err != nil {
		return engine.SecurityDecision{}, fmt.Errorf("%w: approval events unavailable", engine.ErrBlocked)
	}
	summary, err := plan.EffectiveApproval(p, events, now)
	if err != nil {
		return engine.SecurityDecision{}, fmt.Errorf("%w: approval evaluation", engine.ErrBlocked)
	}
	// Distinct human approval is an Assisted-mode precondition for mutating Scale.
	// Autonomous Runs use their own explicit policy decision and evidence chain; their
	// committed Plan intentionally has no Assisted approval quorum.
	if isScale && !isAutonomous {
		if p.Payload.Approvals.Quorum < 1 || !p.Payload.Approvals.RequireApproverDistinctFromInitiator ||
			summary.State != plan.ApprovalApproved {
			return engine.SecurityDecision{}, fmt.Errorf("%w: scale Action requires distinct human approval", engine.ErrBlocked)
		}
	} else if summary.State != plan.ApprovalNotRequired && summary.State != plan.ApprovalApproved {
		return engine.SecurityDecision{}, fmt.Errorf("%w: approval state %s", engine.ErrBlocked, summary.State)
	}

	// Identity, credential binding, grants, delegation and policy/profile/binding revisions.
	var factsErr error
	if run.RequestedBy.Kind == "scheduler" {
		scheduled, ok := g.c.Facts.(ScheduledFacts)
		if !ok || run.CorrelationRef == "" {
			return engine.SecurityDecision{}, fmt.Errorf("%w: scheduled facts unavailable", engine.ErrBlocked)
		}
		factsErr = scheduled.ValidateScheduledExecutionFacts(ctx, p.Owner, p, run)
	} else {
		factsErr = g.c.Facts.ValidateExecutionFacts(ctx, p.Owner, p)
	}
	if factsErr != nil {
		return engine.SecurityDecision{}, fmt.Errorf("%w: durable facts: %v", engine.ErrBlocked, factsErr)
	}
	if ctx.Err() != nil {
		return engine.SecurityDecision{}, engine.ErrBlocked
	}
	var rbacReview *engine.PlanBoundKubernetesRBACReview
	if isScale {
		if g.c.KubernetesRBAC == nil {
			return engine.SecurityDecision{}, engine.ErrPlanBoundRBACUnavailable
		}
		identity, ok := planIdentityForStep(p, step)
		if !ok || identity.Kind == plan.IdentityBindingLocalUser {
			return engine.SecurityDecision{}, engine.ErrBlocked
		}
		reviewRequest := engine.PlanBoundKubernetesRBACRequest{
			Owner: p.Owner, PlanID: p.ID, PlanDigest: p.Digest, Action: step.Action,
			Target: p.Payload.Target, Identity: identity,
		}
		reviewCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		review, reviewErr := g.c.KubernetesRBAC.ReviewPlanBoundKubernetesRBAC(reviewCtx, reviewRequest)
		cancel()
		if reviewErr != nil || engine.ValidatePlanBoundKubernetesRBACReview(reviewRequest, review) != nil {
			return engine.SecurityDecision{}, engine.ErrBlocked
		}
		rbacReview = &review
	}
	if isAutonomous {
		evidenceCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		ev, evErr := g.c.Autonomous.ResolveAutonomousEvidence(evidenceCtx, AutonomousEvidenceRequest{
			Owner: p.Owner, Plan: p, RunID: run.ID, StepID: step.ID, Action: step.Action, ClusterID: step.ClusterID,
			BeforeDispatch: req.BeforeDispatch,
		})
		cancel()
		if evErr != nil {
			return engine.SecurityDecision{}, fmt.Errorf("%w: autonomous evidence unavailable: %v", engine.ErrBlocked, evErr)
		}
		if err := verifyAutonomousEvidence(g.c.Clock().UTC(), g.c.MaxEvidenceAge, p, run.ID, ev, rbacReview); err != nil {
			return engine.SecurityDecision{}, err
		}
		if ctx.Err() != nil {
			return engine.SecurityDecision{}, engine.ErrBlocked
		}
	}

	h := sha256.New()
	for _, part := range []string{run.ID, p.Digest, step.ID, step.Action.ID, fmt.Sprint(step.Action.Version), fmt.Sprint(req.BeforeDispatch), now.Format(time.RFC3339Nano)} {
		h.Write([]byte(part))
		h.Write([]byte{0})
	}
	return engine.SecurityDecision{
		Allowed: true, DecisionRef: "dec." + hex.EncodeToString(h.Sum(nil))[:32],
		CheckedAt: now, ExpiresAt: now.Add(g.c.DecisionTTL),
	}, nil
}

func planIdentityForStep(p plan.Plan, step engine.Step) (plan.IdentityBinding, bool) {
	for _, identity := range p.Payload.Identities {
		ref := identity.CredentialBindingRef
		if identity.Kind == plan.IdentityBindingLocalUser {
			ref = identity.LocalUserID
		}
		if identity.ClusterID == step.ClusterID && ref == step.IdentityBindingRef {
			return identity, true
		}
	}
	return plan.IdentityBinding{}, false
}

func assistedMutationPolicyAllows(policy plan.PolicyDecision, action plan.ActionRef) bool {
	return policyAllows(policy, action, autonomy.Assisted)
}

func effectiveConstraintsAllowAction(effective *autonomy.EffectiveConstraints, action plan.ActionRef, mode autonomy.Mode) bool {
	if effective == nil || effective.Mode != mode {
		return false
	}
	if len(effective.AllowedActions) > 0 {
		allowed := false
		for _, candidate := range effective.AllowedActions {
			if candidate.ID == action.ID && candidate.Version == action.Version {
				allowed = true
				break
			}
		}
		if !allowed {
			return false
		}
	}
	for _, denied := range effective.DeniedActions {
		if denied.ID == action.ID && denied.Version == action.Version {
			return false
		}
	}
	return true
}
