// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)


type desktopCredentialProvisioningAuthorizer struct{ app *App }

func (a desktopCredentialProvisioningAuthorizer) AuthorizeProvisioning(ctx context.Context, by credential.ProvisioningContext, principal identity.PrincipalRef) error {
	if ctx == nil || ctx.Err() != nil || a.app == nil || a.app.auth == nil ||
		by.SessionID == "" || by.EventID == "" || by.Actor.Kind != identity.ActorUser ||
		principal.Kind != identity.PrincipalService || principal.OrgID != target.LocalOrgID || principal.TeamID != "" ||
		principal.ID == a.app.triggerProcessorActiveID {
		return credential.ErrProvisioningDenied
	}
	if err := a.app.authz(auth.PermClusterManage); err != nil {
		return credential.ErrProvisioningDenied
	}
	user, err := a.app.auth.Current()
	if err != nil || user == nil || user.ID != by.Actor.ID || user.Disabled || user.MustChangePassword {
		return credential.ErrProvisioningDenied
	}
	return nil
}

// desktopIdentityAdminAuthorizer keeps identity administration behind the existing Desktop RBAC.
// The runtime uses identity.Service for trusted reads; background execution does not gain mutation
// authority from a UI-provided actor.
type desktopIdentityAdminAuthorizer struct{ app *App }

func (a desktopIdentityAdminAuthorizer) AuthorizeIdentityAdmin(ctx context.Context, actor identity.ActorRef, _ identity.AdminAction, owner identity.OwnerScope) error {
	if ctx.Err() != nil || a.app == nil || a.app.auth == nil ||
		actor.Kind != identity.ActorUser || owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) {
		return identity.ErrForbidden
	}
	user, err := a.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword ||
		!user.Role.Has(auth.PermClusterManage) {
		return identity.ErrForbidden
	}
	return nil
}

// desktopIdentityClusterOwners adapts the existing trusted cluster catalog ownership resolver.
type desktopIdentityClusterOwners struct{ owners target.OwnershipResolver }

func (r desktopIdentityClusterOwners) ResolveClusterOwner(ctx context.Context, clusterID string) (identity.OwnerScope, error) {
	if r.owners == nil || ctx.Err() != nil {
		return identity.OwnerScope{}, identity.ErrUnavailable
	}
	owner, err := r.owners.ResolveClusterOwner(ctx, clusterID)
	if err != nil {
		return identity.OwnerScope{}, identity.ErrUnavailable
	}
	out := identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: owner.OrgID}
	if owner.TeamID != "" {
		out.Kind, out.TeamID = identity.OwnerTeam, owner.TeamID
	}
	if out.Validate() != nil {
		return identity.OwnerScope{}, identity.ErrUnavailable
	}
	return out, nil
}

// desktopPlanSnapshotResolver exposes only snapshots in the local Desktop organization.
type desktopPlanSnapshotResolver struct{ graph *phase3file.Store }

func (r desktopPlanSnapshotResolver) ResolveSnapshot(ctx context.Context, ref string) (target.TargetSnapshot, error) {
	if r.graph == nil || r.graph.Target == nil || ctx.Err() != nil {
		return target.TargetSnapshot{}, plan.ErrUnavailable
	}
	viewer := target.Viewer{Scopes: []target.OwnerScope{target.OrganizationOwner(target.LocalOrgID)}}
	snapshot, err := r.graph.Target.GetSnapshot(ctx, viewer, ref)
	if err != nil {
		return target.TargetSnapshot{}, plan.ErrUnavailable
	}
	return snapshot, nil
}

// desktopAuthorizationOwners resolves owner and environment from the same fenced cluster catalog read.
type desktopAuthorizationOwners struct {
	clusters k8s.ClusterStore
	owners   target.OwnershipResolver
	coord    *revisioncoord.Coordinator
}

