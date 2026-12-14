// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"sort"
	"strings"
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
	Fence            func(context.Context, string) (uint64, error)
	Targets          DesktopTargetSnapshots
	Owners           target.OwnershipResolver
	Identities       *identity.Service
	Credentials      credential.PrincipalStore
	Grants           authorization.Evaluator
	Autonomy         WebPlanAutonomy
	Outcomes         authorization.OutcomeReader
	CurrentUser      func() (*auth.UserInfo, error)
	AuthorizeCluster func(auth.Permission, string) error
	Catalog          CatalogAdapter
	Clock            func() time.Time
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
	// Plan writes require operate permission on the exact resolved target. This
	// resolver runs again during CommitDraft, while the organization fence brackets
	// discovery and is checked transactionally by the PostgreSQL commit validator.
	if err := r.d.AuthorizeCluster(auth.PermOperate, tid.ClusterID); err != nil {
		return TrustedPlanFacts{}, ErrForbidden
	}
	clusterOwnerScope, err := clusterOwner.Scope()
	if err != nil {
		return TrustedPlanFacts{}, ErrConflict
	}
	var snapshotClusterOwner target.OwnerScope
	for _, observed := range snapshot.Owners {
		if observed.ClusterID == tid.ClusterID {
			snapshotClusterOwner = observed.Owner
			break
		}
	}
	if snapshotClusterOwner.Validate() != nil || snapshotClusterOwner != clusterOwnerScope {
		return TrustedPlanFacts{}, ErrConflict
	}
	identityBinding, principal, identityRevisions, err := r.resolveTechnicalIdentity(ctx, owner, clusterOwnerScope, tid.ClusterID, selection.PrincipalRef, now)
	if err != nil {
		return TrustedPlanFacts{}, err
	}

	policiesOwner := autonomy.OwnerScope{Kind: autonomy.OwnerKind(owner.Kind), OrganizationID: owner.OrganizationID, TeamID: owner.TeamID}
	autonomyOwners := []autonomy.OwnerScope{{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID}}
	if owner.Kind == OwnerTeam {
		autonomyOwners = append(autonomyOwners, autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID})
	}
	var policies []autonomy.Policy
	var profiles []autonomy.Profile
	var bindings []autonomy.Binding
	for _, autonomyOwner := range autonomyOwners {
		ownerPolicies, err := r.d.Autonomy.ListPolicies(ctx, autonomyOwner, true)
		if err != nil {
			return TrustedPlanFacts{}, ErrUnavailable
		}
		ownerProfiles, err := r.d.Autonomy.ListProfiles(ctx, autonomyOwner, true)
		if err != nil {
			return TrustedPlanFacts{}, ErrUnavailable
		}
		ownerBindings, err := r.d.Autonomy.ListBindings(ctx, autonomyOwner, true)
		if err != nil {
			return TrustedPlanFacts{}, ErrUnavailable
		}
		policies = append(policies, ownerPolicies...)
		profiles = append(profiles, ownerProfiles...)
		bindings = append(bindings, ownerBindings...)
	}

	var actionDecisions []ActionPolicyDecision
	var actionFactsList []actioncatalog.ActionFacts
	var policyRefs, profileRefs, bindingRefs []PolicyFactRef
	var revisions []Revision
	revisions = append(revisions, identityRevisions...)
	seenActions := make(map[ActionRef]bool, len(operation.Actions))
	type grantRevisionRef struct{ domain, ref string }
	grantRefs := make(map[grantRevisionRef]uint64)
	for _, actionInput := range operation.Actions {
		action := actionInput.Action
		if seenActions[action] {
			return TrustedPlanFacts{}, ErrInvalid
		}
		seenActions[action] = true
		actionFacts, err := r.d.Catalog.ActionFacts(operation.Operation, action)
		// A mutating Action is representable only as a Phase 5 Restricted Assisted Action (exact
		// Operation/Action version allowlist) and only as the sole Action of its Plan. Presence in a
		// Plan grants no execution right: Grants, Approval, SecurityGate and RBAC remain independent.
		if err != nil || !ActionClassAllowedInPlan(operation.Operation, action, actionFacts) ||
			(actionFacts.Execution == actioncatalog.ExecutionMutating && len(operation.Actions) != 1) ||
			// Assisted intent: a mutating Action needs the explicit technical principal selector,
			// exactly as Desktop requires; the resolver never infers it.
			(actionFacts.Execution == actioncatalog.ExecutionMutating && selection.PrincipalRef == "") ||
			len(actionFacts.RequiredCapabilities) != 0 ||
			actionFacts.Targets == nil || actionFacts.Targets.Scope != actioncatalog.ResourceScopeObject ||
			!actionFacts.Targets.RequireUID || actionFacts.Budget == nil ||
			(actionFacts.Targets.RequireResourceVersion && resolved.ResourceVersion == "") ||
			!desktopActionTargetAllowed(*actionFacts.Targets, tid) {
			return TrustedPlanFacts{}, ErrForbidden
		}
		for _, permission := range actionFacts.RequiredLocalPermissions {
			if !auth.KnownPermission(auth.Permission(permission)) ||
				r.d.AuthorizeCluster(auth.Permission(permission), tid.ClusterID) != nil {
				return TrustedPlanFacts{}, ErrForbidden
			}
		}
		// Inputs are validated against the exact Catalog schema; Target Identity is taken only from
		// the trusted Snapshot and is never read from (or required in) the Action Inputs.
		if err := ValidateActionInputContract(r.d.Catalog.Catalog, operation.Operation, actionInput, tid); err != nil {
			return TrustedPlanFacts{}, err
		}
		input := map[string]any{}
		if err := json.Unmarshal(actionInput.CanonicalInputs, &input); err != nil || input == nil {
			return TrustedPlanFacts{}, ErrInvalid
		}
		if disableLogsValue, exists := input["disableLogs"]; exists {
			disableLogs, ok := disableLogsValue.(bool)
			if !ok {
				return TrustedPlanFacts{}, ErrInvalid
			}
			if !disableLogs && r.d.AuthorizeCluster(auth.PermDiagnosticsLogs, tid.ClusterID) != nil {
				return TrustedPlanFacts{}, ErrForbidden
			}
		}
		targetRef := authorization.TargetRef{
			ClusterID: tid.ClusterID, Group: tid.Group, Version: tid.Version, Resource: tid.Resource,
			Namespace: tid.Namespace, Name: tid.Name, UID: tid.UID,
		}
		grant, err := r.d.Grants.EvaluateKubronGrant(ctx, authorization.GrantRequest{
			Principal: principal, OperationID: operation.Operation.ID, ActionID: action.ID, Target: targetRef,
		})
		if err != nil || !validWebGrantDecision(grant, identityBinding.PrincipalRevision) {
			return TrustedPlanFacts{}, ErrForbidden
		}
		for i, id := range grant.GrantIDs {
			if i >= len(grant.GrantRevisions) {
				return TrustedPlanFacts{}, ErrUnavailable
			}
			key := grantRevisionRef{domain: "grant", ref: id}
			if prior, ok := grantRefs[key]; ok && prior != grant.GrantRevisions[i] {
				return TrustedPlanFacts{}, ErrConflict
			}
			grantRefs[key] = grant.GrantRevisions[i]
		}
		if grant.DelegationID != "" {
			key := grantRevisionRef{domain: "delegation", ref: grant.DelegationID}
			if prior, ok := grantRefs[key]; ok && prior != grant.DelegationRevision {
				return TrustedPlanFacts{}, ErrConflict
			}
			grantRefs[key] = grant.DelegationRevision
		}

		scope := autonomy.ScopeRef{
			Kind: autonomy.ScopeAction, OrganizationID: owner.OrganizationID, TeamID: owner.TeamID,
			ClusterID: tid.ClusterID, Namespace: tid.Namespace, ObjectUID: tid.UID,
			ActionID: action.ID, ActionVersion: action.Version, TargetGroupID: snapshot.GroupID,
		}
		applicablePolicies, applicableBindings, applicableProfiles, err :=
			webApplicableAutonomy(policies, profiles, bindings, policiesOwner, scope, snapshot.GroupID, resolved)
		if err != nil {
			return TrustedPlanFacts{}, err
		}
		decision, actionPolicyRefs, actionProfileRefs, actionBindingRefs, err := desktopEvaluateAutonomy(
			now, policiesOwner, scope, snapshot, action, actionFacts,
			applicablePolicies, applicableProfiles, applicableBindings)
		if err != nil || len(decision.ActionDecisions) != 1 {
			return TrustedPlanFacts{}, ErrUnavailable
		}
		actionDecisions = append(actionDecisions, decision.ActionDecisions[0])
		actionFactsList = append(actionFactsList, actionFacts)
		policyRefs, err = mergeDesktopPolicyRefs(policyRefs, actionPolicyRefs)
		if err != nil {
			return TrustedPlanFacts{}, err
		}
		profileRefs, err = mergeDesktopPolicyRefs(profileRefs, actionProfileRefs)
		if err != nil {
			return TrustedPlanFacts{}, err
		}
		bindingRefs, err = mergeDesktopPolicyRefs(bindingRefs, actionBindingRefs)
		if err != nil {
			return TrustedPlanFacts{}, err
		}
	}
	for key, revision := range grantRefs {
		revisions = append(revisions, Revision{Domain: key.domain, Ref: key.ref, Value: revision})
	}
	for _, ref := range policyRefs {
		revisions = append(revisions, Revision{Domain: "autonomy-policy", Ref: ref.Ref, Value: ref.Revision})
	}
	for _, ref := range profileRefs {
		revisions = append(revisions, Revision{Domain: "autonomy-profile", Ref: ref.Ref, Value: ref.Revision})
	}
	for _, ref := range bindingRefs {
		revisions = append(revisions, Revision{Domain: "autonomy-binding", Ref: ref.Ref, Value: ref.Revision})
	}
	catalogVersion, err := r.d.Catalog.Catalog.Version()
	if err != nil {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	revisions = append(revisions,
		Revision{Domain: "target-group", Ref: snapshot.GroupID, Value: snapshot.GroupRevision},
		Revision{Domain: "action-catalog", Ref: catalogVersion, Value: 1})
	policyDecision := desktopAggregateActionDecisions(actionDecisions, policyRefs, profileRefs, bindingRefs)
	rawSnapshot, err := json.Marshal(snapshot.Canonical())
	if err != nil {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	approvals, err := desktopApprovalRequirementsForActions(actionFactsList, policyDecision)
	if err != nil {
		return TrustedPlanFacts{}, err
	}
	after, err := r.d.Fence(ctx, owner.OrganizationID)
	if err != nil || after == 0 {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	if before != after {
		return TrustedPlanFacts{}, ErrConflict
	}
	facts := TrustedPlanFacts{
		Owner: owner,
		Target: TargetBinding{SnapshotRef: snapshot.ID, SnapshotDigest: Digest(rawSnapshot),
			TargetGroupID: snapshot.GroupID, TargetGroupRevision: snapshot.GroupRevision},
		Identities: []IdentityBinding{identityBinding},
		Provenance: Provenance{Initiator: actor, TriggerKind: "user", TriggerRef: snapshot.ID, CreatedAt: now},
		Revisions:  RevisionVector{FenceDomain: "organization", FenceRevision: before, Items: revisions}.canonical(),
		Policy:     policyDecision, Approvals: approvals, Expiry: ExpiryConstraints{CommitExpiresAt: now.Add(5 * time.Minute)},
	}
	if err := facts.Revisions.Validate(); err != nil {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	return facts, nil
}

func validWebGrantDecision(decision authorization.GrantDecision, principalRevision uint64) bool {
	if !decision.Granted || principalRevision == 0 || decision.PrincipalRevision != principalRevision ||
		len(decision.GrantIDs) == 0 || len(decision.GrantIDs) != len(decision.GrantRevisions) {
		return false
	}
	seen := make(map[string]struct{}, len(decision.GrantIDs))
	for i, id := range decision.GrantIDs {
		if id == "" || decision.GrantRevisions[i] == 0 {
			return false
		}
		if _, exists := seen[id]; exists {
			return false
		}
		seen[id] = struct{}{}
	}
	if decision.DelegationID == "" {
		return decision.DelegationRevision == 0
	}
	return decision.DelegationRevision != 0
}

func webApplicableAutonomy(policies []autonomy.Policy, profiles []autonomy.Profile, bindings []autonomy.Binding,
	targetOwner autonomy.OwnerScope, scope autonomy.ScopeRef, groupID string, resolved target.ResolvedTarget) (
	[]autonomy.Policy, []autonomy.Binding, []autonomy.Profile, error) {
	allowedOwner := func(owner autonomy.OwnerScope) bool {
		if owner.OrganizationID != targetOwner.OrganizationID {
			return false
		}
		if targetOwner.Kind == autonomy.OwnerOrganization {
			return owner.Kind == autonomy.OwnerOrganization && owner.TeamID == ""
		}
		return (owner.Kind == autonomy.OwnerOrganization && owner.TeamID == "") ||
			(owner.Kind == autonomy.OwnerTeam && owner.TeamID == targetOwner.TeamID)
	}
	policyIDs := make(map[string]bool)
	profileByID := make(map[string]autonomy.Profile)
	profileIDs := make(map[string]bool)
	bindingIDs := make(map[string]bool)
	for _, profile := range profiles {
		if profile.Validate() != nil || !allowedOwner(profile.Owner) || profileIDs[profile.ID] {
			return nil, nil, nil, ErrUnavailable
		}
		profileByID[profile.ID] = profile
		profileIDs[profile.ID] = true
	}
	var applicablePolicies []autonomy.Policy
	for _, policy := range policies {
		if policy.Validate() != nil || !allowedOwner(policy.Owner) || policyIDs[policy.ID] {
			return nil, nil, nil, ErrUnavailable
		}
		policyIDs[policy.ID] = true
		if policy.Lifecycle != autonomy.Active {
			continue
		}
		applies, err := AutonomyScopeApplies(policy.Scope, scope, groupID, resolved)
		if err != nil {
			return nil, nil, nil, err
		}
		if applies {
			if policy.Scope.Kind == autonomy.ScopeWorkload {
				policy.Scope = scope
			}
			applicablePolicies = append(applicablePolicies, policy)
		}
	}
	var applicableBindings []autonomy.Binding
	applicableProfileIDs := make(map[string]bool)
	for _, binding := range bindings {
		if binding.Validate() != nil || !allowedOwner(binding.Owner) || bindingIDs[binding.ID] {
			return nil, nil, nil, ErrUnavailable
		}
		bindingIDs[binding.ID] = true
		if binding.Lifecycle != autonomy.Active {
			continue
		}
		applies, err := AutonomyScopeApplies(binding.Scope, scope, groupID, resolved)
		if err != nil {
			return nil, nil, nil, err
		}
		if !applies {
			continue
		}
		profile, ok := profileByID[binding.ProfileID]
		if !ok || profile.Lifecycle != autonomy.Active || !webAutonomyOwnersCompatible(profile.Owner, binding.Owner, targetOwner) {
			return nil, nil, nil, ErrUnavailable
		}
		if binding.Scope.Kind == autonomy.ScopeWorkload {
			binding.Scope = scope
		}
		applicableBindings = append(applicableBindings, binding)
		applicableProfileIDs[profile.ID] = true
	}
	profileIDsSorted := make([]string, 0, len(applicableProfileIDs))
	for id := range applicableProfileIDs {
		profileIDsSorted = append(profileIDsSorted, id)
	}
	sort.Strings(profileIDsSorted)
	var applicableProfiles []autonomy.Profile
	for _, id := range profileIDsSorted {
		applicableProfiles = append(applicableProfiles, profileByID[id])
	}
	sort.Slice(applicablePolicies, func(i, j int) bool { return applicablePolicies[i].ID < applicablePolicies[j].ID })
	sort.Slice(applicableBindings, func(i, j int) bool { return applicableBindings[i].ID < applicableBindings[j].ID })
	return applicablePolicies, applicableBindings, applicableProfiles, nil
}

func webAutonomyOwnersCompatible(profile, binding, targetOwner autonomy.OwnerScope) bool {
	if profile.OrganizationID != binding.OrganizationID || profile.OrganizationID != targetOwner.OrganizationID {
		return false
	}
	if profile.Kind == autonomy.OwnerOrganization {
		return profile.TeamID == "" && (binding.Kind == autonomy.OwnerOrganization || binding.Kind == autonomy.OwnerTeam)
	}
	return profile.Kind == autonomy.OwnerTeam && binding.Kind == autonomy.OwnerTeam &&
		profile.TeamID == binding.TeamID && binding.TeamID == targetOwner.TeamID
}

func planOwnerFromTarget(owner target.OwnerScope) (OwnerScope, error) {
	switch owner.Kind {
	case target.OwnerOrganization:
		return OwnerScope{Kind: OwnerOrganization, OrganizationID: owner.OrgID}, nil
	case target.OwnerTeam:
		return OwnerScope{Kind: OwnerTeam, OrganizationID: owner.OrgID, TeamID: owner.TeamID}, nil
	default:
		return OwnerScope{}, ErrForbidden
	}
}

func encodeTechnicalPrincipal(ref identity.PrincipalRef) (string, error) {
	if ref.Validate() != nil || !ref.IsTechnical() {
		return "", ErrUnavailable
	}
	raw := strings.Join([]string{string(ref.Kind), ref.ID}, "\x00")
	return base64.RawStdEncoding.EncodeToString([]byte(raw)), nil
}

func (r *WebTrustedPlanFactsResolver) resolveTechnicalIdentity(ctx context.Context, owner OwnerScope,
	clusterOwner target.OwnerScope, clusterID, selector string, now time.Time) (IdentityBinding, identity.PrincipalRef, []Revision, error) {
	owners := []identity.OwnerScope{}
	if clusterOwner.Kind == target.OwnerTeam &&
		(owner.Kind == OwnerOrganization || owner.TeamID == clusterOwner.TeamID) {
		owners = append(owners, identity.OwnerScope{
			Kind: identity.OwnerTeam, OrgID: owner.OrganizationID, TeamID: clusterOwner.TeamID,
		})
	}
	// ServicePrincipals are Organization-owned and may cross into a Team only through
	// the shared Evaluator's exact Team delegation.
	if clusterOwner.Kind != target.OwnerOrganization && clusterOwner.Kind != target.OwnerTeam {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden
	}
	owners = append(owners, identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: owner.OrganizationID})
	type candidate struct {
		identity identity.Identity
		binding  identity.CredentialBinding
	}
	var candidates []candidate
	for _, identityOwner := range owners {
		items, err := r.d.Identities.List(ctx, identityOwner)
		if err != nil {
			return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
		}
		for _, item := range items {
			if item.State != identity.IdentityActive {
				continue
			}
			if identityOwner.Kind == identity.OwnerTeam && item.Ref.Kind != identity.PrincipalTeam {
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			if identityOwner.Kind == identity.OwnerOrganization && item.Ref.Kind != identity.PrincipalService {
				continue
			}
			resolved, err := r.d.Identities.Resolve(ctx, item.Ref)
			if err != nil || resolved.Validate() != nil || resolved.Ref != item.Ref ||
				resolved.State != identity.IdentityActive || resolved.Owner.Validate() != nil {
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			actualOwner, ownerErr := resolved.Ref.Owner()
			if ownerErr != nil || resolved.Owner != actualOwner || resolved.Owner != identityOwner ||
				resolved.Owner.OrgID != owner.OrganizationID {
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			switch item.Ref.Kind {
			case identity.PrincipalService:
				if resolved.Owner.Kind != identity.OwnerOrganization {
					return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
				}
			case identity.PrincipalTeam:
				if clusterOwner.Kind != target.OwnerTeam || resolved.Owner.Kind != identity.OwnerTeam ||
					resolved.Owner.TeamID != clusterOwner.TeamID ||
					(owner.Kind == OwnerTeam && resolved.Owner.TeamID != owner.TeamID) {
					return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
				}
			default:
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			bindings, err := r.d.Identities.ListBindings(ctx, item.Ref)
			if err != nil {
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			var clusterBindings []identity.CredentialBinding
			for _, binding := range bindings {
				if binding.ClusterID == clusterID {
					clusterBindings = append(clusterBindings, binding)
				}
			}
			if len(clusterBindings) == 0 {
				continue
			}
			if len(clusterBindings) != 1 || clusterBindings[0].Validate() != nil ||
				clusterBindings[0].Principal != resolved.Ref || clusterBindings[0].ClusterID != clusterID ||
				clusterBindings[0].State != identity.BindingActive {
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			active, err := r.d.Identities.ResolveBinding(ctx, item.Ref, clusterID)
			if err != nil || active.Validate() != nil || active.ID != clusterBindings[0].ID ||
				active.Principal != resolved.Ref || active.ClusterID != clusterID ||
				active.Revision != clusterBindings[0].Revision || active.State != identity.BindingActive {
				return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
			}
			// The client-supplied selector only narrows the trusted candidate set (parity with
			// Desktop); it never names an identity the trusted stores did not already surface.
			if selector != "" {
				if encoded, encErr := encodeTechnicalPrincipal(resolved.Ref); encErr != nil || encoded != selector {
					continue
				}
			}
			candidates = append(candidates, candidate{identity: resolved, binding: active})
		}
	}
	if len(candidates) != 1 {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden
	}
	selected := candidates[0]
	records, err := r.d.Credentials.ListPrincipal(ctx, selected.identity.Ref)
	if err != nil {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrUnavailable
	}
	var matching []credential.Meta
	for _, record := range records {
		if record.ClusterID == clusterID && record.BindingID == selected.binding.ID {
			matching = append(matching, record)
		}
	}
	if len(matching) != 1 {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden
	}
	meta := matching[0]
	if meta.ValidateAny() != nil || meta.Scope != credential.ScopePrincipal ||
		meta.Key.Principal != selected.identity.Ref || meta.ClusterID != clusterID ||
		meta.BindingID != selected.binding.ID || meta.Version <= 0 || meta.UpdatedAt.IsZero() ||
		!identity.ValidID(meta.KeyID) || meta.EncFormat != credential.EncEnvelopeV1 ||
		!validCredentialKind(meta.Kind) || (meta.ExpiresAt != nil && !meta.ExpiresAt.After(now)) {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden
	}
	outcome, err := r.d.Outcomes.GetOutcome(ctx, owner.OrganizationID, meta.LastAuditEventID)
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, ErrForbidden
	}
	principalRef, err := encodeTechnicalPrincipal(selected.identity.Ref)
	if err != nil {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, err
	}
	binding := IdentityBinding{
		Kind: IdentityBindingTechnical, PrincipalRef: principalRef, PrincipalRevision: selected.identity.Revision,
		CredentialBindingRef: selected.binding.ID, CredentialBindingRevision: selected.binding.Revision,
		CredentialVersion: uint64(meta.Version), ClusterID: clusterID,
	}
	revisions := []Revision{
		{Domain: "identity", Ref: principalRef, Value: selected.identity.Revision},
		{Domain: "credential-binding", Ref: selected.binding.ID, Value: selected.binding.Revision},
		{Domain: "credential", Ref: selected.binding.ID, Value: uint64(meta.Version)},
	}
	return binding, selected.identity.Ref, revisions, nil
}
