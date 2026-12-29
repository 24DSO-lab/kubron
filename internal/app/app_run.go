// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/pkg/ext"
)

// runPermissionForAction returns the permission required for each Run RPC.
// Owner scoping differs by runtime (Desktop vs Web), but the permission required for each Run RPC never does.
func runPermissionForAction(action string) (auth.Permission, error) {
	switch action {
	case "CreateRun":
		return auth.PermOperate, nil
	default:
		return "", run.ErrForbidden
	}
}

// desktopRunAuthorizer implements run.RunAuthorizer for the Desktop runtime.
// It authorizes Run creation against the local organization owner and the current local user.
type desktopRunAuthorizer struct{ app *App }

func (d desktopRunAuthorizer) AuthorizeCreateRun(ctx context.Context, requester plan.ActorRef, owner run.OwnerScope, planID string) error {
	if ctx.Err() != nil {
		return run.ErrUnavailable
	}
	localOwner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	if d.app == nil || owner != localOwner || requester.Kind != "user" || requester.Validate() != nil || d.app.auth == nil {
		return run.ErrForbidden
	}
	user, err := d.app.auth.Current()
	if err != nil || user == nil || user.ID != requester.ID || user.Disabled || user.MustChangePassword {
		return run.ErrForbidden
	}
	required, err := runPermissionForAction("CreateRun")
	if err != nil {
		return err
	}
	for _, permission := range user.Permissions {
		if !auth.KnownPermission(permission) {
			return run.ErrUnavailable
		}
		if permission == required {
			return nil
		}
	}
	return run.ErrForbidden
}

// webRunOwnerScopeMatches binds a requested owner to the PostgreSQL runtime tenant.
// A TeamID is a distinct identifier; it must never be compared to the organization ID.
func webRunOwnerScopeMatches(owner run.OwnerScope, organizationID string) bool {
	if owner.Validate() != nil || organizationID == "" || owner.OrganizationID != organizationID {
		return false
	}
	switch owner.Kind {
	case plan.OwnerOrganization:
		return owner.TeamID == ""
	case plan.OwnerTeam:
		return owner.TeamID != ""
	default:
		return false
	}
}

// webRunAuthorizer implements run.RunAuthorizer for the Web runtime.
// It authorizes Run creation against the PostgreSQL organization/team owner and the current authenticated user.
type webRunAuthorizer struct{ app *App }

func (w webRunAuthorizer) AuthorizeCreateRun(ctx context.Context, requester plan.ActorRef, owner run.OwnerScope, planID string) error {
	if ctx.Err() != nil || w.app == nil || w.app.auth == nil || requester.Kind != string(identity.ActorUser) {
		return run.ErrForbidden
	}
	sessionUser, err := w.app.auth.Current()
	if err != nil || sessionUser == nil || sessionUser.ID != requester.ID {
		return run.ErrForbidden
	}
	required, err := runPermissionForAction("CreateRun")
	if err != nil {
		return err
	}
	pg, ok := w.app.postgresStore()
	if !ok || pg == nil || !webRunOwnerScopeMatches(owner, pg.OrgID()) {
		return run.ErrForbidden
	}
	users, err := pg.Users().Load()
	if err != nil || users == nil {
		return run.ErrUnavailable
	}
	var current ext.UserRecord
	found := false
	for _, candidate := range users.Users {
		if candidate.ID == requester.ID {
			current, found = candidate, true
			break
		}
	}
	if !found || current.Disabled || current.MustChangePassword || !auth.Role(current.Role).Valid() {
		return run.ErrForbidden
	}
	switch owner.Kind {
	case plan.OwnerTeam:
		members, err := pg.Directory().Members(owner.TeamID)
		if err != nil {
			if errors.Is(err, auth.ErrTeamNotFound) {
				return run.ErrForbidden
			}
			return run.ErrUnavailable
		}
		for _, member := range members {
			if member.UserID == requester.ID && member.Role.Has(required) {
				return nil
			}
		}
		return run.ErrForbidden
	case plan.OwnerOrganization:
		if !auth.Role(current.Role).Has(auth.PermUsersManage) || owner.OrganizationID != pg.OrgID() {
			return run.ErrForbidden
		}
		return nil
	default:
		return run.ErrForbidden
	}
}

