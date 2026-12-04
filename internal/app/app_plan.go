// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

// SetPlanCatalog injects the immutable built-in catalog before application startup.
func SetPlanCatalog(a *App, catalog *actioncatalog.Catalog) {
	if a != nil {
		a.planCatalog = catalog
	}
}

type desktopPlanAuthorizer struct{ app *App }

func (d desktopPlanAuthorizer) ResolveOwnerAndAuthorizePlan(ctx context.Context, actor plan.ActorRef,
	requested plan.OwnerScope, action string) (plan.OwnerScope, error) {
	if ctx.Err() != nil {
		return plan.OwnerScope{}, plan.ErrUnavailable
	}
	localOwner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	if d.app == nil || requested != localOwner || actor.Kind != "user" || actor.Validate() != nil ||
		d.app.auth == nil {
		return plan.OwnerScope{}, plan.ErrForbidden
	}
	user, err := d.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword {
		return plan.OwnerScope{}, plan.ErrForbidden
	}
	required := auth.PermRead
	switch action {
	case plan.ActionDraftCreate, plan.ActionDraftUpdate, plan.ActionApprovalRead:
	case plan.ActionCommit, plan.ActionApprovalAppend:
		required = auth.PermOperate
	default:
		return plan.OwnerScope{}, plan.ErrForbidden
	}
	for _, permission := range user.Permissions {
		if !auth.KnownPermission(permission) {
			return plan.OwnerScope{}, plan.ErrUnavailable
		}
		if permission == required {
			return localOwner, nil
		}
	}
	return plan.OwnerScope{}, plan.ErrForbidden
}

// initPlan wires the production Desktop Plan service to the already-open Phase 3 graph.
// It never opens a second repository, coordinator, target reader or credential path.
func (a *App) initPlan() {
	fail := func(err error) {
		a.planService, a.planErr = nil, err
		slog.Error("trusted Plan service is unavailable", "error", err)
	}
	if a == nil || a.store == nil || a.planCatalog == nil || a.auth == nil || a.target == nil {
		fail(plan.ErrUnavailable)
		return
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok {
		fail(plan.ErrUnavailable)
		return
	}
	graph := graphStore.Phase3Graph()
	if graph == nil || graph.Coord == nil || graph.Plans == nil || graph.Autonomy == nil ||
		graph.Credentials == nil {
		fail(plan.ErrUnavailable)
		return
	}
	recorder, err := store.OpenCriticalRecorder(a.store)
	if err != nil {
		fail(err)
		return
	}
	facts, err := plan.NewDesktopTrustedPlanFactsResolver(plan.DesktopTrustedPlanFactsDeps{
		Coordinator: graph.Coord,
		Targets:     a.target,
		Owners:      store.NewTargetOwnership(a.store),
		Credentials: graph.Credentials,
		Autonomy:    graph.Autonomy,
		CurrentUser: a.auth.Current,
		Catalog:     plan.CatalogAdapter{Catalog: a.planCatalog},
		Clock:       time.Now,
	})
	if err != nil {
		fail(err)
		return
	}
	service, err := plan.NewService(plan.ServiceDeps{
		Drafts: graph.Plans, Commits: graph.Plans,
		Catalog: plan.CatalogAdapter{Catalog: a.planCatalog},
		Facts:   facts, Access: desktopPlanAuthorizer{app: a},
		Audit: recorder, Clock: time.Now,
	})
	if err != nil {
		fail(err)
		return
	}
	a.planService, a.planErr = service, nil
}

func (a *App) trustedPlanService() (*plan.Service, error) {
	if a == nil || a.planService == nil {
		return nil, plan.ErrUnavailable
	}
	return a.planService, nil
}
