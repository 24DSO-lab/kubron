// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	identitydomain "github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/target"
)

// DesktopTargetSnapshots is the read-only Target service boundary used by the Desktop resolver.
type DesktopTargetSnapshots interface {
	GetSnapshot(context.Context, target.Actor, string) (target.TargetSnapshot, error)
	GetGroup(context.Context, target.Actor, string) (target.Group, error)
}

// DesktopCredentials exposes metadata only; the resolver never decrypts or reads credential secrets.
type DesktopCredentials interface {
	List(context.Context, string) ([]credential.Meta, error)
}

// DesktopTechnicalIdentityResolver derives the current technical identity binding from an opaque selector.
// Implementations must use the shared planidentity.TrustedResolver; caller-supplied revisions are never trusted.
type DesktopTechnicalIdentityResolver interface {
	ResolvePlanIdentityBinding(context.Context, OwnerScope, string, string) (IdentityBinding, identitydomain.PrincipalRef, error)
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
	Coordinator         *revisioncoord.Coordinator
	Targets             DesktopTargetSnapshots
	Owners              target.OwnershipResolver
	Credentials         DesktopCredentials
	TechnicalIdentities DesktopTechnicalIdentityResolver
	TechnicalGrants     authorization.Evaluator
	Autonomy            DesktopAutonomy
	CurrentUser         func() (*auth.UserInfo, error)
	Catalog             CatalogAdapter
	Clock               func() time.Time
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
		operation.Validate() != nil || len(operation.Actions) > 256 {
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
		now := r.d.Clock().UTC().Round(0)
		if now.IsZero() {
			return ErrUnavailable
		}

		snapshot, err := r.d.Targets.GetSnapshot(locked, target.Actor{Kind: target.ActorUser, ID: actor.ID}, selection.SnapshotRef)
		if err != nil || snapshot.ID != selection.SnapshotRef || snapshot.Validate() != nil ||
			snapshot.Owner != target.OrganizationOwner(target.LocalOrgID) || len(snapshot.Targets) != 1 {
			return ErrUnavailable
		}
		group, err := r.d.Targets.GetGroup(locked, target.Actor{Kind: target.ActorUser, ID: actor.ID}, snapshot.GroupID)
		if err != nil {
			return ErrUnavailable
		}
		if group.ID != snapshot.GroupID || group.Owner != snapshot.Owner || group.State != target.GroupActive ||
			group.Revision != snapshot.GroupRevision {
			return ErrConflict
		}
		resolved := snapshot.Targets[0]
		identity := resolved.Identity
		if identity.Resource == "" {
			return ErrUnavailable
		}

		clusterOwner, err := r.d.Owners.ResolveClusterOwner(locked, identity.ClusterID)
		if err != nil {
			return ErrUnavailable
		}
		if !target.OwnerCompatible(snapshot.Owner, clusterOwner) {
			return ErrForbidden
		}

		var binding IdentityBinding
		var grantDecision authorization.GrantDecision
		technical := selection.PrincipalRef != ""
		if technical {
			if len(operation.Actions) != 1 || operation.Actions[0].Action != (ActionRef{ID: desktopScaleActionID, Version: 1}) ||
				r.d.TechnicalIdentities == nil || r.d.TechnicalGrants == nil {
				return ErrForbidden
			}
			var principal identitydomain.PrincipalRef
			binding, principal, err = r.d.TechnicalIdentities.ResolvePlanIdentityBinding(
				locked, owner, selection.PrincipalRef, identity.ClusterID,
			)
			if err != nil || binding.Validate() != nil || principal.Validate() != nil ||
				binding.Kind != IdentityBindingTechnical || binding.ClusterID != identity.ClusterID {
				return ErrUnavailable
			}
			targetRef := authorization.TargetRef{
				ClusterID: identity.ClusterID, Group: identity.Group, Version: identity.Version,
				Resource: identity.Resource, Namespace: identity.Namespace, Name: identity.Name, UID: identity.UID,
			}
			grantDecision, err = r.d.TechnicalGrants.EvaluateKubronGrant(locked, authorization.GrantRequest{
				Principal: principal, OperationID: operation.Operation.ID,
				ActionID: operation.Actions[0].Action.ID, Target: targetRef,
			})
			if err != nil || !grantDecision.Granted || grantDecision.PrincipalRevision != binding.PrincipalRevision ||
				len(grantDecision.GrantIDs) == 0 || len(grantDecision.GrantIDs) != len(grantDecision.GrantRevisions) {
				return ErrForbidden
			}
		} else {
			credentialRecords, err := r.d.Credentials.List(locked, actor.ID)
			if err != nil {
				return ErrUnavailable
			}
			binding, err = ResolveLocalUserIdentityBinding(actor, identity.ClusterID, credentialRecords, now)
			if err != nil {
				return err
			}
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

		var actionDecisions []ActionPolicyDecision
		var actionFactsList []actioncatalog.ActionFacts
		policyRefs := []PolicyFactRef{}
		profileRefs := []PolicyFactRef{}
		bindingRefs := []PolicyFactRef{}
		seenActions := make(map[ActionRef]bool, len(operation.Actions))
		for _, actionInput := range operation.Actions {
			action := actionInput.Action
			if seenActions[action] {
				return ErrInvalid
			}
			seenActions[action] = true
			actionFacts, err := r.d.Catalog.ActionFacts(operation.Operation, action)
			if err != nil {
				return ErrUnavailable
			}
			// Same shared Phase 5 contract as the Web resolver and CommitPlan: a mutating Action is
			// representable only as the exact Scale Operation/Action pair, as the sole Action of the
			// Plan and only with an explicit technical (Assisted) selector.
			scaleExecution := technical && len(operation.Actions) == 1 &&
				Phase5AssistedWriteEligible(operation.Operation, action, actionFacts)
			if !ActionClassAllowedInPlan(operation.Operation, action, actionFacts) ||
				(actionFacts.Execution == actioncatalog.ExecutionMutating && !scaleExecution) {
				return ErrUnavailable
			}
			if len(actionFacts.RequiredCapabilities) != 0 {
				return ErrUnavailable
			}
			if err := AuthorizeLocalAction(actor, user, actionFacts); err != nil {
				return err
			}
			if actionFacts.Targets == nil || actionFacts.Targets.Scope != actioncatalog.ResourceScopeObject ||
				!actionFacts.Targets.RequireUID || actionFacts.Budget == nil ||
				(actionFacts.Targets.RequireResourceVersion && resolved.ResourceVersion == "") ||
				!desktopActionTargetAllowed(*actionFacts.Targets, identity) {
				return ErrForbidden
			}

			input := map[string]any{}
			decoder := json.NewDecoder(bytes.NewReader(actionInput.CanonicalInputs))
			if err := decoder.Decode(&input); err != nil || input == nil {
				return ErrInvalid
			}
			var trailing any
			if err := decoder.Decode(&trailing); err != io.EOF {
				return ErrInvalid
			}
			// Diagnostic Actions carry their target in canonical inputs. Scale binds its
			// target exclusively through the committed snapshot, never through UI input fields.
			if err := ValidateActionInputContract(r.d.Catalog.Catalog, operation.Operation, actionInput, identity); err != nil {
				return err
			}
			if disableLogsValue, exists := input["disableLogs"]; exists {
				disableLogs, ok := disableLogsValue.(bool)
				if !ok {
					return ErrInvalid
				}
				if !disableLogs && !desktopUserHasPermission(user, auth.PermDiagnosticsLogs) {
					return ErrForbidden
				}
			}

			scope := autonomy.ScopeRef{
				Kind: autonomy.ScopeAction, OrganizationID: target.LocalOrgID,
				ClusterID: identity.ClusterID, Namespace: identity.Namespace, ObjectUID: identity.UID,
				ActionID: action.ID, ActionVersion: action.Version, TargetGroupID: snapshot.GroupID,
			}
			applicablePolicies, applicableBindings, applicableProfiles, err :=
				desktopApplicableAutonomy(policies, profiles, bindings, autonomyOwner, scope, snapshot.GroupID, resolved)
			if err != nil {
				return err
			}
			actionDecision, actionPolicyRefs, actionProfileRefs, actionBindingRefs, err := desktopEvaluateAutonomy(
				now, autonomyOwner, scope, snapshot, action, actionFacts,
				applicablePolicies, applicableProfiles, applicableBindings,
			)
			if err != nil || len(actionDecision.ActionDecisions) != 1 {
				return ErrUnavailable
			}
			decision := actionDecision.ActionDecisions[0]
			actionDecisions = append(actionDecisions, decision)
			actionFactsList = append(actionFactsList, actionFacts)
			policyRefs, err = mergeDesktopPolicyRefs(policyRefs, actionPolicyRefs)
			if err != nil {
				return err
			}
			profileRefs, err = mergeDesktopPolicyRefs(profileRefs, actionProfileRefs)
			if err != nil {
				return err
			}
			bindingRefs, err = mergeDesktopPolicyRefs(bindingRefs, actionBindingRefs)
			if err != nil {
				return err
			}
		}

		policyDecision := desktopAggregateActionDecisions(actionDecisions, policyRefs, profileRefs, bindingRefs)
		catalogVersion, err := r.d.Catalog.Catalog.Version()
		if err != nil {
			return ErrUnavailable
		}
		fence, err := r.d.Coordinator.Current(locked)
		if err != nil || fence == 0 {
			return ErrUnavailable
		}

		revisionItems := []Revision{
			{Domain: "phase3-fence", Ref: "local", Value: fence},
			{Domain: "target-group", Ref: snapshot.GroupID, Value: snapshot.GroupRevision},
			{Domain: "action-catalog", Ref: catalogVersion, Value: 1},
		}
		if technical {
			revisionItems = append(revisionItems,
				Revision{Domain: "local-user", Ref: user.ID, Value: 1},
				Revision{Domain: "local-user-rbac", Ref: LocalUserRBACDigest(user), Value: 1},
				Revision{Domain: "technical-principal", Ref: binding.PrincipalRef, Value: binding.PrincipalRevision},
				Revision{Domain: "technical-binding", Ref: binding.CredentialBindingRef, Value: binding.CredentialBindingRevision},
				Revision{Domain: "technical-credential", Ref: identity.ClusterID, Value: binding.CredentialVersion},
			)
			for i, grantID := range grantDecision.GrantIDs {
				revisionItems = append(revisionItems, Revision{Domain: "grant", Ref: grantID, Value: grantDecision.GrantRevisions[i]})
			}
			if grantDecision.DelegationID != "" {
				revisionItems = append(revisionItems, Revision{Domain: "delegation", Ref: grantDecision.DelegationID, Value: grantDecision.DelegationRevision})
			}
		} else {
			revisionItems = append(revisionItems,
				Revision{Domain: "credential-user", Ref: identity.ClusterID, Value: uint64(binding.CredentialVersion)},
				Revision{Domain: "local-user", Ref: user.ID, Value: 1},
				Revision{Domain: "local-user-rbac", Ref: LocalUserRBACDigest(user), Value: 1},
			)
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
		approval, err := desktopApprovalRequirementsForActions(actionFactsList, policyDecision)
		if err != nil {
			return err
		}
		facts = TrustedPlanFacts{
			Owner: owner,
			Target: TargetBinding{
				SnapshotRef: snapshot.ID, SnapshotDigest: Digest(rawSnapshot),
				TargetGroupID: snapshot.GroupID, TargetGroupRevision: snapshot.GroupRevision,
			},
			Identities: []IdentityBinding{binding},
			Provenance: Provenance{Initiator: actor, TriggerKind: "user", TriggerRef: snapshot.ID, CreatedAt: now},
			Revisions:  RevisionVector{FenceDomain: "local", FenceRevision: fence, Items: revisionItems}.canonical(),
			Policy:     policyDecision, Approvals: approval,
			Expiry: ExpiryConstraints{CommitExpiresAt: now.Add(5 * time.Minute)},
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
	owner autonomy.OwnerScope, scope autonomy.ScopeRef, targetGroupID string, resolved target.ResolvedTarget) ([]autonomy.Policy, []autonomy.Binding, []autonomy.Profile, error) {
	var matchedPolicies []autonomy.Policy
	for _, policy := range policies {
		if policy.Validate() != nil || !policy.Owner.Equal(owner) {
			return nil, nil, nil, ErrUnavailable
		}
		if policy.Lifecycle == autonomy.Active {
			applies, err := desktopAutonomyScopeApplies(policy.Scope, scope, targetGroupID, resolved)
			if err != nil {
				return nil, nil, nil, err
			}
			if applies {
				// Applicability was proven against the trusted OwnerChain above. Project the matched record
				// into this exact action scope for the generic evaluator; constraints and revision stay intact.
				if policy.Scope.Kind == autonomy.ScopeWorkload {
					policy.Scope = scope
				}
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
			applies, err := desktopAutonomyScopeApplies(binding.Scope, scope, targetGroupID, resolved)
			if err != nil {
				return nil, nil, nil, err
			}
			if applies {
				if binding.Scope.Kind == autonomy.ScopeWorkload {
					binding.Scope = scope
				}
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

// AutonomyScopeApplies is the shared trusted applicability predicate used by Desktop discovery
// and PostgreSQL transactional completeness validation.
func AutonomyScopeApplies(binding, targetScope autonomy.ScopeRef, targetGroupID string, resolved target.ResolvedTarget) (bool, error) {
	return desktopAutonomyScopeApplies(binding, targetScope, targetGroupID, resolved)
}

func desktopAutonomyScopeApplies(binding, targetScope autonomy.ScopeRef, targetGroupID string, resolved target.ResolvedTarget) (bool, error) {
	if binding.OrganizationID != targetScope.OrganizationID ||
		(binding.TeamID != "" && binding.TeamID != targetScope.TeamID) {
		return false, nil
	}
	switch binding.Kind {
	case autonomy.ScopeOrganization:
		return true, nil
	case autonomy.ScopeCluster:
		return binding.ClusterID == targetScope.ClusterID, nil
	case autonomy.ScopeNamespace:
		return binding.ClusterID == targetScope.ClusterID && binding.Namespace == targetScope.Namespace, nil
	case autonomy.ScopeWorkload:
		if binding.ClusterID != targetScope.ClusterID || binding.Namespace != targetScope.Namespace {
			return false, nil
		}
		// Legacy name-only scopes cannot be trusted for Plan resolution.
		if binding.WorkloadUID == "" {
			return false, ErrUnavailable
		}
		if binding.WorkloadUID == resolved.Identity.UID {
			return true, nil
		}
		if resolved.OwnerChain == nil {
			return false, ErrUnavailable
		}
		for _, owner := range resolved.OwnerChain {
			if owner.ClusterID == binding.ClusterID && owner.Namespace == binding.Namespace && owner.UID == binding.WorkloadUID {
				return true, nil
			}
		}
		return false, nil
	case autonomy.ScopeObject:
		return binding.ClusterID == targetScope.ClusterID && binding.ObjectUID == targetScope.ObjectUID, nil
	case autonomy.ScopeAction:
		return binding.ClusterID == targetScope.ClusterID && binding.ObjectUID == targetScope.ObjectUID &&
			binding.ActionID == targetScope.ActionID && binding.ActionVersion == targetScope.ActionVersion, nil
	case autonomy.ScopeTargetGroup:
		return binding.TargetGroupID == targetGroupID, nil
	default:
		return false, nil
	}
}

func desktopEvaluateAutonomy(now time.Time, owner autonomy.OwnerScope, scope autonomy.ScopeRef, snapshot target.TargetSnapshot,
	action ActionRef, facts actioncatalog.ActionFacts, policies []autonomy.Policy, profiles []autonomy.Profile,
	bindings []autonomy.Binding) (PolicyDecision, []PolicyFactRef, []PolicyFactRef, []PolicyFactRef, error) {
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
		}, nil, nil, nil, nil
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
		return PolicyDecision{}, nil, nil, nil, ErrUnavailable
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
	actionDecision.Policies, actionDecision.Profiles, actionDecision.Bindings = policyRefs, profileRefs, bindingRefs
	decision.ActionDecisions = []ActionPolicyDecision{actionDecision}
	decision.Policies, decision.Profiles, decision.Bindings = policyRefs, profileRefs, bindingRefs
	return decision, policyRefs, profileRefs, bindingRefs, nil
}

func mergeDesktopPolicyRefs(existing, incoming []PolicyFactRef) ([]PolicyFactRef, error) {
	byRef := make(map[string]uint64, len(existing)+len(incoming))
	for _, ref := range existing {
		byRef[ref.Ref] = ref.Revision
	}
	for _, ref := range incoming {
		if revision, ok := byRef[ref.Ref]; ok && revision != ref.Revision {
			return nil, ErrUnavailable
		}
		byRef[ref.Ref] = ref.Revision
	}
	out := make([]PolicyFactRef, 0, len(byRef))
	for ref, revision := range byRef {
		out = append(out, PolicyFactRef{Ref: ref, Revision: revision})
	}
	return canonicalPolicyFactRefs(out), nil
}

func desktopAggregateActionDecisions(actions []ActionPolicyDecision, policies, profiles, bindings []PolicyFactRef) PolicyDecision {
	effective := autonomy.EffectiveConstraints{Mode: autonomy.Autonomous, MaxRisk: 100}
	allowed, mutatingAllowed := true, true
	allNoApplicable := len(actions) > 0
	var risk uint8
	var reasons, unknown []string
	var allowedSet map[autonomy.ActionRef]bool
	var windows []autonomy.TimeWindow
	windowsSet := false
	for _, action := range actions {
		mode := autonomy.Mode(action.Decision)
		if autonomyModeRank(mode) < autonomyModeRank(effective.Mode) {
			effective.Mode = mode
		}
		allowed = allowed && action.Allowed
		mutatingAllowed = mutatingAllowed && action.MutatingAllowed
		if action.Risk > risk {
			risk = action.Risk
		}
		if action.Effective != nil {
			if action.Effective.MaxRisk < effective.MaxRisk {
				effective.MaxRisk = action.Effective.MaxRisk
			}
			if action.Effective.AllowedActions != nil {
				next := make(map[autonomy.ActionRef]bool, len(action.Effective.AllowedActions))
				for _, ref := range action.Effective.AllowedActions {
					next[ref] = true
				}
				if allowedSet == nil {
					allowedSet = next
				} else {
					for ref := range allowedSet {
						if !next[ref] {
							delete(allowedSet, ref)
						}
					}
				}
			}
			effective.DeniedActions = append(effective.DeniedActions, action.Effective.DeniedActions...)
			effective.RequiredApprovals = append(effective.RequiredApprovals, action.Effective.RequiredApprovals...)
			effective.Budgets = append(effective.Budgets, action.Effective.Budgets...)
			effective.RequireVerification = effective.RequireVerification || action.Effective.RequireVerification
			effective.RequireRecovery = effective.RequireRecovery || action.Effective.RequireRecovery
			effective.RequireAudit = effective.RequireAudit || action.Effective.RequireAudit
			if len(action.Effective.AllowedTimeWindows) > 0 {
				if !windowsSet {
					windows = cloneDesktopWindows(action.Effective.AllowedTimeWindows)
					windowsSet = true
				} else {
					windows = intersectDesktopWindows(windows, action.Effective.AllowedTimeWindows)
				}
			}
		}
		if !containsString(action.ReasonCodes, "no_applicable_policy") {
			allNoApplicable = false
		}
		reasons = append(reasons, action.ReasonCodes...)
		unknown = append(unknown, action.UnknownInputs...)
	}
	if allowedSet != nil {
		if len(allowedSet) == 0 {
			allowed, mutatingAllowed = false, false
			reasons = append(reasons, "action_allowlist_conflict")
		} else {
			effective.AllowedActions = make([]autonomy.ActionRef, 0, len(allowedSet))
			for ref := range allowedSet {
				effective.AllowedActions = append(effective.AllowedActions, ref)
			}
		}
	}
	if windowsSet && len(windows) == 0 {
		effective.Mode, allowed, mutatingAllowed = autonomy.Observe, false, false
		reasons = append(reasons, "action_constraints_conflict")
	}
	if allNoApplicable {
		effective = autonomy.EffectiveConstraints{Mode: autonomy.Observe, MaxRisk: 0}
	}
	return PolicyDecision{
		Version: PolicyDecisionVersion, NoApplicablePolicy: allNoApplicable,
		Policies: canonicalPolicyFactRefs(policies), Profiles: canonicalPolicyFactRefs(profiles), Bindings: canonicalPolicyFactRefs(bindings),
		Decision: string(effective.Mode), Allowed: allowed, MutatingAllowed: mutatingAllowed && allowed,
		Risk: risk, Effective: &effective, ReasonCodes: uniqueSorted(reasons), UnknownInputs: uniqueSorted(unknown),
		ActionDecisions: append([]ActionPolicyDecision(nil), actions...),
	}
}

func autonomyModeRank(mode autonomy.Mode) int {
	switch mode {
	case autonomy.Observe:
		return 0
	case autonomy.Assisted:
		return 1
	case autonomy.Autonomous:
		return 2
	}
	return 0
}

func cloneDesktopWindows(in []autonomy.TimeWindow) []autonomy.TimeWindow {
	out := make([]autonomy.TimeWindow, len(in))
	for i, window := range in {
		out[i] = window
		out[i].Days = append([]time.Weekday(nil), window.Days...)
	}
	return out
}

func intersectDesktopWindows(a, b []autonomy.TimeWindow) []autonomy.TimeWindow {
	var out []autonomy.TimeWindow
	for _, x := range a {
		for _, y := range b {
			start, end := max(x.StartMinute, y.StartMinute), min(x.EndMinute, y.EndMinute)
			if start >= end {
				continue
			}
			days := []time.Weekday{}
			for _, dx := range x.Days {
				for _, dy := range y.Days {
					if dx == dy {
						days = append(days, dx)
					}
				}
			}
			if len(x.Days) == 0 {
				days = append(days, y.Days...)
			}
			if len(y.Days) == 0 {
				days = append(days, x.Days...)
			}
			if (len(x.Days) == 0 && len(y.Days) == 0) || len(days) > 0 {
				out = append(out, autonomy.TimeWindow{StartMinute: start, EndMinute: end, Days: days})
			}
		}
	}
	return out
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

func desktopSource(count int) autonomy.SourceState {
	if count == 0 {
		return autonomy.SourceMissing
	}
	return autonomy.SourceAvailable
}

func desktopApprovalRequirementsForActions(actionFacts []actioncatalog.ActionFacts, decision PolicyDecision) (ApprovalRequirements, error) {
	var out ApprovalRequirements
	var allowedKinds []string
	hasAllowedKinds := false
	for _, facts := range actionFacts {
		if facts.Approvals == nil {
			continue
		}
		if facts.Approvals.Quorum > out.Quorum {
			out.Quorum = facts.Approvals.Quorum
		}
		out.RequireApproverDistinctFromInitiator = out.RequireApproverDistinctFromInitiator || facts.Approvals.RequireApproverDistinctFromInitiator
		out.RequireDistinctApprovers = out.RequireDistinctApprovers || facts.Approvals.RequireDistinctApprovers
		if len(facts.Approvals.AllowedApproverKinds) > 0 {
			next := uniqueSorted(facts.Approvals.AllowedApproverKinds)
			if !hasAllowedKinds {
				allowedKinds, hasAllowedKinds = next, true
			} else {
				set := map[string]bool{}
				for _, value := range next {
					set[value] = true
				}
				filtered := []string{}
				for _, value := range allowedKinds {
					if set[value] {
						filtered = append(filtered, value)
					}
				}
				allowedKinds = filtered
				if len(allowedKinds) == 0 {
					return ApprovalRequirements{}, ErrUnavailable
				}
			}
		}
		out.RequiredScopes = append(out.RequiredScopes, facts.Approvals.RequiredScopes...)
	}
	if hasAllowedKinds {
		out.AllowedApproverKinds = allowedKinds
	}
	if decision.Effective != nil {
		out.RequiredScopes = append(out.RequiredScopes, decision.Effective.RequiredApprovals...)
	}
	return out.canonical(), nil
}

func autonomousApprovalRequirementsForActions(actionFacts []actioncatalog.ActionFacts, decision PolicyDecision) (ApprovalRequirements, error) {
	var out ApprovalRequirements
	var allowedKinds []string
	hasAllowedKinds := false
	if len(actionFacts) == 0 {
		return ApprovalRequirements{}, ErrForbidden
	}
	for _, facts := range actionFacts {
		contract := facts.AutonomousApprovals
		if facts.Execution != actioncatalog.ExecutionMutating || contract == nil {
			return ApprovalRequirements{}, ErrForbidden
		}
		if contract.Quorum > out.Quorum {
			out.Quorum = contract.Quorum
		}
		out.RequireApproverDistinctFromInitiator = out.RequireApproverDistinctFromInitiator || contract.RequireApproverDistinctFromInitiator
		out.RequireDistinctApprovers = out.RequireDistinctApprovers || contract.RequireDistinctApprovers
		if len(contract.AllowedApproverKinds) > 0 {
			next := uniqueSorted(contract.AllowedApproverKinds)
			if !hasAllowedKinds {
				allowedKinds, hasAllowedKinds = next, true
			} else {
				set := map[string]bool{}
				for _, value := range next {
					set[value] = true
				}
				filtered := []string{}
				for _, value := range allowedKinds {
					if set[value] {
						filtered = append(filtered, value)
					}
				}
				allowedKinds = filtered
				if len(allowedKinds) == 0 {
					return ApprovalRequirements{}, ErrForbidden
				}
			}
		}
		out.RequiredScopes = append(out.RequiredScopes, contract.RequiredScopes...)
	}
	if hasAllowedKinds {
		out.AllowedApproverKinds = allowedKinds
	}
	if decision.Effective != nil {
		out.RequiredScopes = append(out.RequiredScopes, decision.Effective.RequiredApprovals...)
	}
	return out.canonical(), nil
}

var _ TrustedPlanFactsResolver = (*DesktopTrustedPlanFactsResolver)(nil)
