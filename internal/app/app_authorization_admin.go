// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/target"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/store"
)

// AuthorizationConstraintView keeps time values string-based across the Wails boundary.
type AuthorizationConstraintView struct {
	AllowedEnvironments []string `json:"allowedEnvironments"`
	DenyDestructive     bool     `json:"denyDestructive"`
	NotBefore           string   `json:"notBefore"`
}

// AuthorizationGrantView intentionally omits mutation and Critical Audit event identifiers.
type AuthorizationGrantView struct {
	ID                string                          `json:"id"`
	Principal         identity.PrincipalRef           `json:"principal"`
	PrincipalRevision uint64                          `json:"principalRevision"`
	Actions           []authorization.OperationAction `json:"actions"`
	Targets           authorization.TargetScope       `json:"targets"`
	Constraints       AuthorizationConstraintView     `json:"constraints"`
	State             string                          `json:"state"`
	Revision          uint64                          `json:"revision"`
	ExpiresAt         string                          `json:"expiresAt"`
	CreatedBy         identity.ActorRef               `json:"createdBy"`
}

type LocalPermissionGrantView struct {
	ID                       string                                  `json:"id"`
	Revision                 uint64                                  `json:"revision"`
	PrincipalID              string                                  `json:"principalId"`
	PrincipalRevision        uint64                                  `json:"principalRevision"`
	Permission               string                                  `json:"permission"`
	ClusterID                string                                  `json:"clusterId"`
	OwnerKind                string                                  `json:"ownerKind"`
	OwnerTeamID              string                                  `json:"ownerTeamId,omitempty"`
	State                    authorization.LocalPermissionGrantState `json:"state"`
	ExpiresAt                string                                  `json:"expiresAt"`
	CreatedBy                identity.ActorRef                       `json:"createdBy"`
	PrincipalState           string                                  `json:"principalState,omitempty"`
	CurrentPrincipalRevision uint64                                  `json:"currentPrincipalRevision,omitempty"`
}

func localPermissionGrantView(g authorization.LocalPermissionGrant, ownerTeamID string) LocalPermissionGrantView {
	ownerKind := identity.OwnerOrganization
	if ownerTeamID != "" {
		ownerKind = identity.OwnerTeam
	}
	return LocalPermissionGrantView{
		ID: g.ID, Revision: g.Revision, PrincipalID: g.Principal.ID, PrincipalRevision: g.PrincipalRevision,
		Permission: string(g.Permission), ClusterID: g.ClusterID, OwnerKind: string(ownerKind),
		OwnerTeamID: ownerTeamID, State: g.State, ExpiresAt: authorizationExpiryView(g.ExpiresAt), CreatedBy: g.CreatedBy,
	}
}

// ListTechnicalIdentityLocalPermissionGrants lists grants for one explicitly selected current cluster-owner scope.
// LocalPermissionGrant is separate from Action Grants and does not imply Kubernetes RBAC or live dispatch access.
func (a *App) ListTechnicalIdentityLocalPermissionGrants(ref identity.PrincipalRef, ownerTeamID string) ([]LocalPermissionGrantView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return nil, err
	}
	if a == nil || !a.sessionView || ref.Validate() != nil || ref.Kind != identity.PrincipalService || ref.TeamID != "" {
		return nil, authorization.ErrForbidden
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	defer cancel()
	svc, actor, orgID, err := a.authorizationAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if ref.OrgID != orgID {
		return nil, authorization.ErrForbidden
	}
	items, err := svc.ListLocalPermissionGrants(ctx, authorization.ListLocalPermissionGrantRequest{
		Actor: actor, Principal: ref, OwnerTeamID: ownerTeamID,
	})
	if err != nil {
		return nil, err
	}
	out := make([]LocalPermissionGrantView, 0, len(items))
	for _, item := range items {
		out = append(out, localPermissionGrantView(item, ownerTeamID))
	}
	return out, nil
}

