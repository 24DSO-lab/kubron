// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

// DesktopFactRevalidatorDeps are the dependencies for the Desktop fact revalidator.
type DesktopFactRevalidatorDeps struct {
	Graph          *phase3file.Store
	UserStore      UserStore
	CatalogVersion string
	FenceValidator plan.RevisionValidator
	Autonomy       AutonomyPolicyLister
	Profiles       AutonomyProfileLister
	Bindings       AutonomyBindingLister
	Outcomes       interface {
		GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error)
	}
	ProcessingAuthorization authorization.Evaluator
	TargetOwners            target.OwnershipResolver
	Clock                   func() time.Time
}

// UserStore is the interface for background user lookups during fact revalidation.
type UserStore interface {
	GetLocalUserForBackgroundCheck(userID string) (*auth.LocalUserInfo, error)
}

// AutonomyPolicyLister is the interface for reading autonomy policies during revalidation.
// It combines the discovery (ListPolicies) and trusted resolver (GetPolicyRevision) capabilities.
// Implemented by *autonomyrepo.File.
type AutonomyPolicyLister interface {
	autonomy.PolicyLister
	autonomy.PolicyRepository
}

// AutonomyProfileLister is the interface for reading autonomy profiles during revalidation.
// It combines the discovery (ListProfiles) and trusted resolver (GetProfileRevision) capabilities.
// Implemented by *autonomyrepo.File.
type AutonomyProfileLister interface {
	autonomy.ProfileLister
	autonomy.ProfileRepository
}

// AutonomyBindingLister is the interface for reading autonomy bindings during revalidation.
// It combines the discovery (ListBindings) and trusted resolver (GetBindingRevision) capabilities.
// Implemented by *autonomyrepo.File.
type AutonomyBindingLister interface {
	autonomy.BindingLister
	autonomy.BindingRepository
}

// DesktopFactRevalidator implements securitygate.FactRevalidator for Desktop mode.
//
// Every security-relevant domain of the committed Plan's RevisionVector is proven against its
// trusted source, exactly and fail-closed. There is no positive cache (PR #364): every call reads the
// sources again. The Web reference is pgstore.PlanRepository.ValidateForExecution; the rules are the same:
//   - the owner argument, the Plan and the repository lookup must name the same tenant (the local one);
//   - the expected revision set is derived from the stored Plan, every item must be expected with exactly
//     that value, every expected item must be present, and an unknown domain is a denial;
//   - a zero or missing expected revision or version is a denial, never "skip the comparison";
//   - identities are matched one by one (user + cluster + exact credential record version).
type DesktopFactRevalidator struct {
	graph          *phase3file.Store
	userStore      UserStore
	catalogVersion string
	fenceValidator plan.RevisionValidator
	autonomy       AutonomyPolicyLister
	profiles       AutonomyProfileLister
	bindings       AutonomyBindingLister
	outcomes       interface {
		GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error)
	}
	processingAuthorization authorization.Evaluator
	targetOwners            target.OwnershipResolver
	clock                   func() time.Time
}

// NewDesktopFactRevalidator creates a new Desktop fact revalidator.
func NewDesktopFactRevalidator(deps DesktopFactRevalidatorDeps) *DesktopFactRevalidator {
	if deps.Graph == nil || deps.UserStore == nil || deps.FenceValidator == nil ||
		deps.Autonomy == nil || deps.Profiles == nil || deps.Bindings == nil {
		panic("desktop fact revalidator: Graph, UserStore, FenceValidator, Autonomy, Profiles, Bindings are required")
	}
	if deps.Clock == nil {
		deps.Clock = time.Now
	}
	return &DesktopFactRevalidator{
		graph:                   deps.Graph,
		userStore:               deps.UserStore,
		catalogVersion:          deps.CatalogVersion,
		fenceValidator:          deps.FenceValidator,
		autonomy:                deps.Autonomy,
		profiles:                deps.Profiles,
		bindings:                deps.Bindings,
		outcomes:                deps.Outcomes,
		processingAuthorization: deps.ProcessingAuthorization,
		targetOwners:            deps.TargetOwners,
		clock:                   deps.Clock,
	}
}

var desktopLocalOwner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}

func stale(format string, args ...any) error {
	return fmt.Errorf("%w: %s", plan.ErrConflict, fmt.Sprintf(format, args...))
}

func unavailable(format string, args ...any) error {
	return fmt.Errorf("%w: %s", plan.ErrUnavailable, fmt.Sprintf(format, args...))
}

