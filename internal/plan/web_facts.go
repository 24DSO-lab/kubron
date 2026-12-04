// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
)

// WebPlanAutonomy is the owner-scoped read surface used by the PostgreSQL resolver.
type WebPlanAutonomy interface {
	autonomy.PolicyLister
	autonomy.ProfileLister
	autonomy.BindingLister
}

// WebTrustedPlanFactsDeps are session-bound production domain services for Web/PostgreSQL.
// The fence callback reads organization_revision_fences; it is deliberately not a Coordinator.
type WebTrustedPlanFactsDeps struct {
	Fence           func(context.Context, string) (uint64, error)
	Targets         DesktopTargetSnapshots
	Owners          target.OwnershipResolver
	Identities      *identity.Service
	Credentials     credential.PrincipalStore
	Grants          authorization.Evaluator
	Autonomy        WebPlanAutonomy
	Outcomes        authorization.OutcomeReader
	CurrentUser     func() (*auth.UserInfo, error)
	AuthorizeCluster func(auth.Permission, string) error
	Catalog         CatalogAdapter
	Clock           func() time.Time
}

// WebTrustedPlanFactsResolver is the independent PostgreSQL resolver. Discovery is bracketed
// by the Organization Revision Fence; CommitPlan rechecks every emitted revision under its
// own PostgreSQL transaction and fence lock.
type WebTrustedPlanFactsResolver struct{ d WebTrustedPlanFactsDeps }