// AuthorizationDelegationView intentionally omits mutation and Critical Audit event identifiers.
type AuthorizationDelegationView struct {
	ID                string                          `json:"id"`
	OrgID             string                          `json:"orgId"`
	OwnerTeamID       string                          `json:"ownerTeamId"`
	ServicePrincipal  identity.PrincipalRef           `json:"servicePrincipal"`
	PrincipalRevision uint64                          `json:"principalRevision"`
	Actions           []authorization.OperationAction `json:"actions"`
	Targets           authorization.TargetScope       `json:"targets"`
	Constraints       AuthorizationConstraintView     `json:"constraints"`
	State             string                          `json:"state"`
	Revision          uint64                          `json:"revision"`
	ExpiresAt         string                          `json:"expiresAt"`
	CreatedBy         identity.ActorRef               `json:"createdBy"`
}

func authorizationGrantView(g authorization.Grant) AuthorizationGrantView {
	return AuthorizationGrantView{
		ID: g.ID, Principal: g.Principal, PrincipalRevision: g.PrincipalRevision,
		Actions: g.Canonical().Actions, Targets: g.Canonical().Targets, Constraints: authorizationConstraintsView(g.Canonical().Constraints),
		State: string(g.State), Revision: g.Revision, ExpiresAt: authorizationExpiryView(g.ExpiresAt), CreatedBy: g.CreatedBy,
	}
}

func authorizationDelegationView(d authorization.Delegation) AuthorizationDelegationView {
	c := d.Canonical()
	return AuthorizationDelegationView{
		ID: d.ID, OrgID: d.OrgID, OwnerTeamID: d.OwnerTeamID, ServicePrincipal: d.ServicePrincipal,
		PrincipalRevision: d.PrincipalRevision, Actions: c.Actions, Targets: c.Targets, Constraints: authorizationConstraintsView(c.Constraints),
		State: string(d.State), Revision: d.Revision, ExpiresAt: authorizationExpiryView(d.ExpiresAt), CreatedBy: d.CreatedBy,
	}
}

func authorizationExpiryView(value time.Time) string {
	if value.IsZero() {
		return ""
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseAuthorizationExpiry(raw string) (time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, nil
	}
	value, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return time.Time{}, authorization.ErrInvalid
	}
	return value.UTC(), nil
}

func authorizationConstraintsView(value authorization.ConstraintSet) AuthorizationConstraintView {
	out := AuthorizationConstraintView{
		AllowedEnvironments: append([]string(nil), value.AllowedEnvironments...),
		DenyDestructive:     value.DenyDestructive,
	}
	if value.NotBefore != nil {
		out.NotBefore = authorizationExpiryView(*value.NotBefore)
	}
	return out
}

func parseAuthorizationConstraints(value AuthorizationConstraintView) (authorization.ConstraintSet, error) {
	out := authorization.ConstraintSet{
		AllowedEnvironments: append([]string(nil), value.AllowedEnvironments...),
		DenyDestructive:     value.DenyDestructive,
	}
	notBefore := strings.TrimSpace(value.NotBefore)
	if notBefore == "" {
		return out, nil
	}
	parsed, err := time.Parse(time.RFC3339Nano, notBefore)
	if err != nil {
		return authorization.ConstraintSet{}, authorization.ErrInvalid
	}
	parsed = parsed.UTC()
	out.NotBefore = &parsed
	return out, nil
}

func containsDesktopTriggerProcessingAction(actions []authorization.OperationAction) bool {
	for _, action := range actions {
		if action.OperationID == authorization.ProcessingOperationID || action.ActionID == authorization.ProcessingActionID {
			return true
		}
	}
	return false
}