// ValidateFact implements securitygate.FactRevalidator. Every validation reads the trusted source.
func (r *DesktopFactRevalidator) ValidateFact(ctx context.Context, fact securitygate.Fact) error {
	if ctx.Err() != nil {
		return unavailable("context done")
	}
	switch f := fact.(type) {
	case securitygate.LocalUserFact:
		return r.validateLocalUser(f)
	case securitygate.LocalUserRBACFact:
		return r.validateLocalUserRBAC(f)
	case securitygate.PlanFact:
		return r.validatePlan(ctx, f)
	case securitygate.PlanBindingFact:
		return r.validatePlanBinding(ctx, f)
	case securitygate.CatalogFact:
		return r.validateCatalog(f)
	case securitygate.ClusterFact:
		return r.validateCluster(ctx, f)
	case securitygate.ClusterCredentialsFact:
		return r.validateClusterCredentials(ctx, f)
	case securitygate.AutonomyPolicyFact:
		return r.validateAutonomyPolicy(ctx, f)
	case securitygate.AutonomyProfileFact:
		return r.validateAutonomyProfile(ctx, f)
	case securitygate.AutonomyBindingFact:
		return r.validateAutonomyBinding(ctx, f)
	case securitygate.PlanRevisionFenceFact:
		// The fence is only meaningful together with the whole vector (ValidateForExecution).
		return unavailable("the revision fence is validated only with the complete revision vector")
	default:
		return unavailable("unknown fact kind %T", fact)
	}
}

// liveUser reads the user from the trusted, session-independent store and requires it to be exactly
// the expected, active user.
func (r *DesktopFactRevalidator) liveUser(userID string) (*auth.LocalUserInfo, error) {
	if userID == "" {
		return nil, unavailable("missing local user id")
	}
	info, err := r.userStore.GetLocalUserForBackgroundCheck(userID)
	if err != nil {
		return nil, fmt.Errorf("%w: local user unavailable", plan.ErrForbidden)
	}
	if info == nil || info.ID != userID {
		return nil, stale("local user identity mismatch")
	}
	if !info.Active {
		return nil, fmt.Errorf("%w: local user is not active", plan.ErrForbidden)
	}
	return info, nil
}

func (r *DesktopFactRevalidator) validateLocalUser(f securitygate.LocalUserFact) error {
	_, err := r.liveUser(f.UserID)
	return err
}

func (r *DesktopFactRevalidator) validateLocalUserRBAC(f securitygate.LocalUserRBACFact) error {
	if f.ExpectedDigest == "" {
		return unavailable("missing expected RBAC digest")
	}
	info, err := r.liveUser(f.UserID)
	if err != nil {
		return err
	}
	if info.RBACDigest == "" || info.RBACDigest != f.ExpectedDigest {
		return stale("local user RBAC changed")
	}
	return nil
}

func (r *DesktopFactRevalidator) storedPlan(ctx context.Context, planID string) (plan.Plan, error) {
	if r.graph.Plans == nil || planID == "" {
		return plan.Plan{}, unavailable("plan source unavailable")
	}
	stored, err := r.graph.Plans.GetPlan(ctx, desktopLocalOwner, planID)
	if err != nil {
		return plan.Plan{}, unavailable("plan unavailable")
	}
	if stored.ID != planID || !stored.Owner.Equal(desktopLocalOwner) || stored.Validate() != nil {
		return plan.Plan{}, stale("stored plan mismatch")
	}
	return stored, nil
}

func (r *DesktopFactRevalidator) validatePlan(ctx context.Context, f securitygate.PlanFact) error {
	_, err := r.storedPlan(ctx, f.PlanID)
	return err
}

// validatePlanBinding matches the full local-user identity of one cluster of the stored Plan:
// user, cluster and exact credential-store record version. The first identity of a user is never taken.
func (r *DesktopFactRevalidator) validatePlanBinding(ctx context.Context, f securitygate.PlanBindingFact) error {
	if f.ClusterID == "" || f.CredentialVersion == 0 {
		return unavailable("incomplete plan binding fact")
	}
	stored, err := r.storedPlan(ctx, f.PlanID)
	if err != nil {
		return err
	}
	matches := 0
	for _, ident := range stored.Payload.Identities {
		if ident.ClusterID != f.ClusterID {
			continue
		}
		switch ident.Kind {
		case plan.IdentityBindingLocalUser:
			if f.LocalUserID == "" || ident.LocalUserID != f.LocalUserID || ident.CredentialVersion != f.CredentialVersion {
				return stale("plan identity does not match the local-user binding")
			}
		case "", plan.IdentityBindingTechnical:
			if f.LocalUserID != "" || ident.Validate() != nil || ident.CredentialVersion != f.CredentialVersion {
				return stale("plan identity does not match the technical binding")
			}
			// The D1 Plan-bound reviewer re-resolves the principal, binding, credential
			// metadata and grants/delegation immediately before Kubernetes RBAC review.
		default:
			return stale("unsupported identity kind on Desktop")
		}
		matches++
	}
	if matches != 1 {
		return stale("plan has no unique identity for the cluster")
	}
	return nil
}