func (r desktopAuthorizationOwners) ResolveTargetFacts(ctx context.Context, ref authorization.TargetRef) (authorization.TargetFacts, error) {
	if ctx.Err() != nil || r.clusters == nil || r.owners == nil || r.coord == nil || ref.Validate() != nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	var facts authorization.TargetFacts
	read := func(locked context.Context) error {
		owner, err := r.owners.ResolveClusterOwner(locked, ref.ClusterID)
		if err != nil {
			return authorization.ErrUnavailable
		}
		meta, err := r.clusters.Get(ref.ClusterID)
		if err != nil || meta == nil || meta.ID != ref.ClusterID || meta.TeamID != owner.TeamID {
			return authorization.ErrUnavailable
		}
		kind := identity.OwnerOrganization
		if owner.TeamID != "" {
			kind = identity.OwnerTeam
		}
		facts = authorization.TargetFacts{
			OrgID: owner.OrgID, OwnerKind: kind, TeamID: owner.TeamID, Environment: meta.Environment,
		}
		return nil
	}
	var err error
	if r.coord.Held(ctx) {
		err = read(ctx)
	} else {
		err = r.coord.WithExclusive(ctx, read)
	}
	if err != nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	return facts, nil
}

type desktopIdentityStateReader struct{ identities *identity.Service }

func (r desktopIdentityStateReader) GetPrincipalState(ctx context.Context, principal identity.PrincipalRef) (identity.IdentityState, error) {
	if r.identities == nil {
		return "", authorization.ErrUnavailable
	}
	current, err := r.identities.Resolve(ctx, principal)
	if err != nil {
		return "", err
	}
	return current.State, nil
}

func (r desktopIdentityStateReader) GetPrincipalRevision(ctx context.Context, principal identity.PrincipalRef) (uint64, error) {
	if r.identities == nil {
		return 0, authorization.ErrUnavailable
	}
	current, err := r.identities.Resolve(ctx, principal)
	if err != nil {
		return 0, err
	}
	return current.Revision, nil
}

type desktopPrincipalOwners struct {
	identities interface {
		ResolveByID(context.Context, identity.PrincipalKind, string) (identity.Identity, error)
	}
}

func (r desktopPrincipalOwners) GetPrincipalOwner(ctx context.Context, principal identity.PrincipalRef) (identity.OwnerScope, error) {
	if r.identities == nil || ctx.Err() != nil || principal.Validate() != nil {
		return identity.OwnerScope{}, authorization.ErrUnavailable
	}
	current, err := r.identities.ResolveByID(ctx, principal.Kind, principal.ID)
	if err != nil || current.Ref != principal || current.Owner.Validate() != nil {
		return identity.OwnerScope{}, authorization.ErrUnavailable
	}
	return current.Owner, nil
}

type desktopActionFactsResolver struct{ catalog *actioncatalog.Catalog }

func (r desktopActionFactsResolver) ResolveActionFacts(ctx context.Context, operationID, actionID string) (authorization.ActionFacts, error) {
	if ctx.Err() != nil || r.catalog == nil {
		return authorization.ActionFacts{}, authorization.ErrUnavailable
	}
	facts, err := r.catalog.ActionFactsForIDs(operationID, actionID)
	if errors.Is(err, actioncatalog.ErrNotFound) {
		return authorization.ActionFacts{}, authorization.ErrNotFound
	}
	if err != nil || facts.Historical {
		return authorization.ActionFacts{}, authorization.ErrUnavailable
	}
	return authorization.ActionFacts{Destructive: facts.Risk.Destructive}, nil
}

// newDesktopPlanIdentityServices composes D1 trusted identity and grant/delegation evaluation
// over the one process-owned Phase 3 graph. It runs before Plan and Run services are exposed.
func (a *App) newDesktopIdentityService(graph *phase3file.Store, recorder audit.CriticalRecorder) (*identity.Service, error) {
	if a == nil || graph == nil || graph.Identity == nil || graph.Coord == nil || recorder == nil || a.store == nil {
		return nil, plan.ErrUnavailable
	}
	owners := store.NewTargetOwnership(a.store)
	ids, err := identity.NewService(graph.Identity, recorder,
		desktopIdentityAdminAuthorizer{app: a}, desktopIdentityClusterOwners{owners: owners})
	if err != nil {
		return nil, err
	}
	return ids, nil
}