func (a *App) authorizationAdmin(ctx context.Context) (*authorization.Service, identity.ActorRef, string, error) {
	if a == nil || ctx == nil || ctx.Err() != nil || a.auth == nil || a.criticalAudit == nil {
		return nil, identity.ActorRef{}, "", authorization.ErrUnavailable
	}
	if !a.sessionView {
		svc, actor, err := a.desktopProcessorAuthorizationService(ctx)
		if err != nil {
			return nil, identity.ActorRef{}, "", err
		}
		return svc, actor, target.LocalOrgID, nil
	}
	pg, ok := a.postgresStore()
	if !ok {
		return nil, identity.ActorRef{}, "", authorization.ErrUnavailable
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return nil, identity.ActorRef{}, "", authorization.ErrForbidden
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	if actor.Validate() != nil {
		return nil, identity.ActorRef{}, "", authorization.ErrForbidden
	}
	owners := store.NewTargetOwnership(a.store)
	admin := webIdentityAdminAuthorizer{app: a}
	identityService, err := identity.NewService(pg.IdentityBackend(), a.criticalAudit, admin, webIdentityClusterOwner{owners: owners})
	if err != nil {
		return nil, identity.ActorRef{}, "", authorization.ErrUnavailable
	}
	backend := pg.AuthorizationBackend()
	if backend == nil {
		return nil, identity.ActorRef{}, "", authorization.ErrUnavailable
	}
	svc, err := authorization.NewService(
		backend, backend, a.criticalAudit, admin,
		webAuthorizationOwners{app: a, owners: owners},
		webIdentityStateReader{identities: identityService},
		authorization.WithLocalPermissionBackend(backend),
		authorization.WithLocalPermissionAdminAuthorizer(webLocalPermissionAdmin{app: a}),
	)
	if err != nil {
		return nil, identity.ActorRef{}, "", authorization.ErrUnavailable
	}
	return svc, actor, pg.OrgID(), nil
}

// ListTechnicalIdentityGrants returns grants only when the current actor may administer the principal owner.
func (a *App) ListTechnicalIdentityGrants(ref identity.PrincipalRef) ([]AuthorizationGrantView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return nil, err
	}
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, _, err := a.authorizationAdmin(ctx)
	if err != nil {
		return nil, err
	}
	owner, err := ref.Owner()
	if err != nil {
		return nil, authorization.ErrForbidden
	}
	if !a.sessionView {
		if ref.OrgID != target.LocalOrgID || ref.TeamID != "" ||
			(desktopProcessorAuthorizationAdmin{app: a}).authorize(ctx, actor, ref) != nil {
			return nil, authorization.ErrForbidden
		}
	} else if (webIdentityAdminAuthorizer{app: a}).authorizeOwner(ctx, actor, owner) != nil {
		return nil, authorization.ErrForbidden
	}
	items, err := svc.ListGrants(ctx, ref)
	if err != nil {
		return nil, err
	}
	out := make([]AuthorizationGrantView, 0, len(items))
	for _, item := range items {
		out = append(out, authorizationGrantView(item))
	}
	return out, nil
}

// CreateTechnicalIdentityGrant creates an exact Operation/Action grant; Kubernetes RBAC remains independent.
func (a *App) CreateTechnicalIdentityGrant(ref identity.PrincipalRef, actions []authorization.OperationAction, targets authorization.TargetScope, constraints AuthorizationConstraintView, expiresAt string, mutationID string) (AuthorizationGrantView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return AuthorizationGrantView{}, err
	}
	if containsDesktopTriggerProcessingAction(actions) {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	expires, err := parseAuthorizationExpiry(expiresAt)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	constraintsValue, err := parseAuthorizationConstraints(constraints)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	defer cancel()
	svc, actor, _, err := a.authorizationAdmin(ctx)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	if err := a.rejectDesktopProcessorPrincipal(ctx, ref); err != nil {
		return AuthorizationGrantView{}, err
	}
	item, err := svc.CreateGrant(ctx, authorization.CreateGrantRequest{
		Actor: actor, Principal: ref, Actions: actions, Targets: targets, Constraints: constraintsValue,
		ExpiresAt: expires, MutationID: mutationID,
	})
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	return authorizationGrantView(item), nil
}