func (r *DesktopFactRevalidator) validateCatalog(f securitygate.CatalogFact) error {
	if f.CatalogVersion == "" || r.catalogVersion == "" || f.CatalogVersion != r.catalogVersion {
		return stale("catalog version mismatch")
	}
	return nil
}

// validateCluster checks the target group the Plan was bound to. The expected revision is mandatory.
func (r *DesktopFactRevalidator) validateTargetSnapshot(ctx context.Context, p plan.Plan) error {
	binding := p.Payload.Target
	if binding.SnapshotRef == "" || binding.SnapshotDigest == "" || binding.TargetGroupID == "" || binding.TargetGroupRevision == 0 {
		return unavailable("incomplete target snapshot binding")
	}
	if r.graph.Target == nil {
		return unavailable("target snapshot source unavailable")
	}
	viewer := target.Viewer{Scopes: []target.OwnerScope{target.OrganizationOwner(target.LocalOrgID)}}
	snapshot, err := r.graph.Target.GetSnapshot(ctx, viewer, binding.SnapshotRef)
	if err != nil {
		return unavailable("target snapshot unavailable")
	}
	if snapshot.ID != binding.SnapshotRef || snapshot.Validate() != nil ||
		snapshot.GroupID != binding.TargetGroupID || snapshot.GroupRevision != binding.TargetGroupRevision ||
		snapshot.Owner != target.OrganizationOwner(target.LocalOrgID) {
		return stale("target snapshot binding mismatch")
	}
	raw, err := json.Marshal(snapshot.Canonical())
	if err != nil {
		return unavailable("target snapshot encoding failed")
	}
	if digest := plan.Digest(raw); digest != binding.SnapshotDigest {
		return stale("target snapshot digest mismatch")
	}
	return nil
}

func (r *DesktopFactRevalidator) validateCluster(ctx context.Context, f securitygate.ClusterFact) error {
	if f.ClusterID == "" || f.Revision == 0 {
		return unavailable("missing expected target group revision")
	}
	if r.graph.Target == nil {
		return unavailable("target source unavailable")
	}
	viewer := target.Viewer{Scopes: []target.OwnerScope{{Kind: target.OwnerOrganization, OrgID: target.LocalOrgID}}}
	group, err := r.graph.Target.GetGroup(ctx, viewer, f.ClusterID)
	if err != nil {
		return stale("target group unavailable")
	}
	if group.ID != f.ClusterID || group.State != target.GroupActive {
		return stale("target group is not active")
	}
	if group.Owner.Kind != target.OwnerOrganization || group.Owner.OrgID != target.LocalOrgID {
		return stale("target group ownership mismatch")
	}
	if group.Revision != f.Revision {
		return stale("target group revision mismatch")
	}
	return nil
}

func desktopCredentialKindValid(kind credential.Kind) bool {
	switch kind {
	case credential.KindStatic, credential.KindClientCertificate, credential.KindOIDC, credential.KindEKS, credential.KindGKE,
		credential.KindAKS, credential.KindExec:
		return true
	}
	return false
}

// validateClusterCredentials proves the one credential-store record the Plan names: user-scoped, owned by
// the Plan's local user, for this cluster, at exactly the recorded version. Another valid credential is
// no evidence. A deleted/revoked record is absent and therefore denied. The credential store is keyed by
// owner (the local user), so the lookup is by user, never by organization.
func (r *DesktopFactRevalidator) validateClusterCredentials(ctx context.Context, f securitygate.ClusterCredentialsFact) error {
	if f.ClusterID == "" || f.LocalUserID == "" || f.CredentialVersion == 0 {
		return unavailable("incomplete credential fact")
	}
	if r.graph.Credentials == nil {
		return unavailable("credential source unavailable")
	}
	records, err := r.graph.Credentials.List(ctx, f.LocalUserID)
	if err != nil {
		return unavailable("credential source unavailable")
	}
	var found *credential.Meta
	for i := range records {
		rec := &records[i]
		if rec.ClusterID != f.ClusterID || rec.Scope != credential.ScopeUser || rec.OwnerID != f.LocalUserID {
			continue
		}
		if found != nil {
			return stale("ambiguous credential binding")
		}
		found = rec
	}
	if found == nil {
		return stale("credential binding is absent or revoked")
	}
	if found.ValidateAny() != nil || found.Version <= 0 || found.UpdatedAt.IsZero() || found.KeyID == "" ||
		found.EncFormat != credential.EncEnvelopeV1 || !desktopCredentialKindValid(found.Kind) {
		return stale("credential metadata is invalid")
	}
	if uint64(found.Version) != f.CredentialVersion {
		return stale("credential version mismatch")
	}
	if found.ExpiresAt != nil && !found.ExpiresAt.After(time.Now().UTC()) {
		return stale("credential is expired")
	}
	return nil
}

