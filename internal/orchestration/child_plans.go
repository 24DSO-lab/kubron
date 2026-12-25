// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/target"
)

// ChildTargets reads snapshots through the authenticated actor's visibility boundary.
type ChildTargets interface {
	GetSnapshot(context.Context, target.Actor, string) (target.TargetSnapshot, error)
}

type ChildFactValidator interface {
	ValidateForExecution(context.Context, plan.OwnerScope, plan.Plan) error
}

type ChildIdentities interface {
	ResolvePlanIdentity(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error)
}

// CommittedChildPlans uses the existing Plan commit idempotency index. Prepare each
// slot through the ordinary Plan service using its ChildIdempotencyKey as commit key.
// Approval remains a separate, ordinary Plan approval operation.
type CommittedChildPlans struct {
	Commits    plan.CommitRepository
	Targets    ChildTargets
	Owners     target.OwnershipResolver
	Identities ChildIdentities
	Grants     authorization.Evaluator
	Outcomes   authorization.OutcomeReader
	Facts      plan.TrustedPlanFactsResolver
	Validator  ChildFactValidator
}

var _ ChildPlanResolver = (*CommittedChildPlans)(nil)

func (s *CommittedChildPlans) ready() bool {
	return s != nil && s.Commits != nil && s.Targets != nil && s.Owners != nil && s.Identities != nil && s.Grants != nil && s.Outcomes != nil && s.Facts != nil && s.Validator != nil
}

func (s *CommittedChildPlans) ResolveChildPlan(ctx context.Context, req ChildRunRequest) (run.CreateRunCommand, error) {
	if !s.ready() {
		return run.CreateRunCommand{}, ErrInvalid
	}
	key, err := ChildIdempotencyKey(req.ParentOwner, req.ParentID, req.ManifestDigest, req.Slot.ID)
	if err != nil || key != req.IdempotencyKey || req.Slot.Owner.Validate() != nil ||
		req.Slot.Owner.OrganizationID != req.ParentOwner.OrganizationID {
		return run.CreateRunCommand{}, ErrInvalid
	}
	receipt, err := s.Commits.GetCommitByIdempotency(ctx, req.Slot.Owner, string(key))
	if errors.Is(err, plan.ErrNotFound) {
		return run.CreateRunCommand{}, ErrChildPlanNotPrepared
	}
	if err != nil {
		return run.CreateRunCommand{}, err
	}
	p := receipt.Plan
	if err := s.checkScope(ctx, req, p); err != nil {
		return run.CreateRunCommand{}, err
	}
	return run.CreateRunCommand{Owner: p.Owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest),
		Provenance: p.Payload.Provenance, RequestedBy: p.Payload.Provenance.Initiator,
		IdempotencyKey: run.IdempotencyKey(key)}, nil
}

func (s *CommittedChildPlans) checkScope(ctx context.Context, req ChildRunRequest, p plan.Plan) error {
	if !s.ready() {
		return ErrInvalid
	}
	if p.Validate() != nil || p.Owner != req.Slot.Owner || len(p.Payload.Identities) != 1 {
		return run.ErrPlanMismatch
	}
	binding := p.Payload.Identities[0]
	if binding.Kind != plan.IdentityBindingTechnical || binding.CredentialVersion == 0 ||
		binding.ClusterID != req.Slot.ClusterID || binding.PrincipalRef == "" {
		return run.ErrPlanMismatch
	}
	outcome, err := s.Outcomes.GetOutcome(ctx, p.Owner.OrganizationID, p.AuditEventID)
	if err != nil {
		return err
	}
	if outcome.EventID != p.AuditEventID || outcome.Result != audit.CriticalSucceeded {
		return audit.ErrOutcomeUnknown
	}
	actor := p.Payload.Provenance.Initiator
	if actor.Kind != string(identity.ActorUser) {
		return run.ErrPlanMismatch
	}
	snap, err := s.Targets.GetSnapshot(ctx, target.Actor{Kind: target.ActorUser, ID: actor.ID}, p.Payload.Target.SnapshotRef)
	if err != nil {
		return err
	}
	// The currently supported Scale contract requires one object as well as one
	// cluster. The same restriction is enforced by planidentity.Resolver,
	// engine Kubernetes RBAC preflight and scale.Adapter.
	if snap.Validate() != nil || snap.ID != p.Payload.Target.SnapshotRef ||
		snap.GroupID != p.Payload.Target.TargetGroupID || snap.GroupRevision != p.Payload.Target.TargetGroupRevision ||
		len(snap.Coverage) != 1 || len(snap.Owners) != 1 || len(snap.Targets) != 1 ||
		snap.Coverage[0].ClusterID != req.Slot.ClusterID || snap.Owners[0].ClusterID != req.Slot.ClusterID ||
		snap.Targets[0].Identity.ClusterID != req.Slot.ClusterID ||
		(req.Slot.Target != nil && !matchesTarget(req.Slot, snap.Targets[0].Identity)) {
		return run.ErrPlanMismatch
	}
	if snap.Owner.OrgID != p.Owner.OrganizationID ||
		(p.Owner.Kind == plan.OwnerTeam && (snap.Owner.Kind != target.OwnerTeam || snap.Owner.TeamID != p.Owner.TeamID)) ||
		(p.Owner.Kind == plan.OwnerOrganization && snap.Owner.Kind != target.OwnerOrganization) {
		return run.ErrPlanMismatch
	}
	raw, err := json.Marshal(snap.Canonical())
	if err != nil || plan.Digest(raw) != p.Payload.Target.SnapshotDigest {
		return run.ErrPlanMismatch
	}
	return nil
}

