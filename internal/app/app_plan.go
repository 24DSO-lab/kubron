// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

const planOperationTimeout = 60 * time.Second

 // PlanCatalogView is a read-only projection of the server-owned immutable Action Catalog.
 // The client uses it to render inputs; Plan creation still re-resolves every definition server-side.
 type PlanCatalogView struct {
 	Version    string                               `json:"version"`
 	Operations []actioncatalog.OperationDefinition `json:"operations"`
 	Actions    []actioncatalog.ActionDefinition    `json:"actions"`
 }

 // GetPlanCatalog returns trusted Operation and Action schemas for Plan authoring.
 // It exposes metadata only; it does not grant access to any Action or execution capability.
 func (a *App) GetPlanCatalog() (PlanCatalogView, error) {
 	if !a.webPlan && !a.sessionView {
 		if err := a.authz(auth.PermRead); err != nil {
 			return PlanCatalogView{}, err
 		}
 	}
 	if a == nil || a.auth == nil || a.planCatalog == nil || a.planCatalog.IsHistorical() {
 		return PlanCatalogView{}, plan.ErrUnavailable
 	}
 	if a.sessionView && (!a.webPlan || len(a.webPlanOwnerCandidates(auth.PermRead)) == 0) {
 		return PlanCatalogView{}, plan.ErrForbidden
 	}
 	if _, _, err := a.planSession(); err != nil {
 		return PlanCatalogView{}, err
 	}
 	version, err := a.planCatalog.Version()
 	if err != nil {
 		return PlanCatalogView{}, plan.ErrUnavailable
 	}
 	operations, actions := a.planCatalog.Definitions()
 	return PlanCatalogView{Version: version, Operations: operations, Actions: actions}, nil
 }

// SetPlanCatalog injects the immutable built-in catalog before application startup.
func SetPlanCatalog(a *App, catalog *actioncatalog.Catalog) {
	if a != nil {
		a.planCatalog = catalog
	}
}

