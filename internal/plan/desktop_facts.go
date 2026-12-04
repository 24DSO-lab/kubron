// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"io"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/target"
)

// DesktopTargetSnapshots is the read-only Target service boundary used by the Desktop resolver.
type DesktopTargetSnapshots interface {
	GetSnapshot(context.Context, target.Actor, string) (target.TargetSnapshot, error)
}

// DesktopCredentials exposes metadata only; the resolver never decrypts or reads credential secrets.
type DesktopCredentials interface {
	List(context.Context, string) ([]credential.Meta, error)
}

// DesktopAutonomy is the complete owner-scoped discovery contract required for policy evaluation.
type DesktopAutonomy interface {
	autonomy.PolicyLister
	autonomy.ProfileLister
	autonomy.BindingLister
}

// DesktopTrustedPlanFactsDeps are the trusted server-side sources for the File/Desktop single-user path.
// Team/Service principals are deliberately unsupported here and must use the technical grant/delegation path.
type DesktopTrustedPlanFactsDeps struct {
	Coordinator *revisioncoord.Coordinator
	Targets     DesktopTargetSnapshots
	Owners      target.OwnershipResolver
	Credentials DesktopCredentials
	Autonomy    DesktopAutonomy
	CurrentUser func() (*auth.UserInfo, error)
	Catalog     CatalogAdapter
	Clock       func() time.Time
}

// DesktopTrustedPlanFactsResolver resolves one exact local-user diagnostic target under the shared Phase 3 fence.
// The first supported catalog contract is intentionally one target per Operation; larger target sets fail closed.
type DesktopTrustedPlanFactsResolver struct {
	d DesktopTrustedPlanFactsDeps
}