// runActionCatalogValidator checks only immutable catalog membership. It is shared by
// Web and Desktop; the production execution allowlist is not consulted during Run creation.
type runActionCatalogValidator struct{ catalog *actioncatalog.Catalog }

func (v runActionCatalogValidator) ValidateAction(ctx context.Context, catalogVersion string, operation plan.OperationRef, action plan.ActionRef) error {
	if ctx.Err() != nil || v.catalog == nil {
		return run.ErrUnavailable
	}
	version, err := v.catalog.Version()
	if err != nil || version != catalogVersion || v.catalog.IsHistorical() {
		return run.ErrPlanMismatch
	}
	_, err = v.catalog.ActionFacts(
		actioncatalog.Ref{ID: operation.ID, Version: operation.Version},
		actioncatalog.Ref{ID: action.ID, Version: action.Version},
	)
	if err != nil {
		return run.ErrPlanMismatch
	}
	return nil
}

// authorizeRunCreate checks the exact owner scope before the common CreateRunService is called.
// The service's RunAuthorizer repeats the check at its own boundary.
func (a *App) authorizeRunCreate(owner run.OwnerScope) error {
	if a == nil || a.auth == nil || owner.Validate() != nil {
		return run.ErrForbidden
	}
	if !a.webPlan {
		return a.authz(auth.PermOperate)
	}
	switch owner.Kind {
	case plan.OwnerTeam:
		return a.authzTeam(auth.PermOperate, owner.TeamID)
	case plan.OwnerOrganization:
		return a.authz(auth.PermUsersManage)
	default:
		return run.ErrForbidden
	}
}

// CreateRun creates a new Run from a committed Plan.
// The caller must have the PermOperate permission (enforced by the authorizer).
// The Plan must be committed, approved, and match the provided digest.
// Returns the created Run receipt with the Run and its Steps.
func (a *App) CreateRun(ctx context.Context, planID string, planDigest run.Digest, idempotencyKey run.IdempotencyKey, correlationRef string) (run.CreateRunReceipt, error) {
	// Desktop has a fixed local owner, so retain the first-statement permission guard
	// required for Wails RPC methods. Web authorization is owner-scoped after Plan lookup.
	if a != nil && !a.webPlan {
		if err := a.authz(auth.PermOperate); err != nil {
			return run.CreateRunReceipt{}, err
		}
	}
	// The HTTP RPC dispatcher cannot inject context.Context. A nil transport placeholder
	// therefore gets a bounded, server-owned operation context; a native Wails context is
	// preserved when supplied by the desktop runtime.
	if ctx == nil {
		var cancel context.CancelFunc
		ctx, cancel = a.planOpCtx(planOperationTimeout)
		defer cancel()
	}
	return a.createRun(ctx, planID, planDigest, idempotencyKey, correlationRef)
}

