// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// AutonomousSnapshotReader resolves only immutable, server-owned snapshots. It is intentionally
// independent of an interactive Target actor/session.
type AutonomousSnapshotReader interface {
	ResolveSnapshot(context.Context, string) (target.TargetSnapshot, error)
}

// AutonomousWebFactsDeps are the same trusted stores used by the interactive Web resolver, but
// with no CurrentUser or session authorization dependency. The Action Grant is evaluated against
// the Source ServicePrincipal itself; all credentials are resolved for that exact principal.
type AutonomousWebFactsDeps struct {
	Fence            func(context.Context, string) (uint64, error)
	Snapshots        AutonomousSnapshotReader
	Owners           target.OwnershipResolver
	Identities       *identity.Service
	Credentials      credential.PrincipalStore
	Grants           authorization.Evaluator
	LocalPermissions authorization.LocalPermissionGrantBackend
	Autonomy         WebPlanAutonomy
	Rollouts         autonomy.RolloutEvidenceReader
	Outcomes         authorization.OutcomeReader
	Catalog          CatalogAdapter
	DeploymentID     string
	Clock            func() time.Time
	// FenceDomain is "organization" for Web and "local" for standalone Desktop.
	FenceDomain string
}

// AutonomousWebFactsResolver resolves one exact Action for one Source ServicePrincipal. The
// processor principal is deliberately not consulted for Action authorization or credentials.
type AutonomousWebFactsResolver struct{ d AutonomousWebFactsDeps }

func NewAutonomousWebFactsResolver(d AutonomousWebFactsDeps) (*AutonomousWebFactsResolver, error) {
	if d.Fence == nil || d.Snapshots == nil || d.Owners == nil || d.Identities == nil ||
		d.Credentials == nil || d.Grants == nil || d.Autonomy == nil || d.Outcomes == nil ||
		d.Catalog.Catalog == nil || !validID(d.DeploymentID) {
		return nil, ErrUnavailable
	}
	if d.Clock == nil {
		d.Clock = time.Now
	}
	var err error
	d.FenceDomain, err = normalizeAutonomousFenceDomain(d.FenceDomain)
	if err != nil {
		return nil, err
	}
	return &AutonomousWebFactsResolver{d: d}, nil
}

// normalizeAutonomousFenceDomain keeps backend selection explicit while preserving the
// existing Web default for callers that predate standalone Desktop composition.
func normalizeAutonomousFenceDomain(domain string) (string, error) {
	if domain == "" {
		return "organization", nil
	}
	if domain != "organization" && domain != "local" {
		return "", ErrInvalid
	}
	return domain, nil
}

