// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

// desktopIdentityAdminAuthorizer keeps identity administration behind the existing Desktop RBAC.
// The runtime uses identity.Service only for trusted reads today; the same service cannot acquire
// mutation authority from a background worker or a UI-provided actor.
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
// No ownership field is accepted from a Plan or a renderer.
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

// newDesktopPlanBoundReviewer composes the shared D1 resolver, credential metadata resolver,
// Plan-bound Kubernetes client provider and RBAC reviewer over the process-owned Phase 3 graph.
func (a *App) newDesktopPlanBoundReviewer(graph *phase3file.Store, recorder audit.CriticalRecorder) (engineReviewer, error) {
	if a == nil || graph == nil || graph.Identity == nil || graph.Target == nil || graph.Plans == nil ||
		recorder == nil || a.store == nil || a.k8sMgr == nil || a.broker == nil {
		return nil, plan.ErrUnavailable
	}
	ids, err := identity.NewService(graph.Identity, recorder,
		desktopIdentityAdminAuthorizer{app: a}, desktopIdentityClusterOwners{owners: store.NewTargetOwnership(a.store)})
	if err != nil {
		return nil, err
	}
	configurer, ok := a.broker.(interface {
		ConfigurePrincipalIdentity(credential.IdentityResolver, audit.CriticalRecorder) error
	})
	if !ok {
		return nil, plan.ErrUnavailable
	}
	if err := configurer.ConfigurePrincipalIdentity(ids, recorder); err != nil {
		return nil, err
	}
	credentials, ok := a.broker.(planidentity.PrincipalCredentialLister)
	if !ok {
		return nil, plan.ErrUnavailable
	}
	trusted := planidentity.NewTrustedResolver(ids, credentials)
	resolver := planidentity.NewResolver(desktopPlanSnapshotResolver{graph: graph}, trusted)
	clients := planidentity.NewClientProvider(a.k8sMgr, a.broker, trusted)
	return planidentity.NewRBACReviewer(committedPlans{plans: graph.Plans}, resolver, clients), nil
}

// engineReviewer is the exact reviewer contract consumed by the Run Security Gate.
type engineReviewer interface {
	ReviewPlanBoundKubernetesRBAC(context.Context, engine.PlanBoundKubernetesRBACRequest) (engine.PlanBoundKubernetesRBACReview, error)
}