// createRun is the shared Web/Desktop application path. Catalog membership is validated here;
// execution allowlisting remains exclusively in the production Run Engine.
func (a *App) createRun(ctx context.Context, planID string, planDigest run.Digest, idempotencyKey run.IdempotencyKey, correlationRef string) (run.CreateRunReceipt, error) {
	if a == nil || a.auth == nil {
		return run.CreateRunReceipt{}, run.ErrForbidden
	}

	// Get current user (requester)
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return run.CreateRunReceipt{}, run.ErrForbidden
	}
	requester := plan.ActorRef{Kind: "user", ID: user.ID}
	if requester.Validate() != nil {
		return run.CreateRunReceipt{}, run.ErrForbidden
	}
	// Avoid disclosing whether a tenant Plan exists to a caller with no Run-related
	// permission. The exact Team/Organization scope is checked after owner resolution.
	if a.webPlan {
		if err := a.authzAny(auth.PermOperate, auth.PermUsersManage); err != nil {
			return run.CreateRunReceipt{}, err
		}
	} else if err := a.authz(auth.PermOperate); err != nil {
		return run.CreateRunReceipt{}, err
	}

	var (
		plans        run.PlanReader
		authorizer   run.RunAuthorizer
		actions      run.ActionCatalogValidator
		runs         run.RunRepository
		owner        run.OwnerScope
		resolvedPlan plan.Plan
		planResolved bool
	)

	if a.webPlan {
		// Web runtime: use PostgreSQL store
		pg, ok := a.postgresStore()
		if !ok || pg == nil || a.planCatalog == nil {
			return run.CreateRunReceipt{}, run.ErrUnavailable
		}
		planRepo, err := pg.PlanRepository()
		if err != nil {
			return run.CreateRunReceipt{}, run.ErrUnavailable
		}
		runRepo, err := pg.RunRepository()
		if err != nil {
			return run.CreateRunReceipt{}, run.ErrUnavailable
		}
		plans = planRepo
		runs = runRepo
		authorizer = webRunAuthorizer{app: a}
		actions = runActionCatalogValidator{catalog: a.planCatalog}
		resolvedPlan, err = planRepo.GetPlanByID(ctx, planID)
		if err != nil {
			return run.CreateRunReceipt{}, run.ErrPlanMismatch
		}
		owner = resolvedPlan.Owner
		planResolved = true
	} else {
		// Desktop runtime: use File graph
		graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
		if !ok || a.store == nil {
			return run.CreateRunReceipt{}, run.ErrUnavailable
		}
		graph := graphStore.Phase3Graph()
		if graph == nil || graph.Plans == nil || graph.Runs == nil {
			return run.CreateRunReceipt{}, run.ErrUnavailable
		}
		if a.planCatalog == nil {
			return run.CreateRunReceipt{}, run.ErrUnavailable
		}
		plans = graph.Plans
		runs = graph.Runs
		authorizer = desktopRunAuthorizer{app: a}
		actions = runActionCatalogValidator{catalog: a.planCatalog}
	}

	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{
		Plans:      plans,
		Authorizer: authorizer,
		Actions:    actions,
		Runs:       runs,
		Clock:      time.Now,
		NewID:      run.NewID,
	})
	if err != nil {
		slog.Error("run: failed to create CreateRunService", "error", err)
		return run.CreateRunReceipt{}, run.ErrUnavailable
	}

	// Desktop has one fixed local owner. Web resolves the owner from the Plan row
	// constrained to the current PostgreSQL organization, never from an RPC argument.
	if !a.webPlan {
		owner = run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	}
	if owner.Validate() != nil {
		return run.CreateRunReceipt{}, run.ErrForbidden
	}

	p := resolvedPlan
	if !planResolved {
		p, err = plans.GetPlan(ctx, owner, planID)
		if err != nil {
			return run.CreateRunReceipt{}, run.ErrPlanMismatch
		}
	}
	if p.ID != planID || !p.Owner.Equal(owner) || run.Digest(p.Digest) != planDigest {
		return run.CreateRunReceipt{}, run.ErrPlanMismatch
	}
	if err := a.authorizeRunCreate(owner); err != nil {
		if a.webPlan {
			// A Plan outside the requester's exact Team/Organization scope is
			// indistinguishable from a missing Plan at the RPC boundary.
			return run.CreateRunReceipt{}, run.ErrPlanMismatch
		}
		return run.CreateRunReceipt{}, err
	}

	cmd := run.CreateRunCommand{
		Owner:          owner,
		PlanID:         planID,
		PlanDigest:     planDigest,
		Provenance:     p.Payload.Provenance,
		RequestedBy:    requester,
		IdempotencyKey: idempotencyKey,
		CorrelationRef: correlationRef,
	}

	receipt, err := svc.CreateRun(ctx, cmd)
	if err != nil {
		return run.CreateRunReceipt{}, err
	}

	// Record audit event for Run creation
	if a.audit != nil {
		source := "desktop"
		if a.webPlan {
			source = "web"
		}
		a.audit.Record(audit.Event{
			User:   requester.ID,
			Action: "CreateRun",
			Result: audit.ResultOK,
			Detail: "plan=" + planID + " run=" + string(receipt.Run().ID()) + " idempotency=" + string(idempotencyKey),
			Source: source,
		})
	}

	return receipt, nil
}