func (r *AutonomousWebFactsResolver) ResolveAutonomousPlanFacts(ctx context.Context, req AutonomousFactsRequest) (AutonomousPlanFacts, error) {
	if r == nil || ctx == nil || ctx.Err() != nil || req.Owner.Validate() != nil ||
		req.Processor.validate() != nil || req.Processor.Kind != string(identity.PrincipalService) ||
		req.Processor.ID == req.Processing.SourcePrincipal().ID || req.Target.Validate() != nil {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	receipt := req.Processing.Receipt()
	principal := req.Processing.SourcePrincipal()
	if receipt.ValidateSnapshot() != nil || receipt.OrganizationID != req.Owner.OrganizationID ||
		principal.Validate() != nil || principal.Kind != identity.PrincipalService ||
		principal.OrgID != req.Owner.OrganizationID || principal.TeamID != "" ||
		principal != receipt.SourcePrincipal || req.Target.SnapshotRef == "" {
		return AutonomousPlanFacts{}, ErrForbidden
	}

	before, err := r.d.Fence(ctx, req.Owner.OrganizationID)
	if err != nil || before == 0 {
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	now := r.d.Clock().UTC().Round(0)
	if now.IsZero() {
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	snapshot, err := r.d.Snapshots.ResolveSnapshot(ctx, req.Target.SnapshotRef)
	if err != nil || snapshot.ID != req.Target.SnapshotRef || snapshot.Validate() != nil ||
		snapshot.Owner != target.OrganizationOwner(req.Owner.OrganizationID) || len(snapshot.Targets) != 1 {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	resolved := snapshot.Targets[0]
	tid := resolved.Identity
	if tid.Validate() != nil || tid.Resource == "" || tid.UID == "" ||
		tid.ClusterID != req.Target.ClusterID || tid.Group != req.Target.APIGroup ||
		tid.Version != req.Target.APIVersion || tid.Kind != req.Target.Kind ||
		tid.Resource != req.Target.Resource || tid.Namespace != req.Target.Namespace ||
		tid.Name != req.Target.Name || tid.UID != req.Target.UID {
		return AutonomousPlanFacts{}, ErrConflict
	}
	clusterOwner, err := r.d.Owners.ResolveClusterOwner(ctx, tid.ClusterID)
	if err != nil || !target.OwnerCompatible(snapshot.Owner, clusterOwner) {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	clusterOwnerScope, err := clusterOwner.Scope()
	if err != nil {
		return AutonomousPlanFacts{}, ErrConflict
	}
	var snapshotClusterOwner target.OwnerScope
	ownerMatches := 0
	for _, observed := range snapshot.Owners {
		if observed.ClusterID == tid.ClusterID {
			snapshotClusterOwner = observed.Owner
			ownerMatches++
		}
	}
	if ownerMatches != 1 || snapshotClusterOwner.Validate() != nil || snapshotClusterOwner != clusterOwnerScope {
		return AutonomousPlanFacts{}, ErrConflict
	}

	operation, inputs, err := resolveAutonomousMapping(req.Processing)
	if err != nil || operation.Validate() != nil || len(inputs) != 1 || inputs[0].Action.Validate() != nil {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	normalized, _, err := r.d.Catalog.NormalizeOperation(ctx, operation, inputs)
	if err != nil || len(normalized.Actions) != 1 {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	inputs = normalized.Actions
	action := inputs[0].Action
	identityBinding, executionPrincipal, identityRevisions, grant, err := r.resolveSourceExecutionIdentity(
		ctx, req.Owner, clusterOwnerScope, tid.ClusterID, principal, operation, action, authorization.TargetRef{ClusterID: tid.ClusterID, Group: tid.Group,
			Version: tid.Version, Resource: tid.Resource, Namespace: tid.Namespace, Name: tid.Name, UID: tid.UID}, now)
	if err != nil || executionPrincipal != principal {
		return AutonomousPlanFacts{}, ErrForbidden
	}

	processingTarget := authorization.TargetRef{
		ClusterID: tid.ClusterID, Group: tid.Group, Version: tid.Version, Resource: tid.Resource,
		Namespace: tid.Namespace, Name: tid.Name, UID: tid.UID,
	}
	processingDecision, err := authorization.EvaluatePhase6ProcessingGrant(ctx, r.d.Grants,
		identity.PrincipalRef{Kind: identity.PrincipalService, ID: req.Processor.ID, OrgID: req.Owner.OrganizationID},
		req.Owner.OrganizationID, processingTarget)
	if err != nil || processingDecision.PrincipalRevision != req.Processor.Revision ||
		len(processingDecision.GrantIDs) == 0 || len(processingDecision.GrantIDs) != len(processingDecision.GrantRevisions) {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	processingAuthorization := ProcessingAuthorizationProvenance{
		OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID,
		PrincipalRevision: processingDecision.PrincipalRevision,
	}
	for i, grantID := range processingDecision.GrantIDs {
		processingAuthorization.Grants = append(processingAuthorization.Grants, AuthorizationRevision{
			ID: grantID, Revision: processingDecision.GrantRevisions[i],
		})
	}
	if processingDecision.DelegationID != "" || processingDecision.DelegationRevision != 0 {
		if processingDecision.DelegationID == "" || processingDecision.DelegationRevision == 0 {
			return AutonomousPlanFacts{}, ErrForbidden
		}
		processingAuthorization.Delegation = &AuthorizationRevision{
			ID: processingDecision.DelegationID, Revision: processingDecision.DelegationRevision,
		}
	}
	if processingAuthorization.Validate(req.Processor) != nil {
		return AutonomousPlanFacts{}, ErrForbidden
	}

	actionFacts, err := r.d.Catalog.ActionFacts(operation, action)
	if err != nil || actionFacts.Execution != actioncatalog.ExecutionMutating {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	localPermissionRevisions, err := r.resolveLocalPermissions(ctx, executionPrincipal, identityBinding.PrincipalRevision,
		req.Owner.OrganizationID, tid.ClusterID, clusterOwnerScope.TeamID, actionFacts.RequiredLocalPermissions, now)
	if err != nil {
		return AutonomousPlanFacts{}, err
	}
	var inputValues map[string]any
	if err := json.Unmarshal(inputs[0].CanonicalInputs, &inputValues); err != nil || inputValues == nil {
		return AutonomousPlanFacts{}, ErrInvalid
	}
	if disableLogs, present := inputValues["disableLogs"]; present {
		value, ok := disableLogs.(bool)
		if !ok || !value { // no interactive diagnostics permission is inherited by a ServicePrincipal
			return AutonomousPlanFacts{}, ErrForbidden
		}
	}

	policiesOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: req.Owner.OrganizationID}
	var policies []autonomy.Policy
	var profiles []autonomy.Profile
	var bindings []autonomy.Binding
	policies, err = r.d.Autonomy.ListPolicies(ctx, policiesOwner, true)
	if err != nil {
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	profiles, err = r.d.Autonomy.ListProfiles(ctx, policiesOwner, true)
	if err != nil {
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	bindings, err = r.d.Autonomy.ListBindings(ctx, policiesOwner, true)
	if err != nil {
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	scope := autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: req.Owner.OrganizationID,
		ClusterID: tid.ClusterID, Namespace: tid.Namespace, ObjectUID: tid.UID,
		ActionID: action.ID, ActionVersion: action.Version, TargetGroupID: snapshot.GroupID}
	applicablePolicies, applicableBindings, applicableProfiles, err := webApplicableAutonomy(
		policies, profiles, bindings, policiesOwner, scope, snapshot.GroupID, resolved)
	if err != nil {
		return AutonomousPlanFacts{}, err
	}
	decision, policyRefs, profileRefs, bindingRefs, err := desktopEvaluateAutonomy(
		now, policiesOwner, scope, snapshot, action, actionFacts,
		applicablePolicies, applicableProfiles, applicableBindings)
	if err != nil || len(decision.ActionDecisions) != 1 || decision.Effective == nil ||
		decision.Effective.Mode != autonomy.Autonomous || !decision.Allowed || !decision.MutatingAllowed {
		return AutonomousPlanFacts{}, ErrForbidden
	}

	revisions := append([]Revision(nil), identityRevisions...)
	revisions = append(revisions, localPermissionRevisions...)
	revisions = append(revisions, Revision{Domain: "processor-principal", Ref: req.Processor.ID, Value: req.Processor.Revision})
	for i, id := range grant.GrantIDs {
		revisions = append(revisions, Revision{Domain: "grant", Ref: id, Value: grant.GrantRevisions[i]})
	}
	if grant.DelegationID != "" {
		revisions = append(revisions, Revision{Domain: "delegation", Ref: grant.DelegationID, Value: grant.DelegationRevision})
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
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	revisions = append(revisions, Revision{Domain: "target-group", Ref: snapshot.GroupID, Value: snapshot.GroupRevision},
		Revision{Domain: "action-catalog", Ref: catalogVersion, Value: 1})

	rawSnapshot, err := json.Marshal(snapshot.Canonical())
	if err != nil {
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	approvals, err := autonomousApprovalRequirementsForActions([]actioncatalog.ActionFacts{actionFacts}, decision)
	if err != nil {
		return AutonomousPlanFacts{}, err
	}
	// The same Catalog contract check CommitPlan applies: Plan eligibility, target constraints,
	// capabilities, execution budget, Approval floor and strict inputs.
	if err := ValidateAutonomousCommitAction(r.d.Catalog.Catalog, normalized, inputs[0], resolved, approvals); err != nil {
		return AutonomousPlanFacts{}, err
	}
	budgets := make([]BudgetProvenance, 0, len(decision.Effective.BudgetRules))
	for _, rule := range decision.Effective.BudgetRules {
		budgets = append(budgets, BudgetProvenance{RuleID: rule.ID, Revision: rule.Revision,
			Dimension: string(rule.Dimension), Limit: rule.Limit})
	}
	sort.Slice(budgets, func(i, j int) bool { return budgets[i].RuleID < budgets[j].RuleID })
	if len(budgets) == 0 {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	var timeWindow *TimeWindowProvenance
	var windowRules []autonomy.TimeWindowRule
	for _, set := range decision.Effective.TimeWindowSets {
		windowRules = append(windowRules, set...)
	}
	if len(windowRules) > 0 {
		sort.Slice(windowRules, func(i, j int) bool { return windowRules[i].ID < windowRules[j].ID })
		window := windowRules[0]
		timeWindow = &TimeWindowProvenance{RuleRef: window.ID, RuleRevision: window.Revision,
			TimeZone: window.TimeZone, TZDataVersion: autonomy.PinnedTimeZoneDatabaseID}
	}
	var rollout *RolloutProvenance
	if r.d.Rollouts != nil {
		scope := autonomy.RolloutScope{DeploymentID: r.d.DeploymentID, OrganizationID: req.Owner.OrganizationID, ClusterID: tid.ClusterID}
		record, readErr := r.d.Rollouts.Read(ctx, scope)
		if readErr != nil || record.Revision == 0 || record.Validate() != nil || record.Config.Scope != scope ||
			record.Config.Stage == autonomy.RolloutObserveOnly {
			return AutonomousPlanFacts{}, ErrForbidden
		}
		rolloutTarget := autonomy.TargetRef{ClusterID: tid.ClusterID, APIGroup: tid.Group, APIVersion: tid.Version,
			Kind: tid.Kind, APIResource: tid.Resource, Namespace: tid.Namespace, Name: tid.Name, UID: tid.UID}
		actionAllowed, targetAllowed := false, false
		for _, candidate := range record.Config.Actions {
			if candidate == (autonomy.ActionRef{ID: action.ID, Version: action.Version}) {
				actionAllowed = true
				break
			}
		}
		for _, candidate := range record.Config.Targets {
			if candidate == rolloutTarget {
				targetAllowed = true
				break
			}
		}
		if !actionAllowed || !targetAllowed {
			return AutonomousPlanFacts{}, ErrForbidden
		}
		if record.Config.Stage == autonomy.RolloutControlledExpansion {
			basisMatched := false
			for _, profile := range applicableProfiles {
				if profile.ID == record.Config.Basis.ProfileID && profile.Revision == record.Config.Basis.ProfileRevision {
					basisMatched = true
					break
				}
			}
			if !basisMatched {
				return AutonomousPlanFacts{}, ErrForbidden
			}
		}
		rollout = &RolloutProvenance{ID: scope.Key(), Revision: record.Revision, Stage: string(record.Config.Stage), Target: rolloutTarget}
		revisions = append(revisions, Revision{Domain: "rollout", Ref: scope.Key(), Value: record.Revision})
	}
	triggerEvent := req.Processing.Trigger()
	eventVersion, err := strconv.ParseUint(triggerEvent.EventVersion, 10, 32)
	if err != nil || eventVersion == 0 {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	receiptDigest, err := trigger.ReceiptDigest(receipt)
	if err != nil {
		return AutonomousPlanFacts{}, ErrForbidden
	}
	prov := &AutonomousProvenance{
		SchemaVersion: AutonomousProvenanceVersion,
		Source: SourceProvenance{ID: receipt.SourceID, Type: receipt.SourceType, OrganizationID: receipt.OrganizationID,
			Revision: receipt.SourceRevision, MappingDigest: req.Processing.MappingDigest()},
		Trigger: TriggerProvenance{ID: receipt.TriggerID, EventType: receipt.EventType, EventVersion: uint32(eventVersion),
			ObservedAt: receipt.ObservedAt, CorrelationID: receipt.CorrelationID, PayloadDigest: receipt.PayloadDigest},
		SourcePrincipal:    PrincipalProvenance{Kind: string(principal.Kind), ID: principal.ID, Revision: identityBinding.PrincipalRevision},
		ProcessorPrincipal: req.Processor,
		Receipt:            ReceiptProvenance{ID: receipt.ID, Digest: receiptDigest, State: string(receipt.State), FencingEpoch: receipt.FencingEpoch},
		DeploymentID:       r.d.DeploymentID,
		Target: autonomy.TargetRef{ClusterID: tid.ClusterID, APIGroup: tid.Group, APIVersion: tid.Version,
			Kind: tid.Kind, APIResource: tid.Resource, Namespace: tid.Namespace, Name: tid.Name, UID: tid.UID},
		Action: action, ActionInputDigest: inputs[0].InputDigest, Budgets: budgets, TimeWindow: timeWindow, Rollout: rollout,
		ProcessingAuthorization: processingAuthorization.canonical(),
	}
	after, err := r.d.Fence(ctx, req.Owner.OrganizationID)
	if err != nil || after == 0 {
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	if after != before {
		return AutonomousPlanFacts{}, ErrConflict
	}
	facts := TrustedPlanFacts{
		Owner: req.Owner,
		Target: TargetBinding{SnapshotRef: snapshot.ID, SnapshotDigest: Digest(rawSnapshot),
			TargetGroupID: snapshot.GroupID, TargetGroupRevision: snapshot.GroupRevision},
		Identities: []IdentityBinding{identityBinding},
		Provenance: Provenance{Initiator: ActorRef{Kind: req.Processor.Kind, ID: req.Processor.ID},
			TriggerKind: TriggerKindAutonomous, TriggerRef: receipt.TriggerID, CreatedAt: now},
		Revisions: RevisionVector{FenceDomain: r.d.FenceDomain, FenceRevision: before, Items: revisions}.canonical(),
		Policy:    canonicalPolicyDecision(desktopAggregateActionDecisions(decision.ActionDecisions, policyRefs, profileRefs, bindingRefs)),
		Approvals: approvals, Expiry: ExpiryConstraints{CommitExpiresAt: now.Add(5 * time.Minute)},
		Autonomous: prov,
	}
	if err := facts.Revisions.Validate(); err != nil {
		return AutonomousPlanFacts{}, ErrUnavailable
	}
	return AutonomousPlanFacts{TrustedPlanFacts: facts, Target: req.Target, Operation: operation, Inputs: inputs}, nil
}

// resolveSourceExecutionIdentity binds the exact Source principal to one active identity,
// credential binding/version and Action Grant. It never accepts a processor/user fallback.
func (r *AutonomousWebFactsResolver) resolveSourceExecutionIdentity(ctx context.Context, owner OwnerScope,
	clusterOwner target.OwnerScope, clusterID string, source identity.PrincipalRef, operation OperationRef,
	action ActionRef, targetRef authorization.TargetRef, now time.Time) (IdentityBinding, identity.PrincipalRef, []Revision, authorization.GrantDecision, error) {
	if r == nil || source.Validate() != nil || source.Kind != identity.PrincipalService ||
		source.OrgID != owner.OrganizationID || source.TeamID != "" || owner.Validate() != nil ||
		clusterOwner.Validate() != nil || !validID(clusterID) || operation.Validate() != nil ||
		action.Validate() != nil || targetRef.Validate() != nil || targetRef.ClusterID != clusterID || now.IsZero() {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, authorization.GrantDecision{}, ErrForbidden
	}
	selector, err := encodeTechnicalPrincipal(source)
	if err != nil {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, authorization.GrantDecision{}, ErrForbidden
	}
	web := &WebTrustedPlanFactsResolver{d: WebTrustedPlanFactsDeps{
		Identities: r.d.Identities, Credentials: r.d.Credentials, Outcomes: r.d.Outcomes,
	}}
	binding, principal, revisions, err := web.resolveTechnicalIdentity(ctx, owner, clusterOwner, clusterID, selector, now)
	if err != nil || principal != source || binding.Validate() != nil || binding.Kind != IdentityBindingTechnical || binding.ClusterID != clusterID {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, authorization.GrantDecision{}, ErrForbidden
	}
	decision, err := r.d.Grants.EvaluateKubronGrant(ctx, authorization.GrantRequest{
		Principal: principal, OperationID: operation.ID, ActionID: action.ID, Target: targetRef,
	})
	if err != nil || !validWebGrantDecision(decision, binding.PrincipalRevision) {
		return IdentityBinding{}, identity.PrincipalRef{}, nil, authorization.GrantDecision{}, ErrForbidden
	}
	return binding, principal, revisions, decision, nil
}

func (r *AutonomousWebFactsResolver) resolveLocalPermissions(ctx context.Context, principal identity.PrincipalRef,
	principalRevision uint64, orgID, clusterID, teamID string, required []string, now time.Time) ([]Revision, error) {
	if len(required) == 0 {
		return nil, nil
	}
	if r.d.LocalPermissions == nil || principal.Validate() != nil || principal.Kind != identity.PrincipalService ||
		principal.OrgID != orgID || principal.TeamID != "" || principalRevision == 0 || !validID(clusterID) {
		return nil, ErrForbidden
	}
	seen := make(map[string]bool, len(required))
	for _, value := range required {
		permission := auth.Permission(value)
		if permission != auth.PermOperate || seen[value] {
			return nil, ErrForbidden
		}
		seen[value] = true
	}
	grants, err := r.d.LocalPermissions.ListLocalPermissionGrants(ctx, principal)
	if err != nil {
		return nil, ErrUnavailable
	}
	var selected []authorization.LocalPermissionGrant
	for _, grant := range grants {
		if grant.Permission == auth.PermOperate && grant.ClusterID == clusterID && grant.State == authorization.LocalPermissionActive {
			selected = append(selected, grant)
		}
	}
	if len(selected) != len(required) {
		return nil, ErrForbidden
	}
	revisions := make([]Revision, 0, len(selected))
	for _, grant := range selected {
		if grant.Validate() != nil || grant.Principal != principal || grant.PrincipalRevision != principalRevision ||
			grant.Principal.OrgID != orgID || grant.Permission != auth.PermOperate || grant.ClusterID != clusterID ||
			grant.TeamID != teamID || grant.State != authorization.LocalPermissionActive || !grant.ExpiresAt.After(now) {
			return nil, ErrForbidden
		}
		outcome, err := r.d.Outcomes.GetOutcome(ctx, orgID, grant.LastAuditEventID)
		if err != nil || outcome.EventID != grant.LastAuditEventID || outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != grant.Revision {
			return nil, ErrForbidden
		}
		revisions = append(revisions, Revision{Domain: "local-permission", Ref: grant.ID, Value: grant.Revision})
	}
	return revisions, nil
}

func resolveAutonomousMapping(processing trigger.ProcessingContext) (OperationRef, []ActionInput, error) {
	mapping, err := processing.StaticActionMapping()
	if err != nil {
		return OperationRef{}, nil, err
	}
	inputs, err := mapping.StaticInputs()
	if err != nil {
		return OperationRef{}, nil, err
	}
	return OperationRef{ID: mapping.OperationID, Version: mapping.OperationVersion}, []ActionInput{{
		Action: ActionRef{ID: mapping.CatalogID, Version: mapping.Version}, CanonicalInputs: inputs,
	}}, nil
}