// The autonomy facts compare against the CURRENT head revision, not merely an existing historical one:
// a superseded revision must be rejected exactly as the Web reference does.
func (r *DesktopFactRevalidator) validateAutonomyPolicy(ctx context.Context, f securitygate.AutonomyPolicyFact) error {
	if f.PolicyID == "" || f.Revision == 0 {
		return unavailable("missing expected policy revision")
	}
	head, err := r.autonomy.GetPolicy(ctx, autonomyLocalOwner(), f.PolicyID)
	if err != nil {
		return stale("autonomy policy unavailable")
	}
	if head.ID != f.PolicyID {
		return stale("autonomy policy identity mismatch: expected %q, got %q", f.PolicyID, head.ID)
	}
	if head.Revision != f.Revision {
		return stale("autonomy policy revision mismatch: expected %d, current %d", f.Revision, head.Revision)
	}
	if head.Lifecycle != autonomy.Active {
		return stale("autonomy policy lifecycle is %q, expected %q", head.Lifecycle, autonomy.Active)
	}
	return nil
}

func (r *DesktopFactRevalidator) validateAutonomyProfile(ctx context.Context, f securitygate.AutonomyProfileFact) error {
	if f.ProfileID == "" || f.Revision == 0 {
		return unavailable("missing expected profile revision")
	}
	head, err := r.profiles.GetProfile(ctx, autonomyLocalOwner(), f.ProfileID)
	if err != nil {
		return stale("autonomy profile unavailable")
	}
	if head.ID != f.ProfileID || head.Revision != f.Revision || head.Lifecycle != autonomy.Active {
		return stale("autonomy profile changed or inactive")
	}
	return nil
}

func (r *DesktopFactRevalidator) validateAutonomyBinding(ctx context.Context, f securitygate.AutonomyBindingFact) error {
	if f.BindingID == "" || f.Revision == 0 {
		return unavailable("missing expected binding revision")
	}
	head, err := r.bindings.GetBinding(ctx, autonomyLocalOwner(), f.BindingID)
	if err != nil {
		return stale("autonomy binding unavailable")
	}
	if head.ID != f.BindingID || head.Revision != f.Revision || head.Lifecycle != autonomy.Active {
		return stale("autonomy binding changed or inactive")
	}
	return nil
}

// validateAutonomousProcessor independently proves the Organization-owned processor identity
// and its last successful Critical Audit outcome; it never relies on the Run initiator alone.
func (r *DesktopFactRevalidator) validateAutonomousProcessor(ctx context.Context, p plan.Plan, id string, revision uint64) error {
	if r == nil || r.graph == nil || r.graph.Identity == nil || r.outcomes == nil ||
		p.Payload.Autonomous == nil || id != p.Payload.Autonomous.ProcessorPrincipal.ID ||
		revision != p.Payload.Autonomous.ProcessorPrincipal.Revision || revision == 0 {
		return unavailable("processor identity evidence is unavailable")
	}
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: id, OrgID: p.Owner.OrganizationID}
	current, err := r.graph.Identity.Get(ctx, ref)
	if err != nil || current.Validate() != nil || current.Ref != ref || current.State != identity.IdentityActive ||
		current.Owner.Kind != identity.OwnerOrganization || current.Owner.OrgID != p.Owner.OrganizationID ||
		current.Owner.TeamID != "" || current.Revision != revision || current.LastAuditEventID == "" {
		return fmt.Errorf("%w: processor identity changed or inactive", plan.ErrForbidden)
	}
	outcome, err := r.outcomes.GetOutcome(ctx, p.Owner.OrganizationID, current.LastAuditEventID)
	if err != nil || outcome.EventID != current.LastAuditEventID || outcome.Result != audit.CriticalSucceeded ||
		outcome.ResourceRevision != current.Revision || outcome.Validate() != nil {
		return fmt.Errorf("%w: processor identity audit is unconfirmed", plan.ErrForbidden)
	}
	a := p.Payload.Autonomous
	if r.processingAuthorization == nil || a.ProcessingAuthorization.Validate(a.ProcessorPrincipal) != nil {
		return unavailable("processor processing authorization is unavailable")
	}
	targetRef := authorization.TargetRef{ClusterID: a.Target.ClusterID, Group: a.Target.APIGroup, Version: a.Target.APIVersion,
		Resource: a.Target.APIResource, Namespace: a.Target.Namespace, Name: a.Target.Name, UID: a.Target.UID}
	decision, err := authorization.EvaluatePhase6ProcessingGrant(ctx, r.processingAuthorization, ref, p.Owner.OrganizationID, targetRef)
	if err != nil || !desktopProcessingAuthorizationMatches(decision, a.ProcessingAuthorization) {
		return fmt.Errorf("%w: processor processing Grant or Delegation changed", plan.ErrForbidden)
	}
	return nil
}