// ValidateChildPlan is called immediately before creation. Recovery can still find
// an already created Run after a grant, credential or policy has changed.
func (s *CommittedChildPlans) ValidateChildPlan(ctx context.Context, req ChildRunRequest, cmd run.CreateRunCommand) error {
	if !s.ready() {
		return ErrInvalid
	}
	receipt, err := s.Commits.GetCommitByIdempotency(ctx, req.Slot.Owner, string(req.IdempotencyKey))
	if err != nil {
		return err
	}
	p := receipt.Plan
	if err := s.checkScope(ctx, req, p); err != nil {
		return err
	}
	if p.ID != cmd.PlanID || run.Digest(p.Digest) != cmd.PlanDigest {
		return run.ErrPlanMismatch
	}
	if err := s.validateBindings(ctx, req, p.Owner, p.Payload); err != nil {
		return err
	}
	return s.Validator.ValidateForExecution(ctx, p.Owner, p)
}

// validatePrepared applies the same live checks to a newly committed Plan and
// an idempotent preparation replay. It never updates the committed Plan.
func (s *CommittedChildPlans) validatePrepared(ctx context.Context, req ChildRunRequest, p plan.Plan) error {
	if err := s.checkScope(ctx, req, p); err != nil {
		return err
	}
	if err := s.validatePayload(ctx, req, p.Owner, p.Payload); err != nil {
		return err
	}
	return s.Validator.ValidateForExecution(ctx, p.Owner, p)
}

func (s *CommittedChildPlans) validatePayload(ctx context.Context, req ChildRunRequest, owner plan.OwnerScope, payload plan.Payload) error {
	if err := s.validateBindings(ctx, req, owner, payload); err != nil {
		return err
	}
	binding := payload.Identities[0]
	facts, err := s.Facts.ResolvePlanFacts(ctx, owner, payload.Provenance.Initiator,
		plan.TargetSelection{SnapshotRef: payload.Target.SnapshotRef, PrincipalRef: binding.PrincipalRef}, payload.Operation)
	if err != nil {
		return err
	}
	oldPolicy, e1 := plan.PolicyDecisionDigest(payload.Policy)
	newPolicy, e2 := plan.PolicyDecisionDigest(facts.Policy)
	if e1 != nil || e2 != nil || oldPolicy != newPolicy || facts.Owner != owner ||
		facts.Target != payload.Target || !reflect.DeepEqual(facts.Identities, payload.Identities) ||
		!sameChildRevisions(facts.Revisions, payload.Revisions) || !reflect.DeepEqual(facts.Approvals, payload.Approvals) {
		return run.ErrPlanMismatch
	}
	return nil
}

// Plan persistence canonicalizes revision order. Compare the validated vector
// as a set of domain/ref pairs while retaining the fence and every value.
func sameChildRevisions(a, b plan.RevisionVector) bool {
	if a.Validate() != nil || b.Validate() != nil || a.FenceDomain != b.FenceDomain ||
		a.FenceRevision != b.FenceRevision || len(a.Items) != len(b.Items) {
		return false
	}
	type key struct{ domain, ref string }
	values := make(map[key]uint64, len(a.Items))
	for _, item := range a.Items {
		values[key{item.Domain, item.Ref}] = item.Value
	}
	for _, item := range b.Items {
		if values[key{item.Domain, item.Ref}] != item.Value {
			return false
		}
	}
	return true
}