func NewDesktopTrustedPlanFactsResolver(d DesktopTrustedPlanFactsDeps) (*DesktopTrustedPlanFactsResolver, error) {
	if d.Coordinator == nil || d.Targets == nil || d.Owners == nil || d.Credentials == nil ||
		d.Autonomy == nil || d.CurrentUser == nil || d.Catalog.Catalog == nil {
		return nil, ErrUnavailable
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	return &DesktopTrustedPlanFactsResolver{d: d}, nil
}

func (r *DesktopTrustedPlanFactsResolver) ResolvePlanFacts(ctx context.Context, owner OwnerScope, actor ActorRef,
	selection TargetSelection, operation OperationPayload) (TrustedPlanFacts, error) {
	if r == nil || r.d.Coordinator == nil || ctx.Err() != nil {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	if owner != (OwnerScope{Kind: OwnerOrganization, OrganizationID: target.LocalOrgID}) ||
		actor.Kind != "user" || !validID(actor.ID) || selection.Validate() != nil ||
		operation.Validate() != nil || len(operation.Actions) != 1 {
		return TrustedPlanFacts{}, ErrForbidden
	}

	var facts TrustedPlanFacts
	err := r.d.Coordinator.WithExclusive(ctx, func(locked context.Context) error {
		user, err := r.d.CurrentUser()
		if err != nil || user == nil {
			return ErrForbidden
		}
		if user.ID != actor.ID || user.Disabled || user.MustChangePassword {
			return ErrForbidden
		}

		action := operation.Actions[0]
		actionFacts, err := r.d.Catalog.ActionFacts(operation.Operation, action.Action)
		if err != nil {
			return ErrUnavailable
		}
		if actionFacts.Execution != actioncatalog.ExecutionPlanning &&
			actionFacts.Execution != actioncatalog.ExecutionReadOnly {
			return ErrUnavailable
		}
		if len(actionFacts.RequiredCapabilities) != 0 {
			return ErrUnavailable
		}
		if err := AuthorizeLocalAction(actor, user, actionFacts); err != nil {
			return err
		}
		if actionFacts.Targets == nil || actionFacts.Targets.Scope != actioncatalog.ResourceScopeObject ||
			!actionFacts.Targets.RequireUID || actionFacts.Budget == nil {
			return ErrUnavailable
		}

		snapshot, err := r.d.Targets.GetSnapshot(locked, target.Actor{Kind: target.ActorUser, ID: actor.ID}, selection.SnapshotRef)
		if err != nil || snapshot.ID != selection.SnapshotRef || snapshot.Validate() != nil ||
			snapshot.Owner != target.OrganizationOwner(target.LocalOrgID) || len(snapshot.Targets) != 1 {
			return ErrUnavailable
		}
		resolved := snapshot.Targets[0]
		identity := resolved.Identity
		if identity.Resource == "" || !desktopActionTargetAllowed(*actionFacts.Targets, identity) {
			return ErrForbidden
		}
		input := map[string]any{}
		decoder := json.NewDecoder(bytes.NewReader(action.CanonicalInputs))
		if err := decoder.Decode(&input); err != nil {
			return ErrInvalid
		}
		var trailing any
		if err := decoder.Decode(&trailing); err != io.EOF {
			return ErrInvalid
		}
		if input["kind"] != identity.Kind || input["namespace"] != identity.Namespace || input["name"] != identity.Name {
			return ErrForbidden
		}
		disableLogs, ok := input["disableLogs"].(bool)
		if !ok {
			return ErrInvalid
		}
		if !disableLogs && !desktopUserHasPermission(user, auth.PermDiagnosticsLogs) {
			return ErrForbidden
		}

		clusterOwner, err := r.d.Owners.ResolveClusterOwner(locked, identity.ClusterID)
		if err != nil {
			return ErrUnavailable
		}
		if !target.OwnerCompatible(snapshot.Owner, clusterOwner) {
			return ErrForbidden
		}

		credentialRecords, err := r.d.Credentials.List(locked, actor.ID)
		if err != nil {
			return ErrUnavailable
		}
		binding, err := ResolveLocalUserIdentityBinding(actor, identity.ClusterID, credentialRecords, r.d.Clock())
		if err != nil {
			return err
		}

		autonomyOwner := autonomy.OwnerScope{
			Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID,
		}
		policies, err := r.d.Autonomy.ListPolicies(locked, autonomyOwner, true)
		if err != nil {
			return ErrUnavailable
		}
		profiles, err := r.d.Autonomy.ListProfiles(locked, autonomyOwner, true)
		if err != nil {
			return ErrUnavailable
		}
		bindings, err := r.d.Autonomy.ListBindings(locked, autonomyOwner, true)
		if err != nil {
			return ErrUnavailable
		}
		scope := autonomy.ScopeRef{
			Kind: autonomy.ScopeAction, OrganizationID: target.LocalOrgID,
			ClusterID: identity.ClusterID, Namespace: identity.Namespace, ObjectUID: identity.UID,
			ActionID: action.Action.ID, ActionVersion: action.Action.Version,
		}
		applicablePolicies, applicableBindings, applicableProfiles, err :=
			desktopApplicableAutonomy(policies, profiles, bindings, autonomyOwner, scope, snapshot.GroupID)
		if err != nil {
			return err
		}

		now := r.d.Clock().UTC().Round(0)
		if now.IsZero() {
			return ErrUnavailable
		}
		catalogVersion, err := r.d.Catalog.Catalog.Version()
		if err != nil {
			return ErrUnavailable
		}
		catalogRevision, err := catalogDigestRevision(catalogVersion)
		if err != nil {
			return ErrUnavailable
		}
		fence, err := r.d.Coordinator.Current(locked)
		if err != nil || fence == 0 {
			return ErrUnavailable
		}

		policyDecision, policyRefs, profileRefs, bindingRefs := desktopEvaluateAutonomy(
			now, autonomyOwner, scope, snapshot, action.Action, actionFacts,
			applicablePolicies, applicableProfiles, applicableBindings,
		)
		revisionItems := []Revision{
			{Domain: "phase3-fence", Ref: "local", Value: fence},
			{Domain: "target-group", Ref: snapshot.GroupID, Value: snapshot.GroupRevision},
			{Domain: "credential-user", Ref: identity.ClusterID, Value: uint64(binding.CredentialVersion)},
			{Domain: "local-user-rbac", Ref: user.ID, Value: LocalUserRBACRevision(user)},
			{Domain: "action-catalog", Ref: "builtin", Value: catalogRevision},
		}
		for _, ref := range policyRefs {
			revisionItems = append(revisionItems, Revision{Domain: "autonomy-policy", Ref: ref.Ref, Value: ref.Revision})
		}
		for _, ref := range profileRefs {
			revisionItems = append(revisionItems, Revision{Domain: "autonomy-profile", Ref: ref.Ref, Value: ref.Revision})
		}
		for _, ref := range bindingRefs {
			revisionItems = append(revisionItems, Revision{Domain: "autonomy-binding", Ref: ref.Ref, Value: ref.Revision})
		}
		for i := range revisionItems {
			for j := 0; j < i; j++ {
				if revisionItems[i].Domain == revisionItems[j].Domain && revisionItems[i].Ref == revisionItems[j].Ref {
					return ErrUnavailable
				}
			}
		}
		rawSnapshot, err := json.Marshal(snapshot.Canonical())
		if err != nil {
			return ErrUnavailable
		}
		approval := desktopApprovalRequirements(actionFacts, policyDecision)
		facts = TrustedPlanFacts{
			Owner: owner,
			Target: TargetBinding{
				SnapshotRef: snapshot.ID, SnapshotDigest: Digest(rawSnapshot),
				TargetGroupID: snapshot.GroupID, TargetGroupRevision: snapshot.GroupRevision,
			},
			Identities: []IdentityBinding{binding},
			Provenance: Provenance{Initiator: actor, TriggerKind: "user", TriggerRef: snapshot.ID, CreatedAt: now},
			Revisions:  RevisionVector{FenceDomain: "local", FenceRevision: fence, Items: revisionItems}.canonical(),
			Policy:     policyDecision,
			Approvals:  approval,
			Expiry:     ExpiryConstraints{CommitExpiresAt: now.Add(5 * time.Minute)},
		}
		return nil
	})
	if err != nil {
		return TrustedPlanFacts{}, err
	}
	if err := facts.Revisions.Validate(); err != nil {
		return TrustedPlanFacts{}, ErrUnavailable
	}
	return facts, nil
}

func desktopActionTargetAllowed(constraints actioncatalog.TargetConstraints, identity target.TargetIdentity) bool {
	for _, kind := range constraints.AllowedKinds {
		if kind.Group == identity.Group && kind.Version == identity.Version && kind.Kind == identity.Kind && kind.Resource == identity.Resource {
			if kind.Scope == actioncatalog.ResourceScopeNamespace && identity.Namespace != "" {
				return true
			}
			if kind.Scope == actioncatalog.ResourceScopeCluster && identity.Namespace == "" {
				return true
			}
		}
	}
	return false
}

func desktopApplicableAutonomy(policies []autonomy.Policy, profiles []autonomy.Profile, bindings []autonomy.Binding,
	owner autonomy.OwnerScope, scope autonomy.ScopeRef, targetGroupID string) ([]autonomy.Policy, []autonomy.Binding, []autonomy.Profile, error) {
	var matchedPolicies []autonomy.Policy
	for _, policy := range policies {
		if policy.Validate() != nil || !policy.Owner.Equal(owner) {
			return nil, nil, nil, ErrUnavailable
		}
		if policy.Lifecycle == autonomy.Active {
			if policy.Scope.Kind == autonomy.ScopeWorkload {
				return nil, nil, nil, ErrUnavailable
			}
			if desktopAutonomyScopeApplies(policy.Scope, scope, targetGroupID) {
				matchedPolicies = append(matchedPolicies, policy)
			}
		}
	}
	var matchedBindings []autonomy.Binding
	profileIDs := map[string]bool{}
	for _, binding := range bindings {
		if binding.Validate() != nil || !binding.Owner.Equal(owner) {
			return nil, nil, nil, ErrUnavailable
		}
		if binding.Lifecycle == autonomy.Active {
			if binding.Scope.Kind == autonomy.ScopeWorkload {
				return nil, nil, nil, ErrUnavailable
			}
			if desktopAutonomyScopeApplies(binding.Scope, scope, targetGroupID) {
				matchedBindings = append(matchedBindings, binding)
				profileIDs[binding.ProfileID] = true
			}
		}
	}
	var matchedProfiles []autonomy.Profile
	for _, profile := range profiles {
		if profile.Validate() != nil || !profile.Owner.Equal(owner) {
			return nil, nil, nil, ErrUnavailable
		}
		if profileIDs[profile.ID] && profile.Lifecycle == autonomy.Active {
			matchedProfiles = append(matchedProfiles, profile)
			delete(profileIDs, profile.ID)
		}
	}
	if len(profileIDs) != 0 {
		return nil, nil, nil, ErrUnavailable
	}
	return matchedPolicies, matchedBindings, matchedProfiles, nil
}

func desktopAutonomyScopeApplies(binding, targetScope autonomy.ScopeRef, targetGroupID string) bool {
	if binding.OrganizationID != targetScope.OrganizationID ||
		(binding.TeamID != "" && binding.TeamID != targetScope.TeamID) {
		return false
	}
	switch binding.Kind {
	case autonomy.ScopeOrganization:
		return true
	case autonomy.ScopeCluster:
		return binding.ClusterID == targetScope.ClusterID
	case autonomy.ScopeNamespace:
		return binding.ClusterID == targetScope.ClusterID && binding.Namespace == targetScope.Namespace
	case autonomy.ScopeObject:
		return binding.ClusterID == targetScope.ClusterID && binding.ObjectUID == targetScope.ObjectUID
	case autonomy.ScopeAction:
		return binding.ClusterID == targetScope.ClusterID && binding.ObjectUID == targetScope.ObjectUID &&
			binding.ActionID == targetScope.ActionID && binding.ActionVersion == targetScope.ActionVersion
	case autonomy.ScopeTargetGroup:
		return binding.TargetGroupID == targetGroupID
	default:
		return false
	}
}

func desktopEvaluateAutonomy(now time.Time, owner autonomy.OwnerScope, scope autonomy.ScopeRef, snapshot target.TargetSnapshot,
	action ActionRef, facts actioncatalog.ActionFacts, policies []autonomy.Policy, profiles []autonomy.Profile,
	bindings []autonomy.Binding) (PolicyDecision, []PolicyFactRef, []PolicyFactRef, []PolicyFactRef) {
	if len(policies) == 0 {
		effective := &autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0}
		actionDecision := ActionPolicyDecision{
			Action: action, Decision: string(autonomy.Observe), Allowed: false, MutatingAllowed: false,
			Risk: 0, Effective: effective, ReasonCodes: []string{"no_applicable_policy"}, UnknownInputs: []string{"policies"},
		}
		return PolicyDecision{
			Version: PolicyDecisionVersion, NoApplicablePolicy: true, Decision: string(autonomy.Observe),
			Allowed: false, MutatingAllowed: false, Risk: 0, Effective: effective,
			ReasonCodes: []string{"no_applicable_policy"}, UnknownInputs: []string{"policies"},
			ActionDecisions: []ActionPolicyDecision{actionDecision},
		}, nil, nil, nil
	}
	budgetFactsKnown := true
	for _, policy := range policies {
		if len(policy.Constraints.Budgets) != 0 {
			budgetFactsKnown = false
		}
	}
	for _, profile := range profiles {
		if len(profile.Constraints.Budgets) != 0 {
			budgetFactsKnown = false
		}
	}
	input := autonomy.Input{
		At: now, Scope: scope, TargetOwner: owner, ScopeFactsKnown: true,
		Policies: policies, Profiles: profiles, Bindings: bindings,
		PolicySource:  autonomy.SourceAvailable,
		ProfileSource: desktopSource(len(profiles)), BindingSource: desktopSource(len(bindings)),
		TargetGroupSource: autonomy.SourceAvailable, TargetGroupID: snapshot.GroupID,
		TargetGroupRevision: snapshot.GroupRevision,
		Action:              &autonomy.ActionRef{ID: action.ID, Version: action.Version},
		Mutating:            facts.Execution == actioncatalog.ExecutionMutating,
		Risk:                facts.Risk.Score, RiskKnown: true,
		ApprovalFactsKnown: true, BudgetFactsKnown: budgetFactsKnown, BudgetAvailable: budgetFactsKnown,
	}
	results, err := autonomy.EvaluateActions([]autonomy.ActionEvaluation{{Action: autonomy.ActionRef{ID: action.ID, Version: action.Version}, Input: input}})
	if err != nil || len(results) != 1 {
		effective := &autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0}
		policyRefs := autonomyModelsToPlanRefs(policies, func(p autonomy.Policy) (string, uint64) { return p.ID, p.Revision })
		profileRefs := autonomyModelsToPlanRefs(profiles, func(p autonomy.Profile) (string, uint64) { return p.ID, p.Revision })
		bindingRefs := autonomyModelsToPlanRefs(bindings, func(p autonomy.Binding) (string, uint64) { return p.ID, p.Revision })
		ad := ActionPolicyDecision{Action: action, Decision: string(autonomy.Observe), Risk: facts.Risk.Score,
			Effective: effective, ReasonCodes: []string{"policy_unavailable"}, UnknownInputs: []string{"policies"}}
		decision := PolicyDecision{Version: PolicyDecisionVersion, Decision: string(autonomy.Observe), Risk: facts.Risk.Score,
			Effective: effective, ReasonCodes: []string{"policy_unavailable"}, UnknownInputs: []string{"policies"},
			ActionDecisions: []ActionPolicyDecision{ad}, Policies: policyRefs, Profiles: profileRefs, Bindings: bindingRefs}
		return decision, policyRefs, profileRefs, bindingRefs
	}
	result := results[0].Decision
	effective := result.Effective
	actionDecision := ActionPolicyDecision{
		Action: action, Decision: string(result.Mode), Allowed: result.Allowed, MutatingAllowed: result.MutatingAllowed,
		Risk: facts.Risk.Score, Effective: &effective, ReasonCodes: result.ReasonCodes, UnknownInputs: result.UnknownInputs,
	}
	decision := PolicyDecision{
		Version: PolicyDecisionVersion, Decision: string(result.Mode), Allowed: result.Allowed,
		MutatingAllowed: result.MutatingAllowed, Risk: facts.Risk.Score, Effective: &effective,
		ReasonCodes: result.ReasonCodes, UnknownInputs: result.UnknownInputs,
		ActionDecisions: []ActionPolicyDecision{actionDecision},
	}
	policyRefs := autonomyModelsToPlanRefs(policies, func(p autonomy.Policy) (string, uint64) { return p.ID, p.Revision })
	profileRefs := autonomyModelsToPlanRefs(profiles, func(p autonomy.Profile) (string, uint64) { return p.ID, p.Revision })
	bindingRefs := autonomyModelsToPlanRefs(bindings, func(p autonomy.Binding) (string, uint64) { return p.ID, p.Revision })
	decision.Policies, decision.Profiles, decision.Bindings = policyRefs, profileRefs, bindingRefs
	return decision, policyRefs, profileRefs, bindingRefs
}