func desktopProcessingAuthorizationMatches(decision authorization.GrantDecision, expected plan.ProcessingAuthorizationProvenance) bool {
	if !decision.Granted || decision.PrincipalRevision != expected.PrincipalRevision ||
		len(decision.GrantIDs) == 0 || len(decision.GrantIDs) != len(decision.GrantRevisions) {
		return false
	}
	actual := plan.ProcessingAuthorizationProvenance{
		OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID,
		PrincipalRevision: decision.PrincipalRevision,
	}
	for i, id := range decision.GrantIDs {
		actual.Grants = append(actual.Grants, plan.AuthorizationRevision{ID: id, Revision: decision.GrantRevisions[i]})
	}
	if decision.DelegationID != "" || decision.DelegationRevision != 0 {
		if decision.DelegationID == "" || decision.DelegationRevision == 0 {
			return false
		}
		actual.Delegation = &plan.AuthorizationRevision{ID: decision.DelegationID, Revision: decision.DelegationRevision}
	}
	actual = actual.Canonical()
	expected = expected.Canonical()
	if actual.OperationID != expected.OperationID || actual.ActionID != expected.ActionID ||
		actual.PrincipalRevision != expected.PrincipalRevision || len(actual.Grants) != len(expected.Grants) ||
		(actual.Delegation == nil) != (expected.Delegation == nil) {
		return false
	}
	for i := range actual.Grants {
		if actual.Grants[i] != expected.Grants[i] {
			return false
		}
	}
	return actual.Delegation == nil || *actual.Delegation == *expected.Delegation
}

// validateAutonomousLocalPermission proves the exact short-lived Operate grant used by
// the Source ServicePrincipal. The grant ID/revision are Plan-bound and re-read on every check.
func (r *DesktopFactRevalidator) validateAutonomousLocalPermission(ctx context.Context, p plan.Plan, id string, revision uint64) error {
	if r == nil || r.graph == nil || r.graph.Authorization == nil || r.targetOwners == nil ||
		r.outcomes == nil || p.Payload.Autonomous == nil || !identity.ValidID(id) || revision == 0 {
		return unavailable("local permission evidence is unavailable")
	}
	grant, err := r.graph.Authorization.GetLocalPermissionGrant(ctx, id)
	if err != nil || grant.Validate() != nil || grant.ID != id || grant.Revision != revision ||
		grant.State != authorization.LocalPermissionActive || grant.Permission != auth.PermOperate ||
		grant.Principal.Kind != identity.PrincipalService || grant.Principal.ID != p.Payload.Autonomous.SourcePrincipal.ID ||
		grant.Principal.OrgID != p.Owner.OrganizationID || grant.Principal.TeamID != "" ||
		grant.PrincipalRevision != p.Payload.Autonomous.SourcePrincipal.Revision ||
		grant.ClusterID != p.Payload.Autonomous.Target.ClusterID || !grant.ExpiresAt.After(r.clock().UTC()) {
		return fmt.Errorf("%w: local permission grant changed or expired", plan.ErrForbidden)
	}
	owner, err := r.targetOwners.ResolveClusterOwner(ctx, grant.ClusterID)
	if err != nil || owner.OrgID != grant.Principal.OrgID || owner.TeamID != grant.TeamID {
		return fmt.Errorf("%w: local permission cluster ownership changed", plan.ErrForbidden)
	}
	outcome, err := r.outcomes.GetOutcome(ctx, p.Owner.OrganizationID, grant.LastAuditEventID)
	if err != nil || outcome.EventID != grant.LastAuditEventID || outcome.Result != audit.CriticalSucceeded ||
		outcome.ResourceRevision != grant.Revision || outcome.Validate() != nil {
		return fmt.Errorf("%w: local permission audit is unconfirmed", plan.ErrForbidden)
	}
	return nil
}

func autonomyLocalOwner() autonomy.OwnerScope {
	return autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: target.LocalOrgID}
}

