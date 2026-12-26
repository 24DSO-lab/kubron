// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
)

type denyWebWorkerIdentityAdmin struct{}

func (denyWebWorkerIdentityAdmin) AuthorizeIdentityAdmin(context.Context, identity.ActorRef, identity.AdminAction, identity.OwnerScope) error {
	return identity.ErrForbidden
}

// NewWebExecutionIdentityService creates the session-independent identity reader used by the
// process-owned Worker and credential broker. Administrative mutations remain unavailable here.
func NewWebExecutionIdentityService(pg *pgstore.Store) (*identity.Service, error) {
	if pg == nil || pg.CriticalRecorder() == nil {
		return nil, identity.ErrUnavailable
	}
	owners := store.NewTargetOwnership(store.FromPostgres(pg))
	return identity.NewService(pg.IdentityBackend(), pg.CriticalRecorder(),
		denyWebWorkerIdentityAdmin{}, webIdentityClusterOwner{owners: owners})
}

type webIdentityAdminAuthorizer struct{ app *App }

func (w webIdentityAdminAuthorizer) authorizeOwner(ctx context.Context, actor identity.ActorRef, owner identity.OwnerScope) error {
	if ctx.Err() != nil || w.app == nil || w.app.auth == nil || actor.Kind != identity.ActorUser || owner.Validate() != nil {
		return identity.ErrForbidden
	}
	pg, ok := w.app.postgresStore()
	if !ok || owner.OrgID != pg.OrgID() {
		return identity.ErrForbidden
	}
	user, err := w.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword {
		return identity.ErrForbidden
	}
	switch owner.Kind {
	case identity.OwnerOrganization:
		_, err = w.app.auth.Check(auth.PermUsersManage)
	case identity.OwnerTeam:
		if _, orgAdmin := w.app.auth.Check(auth.PermUsersManage); orgAdmin == nil {
			return identity.ErrForbidden
		}
		err = w.app.auth.AuthorizeTeam(auth.PermClusterManage, owner.TeamID)
	default:
		return identity.ErrForbidden
	}
	if err != nil {
		return identity.ErrForbidden
	}
	return nil
}

func (w webIdentityAdminAuthorizer) AuthorizeIdentityAdmin(ctx context.Context, actor identity.ActorRef, _ identity.AdminAction, owner identity.OwnerScope) error {
	return w.authorizeOwner(ctx, actor, owner)
}

func (w webIdentityAdminAuthorizer) AuthorizeGrantAdmin(ctx context.Context, actor identity.ActorRef, principal identity.PrincipalRef, action authorization.AdminAction) error {
	switch action {
	case authorization.AdminGrantCreate, authorization.AdminGrantUpdate, authorization.AdminGrantRevoke:
	default:
		return identity.ErrForbidden
	}
	owner, err := principal.Owner()
	if err != nil {
		return identity.ErrForbidden
	}
	return w.authorizeOwner(ctx, actor, owner)
}

func (w webIdentityAdminAuthorizer) authorizeDelegationOwner(ctx context.Context, actor identity.ActorRef, ownerTeamID string) error {
	if ctx.Err() != nil || w.app == nil || w.app.auth == nil || actor.Kind != identity.ActorUser || !identity.ValidID(ownerTeamID) {
		return identity.ErrForbidden
	}
	if _, ok := w.app.postgresStore(); !ok {
		return identity.ErrForbidden
	}
	user, err := w.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword {
		return identity.ErrForbidden
	}
	// Delegation is always issued by the owning Team. Organization Admin is not a substitute.
	if _, orgAdmin := w.app.auth.Check(auth.PermUsersManage); orgAdmin == nil {
		return identity.ErrForbidden
	}
	allowed := false
	for _, teamID := range w.app.auth.TeamsWith(auth.PermClusterManage) {
		if teamID == ownerTeamID {
			allowed = true
			break
		}
	}
	if !allowed || w.app.auth.AuthorizeTeam(auth.PermClusterManage, ownerTeamID) != nil {
		return identity.ErrForbidden
	}
	return nil
}

func (w webIdentityAdminAuthorizer) AuthorizeDelegationAdmin(ctx context.Context, actor identity.ActorRef, ownerTeamID string, action authorization.AdminAction) error {
	switch action {
	case authorization.AdminDelegationCreate, authorization.AdminDelegationUpdate, authorization.AdminDelegationSuspend, authorization.AdminDelegationResume, authorization.AdminDelegationRevoke:
	default:
		return identity.ErrForbidden
	}
	return w.authorizeDelegationOwner(ctx, actor, ownerTeamID)
}

