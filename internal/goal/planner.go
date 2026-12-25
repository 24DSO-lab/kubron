// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package goal

import (
	"context"
	"encoding/json"
	"math"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/target"
)

// ProfileSource must be supplied by trusted deployment composition. There is
// no default profile. A source must reject revoked or inapplicable profiles.
type ProfileSource interface {
	ResolveValidatedProfile(context.Context, plan.OwnerScope) (CapacityProfile, error)
}

// SnapshotReader and Facts use the existing Target and Plan domain boundaries.
type SnapshotReader interface {
	GetSnapshot(context.Context, target.Actor, string) (target.TargetSnapshot, error)
}

// ScaleObserver is a trusted, read-only backend observation source. It must
// independently authorize access and bind its observation to the exact snapshot
// and selected execution identity. It must never invoke an Action adapter.
type ScaleObserver interface {
	ObserveScale(context.Context, plan.OwnerScope, plan.ActorRef, string, string) (ScaleObservation, error)
}

type Planner struct {
	Catalog        *actioncatalog.Catalog
	Profiles       ProfileSource
	Snapshots      SnapshotReader
	Observer       ScaleObserver
	Facts          plan.TrustedPlanFactsResolver
	Access         plan.Authorizer
	BackendVersion string
	Clock          func() time.Time
}

func (p *Planner) now() time.Time {
	if p.Clock != nil {
		return p.Clock().UTC()
	}
	return time.Now().UTC()
}

func validateInput(g GoalInput) error {
	if !validID(g.ID) || g.Owner.Validate() != nil || !validID(g.SnapshotRef) ||
		!validLimits(g.Budget, false) || g.Budget[PlannerMillis] == 0 ||
		g.Budget[DeadlineMillis] == 0 || g.Constraints.MaxRisk > 100 {
		return reject("goal_schema")
	}
	if g.Mode != Observe && g.Mode != Assisted {
		return reject("mode_unsupported")
	}
	if g.Outcome.Kind != "deployment.replicas" {
		return unsupported("outcome_unsupported")
	}
	if g.Outcome.Replicas < 1 {
		return reject("replicas_invalid")
	}
	// This planner supports exactly one object, one criterion and one Action.
	// These are supported shapes, not platform capacity defaults.
	if len(g.Criteria) != 1 || len(g.Constraints.AllowedOperations) != 1 ||
		len(g.Constraints.AllowedActions) != 1 {
		return unsupported("goal_shape_unsupported")
	}
	c := g.Criteria[0]
	if !validID(c.ID) || !c.Required || c.SnapshotRef != g.SnapshotRef ||
		c.MaxAgeMillis == 0 || c.TimeoutMillis == 0 || c.TimeoutMillis > g.Budget[DeadlineMillis] ||
		!validID(c.Postcondition.ID) || c.Postcondition.Version == 0 {
		return reject("criterion_invalid")
	}
	for _, e := range g.Evidence {
		if !validID(e.SourceRef) || !validDigest(e.Digest) {
			return reject("evidence_reference_invalid")
		}
	}
	return nil
}

func securityDigest(f plan.TrustedPlanFacts) (string, error) {
	return digest(struct {
		Owner      plan.OwnerScope
		Target     plan.TargetBinding
		Identities []plan.IdentityBinding
		Revisions  plan.RevisionVector
		Policy     plan.PolicyDecision
		Approvals  plan.ApprovalRequirements
	}{f.Owner, f.Target, f.Identities, f.Revisions, f.Policy, f.Approvals})
}

func snapshotDigest(s target.TargetSnapshot) (string, error) { return digest(s.Canonical()) }