// expectedRevisions derives, from the stored Plan alone, exactly which revision items a complete
// Desktop vector must contain and with which value. The local-user-rbac item carries its digest in Ref.
func expectedDesktopRevisions(p plan.Plan, catalogVersion string, scheduled bool) (map[string]uint64, string, string, error) {
	exp := map[string]uint64{}
	add := func(domain, ref string, value uint64) error {
		if domain == "" || ref == "" || value == 0 {
			return unavailable("missing expected revision for %s", domain)
		}
		key := domain + "/" + ref
		if prior, ok := exp[key]; ok && prior != value {
			return stale("conflicting expected revision for %s", key)
		}
		exp[key] = value
		return nil
	}
	rv := p.Payload.Revisions
	if rv.FenceDomain != "local" || rv.FenceRevision == 0 {
		return nil, "", "", unavailable("missing local fence")
	}
	// FenceDomain/FenceRevision are RevisionVector envelope metadata, not entries in Items.
	// The owning Phase 3 coordinator validates the envelope; execution-time Desktop
	// revalidation proves each security domain against its own source below.
	if p.Payload.CatalogVersion == "" || p.Payload.CatalogVersion != catalogVersion {
		return nil, "", "", stale("catalog version mismatch")
	}
	if err := add("action-catalog", p.Payload.CatalogVersion, 1); err != nil {
		return nil, "", "", err
	}
	tg := p.Payload.Target
	if err := add("target-group", tg.TargetGroupID, tg.TargetGroupRevision); err != nil {
		return nil, "", "", err
	}
	if len(p.Payload.Identities) == 0 {
		return nil, "", "", unavailable("plan has no identity binding")
	}
	userID, rbac := "", ""
	clusters := map[string]struct{}{}
	technical := false
	autonomous := p.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous
	for _, ident := range p.Payload.Identities {
		if ident.Validate() != nil {
			return nil, "", "", stale("invalid identity binding on Desktop")
		}
		if _, dup := clusters[ident.ClusterID]; dup {
			return nil, "", "", stale("duplicate identity for cluster %s", ident.ClusterID)
		}
		clusters[ident.ClusterID] = struct{}{}
		switch ident.Kind {
		case plan.IdentityBindingLocalUser:
			if scheduled {
				return nil, "", "", fmt.Errorf("%w: scheduled runs require technical Execution Identity", plan.ErrForbidden)
			}
			if technical || (userID != "" && userID != ident.LocalUserID) {
				return nil, "", "", stale("mixed or multiple local-user identities")
			}
			userID = ident.LocalUserID
			if err := add("credential-user", ident.ClusterID, ident.CredentialVersion); err != nil {
				return nil, "", "", err
			}
		case "", plan.IdentityBindingTechnical:
			if userID != "" {
				return nil, "", "", stale("mixed local-user and technical identities")
			}
			technical = true
			if autonomous {
				// Autonomous facts use the shared Web resolver's canonical identity and
				// credential domains. The credential revision is keyed by the exact
				// credential binding, not by the target cluster.
				if err := add("identity", ident.PrincipalRef, ident.PrincipalRevision); err != nil {
					return nil, "", "", err
				}
				if err := add("credential-binding", ident.CredentialBindingRef, ident.CredentialBindingRevision); err != nil {
					return nil, "", "", err
				}
				if err := add("credential", ident.CredentialBindingRef, ident.CredentialVersion); err != nil {
					return nil, "", "", err
				}
			} else {
				if err := add("technical-principal", ident.PrincipalRef, ident.PrincipalRevision); err != nil {
					return nil, "", "", err
				}
				if err := add("technical-binding", ident.CredentialBindingRef, ident.CredentialBindingRevision); err != nil {
					return nil, "", "", err
				}
				if err := add("technical-credential", ident.ClusterID, ident.CredentialVersion); err != nil {
					return nil, "", "", err
				}
			}
		default:
			return nil, "", "", stale("unsupported identity kind on Desktop")
		}
	}
	if autonomous {
		a := p.Payload.Autonomous
		if a == nil || a.ProcessorPrincipal.Kind != string(identity.PrincipalService) ||
			!identity.ValidID(a.ProcessorPrincipal.ID) || a.ProcessorPrincipal.Revision == 0 ||
			p.Payload.Provenance.Initiator != (plan.ActorRef{Kind: a.ProcessorPrincipal.Kind, ID: a.ProcessorPrincipal.ID}) {
			return nil, "", "", unavailable("Autonomous Plan has no valid processor principal")
		}
		if err := add("processor-principal", a.ProcessorPrincipal.ID, a.ProcessorPrincipal.Revision); err != nil {
			return nil, "", "", err
		}
		if a.Rollout != nil {
			if err := add("rollout", a.Rollout.ID, a.Rollout.Revision); err != nil {
				return nil, "", "", err
			}
		}
	}
	if !technical {
		if err := add("local-user", userID, 1); err != nil {
			return nil, "", "", err
		}
		for _, item := range rv.Items {
			if item.Domain != "local-user-rbac" {
				continue
			}
			if rbac != "" || item.Value != 1 {
				return nil, "", "", stale("ambiguous RBAC revision")
			}
			rbac = item.Ref
		}
		if err := add("local-user-rbac", rbac, 1); err != nil {
			return nil, "", "", err
		}
	} else {
		if !scheduled && !autonomous {
			initiator := p.Payload.Provenance.Initiator
			if initiator.Kind != "user" || initiator.Validate() != nil {
				return nil, "", "", stale("technical Plan has no valid local initiator")
			}
			userID = initiator.ID
			if err := add("local-user", userID, 1); err != nil {
				return nil, "", "", err
			}
			for _, item := range rv.Items {
				if item.Domain != "local-user-rbac" {
					continue
				}
				if rbac != "" || item.Value != 1 {
					return nil, "", "", stale("ambiguous initiator RBAC revision")
				}
				rbac = item.Ref
			}
			if err := add("local-user-rbac", rbac, 1); err != nil {
				return nil, "", "", err
			}
		}
		grantCount := 0
		for _, item := range rv.Items {
			switch item.Domain {
			case "grant", "authorization-grant", "delegation", "authorization-delegation":
				if err := add(item.Domain, item.Ref, item.Value); err != nil {
					return nil, "", "", err
				}
				if item.Domain == "grant" || item.Domain == "authorization-grant" {
					grantCount++
				}
			case "local-permission":
				if !autonomous {
					return nil, "", "", unavailable("local permission is valid only for Autonomous Plans")
				}
				if err := add(item.Domain, item.Ref, item.Value); err != nil {
					return nil, "", "", err
				}
			}
		}
		if autonomous {
			localPermissionCount := 0
			for _, item := range rv.Items {
				if item.Domain == "local-permission" {
					localPermissionCount++
				}
			}
			if localPermissionCount != 1 {
				return nil, "", "", unavailable("Autonomous Plan must bind exactly one local permission grant")
			}
		}
		if grantCount == 0 {
			return nil, "", "", unavailable("technical Plan has no grant revisions")
		}
	}
	if !scheduled && !autonomous && (userID == "" || rbac == "") {
		return nil, "", "", unavailable("Plan has no initiator RBAC binding")
	}
	pol := p.Payload.Policy
	switch pol.Version {
	case 0:
		if pol.PolicyRef != "" {
			if err := add("autonomy-policy", pol.PolicyRef, pol.PolicyRevision); err != nil {
				return nil, "", "", err
			}
		}
		if pol.ProfileRef != "" {
			if err := add("autonomy-profile", pol.ProfileRef, pol.ProfileRevision); err != nil {
				return nil, "", "", err
			}
		}
		if pol.BindingRef != "" {
			if err := add("autonomy-binding", pol.BindingRef, pol.BindingRevision); err != nil {
				return nil, "", "", err
			}
		}
	case plan.PolicyDecisionVersion:
		for _, ref := range pol.Policies {
			if err := add("autonomy-policy", ref.Ref, ref.Revision); err != nil {
				return nil, "", "", err
			}
		}
		for _, ref := range pol.Profiles {
			if err := add("autonomy-profile", ref.Ref, ref.Revision); err != nil {
				return nil, "", "", err
			}
		}
		for _, ref := range pol.Bindings {
			if err := add("autonomy-binding", ref.Ref, ref.Revision); err != nil {
				return nil, "", "", err
			}
		}
	default:
		return nil, "", "", unavailable("unsupported policy decision version")
	}
	return exp, userID, rbac, nil
}