type webIdentityClusterOwner struct{ owners target.OwnershipResolver }

func (r webIdentityClusterOwner) ResolveClusterOwner(ctx context.Context, clusterID string) (identity.OwnerScope, error) {
	if r.owners == nil {
		return identity.OwnerScope{}, identity.ErrUnavailable
	}
	owner, err := r.owners.ResolveClusterOwner(ctx, clusterID)
	if err != nil {
		return identity.OwnerScope{}, identity.ErrNotFound
	}
	scope, err := owner.Scope()
	if err != nil {
		return identity.OwnerScope{}, identity.ErrUnavailable
	}
	if scope.Kind == target.OwnerOrganization {
		return identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: owner.OrgID}, nil
	}
	return identity.OwnerScope{Kind: identity.OwnerTeam, OrgID: owner.OrgID, TeamID: owner.TeamID}, nil
}

type webAuthorizationOwners struct {
	app    *App
	owners target.OwnershipResolver
}

func (r webAuthorizationOwners) ResolveTargetFacts(ctx context.Context, ref authorization.TargetRef) (authorization.TargetFacts, error) {
	if ctx.Err() != nil || r.app == nil || r.app.store == nil || r.owners == nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	owner, err := r.owners.ResolveClusterOwner(ctx, ref.ClusterID)
	if err != nil {
		return authorization.TargetFacts{}, authorization.ErrNotFound
	}
	meta, err := r.app.store.Clusters().Get(ref.ClusterID)
	if err != nil || meta == nil || meta.ID != ref.ClusterID {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	scope, err := owner.Scope()
	if err != nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	var ownerKind identity.OwnerKind
	switch scope.Kind {
	case target.OwnerOrganization:
		ownerKind = identity.OwnerOrganization
	case target.OwnerTeam:
		ownerKind = identity.OwnerTeam
	default:
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	return authorization.TargetFacts{OrgID: owner.OrgID, OwnerKind: ownerKind, TeamID: owner.TeamID, Environment: meta.Environment}, nil
}

type webIdentityStateReader struct{ identities *identity.Service }

func (r webIdentityStateReader) GetPrincipalState(ctx context.Context, principal identity.PrincipalRef) (identity.IdentityState, error) {
	if r.identities == nil {
		return "", authorization.ErrUnavailable
	}
	resolved, err := r.identities.Resolve(ctx, principal)
	if err != nil {
		return "", authorization.ErrNotFound
	}
	return resolved.State, nil
}

func (r webIdentityStateReader) GetPrincipalRevision(ctx context.Context, principal identity.PrincipalRef) (uint64, error) {
	if r.identities == nil {
		return 0, authorization.ErrUnavailable
	}
	resolved, err := r.identities.Resolve(ctx, principal)
	if err != nil || resolved.Revision == 0 {
		return 0, authorization.ErrUnavailable
	}
	return resolved.Revision, nil
}

func (r webIdentityStateReader) GetPrincipalOwner(ctx context.Context, principal identity.PrincipalRef) (identity.OwnerScope, error) {
	if r.identities == nil {
		return identity.OwnerScope{}, authorization.ErrUnavailable
	}
	resolved, err := r.identities.Resolve(ctx, principal)
	if err != nil {
		return identity.OwnerScope{}, authorization.ErrNotFound
	}
	return resolved.Owner, nil
}

type webActionFactsResolver struct{ catalog *actioncatalog.Catalog }

func (r webActionFactsResolver) ResolveActionFacts(ctx context.Context, operationID, actionID string) (authorization.ActionFacts, error) {
	if ctx.Err() != nil || r.catalog == nil {
		return authorization.ActionFacts{}, authorization.ErrUnavailable
	}
	facts, err := r.catalog.ActionFactsForIDs(operationID, actionID)
	if err != nil || facts.Historical {
		return authorization.ActionFacts{}, authorization.ErrNotFound
	}
	return authorization.ActionFacts{Destructive: facts.Execution == actioncatalog.ExecutionMutating}, nil
}

type webPlanAuthorizer struct{ app *App }

func (w webPlanAuthorizer) ResolveOwnerAndAuthorizePlan(ctx context.Context, actor plan.ActorRef, owner plan.OwnerScope, action string) (plan.OwnerScope, error) {
	if ctx.Err() != nil || w.app == nil || w.app.auth == nil || owner.Validate() != nil ||
		actor.Kind != string(identity.ActorUser) {
		return plan.OwnerScope{}, plan.ErrForbidden
	}
	user, err := w.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword {
		return plan.OwnerScope{}, plan.ErrForbidden
	}
	required, err := planPermissionForAction(action)
	if err != nil {
		return plan.OwnerScope{}, err
	}
	pg, ok := w.app.postgresStore()
	if !ok || owner.OrganizationID != pg.OrgID() {
		return plan.OwnerScope{}, plan.ErrForbidden
	}
	switch owner.Kind {
	case plan.OwnerTeam:
		member := false
		for _, teamID := range w.app.auth.TeamsWith(required) {
			if teamID == owner.TeamID {
				member = true
				break
			}
		}
		if !member {
			return plan.OwnerScope{}, plan.ErrForbidden
		}
	case plan.OwnerOrganization:
		// Organization-owned Plans are visible only to Organization Admins. Team membership
		// is not evidence of access to every cluster in the Organization.
		if _, err := w.app.auth.Check(auth.PermUsersManage); err != nil {
			return plan.OwnerScope{}, plan.ErrForbidden
		}
	default:
		return plan.OwnerScope{}, plan.ErrForbidden
	}
	return owner, nil
}

func (a *App) postgresStore() (*pgstore.Store, bool) {
	if a == nil || a.store == nil {
		return nil, false
	}
	p, ok := a.store.(interface{ PostgresStore() *pgstore.Store })
	if !ok || p.PostgresStore() == nil {
		return nil, false
	}
	return p.PostgresStore(), true
}

// initWebPlan creates a separate Plan Service for this exact Web session. All persistent
// repositories and the audit recorder are borrowed from the already-open shared pgstore.Store.
// ensureWebPlan rebuilds the Plan service only for a live Web session view.
func (a *App) ensureWebPlan() {
	if a == nil || !a.sessionView {
		return
	}
	a.initWebPlan()
}

func (a *App) initWebPlan() {
	if a.planCancel != nil {
		a.planCancel()
	}
	a.planCtx, a.planCancel = context.WithCancel(a.baseContext())
	fail := func(err error) { a.planService, a.planErr, a.webPlan = nil, err, false }
	pg, ok := a.postgresStore()
	if !ok || !a.sessionView || a.auth == nil || a.target == nil || a.autonomy == nil || a.planCatalog == nil {
		fail(plan.ErrUnavailable)
		return
	}
	drafts, err := pg.PlanDraftRepository()
	if err != nil {
		fail(err)
		return
	}
	commits, err := pg.PlanRepository()
	if err != nil {
		fail(err)
		return
	}
	recorder := a.criticalAudit
	if recorder == nil {
		fail(plan.ErrUnavailable)
		return
	}
	outcomes, ok := recorder.(authorization.OutcomeReader)
	if !ok {
		fail(plan.ErrUnavailable)
		return
	}
	owners := store.NewTargetOwnership(a.store)
	identityService, err := identity.NewService(pg.IdentityBackend(), recorder,
		webIdentityAdminAuthorizer{app: a}, webIdentityClusterOwner{owners: owners})
	if err != nil {
		fail(err)
		return
	}
	authzBackend := pg.AuthorizationBackend()
	grants, err := authorization.NewEvaluator(authorization.Deps{
		Grants: authzBackend, Delegations: authzBackend, Owners: webAuthorizationOwners{app: a, owners: owners},
		Principals:      webIdentityStateReader{identities: identityService},
		PrincipalOwners: webIdentityStateReader{identities: identityService},
		Actions:         webActionFactsResolver{catalog: a.planCatalog}, Outcomes: outcomes, Clock: authorization.ClockFunc(time.Now),
	})
	if err != nil {
		fail(err)
		return
	}
	facts, err := plan.NewWebTrustedPlanFactsResolver(plan.WebTrustedPlanFactsDeps{
		Fence: pg.OrganizationRevision, Targets: a.target, Owners: owners, Identities: identityService,
		Credentials: pg.Credentials(), Grants: grants, Autonomy: a.autonomy, Outcomes: outcomes,
		CurrentUser: a.auth.Current, AuthorizeCluster: a.auth.AuthorizeCluster,
		Catalog: plan.CatalogAdapter{Catalog: a.planCatalog}, Clock: time.Now,
	})
	if err != nil {
		fail(err)
		return
	}
	service, err := plan.NewService(plan.ServiceDeps{
		Drafts: drafts, Commits: commits, Catalog: plan.CatalogAdapter{Catalog: a.planCatalog},
		Facts: facts, Access: webPlanAuthorizer{app: a}, Audit: recorder, Clock: time.Now,
	})
	if err != nil {
		fail(err)
		return
	}
	a.planService, a.planErr, a.webPlan = service, nil, true
}

func appPlanOwnerFromTarget(owner target.OwnerScope) (plan.OwnerScope, error) {
	switch owner.Kind {
	case target.OwnerOrganization:
		return plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: owner.OrgID}, nil
	case target.OwnerTeam:
		return plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: owner.OrgID, TeamID: owner.TeamID}, nil
	default:
		return plan.OwnerScope{}, plan.ErrForbidden
	}
}