func NewWebTrustedPlanFactsResolver(d WebTrustedPlanFactsDeps) (*WebTrustedPlanFactsResolver, error) {
	if d.Fence == nil || d.Targets == nil || d.Owners == nil || d.Identities == nil ||
		d.Credentials == nil || d.Grants == nil || d.Autonomy == nil || d.Outcomes == nil ||
		d.CurrentUser == nil || d.AuthorizeCluster == nil || d.Catalog.Catalog == nil {
		return nil, ErrUnavailable
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	return &WebTrustedPlanFactsResolver{d: d}, nil
}

func (r *WebTrustedPlanFactsResolver) ResolvePlanFacts(ctx context.Context, owner OwnerScope, actor ActorRef,
	selection TargetSelection, operation OperationPayload) (TrustedPlanFacts, error) {
	if r == nil || ctx.Err() != nil || owner.Validate() != nil || actor.Kind != string(identity.ActorUser) ||
		actor.Validate() != nil || selection.Validate() != nil || operation.Validate() != nil ||
		len(operation.Actions) == 0 || len(operation.Actions) > 256 {
		return TrustedPlanFacts{}, ErrForbidden
	}
	before, err := r.d.Fence(ctx, owner.OrganizationID)
	if err != nil || before == 0 {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	user, err := r.d.CurrentUser()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword {
		return TrustedPlanFacts{}, ErrForbidden
	}
	now := r.d.Clock().UTC().Round(0)
	if now.IsZero() {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	snapshot, err := r.d.Targets.GetSnapshot(ctx, target.Actor{Kind: target.ActorUser, ID: actor.ID}, selection.SnapshotRef)
	if err != nil || snapshot.ID != selection.SnapshotRef || snapshot.Validate() != nil {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	snapshotOwner, err := planOwnerFromTarget(snapshot.Owner)
	if err != nil || !snapshotOwner.Equal(owner) || len(snapshot.Targets) != 1 {
		return TrustedPlanFacts{}, ErrForbidden
	}
	group, err := r.d.Targets.GetGroup(ctx, target.Actor{Kind: target.ActorUser, ID: actor.ID}, snapshot.GroupID)
	if err != nil || group.ID != snapshot.GroupID || group.Owner != snapshot.Owner ||
		group.State != target.GroupActive || group.Revision != snapshot.GroupRevision {
		return TrustedPlanFacts{}, ErrConflict
	}
	resolved := snapshot.Targets[0]
	tid := resolved.Identity
	if tid.Resource == "" || tid.UID == "" || tid.ClusterID == "" {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	clusterOwner, err := r.d.Owners.ResolveClusterOwner(ctx, tid.ClusterID)
	if err != nil || !target.OwnerCompatible(snapshot.Owner, clusterOwner) {
		return TrustedPlanFacts{}, ErrForbidden
	}
	if err := r.d.AuthorizeCluster(auth.PermRead, tid.ClusterID); err != nil {
		return TrustedPlanFacts{}, ErrForbidden
	}
	identityBinding, principal, identityRevisions, err := r.resolveTechnicalIdentity(ctx, owner, tid.ClusterID, now)
	if err != nil {
		return TrustedPlanFacts{}, err
	}

	policiesOwner := autonomy.OwnerScope{Kind: autonomy.OwnerKind(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
	policies, err := r.d.Autonomy.ListPolicies(ctx, policiesOwner, true)
	if err != nil { return TrustedPlanFacts{}, ErrUnavailable }
	profiles, err := r.d.Autonomy.ListProfiles(ctx, policiesOwner, true)
	if err != nil { return TrustedPlanFacts{}, ErrUnavailable }
	bindings, err := r.d.Autonomy.ListBindings(ctx, policiesOwner, true)
	if err != nil { return TrustedPlanFacts{}, ErrUnavailable }

	var actionDecisions []ActionPolicyDecision
	var actionFactsList []actioncatalog.ActionFacts
	var policyRefs, profileRefs, bindingRefs []PolicyFactRef
	var revisions []Revision
	revisions = append(revisions, identityRevisions...)
	seenActions := make(map[ActionRef]bool, len(operation.Actions))
	grantRefs := make(map[string]uint64)
	for _, actionInput := range operation.Actions {
		action := actionInput.Action
		if seenActions[action] { return TrustedPlanFacts{}, ErrInvalid }
		seenActions[action] = true
		actionFacts, err := r.d.Catalog.ActionFacts(operation.Operation, action)
		if err != nil || (actionFacts.Execution != actioncatalog.ExecutionPlanning &&
			actionFacts.Execution != actioncatalog.ExecutionReadOnly) || len(actionFacts.RequiredCapabilities) != 0 ||
			actionFacts.Targets == nil || actionFacts.Targets.Scope != actioncatalog.ResourceScopeObject ||
			!actionFacts.Targets.RequireUID || actionFacts.Budget == nil ||
			!desktopActionTargetAllowed(*actionFacts.Targets, tid) {
			return TrustedPlanFacts{}, ErrForbidden
		}
		for _, permission := range actionFacts.RequiredLocalPermissions {
			if !auth.KnownPermission(auth.Permission(permission)) ||
				r.d.AuthorizeCluster(auth.Permission(permission), tid.ClusterID) != nil {
				return TrustedPlanFacts{}, ErrForbidden
			}
		}
		input := map[string]any{}
		if err := json.Unmarshal(actionInput.CanonicalInputs, &input); err != nil || input == nil ||
			input["kind"] != tid.Kind || input["namespace"] != tid.Namespace || input["name"] != tid.Name {
			return TrustedPlanFacts{}, ErrForbidden
		}
		if disableLogsValue, exists := input["disableLogs"]; exists {
			if _, ok := disableLogsValue.(bool); !ok { return TrustedPlanFacts{}, ErrInvalid }
		}
		targetRef := authorization.TargetRef{
			ClusterID: tid.ClusterID, Group: tid.Group, Version: tid.Version, Resource: tid.Resource,
			Namespace: tid.Namespace, Name: tid.Name, UID: tid.UID,
		}
		grant, err := r.d.Grants.EvaluateKubronGrant(ctx, authorization.GrantRequest{
			Principal: principal, OperationID: operation.Operation.ID, ActionID: action.ID, Target: targetRef,
		})
		if err != nil || !grant.Granted {
			return TrustedPlanFacts{}, ErrForbidden
		}
		for i, id := range grant.GrantIDs {
			if i >= len(grant.GrantRevisions) { return TrustedPlanFacts{}, ErrUnavailable }
			if prior, ok := grantRefs[id]; ok && prior != grant.GrantRevisions[i] { return TrustedPlanFacts{}, ErrConflict }
			grantRefs[id] = grant.GrantRevisions[i]
		}
		if grant.DelegationID != "" {
			if prior, ok := grantRefs["delegation:"+grant.DelegationID]; ok && prior != grant.DelegationRevision {
				return TrustedPlanFacts{}, ErrConflict
			}
			grantRefs["delegation:"+grant.DelegationID] = grant.DelegationRevision
		}

		scope := autonomy.ScopeRef{
			Kind: autonomy.ScopeAction, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID,
			ClusterID: tid.ClusterID, Namespace: tid.Namespace, ObjectUID: tid.UID,
			ActionID: action.ID, ActionVersion: action.Version, TargetGroupID: snapshot.GroupID,
		}
		applicablePolicies, applicableBindings, applicableProfiles, err :=
			desktopApplicableAutonomy(policies, profiles, bindings, policiesOwner, scope, snapshot.GroupID, resolved)
		if err != nil { return TrustedPlanFacts{}, err }
		decision, actionPolicyRefs, actionProfileRefs, actionBindingRefs, err := desktopEvaluateAutonomy(
			now, policiesOwner, scope, snapshot, action, actionFacts,
			applicablePolicies, applicableProfiles, applicableBindings)
		if err != nil || len(decision.ActionDecisions) != 1 { return TrustedPlanFacts{}, ErrUnavailable }
		actionDecisions = append(actionDecisions, decision.ActionDecisions[0])
		actionFactsList = append(actionFactsList, actionFacts)
		policyRefs, err = mergeDesktopPolicyRefs(policyRefs, actionPolicyRefs)
		if err != nil { return TrustedPlanFacts{}, err }
		profileRefs, err = mergeDesktopPolicyRefs(profileRefs, actionProfileRefs)
		if err != nil { return TrustedPlanFacts{}, err }
		bindingRefs, err = mergeDesktopPolicyRefs(bindingRefs, actionBindingRefs)
		if err != nil { return TrustedPlanFacts{}, err }
	}
	for id, revision := range grantRefs {
		domain, ref := "grant", id
		if len(id) > len("delegation:") && id[:len("delegation:")] == "delegation:" {
			domain, ref = "delegation", id[len("delegation:"):]
		}
		revisions = append(revisions, Revision{Domain: domain, Ref: ref, Value: revision})
	}
	for _, ref := range policyRefs { revisions = append(revisions, Revision{Domain:"autonomy-policy", Ref:ref.Ref, Value:ref.Revision}) }
	for _, ref := range profileRefs { revisions = append(revisions, Revision{Domain:"autonomy-profile", Ref:ref.Ref, Value:ref.Revision}) }
	for _, ref := range bindingRefs { revisions = append(revisions, Revision{Domain:"autonomy-binding", Ref:ref.Ref, Value:ref.Revision}) }
	catalogVersion, err := r.d.Catalog.Catalog.Version()
	if err != nil { return TrustedPlanFacts{}, ErrUnavailable }
	revisions = append(revisions,
		Revision{Domain:"target-group", Ref:snapshot.GroupID, Value:snapshot.GroupRevision},
		Revision{Domain:"action-catalog", Ref:catalogVersion, Value:1})
	policyDecision := desktopAggregateActionDecisions(actionDecisions, policyRefs, profileRefs, bindingRefs)
	rawSnapshot, err := json.Marshal(snapshot.Canonical())
	if err != nil { return TrustedPlanFacts{}, ErrUnavailable }
	approvals, err := desktopApprovalRequirementsForActions(actionFactsList, policyDecision)
	if err != nil { return TrustedPlanFacts{}, err }
	after, err := r.d.Fence(ctx, owner.OrganizationID)
	if err != nil || after == 0 { return TrustedPlanFacts{}, ErrUnavailable }
	if before != after { return TrustedPlanFacts{}, ErrConflict }
	facts := TrustedPlanFacts{
		Owner: owner,
		Target: TargetBinding{SnapshotRef:snapshot.ID, SnapshotDigest:Digest(rawSnapshot),
			TargetGroupID:snapshot.GroupID, TargetGroupRevision:snapshot.GroupRevision},
		Identities: []IdentityBinding{identityBinding},
		Provenance: Provenance{Initiator:actor, TriggerKind:"user", TriggerRef:snapshot.ID, CreatedAt:now},
		Revisions: RevisionVector{FenceDomain:"organization", FenceRevision:before, Items:revisions}.canonical(),
		Policy:policyDecision, Approvals:approvals, Expiry:ExpiryConstraints{CommitExpiresAt:now.Add(5*time.Minute)},
	}
	if err := facts.Revisions.Validate(); err != nil { return TrustedPlanFacts{}, ErrUnavailable }
	return facts, nil
}

func planOwnerFromTarget(owner target.OwnerScope) (OwnerScope, error) {
	switch owner.Kind {
	case target.OwnerOrganization:
		return OwnerScope{Kind:OwnerOrganization, OrganizationID:owner.OrgID}, nil
	case target.OwnerTeam:
		return OwnerScope{Kind:OwnerTeam, OrganizationID:owner.OrgID, TeamID:owner.TeamID}, nil
	default:
		return OwnerScope{}, ErrForbidden
	}
}

func encodeTechnicalPrincipal(ref identity.PrincipalRef) (string, error) {
	if ref.Validate() != nil || !ref.IsTechnical() { return "", ErrUnavailable }
	raw, err := json.Marshal(ref)
	if err != nil { return "", ErrUnavailable }
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

func (r *WebTrustedPlanFactsResolver) resolveTechnicalIdentity(ctx context.Context, owner OwnerScope,
	clusterID string, now time.Time) (IdentityBinding, identity.PrincipalRef, []Revision, error) {
	owners := []identity.OwnerScope{{Kind:identity.OwnerOrganization, OrgID:owner.OrganizationID}}
	if owner.Kind == OwnerTeam {
		owners = append([]identity.OwnerScope{{Kind:identity.OwnerTeam, OrgID:owner.OrganizationID, TeamID:owner.TeamID}}, owners...)
	}
	type candidate struct {
		identity identity.Identity
		binding identity.CredentialBinding
	}
	var candidates []candidate
	for _, identityOwner := range owners {
		items, err := r.d.Identities.List(ctx, identityOwner)
		if err != nil { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable }
		for _, item := range items {
			if item.State != identity.IdentityActive { continue }
			if owner.Kind == OwnerTeam && identityOwner.Kind == identity.OwnerTeam && item.Ref.Kind != identity.PrincipalTeam { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable }
			if identityOwner.Kind == identity.OwnerOrganization && item.Ref.Kind != identity.PrincipalService { continue }
			resolved, err := r.d.Identities.Resolve(ctx, item.Ref)
			if err != nil || resolved.State != identity.IdentityActive { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable }
			bindings, err := r.d.Identities.ListBindings(ctx, item.Ref)
			if err != nil { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable }
			var clusterBindings []identity.CredentialBinding
			for _, binding := range bindings {
				if binding.ClusterID == clusterID { clusterBindings = append(clusterBindings, binding) }
			}
			if len(clusterBindings) == 0 { continue }
			if len(clusterBindings) != 1 || clusterBindings[0].State != identity.BindingActive {
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			active, err := r.d.Identities.ResolveBinding(ctx, item.Ref, clusterID)
			if err != nil || active.ID != clusterBindings[0].ID || active.State != identity.BindingActive {
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			candidates = append(candidates, candidate{identity:resolved, binding:active})
		}
	}
	if len(candidates) != 1 { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden }
	selected := candidates[0]
	records, err := r.d.Credentials.ListPrincipal(ctx, selected.identity.Ref)
	if err != nil { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable }
	var matching []credential.Meta
	for _, record := range records {
		if record.ClusterID == clusterID && record.BindingID == selected.binding.ID { matching = append(matching, record) }
	}
	if len(matching) != 1 { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden }
	meta := matching[0]
	if meta.Version <= 0 || (meta.ExpiresAt != nil && !meta.ExpiresAt.After(now)) ||
		meta.LastAuditEventID == "" { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden }
	outcome, err := r.d.Outcomes.GetOutcome(ctx, owner.OrganizationID, meta.LastAuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded { return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden }
	principalRef, err := encodeTechnicalPrincipal(selected.identity.Ref)
	if err != nil { return IdentityBinding{}, identity.PrincipalRef{}, nil, err }
	binding := IdentityBinding{
		Kind:IdentityBindingTechnical, PrincipalRef:principalRef, PrincipalRevision:selected.identity.Revision,
		CredentialBindingRef:selected.binding.ID, CredentialBindingRevision:selected.binding.Revision,
		CredentialVersion:uint64(meta.Version), ClusterID:clusterID,
	}
	revisions := []Revision{
		{Domain:"identity", Ref:principalRef, Value:selected.identity.Revision},
		{Domain:"credential-binding", Ref:selected.binding.ID, Value:selected.binding.Revision},
		{Domain:"credential", Ref:selected.binding.ID, Value:uint64(meta.Version)},
	}
	return binding, selected.identity.Ref, revisions, nil
}