func (a *App) newDesktopPlanIdentityServices(graph *phase3file.Store, recorder audit.CriticalRecorder) (*planidentity.TrustedResolver, authorization.Evaluator, error) {
	if a == nil || graph == nil || graph.Identity == nil || graph.Authorization == nil ||
		graph.Credentials == nil || graph.Coord == nil || recorder == nil ||
		a.store == nil || a.broker == nil || a.planCatalog == nil {
		return nil, nil, plan.ErrUnavailable
	}
	owners := store.NewTargetOwnership(a.store)
	ids, err := a.newDesktopIdentityService(graph, recorder)
	if err != nil {
		return nil, nil, err
	}
	configurer, ok := a.broker.(interface {
		ConfigurePrincipalIdentity(credential.IdentityResolver, audit.CriticalRecorder) error
	})
	if !ok {
		return nil, nil, plan.ErrUnavailable
	}
	if err := configurer.ConfigurePrincipalIdentity(ids, recorder); err != nil {
		return nil, nil, err
	}
	if _, supportsProvisioning := a.broker.(credential.ProvisioningBroker); supportsProvisioning {
		provisioningConfigurer, ok := a.broker.(interface {
			ConfigureProvisioningAuthorizer(credential.ProvisioningAuthorizer) error
		})
		if !ok {
			return nil, nil, plan.ErrUnavailable
		}
		if err := provisioningConfigurer.ConfigureProvisioningAuthorizer(desktopCredentialProvisioningAuthorizer{app: a}); err != nil {
			return nil, nil, err
		}
	}
	credentials, ok := a.broker.(planidentity.PrincipalCredentialLister)
	if !ok {
		return nil, nil, plan.ErrUnavailable
	}
	outcomes, ok := recorder.(authorization.OutcomeReader)
	if !ok {
		return nil, nil, plan.ErrUnavailable
	}
	grants, err := authorization.NewEvaluator(authorization.Deps{
		Grants: graph.Authorization, Delegations: graph.Authorization,
		Owners:          desktopAuthorizationOwners{clusters: a.store.Clusters(), owners: owners, coord: graph.Coord},
		Principals:      desktopIdentityStateReader{identities: ids},
		PrincipalOwners: desktopPrincipalOwners{identities: ids},
		Actions:         desktopActionFactsResolver{catalog: a.planCatalog},
		Outcomes:        outcomes, Clock: authorization.ClockFunc(time.Now),
	})
	if err != nil {
		return nil, nil, err
	}
	return planidentity.NewTrustedResolver(ids, credentials), grants, nil
}

// newDesktopPlanBoundReviewer wires the shared D1 resolver and Kubernetes RBAC reviewer.
// Missing identity, grant, delegation or credential dependencies keep the runtime unavailable.
func (a *App) newDesktopPlanBoundReviewer(graph *phase3file.Store) (engineReviewer, error) {
	if a == nil || a.k8sMgr == nil {
		return nil, plan.ErrUnavailable
	}
	return a.newDesktopPlanBoundReviewerWithManager(graph, a.k8sMgr)
}

// newDesktopPlanBoundReviewerWithManager keeps the production reviewer composition intact while
// allowing integration tests to replace only the external Kubernetes connection boundary.
func (a *App) newDesktopPlanBoundClientProvider(graph *phase3file.Store, manager planidentity.PlanConnectionManager) (*planidentity.ClientProvider, error) {
	if a == nil || a.broker == nil || graph == nil || manager == nil || a.planTrustedIdentity == nil {
		return nil, plan.ErrUnavailable
	}
	return planidentity.NewClientProvider(manager, a.broker, a.planTrustedIdentity), nil
}

func (a *App) newDesktopPlanBoundReviewerWithManager(graph *phase3file.Store, manager planidentity.PlanConnectionManager) (engineReviewer, error) {
	if a == nil || a.store == nil || graph == nil || graph.Target == nil || graph.Plans == nil ||
		a.planGrantEvaluator == nil {
		return nil, plan.ErrUnavailable
	}
	clients, err := a.newDesktopPlanBoundClientProvider(graph, manager)
	if err != nil {
		return nil, err
	}
	resolver := planidentity.NewResolver(
		desktopPlanSnapshotResolver{graph: graph}, a.planTrustedIdentity,
		store.NewTargetOwnership(a.store), a.planGrantEvaluator,
	)
	return planidentity.NewRBACReviewer(committedPlans{plans: graph.Plans}, resolver, clients), nil
}

// engineReviewer is the exact reviewer contract consumed by the Run Security Gate.
type engineReviewer interface {
	ReviewPlanBoundKubernetesRBAC(context.Context, engine.PlanBoundKubernetesRBACRequest) (engine.PlanBoundKubernetesRBACReview, error)
}