// UpdateTechnicalIdentityGrant replaces the exact grant scope using revision CAS and Critical Audit.
func (a *App) UpdateTechnicalIdentityGrant(id string, expectedRevision uint64, actions []authorization.OperationAction, targets authorization.TargetScope, constraints AuthorizationConstraintView, expiresAt string, mutationID string) (AuthorizationGrantView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return AuthorizationGrantView{}, err
	}
	if containsDesktopTriggerProcessingAction(actions) {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	expires, err := parseAuthorizationExpiry(expiresAt)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	constraintsValue, err := parseAuthorizationConstraints(constraints)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	defer cancel()
	svc, actor, _, err := a.authorizationAdmin(ctx)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	current, err := svc.GetGrant(ctx, id)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	if err := a.rejectDesktopProcessorPrincipal(ctx, current.Principal); err != nil {
		return AuthorizationGrantView{}, err
	}
	item, err := svc.UpdateGrant(ctx, authorization.UpdateGrantRequest{
		Actor: actor, ID: id, ExpectedRevision: expectedRevision, Actions: actions, Targets: targets,
		Constraints: constraintsValue, ExpiresAt: expires, MutationID: mutationID,
	})
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	return authorizationGrantView(item), nil
}

// RevokeTechnicalIdentityGrant revokes a grant permanently using revision CAS and Critical Audit.
func (a *App) RevokeTechnicalIdentityGrant(id string, expectedRevision uint64, mutationID string) (AuthorizationGrantView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return AuthorizationGrantView{}, err
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	defer cancel()
	svc, actor, _, err := a.authorizationAdmin(ctx)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	current, err := svc.GetGrant(ctx, id)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	if err := a.rejectDesktopProcessorPrincipal(ctx, current.Principal); err != nil {
		return AuthorizationGrantView{}, err
	}
	item, err := svc.RevokeGrant(ctx, authorization.RevokeGrantRequest{
		Actor: actor, ID: id, ExpectedRevision: expectedRevision, MutationID: mutationID,
	})
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	return authorizationGrantView(item), nil
}

// ListTechnicalIdentityDelegations returns only delegations owned by a Team the current actor administers.
func (a *App) ListTechnicalIdentityDelegations(service identity.PrincipalRef, ownerTeamID string) ([]AuthorizationDelegationView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return nil, err
	}
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, orgID, err := a.authorizationAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if service.Kind != identity.PrincipalService || service.OrgID != orgID ||
		(webIdentityAdminAuthorizer{app: a}).authorizeDelegationOwner(ctx, actor, ownerTeamID) != nil {
		return nil, authorization.ErrForbidden
	}
	if err := a.rejectDesktopProcessorPrincipal(ctx, service); err != nil {
		return nil, err
	}
	items, err := svc.ListDelegations(ctx, service, ownerTeamID)
	if err != nil {
		return nil, err
	}
	out := make([]AuthorizationDelegationView, 0, len(items))
	for _, item := range items {
		out = append(out, authorizationDelegationView(item))
	}
	return out, nil
}

// CreateTechnicalIdentityDelegation grants a Team-owned scope to a ServicePrincipal in the same Organization.
func (a *App) CreateTechnicalIdentityDelegation(ownerTeamID string, service identity.PrincipalRef, actions []authorization.OperationAction, targets authorization.TargetScope, constraints AuthorizationConstraintView, expiresAt string, mutationID string) (AuthorizationDelegationView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return AuthorizationDelegationView{}, err
	}
	if containsDesktopTriggerProcessingAction(actions) {
		return AuthorizationDelegationView{}, authorization.ErrForbidden
	}
	expires, err := parseAuthorizationExpiry(expiresAt)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	constraintsValue, err := parseAuthorizationConstraints(constraints)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	defer cancel()
	svc, actor, orgID, err := a.authorizationAdmin(ctx)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	if err := a.rejectDesktopProcessorPrincipal(ctx, service); err != nil {
		return AuthorizationDelegationView{}, err
	}
	item, err := svc.CreateDelegation(ctx, authorization.CreateDelegationRequest{
		Actor: actor, OrgID: orgID, OwnerTeamID: ownerTeamID, ServicePrincipal: service,
		Actions: actions, Targets: targets, Constraints: constraintsValue, ExpiresAt: expires, MutationID: mutationID,
	})
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	return authorizationDelegationView(item), nil
}