// ValidateForExecution implements securitygate.FactRevalidator. The owner argument, the Plan's owner and
// the stored Plan's owner must all be the local tenant; the Plan is re-read from the trusted repository and
// must be the same Plan (ID and digest). Every domain is then proven against its own source.
func (r *DesktopFactRevalidator) ValidateForExecution(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error {
	return r.validateForExecution(ctx, owner, p, false)
}

// ValidateScheduledForExecution revalidates the same technical identity, credential, policy,
// grant, delegation, target and catalog facts while omitting only the creator's local-user/RBAC
// revisions. The Schedule owner and Plan binding are checked by the caller; this method checks
// every remaining security fact against its trusted source. The shared fence is not a freshness
// requirement because unrelated File-graph writes advance it after Plan commit.
func (r *DesktopFactRevalidator) ValidateScheduledForExecution(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error {
	return r.validateForExecution(ctx, owner, p, true)
}

func (r *DesktopFactRevalidator) validateForExecution(ctx context.Context, owner plan.OwnerScope, p plan.Plan, scheduled bool) error {
	if ctx.Err() != nil {
		return unavailable("context done")
	}
	if owner.Validate() != nil || owner != desktopLocalOwner || !p.Owner.Equal(owner) {
		return fmt.Errorf("%w: tenant mismatch", plan.ErrForbidden)
	}
	if err := p.Validate(); err != nil {
		return stale("plan integrity")
	}
	stored, err := r.storedPlan(ctx, p.ID)
	if err != nil {
		return err
	}
	if stored.Digest != p.Digest {
		return stale("plan digest differs from the stored plan")
	}
	p = stored // from here on, only the trusted copy is used
	if err := r.validateTargetSnapshot(ctx, p); err != nil {
		return err
	}

	exp, userID, rbacDigest, err := expectedDesktopRevisions(p, r.catalogVersion, scheduled)
	if err != nil {
		return err
	}
	if !scheduled {
		if err := r.fenceValidator.ValidateRevisionVector(ctx, owner, p.Payload.Revisions); err != nil {
			return err
		}
	}
	// The shared fence is a snapshot-consistency token, not a durable Plan revision.
	// It advances on unrelated File-graph writes (including the Plan commit itself).
	// Execution therefore revalidates every security-relevant revision below against
	// its owning repository instead of requiring the global fence to remain unchanged.

	seen := make(map[string]bool, len(exp))
	phase3FenceSeen := false
	for _, item := range p.Payload.Revisions.Items {
		if scheduled && (item.Domain == "local-user" || item.Domain == "local-user-rbac") {
			continue
		}
		// Older Desktop Plan composers persisted the snapshot fence as an Items
		// marker as well as in the RevisionVector envelope. The autonomous Web
		// facts resolver uses the envelope only. Accept the legacy marker only
		// when it exactly mirrors that envelope; it is not an independent fact.
		if item.Domain == "phase3-fence" {
			if phase3FenceSeen || item.Ref != p.Payload.Revisions.FenceDomain ||
				item.Value != p.Payload.Revisions.FenceRevision {
				return stale("phase3 fence marker does not match revision vector envelope")
			}
			phase3FenceSeen = true
			continue
		}
		key := item.Domain + "/" + item.Ref
		want, ok := exp[key]
		if !ok {
			return unavailable("unexpected or unknown revision item %s", item.Domain)
		}
		if seen[key] {
			return stale("duplicate revision item %s", key)
		}
		if item.Value != want {
			return stale("revision value mismatch for %s", item.Domain)
		}
		seen[key] = true
		var ferr error
		switch item.Domain {
		case "action-catalog":
			ferr = r.ValidateFact(ctx, securitygate.CatalogFact{CatalogVersion: item.Ref})
		case "target-group":
			ferr = r.ValidateFact(ctx, securitygate.ClusterFact{ClusterID: item.Ref, Revision: item.Value})
		case "credential-user":
			ferr = r.ValidateFact(ctx, securitygate.ClusterCredentialsFact{ClusterID: item.Ref, LocalUserID: userID, CredentialVersion: item.Value})
		case "local-user":
			ferr = r.ValidateFact(ctx, securitygate.LocalUserFact{UserID: item.Ref})
		case "local-user-rbac":
			ferr = r.ValidateFact(ctx, securitygate.LocalUserRBACFact{UserID: userID, ExpectedDigest: item.Ref})
		case "autonomy-policy":
			ferr = r.ValidateFact(ctx, securitygate.AutonomyPolicyFact{PolicyID: item.Ref, Revision: item.Value})
		case "autonomy-profile":
			ferr = r.ValidateFact(ctx, securitygate.AutonomyProfileFact{ProfileID: item.Ref, Revision: item.Value})
		case "autonomy-binding":
			ferr = r.ValidateFact(ctx, securitygate.AutonomyBindingFact{BindingID: item.Ref, Revision: item.Value})
		case "identity", "credential-binding", "credential",
			"technical-principal", "technical-binding", "technical-credential",
			"grant", "authorization-grant", "delegation", "authorization-delegation":
			// Re-resolved by the shared D1 Plan-bound reviewer after this complete vector check.
		case "rollout":
			// The committed Run carries the immutable rollout scope/revision and each
			// Step carries the exact target binding. Rollout admission re-reads the
			// authoritative head before dispatch; here we bind the vector to provenance.
		case "processor-principal":
			ferr = r.validateAutonomousProcessor(ctx, p, item.Ref, item.Value)
		case "local-permission":
			ferr = r.validateAutonomousLocalPermission(ctx, p, item.Ref, item.Value)
		default:
			ferr = unavailable("unknown revision domain %s", item.Domain)
		}
		if ferr != nil {
			return ferr
		}
	}
	for key := range exp {
		if !seen[key] {
			return unavailable("required revision item %s is missing", key)
		}
	}
	if !scheduled && p.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous && (userID == "" || rbacDigest == "") {
		return unavailable("missing RBAC digest")
	}
	// Local-user credentials are checked here. Technical identity, credential, grants and
	// delegation are re-resolved by D1 immediately before the Kubernetes RBAC review.
	for _, ident := range p.Payload.Identities {
		if ident.Kind == plan.IdentityBindingLocalUser {
			if err := r.ValidateFact(ctx, securitygate.PlanBindingFact{
				PlanID: p.ID, LocalUserID: ident.LocalUserID, ClusterID: ident.ClusterID,
				CredentialVersion: ident.CredentialVersion,
			}); err != nil {
				return err
			}
			if err := r.ValidateFact(ctx, securitygate.ClusterCredentialsFact{
				ClusterID: ident.ClusterID, LocalUserID: ident.LocalUserID, CredentialVersion: ident.CredentialVersion,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}