// planPermissionForAction is the shared Desktop/Web Plan authorization matrix.
// Owner scoping differs by runtime, but the permission required for each Plan RPC never does.
func planPermissionForAction(action string) (auth.Permission, error) {
	switch action {
	case plan.ActionDraftRead, plan.ActionApprovalRead, plan.ActionPlanRead:
		return auth.PermRead, nil
	case plan.ActionDraftCreate, plan.ActionDraftUpdate, plan.ActionCommit, plan.ActionApprovalAppend:
		return auth.PermOperate, nil
	default:
		return "", plan.ErrForbidden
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
	required, err := planPermissionForAction(action)
	if err != nil {
		return plan.OwnerScope{}, err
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

// bindPostgresPlanCatalog binds the immutable server-owned Action Catalog facts to the root
// PostgreSQL Store. It is idempotent for the same catalog and is shared by the Web Plan
// service and the Run Engine runtime, so both validate against exactly the same catalog.
func bindPostgresPlanCatalog(pg *pgstore.Store, catalog *actioncatalog.Catalog) error {
	if pg == nil || catalog == nil {
		return plan.ErrUnavailable
	}
	version, err := catalog.Version()
	if err != nil || pg.SetPlanCatalogVersion(version) != nil {
		return plan.ErrUnavailable
	}
	if err := pg.SetPlanActionFactsResolver(func(operationID, actionID string) (bool, error) {
		facts, err := catalog.ActionFactsForIDs(operationID, actionID)
		if err != nil || facts.Historical {
			return false, plan.ErrUnavailable
		}
		// "destructive" in the Grant contract means a destructive Action, not merely a mutating one:
		// the Catalog's Risk.Destructive flag decides. Phase 5 eligibility of a mutating Action is
		// enforced separately by the Action validator below, never inferred from this flag.
		return facts.Risk.Destructive, nil
	}); err != nil {
		return err
	}
	if err := pg.SetPlanActionPermissions(func(operationID string, operationVersion uint64, actionID string, actionVersion uint64) ([]string, error) {
		facts, err := catalog.ActionFacts(
			actioncatalog.Ref{ID: operationID, Version: operationVersion}, actioncatalog.Ref{ID: actionID, Version: actionVersion})
		if err != nil || facts.Historical {
			return nil, plan.ErrUnavailable
		}
		return append([]string(nil), facts.RequiredLocalPermissions...), nil
	}); err != nil {
		return err
	}
	return pg.SetPlanActionValidator(func(payload plan.OperationPayload, in plan.ActionInput,
		resolved target.ResolvedTarget, approvals plan.ApprovalRequirements, autonomous bool) error {
		if autonomous {
			return plan.ValidateAutonomousCommitAction(catalog, payload, in, resolved, approvals)
		}
		return plan.ValidateCommitAction(catalog, payload, in, resolved, approvals)
	})
}

// initPlan wires the production Desktop Plan service to the already-open Phase 3 graph.
// It never opens a second repository, coordinator, target reader or credential path.
func (a *App) initPlan() {
	fail := func(err error) {
		a.planService, a.planErr = nil, err
		a.planTrustedIdentity, a.planGrantEvaluator = nil, nil
		slog.Error("trusted Plan service is unavailable", "error", err)
	}
	if a == nil || a.store == nil || a.planCatalog == nil {
		fail(plan.ErrUnavailable)
		return
	}
	// Bind immutable server-owned catalog facts once on the root PostgreSQL Store before
	// session views are created. Each view later receives its own repository wrapper and Service.
	if pg, ok := a.postgresStore(); ok {
		if err := bindPostgresPlanCatalog(pg, a.planCatalog); err != nil {
			fail(err)
			return
		}
		recorder, err := store.OpenCriticalRecorder(a.store)
		if err != nil {
			fail(err)
			return
		}
		a.criticalAudit = recorder
		a.planTrustedIdentity, a.planGrantEvaluator = nil, nil
		a.planService, a.planErr = nil, plan.ErrUnavailable
		return
	}
	if a.auth == nil || a.target == nil {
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
	a.criticalAudit = recorder
	a.planTrustedIdentity, a.planGrantEvaluator, err = a.newDesktopPlanIdentityServices(graph, recorder)
	if err != nil {
		// Local-user diagnostic Plans remain available; technical Scale Plans fail closed
		// because their trusted identity and grant/delegation dependencies are absent.
		a.planTrustedIdentity, a.planGrantEvaluator = nil, nil
		slog.Warn("technical Plan identity is unavailable", "error", err)
	}
	facts, err := plan.NewDesktopTrustedPlanFactsResolver(plan.DesktopTrustedPlanFactsDeps{
		Coordinator:         graph.Coord,
		Targets:             a.target,
		Owners:              store.NewTargetOwnership(a.store),
		Credentials:         graph.Credentials,
		TechnicalIdentities: a.planTrustedIdentity,
		TechnicalGrants:     a.planGrantEvaluator,
		Autonomy:            graph.Autonomy,
		CurrentUser:         a.auth.Current,
		Catalog:             plan.CatalogAdapter{Catalog: a.planCatalog},
		Clock:               time.Now,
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

// PlanApprovalInput contains only reviewer-controlled fields. All Plan-derived security
// bindings are populated from the committed immutable Plan on the server.
type PlanApprovalInput struct {
	PlanID         string                `json:"plan_id"`
	Decision       plan.ApprovalDecision `json:"decision"`
	Scope          []string              `json:"scope"`
	ExpiresAt      time.Time             `json:"expires_at,omitempty"`
	RevokesEventID string                `json:"revokes_event_id,omitempty"`
	IdempotencyKey string                `json:"idempotency_key"`
}

func (a *App) planServiceForCall() (*plan.Service, error) {
	if a == nil || a.planService == nil || a.planErr != nil || a.auth == nil ||
		(a.webPlan && (a.planCtx == nil || a.planCtx.Err() != nil)) {
		return nil, plan.ErrUnavailable
	}
	return a.planService, nil
}

func (a *App) planSession() (plan.ActorRef, plan.OwnerScope, error) {
	if a == nil || a.auth == nil {
		return plan.ActorRef{}, plan.OwnerScope{}, plan.ErrForbidden
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return plan.ActorRef{}, plan.OwnerScope{}, plan.ErrForbidden
	}
	actor := plan.ActorRef{Kind: "user", ID: user.ID}
	if actor.Validate() != nil {
		return plan.ActorRef{}, plan.OwnerScope{}, plan.ErrForbidden
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}
	return actor, owner, nil
}

func newPlanDraftID() (string, error) {
	return (target.RandomIDs{}).NewID("plan")
}

// CreatePlanDraft creates a mutable preview. Plan.Service replaces all client-supplied
// security facts with values resolved from the trusted desktop domain graph.
func (a *App) CreatePlanDraft(payload plan.Payload) (plan.Draft, error) {
	if !a.webPlan {
		if err := a.authz(auth.PermOperate); err != nil {
			return plan.Draft{}, err
		}
	}
	svc, err := a.planServiceForCall()
	if err != nil {
		return plan.Draft{}, err
	}
	actor, owner, err := a.planSession()
	if err != nil {
		return plan.Draft{}, err
	}
	ctx, cancel := a.planOpCtx(planOperationTimeout)
	defer cancel()
	if a.webPlan {
		owner, err = a.webPlanOwnerForTarget(ctx, actor, payload.Target.SnapshotRef)
		if err != nil {
			return plan.Draft{}, err
		}
		if err := a.webPlanCheckSnapshotClusters(ctx, actor, owner, auth.PermOperate, payload.Target.SnapshotRef); err != nil {
			return plan.Draft{}, err
		}
	}
	id, err := newPlanDraftID()
	if err != nil {
		return plan.Draft{}, err
	}
	return svc.CreateDraft(ctx, actor, owner, id, payload)
}

// UpdatePlanDraft performs a revision-checked update; trusted facts are re-resolved by Plan.Service.
func (a *App) UpdatePlanDraft(id string, expectedRevision uint64, payload plan.Payload) (plan.Draft, error) {
	if !a.webPlan {
		if err := a.authz(auth.PermOperate); err != nil {
			return plan.Draft{}, err
		}
	}
	svc, err := a.planServiceForCall()
	if err != nil {
		return plan.Draft{}, err
	}
	actor, owner, err := a.planSession()
	if err != nil {
		return plan.Draft{}, err
	}
	ctx, cancel := a.planOpCtx(planOperationTimeout)
	defer cancel()
	if a.webPlan {
		owner, err = a.webPlanOwnerForTarget(ctx, actor, payload.Target.SnapshotRef)
		if err != nil {
			return plan.Draft{}, err
		}
		if err := a.webPlanCheckSnapshotClusters(ctx, actor, owner, auth.PermOperate, payload.Target.SnapshotRef); err != nil {
			return plan.Draft{}, err
		}
	}
	return svc.UpdateDraft(ctx, actor, owner, id, expectedRevision, payload)
}

// CommitPlanDraft commits a draft using a caller-provided idempotency key.
func (a *App) CommitPlanDraft(id string, expectedRevision uint64, idempotencyKey string) (plan.Plan, error) {
	if !a.webPlan {
		if err := a.authz(auth.PermOperate); err != nil {
			return plan.Plan{}, err
		}
	}
	svc, err := a.planServiceForCall()
	if err != nil {
		return plan.Plan{}, err
	}
	actor, owner, err := a.planSession()
	if err != nil {
		return plan.Plan{}, err
	}
	ctx, cancel := a.planOpCtx(planOperationTimeout)
	defer cancel()
	if a.webPlan {
		return a.webPlanCommitDraft(ctx, svc, actor, id, expectedRevision, idempotencyKey)
	}
	return svc.CommitDraft(ctx, actor, owner, id, expectedRevision, idempotencyKey)
}

// GetPlanDraft returns a validated mutable Draft through the authorized Plan service.
func (a *App) GetPlanDraft(id string) (plan.Draft, error) {
	if !a.webPlan {
		if err := a.authz(auth.PermRead); err != nil {
			return plan.Draft{}, err
		}
	}
	svc, err := a.planServiceForCall()
	if err != nil {
		return plan.Draft{}, err
	}
	actor, owner, err := a.planSession()
	if err != nil {
		return plan.Draft{}, err
	}
	ctx, cancel := a.planOpCtx(planOperationTimeout)
	defer cancel()
	if a.webPlan {
		return a.webPlanFindDraft(ctx, svc, actor, id)
	}
	return svc.GetDraft(ctx, actor, owner, id)
}

// GetPlan returns the complete immutable committed Plan. It has a dedicated read permission.
func (a *App) GetPlan(id string) (plan.Plan, error) {
	if !a.webPlan {
		if err := a.authz(auth.PermRead); err != nil {
			return plan.Plan{}, err
		}
	}
	svc, err := a.planServiceForCall()
	if err != nil {
		return plan.Plan{}, err
	}
	actor, owner, err := a.planSession()
	if err != nil {
		return plan.Plan{}, err
	}
	ctx, cancel := a.planOpCtx(planOperationTimeout)
	defer cancel()
	if a.webPlan {
		return a.webPlanFindPlan(ctx, svc, actor, id, auth.PermRead)
	}
	return svc.GetPlan(ctx, actor, owner, id)
}

// AppendPlanApproval derives digest, target and policy bindings from the immutable Plan;
// the desktop caller can supply only the decision and its user-controlled scope/expiry.
func (a *App) AppendPlanApproval(input PlanApprovalInput) (plan.ApprovalEvent, error) {
	if !a.webPlan {
		if err := a.authz(auth.PermOperate); err != nil {
			return plan.ApprovalEvent{}, err
		}
	}
	svc, err := a.planServiceForCall()
	if err != nil {
		return plan.ApprovalEvent{}, err
	}
	actor, owner, err := a.planSession()
	if err != nil {
		return plan.ApprovalEvent{}, err
	}
	ctx, cancel := a.planOpCtx(planOperationTimeout)
	defer cancel()
	if a.webPlan {
		return a.webPlanAppendApproval(ctx, svc, actor, input)
	}
	committed, err := svc.GetPlan(ctx, actor, owner, input.PlanID)
	if err != nil {
		return plan.ApprovalEvent{}, err
	}
	event := plan.ApprovalEvent{
		PlanID: committed.ID, PlanDigest: committed.Digest, Decision: input.Decision,
		Scope: append([]string(nil), input.Scope...), TargetDigest: committed.Payload.Target.SnapshotDigest,
		Risk: committed.Payload.Policy.Risk, ExpiresAt: input.ExpiresAt, RevokesEventID: input.RevokesEventID,
	}
	if committed.Payload.Policy.Version == plan.PolicyDecisionVersion {
		event.PolicyDecisionVersion = plan.PolicyDecisionVersion
		event.PolicyDecisionDigest, err = plan.PolicyDecisionDigest(committed.Payload.Policy)
		if err != nil {
			return plan.ApprovalEvent{}, err
		}
	} else {
		event.PolicyRef = committed.Payload.Policy.PolicyRef
		event.PolicyRevision = committed.Payload.Policy.PolicyRevision
	}
	return svc.AppendApproval(ctx, actor, owner, input.IdempotencyKey, event)
}

// GetPlanApprovalState returns the effective append-only approval state for a committed Plan.
func (a *App) GetPlanApprovalState(planID string) (plan.ApprovalSummary, error) {
	if !a.webPlan {
		if err := a.authz(auth.PermRead); err != nil {
			return plan.ApprovalSummary{}, err
		}
	}
	svc, err := a.planServiceForCall()
	if err != nil {
		return plan.ApprovalSummary{}, err
	}
	actor, owner, err := a.planSession()
	if err != nil {
		return plan.ApprovalSummary{}, err
	}
	ctx, cancel := a.planOpCtx(planOperationTimeout)
	defer cancel()
	if a.webPlan {
		return a.webPlanApprovalState(ctx, svc, actor, planID)
	}
	return svc.ApprovalState(ctx, actor, owner, planID)
}