// Propose constructs the only supported decomposition from the declarative
// outcome. An optional candidate is untrusted and must match the reconstruction.
func (p *Planner) Propose(ctx context.Context, actor plan.ActorRef, g GoalInput, principal string, candidate *Candidate) (Proposal, error) {
	if err := validateInput(g); err != nil {
		return Proposal{}, err
	}
	if g.Budget[PlannerMillis] > math.MaxInt64/uint64(time.Millisecond) || !validID(principal) {
		return Proposal{}, reject("planner_request_invalid")
	}
	ctx, cancelGoal := context.WithTimeout(ctx, time.Duration(g.Budget[PlannerMillis])*time.Millisecond)
	defer cancelGoal()
	if p == nil || p.Catalog == nil || p.Catalog.IsHistorical() || p.Access == nil ||
		p.Snapshots == nil || p.Facts == nil {
		return Proposal{}, dependency("planner_dependencies_unavailable")
	}
	if p.Profiles == nil {
		return Proposal{}, dependency("capacity_profile_unavailable")
	}
	if p.Observer == nil {
		return Proposal{}, dependency("scale_observation_unavailable")
	}
	if actor.Validate() != nil || actor.Kind != "user" {
		return Proposal{}, reject("actor_invalid")
	}
	owner, err := p.Access.ResolveOwnerAndAuthorizePlan(ctx, actor, g.Owner, plan.ActionDraftCreate)
	if err != nil || owner != g.Owner {
		return Proposal{}, reject("owner_denied")
	}
	start := p.now()
	profile, err := p.Profiles.ResolveValidatedProfile(ctx, owner)
	if err != nil {
		return Proposal{}, dependency("capacity_profile_unavailable")
	}
	limits, err := profile.limits(owner, p.BackendVersion, start)
	if err != nil {
		return Proposal{}, err
	}
	for _, d := range dimensions {
		if g.Budget[d] < limits[d] {
			limits[d] = g.Budget[d]
		}
	}
	if limits[PlannerMillis] == 0 || limits[PlannerMillis] > math.MaxInt64/uint64(time.Millisecond) {
		return Proposal{}, reject("planner_budget_invalid")
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(limits[PlannerMillis])*time.Millisecond)
	defer cancel()
	if g.Mode != Assisted {
		return Proposal{}, unsupported("observe_mutation_forbidden")
	}
	opRef := plan.OperationRef{ID: ScaleAction, Version: 1}
	actRef := plan.ActionRef{ID: ScaleAction, Version: 1}
	if g.Constraints.AllowedOperations[0] != opRef || g.Constraints.AllowedActions[0] != actRef {
		return Proposal{}, unsupported("operation_action_unsupported")
	}
	op, err := p.Catalog.Operation(actioncatalog.Ref{ID: opRef.ID, Version: opRef.Version})
	if err != nil || len(op.ActionRefs) != 1 || op.ActionRefs[0] != (actioncatalog.Ref{ID: actRef.ID, Version: actRef.Version}) {
		return Proposal{}, unsupported("operation_catalog_mismatch")
	}
	def, err := p.Catalog.Action(op.ActionRefs[0])
	if err != nil {
		return Proposal{}, unsupported("action_missing")
	}
	facts, err := p.Catalog.ActionFacts(opRefToCatalog(opRef), op.ActionRefs[0])
	if err != nil || !plan.Phase5AssistedWriteEligible(opRef, actRef, facts) {
		return Proposal{}, unsupported("action_contract_unsupported")
	}
	criterion := g.Criteria[0]
	if criterion.Postcondition != (actioncatalog.ContractRef{ID: ScalePostcondition, Version: 1}) ||
		len(def.Postconditions) != 1 || def.Postconditions[0] != criterion.Postcondition ||
		def.Verification == nil {
		return Proposal{}, unsupported("criterion_unreachable")
	}
	// Unknown catalog costs cannot be inferred from budgets or candidate values.
	if op.CostUnits == 0 || def.CostUnits == 0 || math.MaxUint64-op.CostUnits < def.CostUnits {
		return Proposal{}, dependency("catalog_cost_unavailable")
	}
	cost := op.CostUnits + def.CostUnits
	if cost > limits[Cost] {
		return Proposal{}, reject("cost_exceeded")
	}
	if def.Risk.Score > g.Constraints.MaxRisk {
		return Proposal{}, reject("risk_exceeded")
	}
	if def.Budget == nil || uint64(def.Budget.TimeoutMillis) > limits[DeadlineMillis] ||
		criterion.TimeoutMillis > limits[DeadlineMillis] {
		return Proposal{}, reject("action_deadline_exceeded")
	}
	// Single-cluster Plan. No Parent/Child Runs are proposed by this task.
	counts := Limits{Clusters: 1, Targets: 1, Operations: 1, Actions: 1, Steps: 1, Depth: 1, ConcurrentSteps: 1, Cost: cost}
	for d, n := range counts {
		if n > limits[d] {
			return Proposal{}, reject("capacity_exceeded")
		}
	}
	snap, err := p.Snapshots.GetSnapshot(ctx, target.Actor{Kind: target.ActorUser, ID: actor.ID}, g.SnapshotRef)
	if err != nil || snap.Validate() != nil || snap.ID != g.SnapshotRef || len(snap.Targets) != 1 || len(snap.Coverage) != 1 {
		return Proposal{}, reject("snapshot_unavailable")
	}
	if !sameOwner(owner, snap.Owner) {
		return Proposal{}, reject("snapshot_owner_mismatch")
	}
	t := snap.Targets[0]
	id := t.Identity
	if id.Group != "apps" || id.Version != "v1" || id.Kind != "Deployment" ||
		id.Resource != "deployments" || id.Namespace == "" || id.UID == "" {
		return Proposal{}, unsupported("target_kind_unsupported")
	}
	teams := uint64(0)
	for _, o := range snap.Owners {
		if o.Owner.Kind == target.OwnerTeam {
			teams = 1
		}
	}
	if teams > limits[Teams] {
		return Proposal{}, reject("capacity_exceeded")
	}
	counts[Teams], counts[Parents], counts[Children], counts[ConcurrentChildren] = teams, 0, 0, 0
	sd, err := snapshotDigest(snap)
	if err != nil {
		return Proposal{}, dependency("snapshot_digest_unavailable")
	}
	obs, err := p.Observer.ObserveScale(ctx, owner, actor, principal, snap.ID)
	if err != nil {
		return Proposal{}, dependency("scale_observation_unavailable")
	}
	now := p.now()
	// The existing Scale preflight contract limits observation age to 30s.
	maxAge := scaleObservationMaxAge
	if criterion.MaxAgeMillis < uint64(maxAge/time.Millisecond) {
		maxAge = time.Duration(criterion.MaxAgeMillis) * time.Millisecond
	}
	if obs.SnapshotRef != snap.ID || obs.SnapshotDigest != sd || obs.Target != id ||
		obs.ResourceVersion == "" || obs.ResourceVersion != t.ResourceVersion ||
		obs.Deleting || !obs.HPAListComplete || obs.MatchingHPA || obs.Replicas < 1 ||
		obs.ObservedAt.IsZero() || obs.ObservedAt.After(now) || now.Sub(obs.ObservedAt) > maxAge ||
		!validID(obs.SourceRef) || !validID(obs.SourceVersion) {
		return Proposal{}, reject("scale_precondition_unproven")
	}
	if obs.Replicas == g.Outcome.Replicas {
		return Proposal{}, unsupported("already_satisfied")
	}
	raw := map[string]any{"expectedReplicas": obs.Replicas, "replicas": g.Outcome.Replicas}
	normalized, err := p.Catalog.ValidateInput(op.ActionRefs[0], raw)
	if err != nil {
		return Proposal{}, reject("typed_input_invalid")
	}
	b, err := json.Marshal(normalized)
	if err != nil {
		return Proposal{}, reject("typed_input_invalid")
	}
	_, inputDigest, err := actioncatalog.NormalizeAndDigest(def.InputSchema, raw)
	if err != nil {
		return Proposal{}, reject("typed_input_invalid")
	}
	operation := plan.OperationPayload{Operation: opRef, Actions: []plan.ActionInput{{
		Action: actRef, SchemaVersion: def.InputSchema.Version, CanonicalInputs: b, InputDigest: inputDigest,
	}}}
	if err := plan.ValidateActionInputContract(p.Catalog, opRef, operation.Actions[0], id); err != nil {
		return Proposal{}, reject("typed_input_invalid")
	}
	version, err := p.Catalog.Version()
	if err != nil {
		return Proposal{}, dependency("catalog_unavailable")
	}
	built := Candidate{CatalogVersion: version, Operation: operation, SnapshotRef: snap.ID, SnapshotDigest: sd,
		Wave: 1, CriterionID: criterion.ID, Postcondition: criterion.Postcondition}
	if candidate != nil {
		a, e1 := digest(*candidate)
		b, e2 := digest(built)
		if e1 != nil || e2 != nil || a != b {
			return Proposal{}, reject("candidate_mismatch")
		}
	}
	f, err := p.Facts.ResolvePlanFacts(ctx, owner, actor, plan.TargetSelection{SnapshotRef: snap.ID, PrincipalRef: principal}, operation)
	if err != nil || f.Owner != owner || f.Provenance.Initiator != actor || f.Target.SnapshotRef != snap.ID ||
		f.Target.SnapshotDigest != sd || f.Target.TargetGroupID != snap.GroupID ||
		f.Target.TargetGroupRevision != snap.GroupRevision || !f.Policy.Allowed || !f.Policy.MutatingAllowed ||
		f.Policy.Validate() != nil || f.Policy.Version != plan.PolicyDecisionVersion ||
		f.Policy.Decision != string(autonomy.Assisted) || f.Policy.Effective == nil ||
		f.Policy.Effective.MaxRisk < def.Risk.Score || len(f.Policy.UnknownInputs) != 0 ||
		len(f.Policy.Effective.Budgets) != 0 || len(f.Policy.Effective.BudgetRules) != 0 ||
		len(f.Policy.ActionDecisions) != 1 || f.Policy.ActionDecisions[0].Action != actRef ||
		!f.Policy.ActionDecisions[0].Allowed || !f.Policy.ActionDecisions[0].MutatingAllowed ||
		len(f.Policy.ActionDecisions[0].UnknownInputs) != 0 ||
		f.Target.Validate() != nil || f.Revisions.Validate() != nil || f.Approvals.Validate() != nil ||
		f.Provenance.Validate() != nil || f.Expiry.Validate() != nil || !f.Expiry.CommitExpiresAt.After(now) ||
		len(f.Identities) != 1 || f.Identities[0].Validate() != nil ||
		f.Identities[0].ClusterID != id.ClusterID || f.Identities[0].PrincipalRef != principal ||
		f.Identities[0].Kind != plan.IdentityBindingTechnical || f.Identities[0].CredentialVersion == 0 {
		return Proposal{}, reject("plan_security_facts_denied")
	}
	security, err := securityDigest(f)
	if err != nil {
		return Proposal{}, dependency("security_digest_unavailable")
	}
	inDigest, err := digest(g)
	if err != nil {
		return Proposal{}, reject("goal_schema")
	}
	if ctx.Err() != nil || p.now().Sub(start) > time.Duration(limits[PlannerMillis])*time.Millisecond {
		return Proposal{}, dependency("planner_timeout")
	}
	profileDigest, err := digest(profile)
	if err != nil {
		return Proposal{}, dependency("capacity_digest_unavailable")
	}
	observationDigest, err := digest(obs)
	if err != nil {
		return Proposal{}, dependency("observation_digest_unavailable")
	}
	return Proposal{Candidate: built, PlannerVersion: PlannerVersion, InputDigest: inDigest, Observation: obs,
		ProfileID: profile.ID, ProfileVersion: profile.Version, ProfileValidationRef: profile.ValidationRef,
		ProfileDigest: profileDigest, ObservationDigest: observationDigest, EffectiveLimits: limits, InvocationCounts: counts,
		Risk: def.Risk, ActionTimeoutMillis: def.Budget.TimeoutMillis, CostUnits: cost,
		ReasonCode: "deployment_scale_matches_criterion", SecurityDigest: security}, nil
}

func opRefToCatalog(o plan.OperationRef) actioncatalog.Ref {
	return actioncatalog.Ref{ID: o.ID, Version: o.Version}
}

func sameOwner(a plan.OwnerScope, b target.OwnerScope) bool {
	return string(a.Kind) == string(b.Kind) && a.OrganizationID == b.OrgID && a.TeamID == b.TeamID
}