func (a *App) webPlanOwnerForTarget(ctx context.Context, actor plan.ActorRef, snapshotID string) (plan.OwnerScope, error) {
	if a == nil || a.target == nil {
		return plan.OwnerScope{}, plan.ErrUnavailable
	}
	snapshot, err := a.target.GetSnapshot(ctx, target.Actor{Kind: target.ActorUser, ID: actor.ID}, snapshotID)
	if err != nil {
		return plan.OwnerScope{}, plan.ErrForbidden
	}
	owner, err := appPlanOwnerFromTarget(snapshot.Owner)
	if err != nil {
		return plan.OwnerScope{}, err
	}
	return owner, nil
}

func (a *App) webPlanOwnerCandidates(permission auth.Permission) []plan.OwnerScope {
	pg, ok := a.postgresStore()
	if !ok || a.auth == nil {
		return nil
	}
	var owners []plan.OwnerScope
	teams := a.auth.TeamsWith(permission)
	for _, teamID := range teams {
		owners = append(owners, plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: teamID})
	}
	if _, err := a.auth.Check(auth.PermUsersManage); err == nil {
		owners = append(owners, plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()})
	}
	return owners
}

func (a *App) webPlanCheckSnapshotClusters(ctx context.Context, actor plan.ActorRef, owner plan.OwnerScope, permission auth.Permission, snapshotRef string) error {
	if a == nil || a.auth == nil || a.target == nil || ctx.Err() != nil ||
		actor.Kind != string(identity.ActorUser) || actor.Validate() != nil || owner.Validate() != nil || snapshotRef == "" {
		return plan.ErrForbidden
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword {
		return plan.ErrForbidden
	}
	snapshot, err := a.target.GetSnapshot(ctx, target.Actor{Kind: target.ActorUser, ID: actor.ID}, snapshotRef)
	if err != nil || snapshot.ID != snapshotRef || snapshot.Validate() != nil || len(snapshot.Targets) == 0 ||
		string(snapshot.Owner.Kind) != string(owner.Kind) || snapshot.Owner.OrgID != owner.OrganizationID || snapshot.Owner.TeamID != owner.TeamID {
		return plan.ErrForbidden
	}
	seen := make(map[string]bool, len(snapshot.Targets))
	for _, resolved := range snapshot.Targets {
		clusterID := resolved.Identity.ClusterID
		if clusterID == "" {
			return plan.ErrForbidden
		}
		if seen[clusterID] {
			continue
		}
		seen[clusterID] = true
		if err := a.auth.AuthorizeCluster(permission, clusterID); err != nil {
			return plan.ErrForbidden
		}
	}
	return nil
}

func (a *App) webPlanFindDraft(ctx context.Context, svc *plan.Service, actor plan.ActorRef, id string) (plan.Draft, error) {
	owners := a.webPlanOwnerCandidates(auth.PermRead)
	if len(owners) == 0 {
		return plan.Draft{}, plan.ErrForbidden
	}
	for _, owner := range owners {
		draft, err := svc.GetDraft(ctx, actor, owner, id)
		if errors.Is(err, plan.ErrNotFound) || errors.Is(err, plan.ErrForbidden) {
			continue
		}
		if err != nil {
			return plan.Draft{}, err
		}
		if err := a.webPlanCheckSnapshotClusters(ctx, actor, draft.Owner, auth.PermRead, draft.Payload.Target.SnapshotRef); err != nil {
			return plan.Draft{}, err
		}
		return draft, nil
	}
	return plan.Draft{}, plan.ErrNotFound
}

func (a *App) webPlanFindPlan(ctx context.Context, svc *plan.Service, actor plan.ActorRef, id string, permission auth.Permission) (plan.Plan, error) {
	owners := a.webPlanOwnerCandidates(permission)
	if len(owners) == 0 {
		return plan.Plan{}, plan.ErrForbidden
	}
	for _, owner := range owners {
		committed, err := svc.GetPlan(ctx, actor, owner, id)
		if errors.Is(err, plan.ErrNotFound) || errors.Is(err, plan.ErrForbidden) {
			continue
		}
		if err != nil {
			return plan.Plan{}, err
		}
		if err := a.webPlanCheckSnapshotClusters(ctx, actor, committed.Owner, permission, committed.Payload.Target.SnapshotRef); err != nil {
			return plan.Plan{}, err
		}
		return committed, nil
	}
	return plan.Plan{}, plan.ErrNotFound
}

func (a *App) webPlanCommitDraft(ctx context.Context, svc *plan.Service, actor plan.ActorRef, id string, revision uint64, key string) (plan.Plan, error) {
	owners := a.webPlanOwnerCandidates(auth.PermRead)
	if len(owners) == 0 {
		return plan.Plan{}, plan.ErrForbidden
	}
	for _, owner := range owners {
		draft, err := svc.GetDraft(ctx, actor, owner, id)
		if errors.Is(err, plan.ErrNotFound) || errors.Is(err, plan.ErrForbidden) {
			continue
		}
		if err != nil {
			return plan.Plan{}, err
		}
		if draft.Revision != revision {
			return plan.Plan{}, plan.ErrConflict
		}
		if err := a.webPlanCheckSnapshotClusters(ctx, actor, owner, auth.PermOperate, draft.Payload.Target.SnapshotRef); err != nil {
			return plan.Plan{}, err
		}
		return svc.CommitDraft(ctx, actor, owner, id, revision, key)
	}
	return plan.Plan{}, plan.ErrNotFound
}

func (a *App) webPlanAppendApproval(ctx context.Context, svc *plan.Service, actor plan.ActorRef, input PlanApprovalInput) (plan.ApprovalEvent, error) {
	committed, err := a.webPlanFindPlan(ctx, svc, actor, input.PlanID, auth.PermOperate)
	if err != nil {
		return plan.ApprovalEvent{}, err
	}
	event, err := approvalEventForPlan(committed, input)
	if err != nil {
		return plan.ApprovalEvent{}, err
	}
	return svc.AppendApproval(ctx, actor, committed.Owner, input.IdempotencyKey, event)
}

func (a *App) webPlanApprovalState(ctx context.Context, svc *plan.Service, actor plan.ActorRef, id string) (plan.ApprovalSummary, error) {
	committed, err := a.webPlanFindPlan(ctx, svc, actor, id, auth.PermRead)
	if err != nil {
		return plan.ApprovalSummary{}, err
	}
	return svc.ApprovalState(ctx, actor, committed.Owner, id)
}

func approvalEventForPlan(committed plan.Plan, input PlanApprovalInput) (plan.ApprovalEvent, error) {
	event := plan.ApprovalEvent{
		PlanID: committed.ID, PlanDigest: committed.Digest, Decision: input.Decision,
		Scope: append([]string(nil), input.Scope...), TargetDigest: committed.Payload.Target.SnapshotDigest,
		Risk: committed.Payload.Policy.Risk, ExpiresAt: input.ExpiresAt, RevokesEventID: input.RevokesEventID,
	}
	if committed.Payload.Policy.Version == plan.PolicyDecisionVersion {
		event.PolicyDecisionVersion = plan.PolicyDecisionVersion
		digest, err := plan.PolicyDecisionDigest(committed.Payload.Policy)
		if err != nil {
			return plan.ApprovalEvent{}, err
		}
		event.PolicyDecisionDigest = digest
	} else {
		event.PolicyRef = committed.Payload.Policy.PolicyRef
		event.PolicyRevision = committed.Payload.Policy.PolicyRevision
	}
	return event, nil
}