func (s *CommittedChildPlans) validateBindings(ctx context.Context, req ChildRunRequest, owner plan.OwnerScope, payload plan.Payload) error {
	if len(payload.Identities) != 1 || payload.Identities[0].Kind != plan.IdentityBindingTechnical ||
		payload.Identities[0].CredentialVersion == 0 || payload.Identities[0].ClusterID != req.Slot.ClusterID ||
		payload.Provenance.Initiator.Kind != string(identity.ActorUser) {
		return run.ErrPlanMismatch
	}
	binding := payload.Identities[0]
	principal, err := s.Identities.ResolvePlanIdentity(ctx, owner, binding)
	if err != nil || !principal.IsTechnical() {
		return run.ErrPlanMismatch
	}
	snap, err := s.Targets.GetSnapshot(ctx, target.Actor{Kind: target.ActorUser, ID: payload.Provenance.Initiator.ID}, payload.Target.SnapshotRef)
	if err != nil || snap.Validate() != nil || len(snap.Targets) != 1 || len(snap.Owners) != 1 || len(snap.Coverage) != 1 ||
		snap.Targets[0].Identity.ClusterID != req.Slot.ClusterID || !matchesTarget(req.Slot, snap.Targets[0].Identity) || snap.Owners[0].ClusterID != req.Slot.ClusterID ||
		snap.Coverage[0].ClusterID != req.Slot.ClusterID || snap.ID != payload.Target.SnapshotRef ||
		snap.GroupID != payload.Target.TargetGroupID || snap.GroupRevision != payload.Target.TargetGroupRevision ||
		snap.Owner.OrgID != owner.OrganizationID ||
		(owner.Kind == plan.OwnerTeam && (snap.Owner.Kind != target.OwnerTeam || snap.Owner.TeamID != owner.TeamID)) ||
		(owner.Kind == plan.OwnerOrganization && snap.Owner.Kind != target.OwnerOrganization) {
		return run.ErrPlanMismatch
	}
	raw, err := json.Marshal(snap.Canonical())
	if err != nil || plan.Digest(raw) != payload.Target.SnapshotDigest {
		return run.ErrPlanMismatch
	}
	clusterOwner, err := s.Owners.ResolveClusterOwner(ctx, req.Slot.ClusterID)
	if err != nil {
		return err
	}
	scope, err := clusterOwner.Scope()
	if err != nil || scope != snap.Owners[0].Owner || scope != snap.Owner {
		return run.ErrPlanMismatch
	}
	tid := snap.Targets[0].Identity
	for _, action := range payload.Operation.Actions {
		grant, err := s.Grants.EvaluateKubronGrant(ctx, authorization.GrantRequest{
			Principal: principal, OperationID: payload.Operation.Operation.ID, ActionID: action.Action.ID,
			Target: authorization.TargetRef{ClusterID: tid.ClusterID, Group: tid.Group, Version: tid.Version,
				Resource: tid.Resource, Namespace: tid.Namespace, Name: tid.Name, UID: tid.UID},
		})
		if err != nil || !grant.Granted || grant.PrincipalRevision != binding.PrincipalRevision ||
			(principal.Kind == identity.PrincipalService && scope.Kind == target.OwnerTeam &&
				(grant.DelegationID == "" || grant.DelegationRevision == 0)) ||
			!childGrantMatches(grant, payload.Revisions) {
			return run.ErrPlanMismatch
		}
	}
	return nil
}
func childGrantMatches(g authorization.GrantDecision, v plan.RevisionVector) bool {
	if len(g.GrantIDs) == 0 || len(g.GrantIDs) != len(g.GrantRevisions) {
		return false
	}
	grants, delegations := map[string]uint64{}, map[string]uint64{}
	for _, item := range v.Items {
		switch item.Domain {
		case "grant", "authorization-grant":
			grants[item.Ref] = item.Value
		case "delegation", "authorization-delegation":
			delegations[item.Ref] = item.Value
		}
	}
	if len(grants) != len(g.GrantIDs) {
		return false
	}
	for i, id := range g.GrantIDs {
		if grants[id] == 0 || grants[id] != g.GrantRevisions[i] {
			return false
		}
		delete(grants, id)
	}
	if len(grants) != 0 {
		return false
	}
	if g.DelegationID == "" {
		return g.DelegationRevision == 0 && len(delegations) == 0
	}
	return len(delegations) == 1 && g.DelegationRevision != 0 && delegations[g.DelegationID] == g.DelegationRevision
}