func desktopUserHasPermission(user *auth.UserInfo, required auth.Permission) bool {
	if user == nil {
		return false
	}
	for _, permission := range user.Permissions {
		if permission == required {
			return true
		}
	}
	return false
}

func autonomyModelsToPlanRefs[T any](items []T, fields func(T) (string, uint64)) []PolicyFactRef {
	out := make([]PolicyFactRef, 0, len(items))
	for _, item := range items {
		ref, revision := fields(item)
		out = append(out, PolicyFactRef{Ref: ref, Revision: revision})
	}
	return out
}

func autonomyPolicyRefs(in []autonomy.Revision) []PolicyFactRef {
	out := make([]PolicyFactRef, 0, len(in))
	for _, ref := range in {
		out = append(out, PolicyFactRef{Ref: ref.ID, Revision: ref.Revision})
	}
	return out
}

func desktopSource(count int) autonomy.SourceState {
	if count == 0 {
		return autonomy.SourceMissing
	}
	return autonomy.SourceAvailable
}

func desktopApprovalRequirements(facts actioncatalog.ActionFacts, decision PolicyDecision) ApprovalRequirements {
	var out ApprovalRequirements
	if facts.Approvals != nil {
		out.Quorum = facts.Approvals.Quorum
		out.RequireApproverDistinctFromInitiator = facts.Approvals.RequireApproverDistinctFromInitiator
		out.RequireDistinctApprovers = facts.Approvals.RequireDistinctApprovers
		out.AllowedApproverKinds = append(out.AllowedApproverKinds, facts.Approvals.AllowedApproverKinds...)
		out.RequiredScopes = append(out.RequiredScopes, facts.Approvals.RequiredScopes...)
	}
	if decision.Effective != nil {
		out.RequiredScopes = append(out.RequiredScopes, decision.Effective.RequiredApprovals...)
	}
	return out.canonical()
}

func catalogDigestRevision(version string) (uint64, error) {
	const prefix = "sha256:"
	if len(version) != len(prefix)+64 || version[:len(prefix)] != prefix {
		return 0, ErrUnavailable
	}
	raw, err := hex.DecodeString(version[len(prefix):])
	if err != nil || len(raw) != sha256.Size {
		return 0, ErrUnavailable
	}
	value := binary.BigEndian.Uint64(raw[:8])
	if value == 0 {
		value = 1
	}
	return value, nil
}

var _ TrustedPlanFactsResolver = (*DesktopTrustedPlanFactsResolver)(nil)