// UpdateTechnicalIdentityDelegation replaces the delegation scope using revision CAS and Critical Audit.
func (a *App) UpdateTechnicalIdentityDelegation(id string, expectedRevision uint64, actions []authorization.OperationAction, targets authorization.TargetScope, constraints AuthorizationConstraintView, expiresAt string, mutationID string) (AuthorizationDelegationView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return AuthorizationDelegationView{}, err
	}
	if containsDesktopTriggerProcessingAction(actions) {
		return AuthorizationDelegationView{}, authorization.ErrForbidden
	}
	expires, err := parseAuthorizationExpiry(expiresAt)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	constraintsValue, err := parseAuthorizationConstraints(constraints)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	ctx, cancel := a.planOpCtx(20 * time.Second)
	defer cancel()
	svc, actor, _, err := a.authorizationAdmin(ctx)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	current, err := svc.GetDelegation(ctx, id)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	if err := a.rejectDesktopProcessorPrincipal(ctx, current.ServicePrincipal); err != nil {
		return AuthorizationDelegationView{}, err
	}
	item, err := svc.UpdateDelegation(ctx, authorization.UpdateDelegationRequest{
		Actor: actor, ID: id, ExpectedRevision: expectedRevision, Actions: actions, Targets: targets,
		Constraints: constraintsValue, ExpiresAt: expires, MutationID: mutationID,
	})
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	return authorizationDelegationView(item), nil
}

func (a *App) transitionTechnicalIdentityDelegation(id string, expectedRevision uint64, mutationID string, transition func(context.Context, *authorization.Service, authorization.DelegationTransitionRequest) (authorization.Delegation, error)) (AuthorizationDelegationView, error) {
	ctx, cancel := a.planOpCtx(20 * time.Second)
	defer cancel()
	svc, actor, _, err := a.authorizationAdmin(ctx)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	current, err := svc.GetDelegation(ctx, id)
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	if err := a.rejectDesktopProcessorPrincipal(ctx, current.ServicePrincipal); err != nil {
		return AuthorizationDelegationView{}, err
	}
	item, err := transition(ctx, svc, authorization.DelegationTransitionRequest{
		Actor: actor, ID: id, ExpectedRevision: expectedRevision, MutationID: mutationID,
	})
	if err != nil {
		return AuthorizationDelegationView{}, err
	}
	return authorizationDelegationView(item), nil
}

// SuspendTechnicalIdentityDelegation suspends a delegation; it does not change the principal or credential.
func (a *App) SuspendTechnicalIdentityDelegation(id string, expectedRevision uint64, mutationID string) (AuthorizationDelegationView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return AuthorizationDelegationView{}, err
	}
	return a.transitionTechnicalIdentityDelegation(id, expectedRevision, mutationID, func(ctx context.Context, svc *authorization.Service, req authorization.DelegationTransitionRequest) (authorization.Delegation, error) {
		return svc.SuspendDelegation(ctx, req)
	})
}

// ResumeTechnicalIdentityDelegation resumes a delegation using fresh Team-owner authorization.
func (a *App) ResumeTechnicalIdentityDelegation(id string, expectedRevision uint64, mutationID string) (AuthorizationDelegationView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return AuthorizationDelegationView{}, err
	}
	return a.transitionTechnicalIdentityDelegation(id, expectedRevision, mutationID, func(ctx context.Context, svc *authorization.Service, req authorization.DelegationTransitionRequest) (authorization.Delegation, error) {
		return svc.ResumeDelegation(ctx, req)
	})
}

// RevokeTechnicalIdentityDelegation permanently revokes a delegation.
func (a *App) RevokeTechnicalIdentityDelegation(id string, expectedRevision uint64, mutationID string) (AuthorizationDelegationView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return AuthorizationDelegationView{}, err
	}
	return a.transitionTechnicalIdentityDelegation(id, expectedRevision, mutationID, func(ctx context.Context, svc *authorization.Service, req authorization.DelegationTransitionRequest) (authorization.Delegation, error) {
		return svc.RevokeDelegation(ctx, req)
	})
}
