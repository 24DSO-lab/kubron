// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/store"
)

// TechnicalIdentityView deliberately excludes audit internals and all credential material.
type TechnicalIdentityView struct {
	Kind        string    `json:"kind"`
	ID          string    `json:"id"`
	OrgID       string    `json:"orgId"`
	TeamID      string    `json:"teamId,omitempty"`
	OwnerKind   string    `json:"ownerKind"`
	DisplayName string    `json:"displayName"`
	State       string    `json:"state"`
	Revision    uint64    `json:"revision"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// TechnicalIdentityBindingView describes the logical principal-to-cluster assignment.
// It never contains a credential, token, kubeconfig or secret reference.
type TechnicalIdentityBindingView struct {
	ID        string                         `json:"id"`
	Principal TechnicalIdentityPrincipalView `json:"principal"`
	ClusterID string                         `json:"clusterId"`
	State     string                         `json:"state"`
	Revision  uint64                         `json:"revision"`
	CreatedAt time.Time                      `json:"createdAt"`
	UpdatedAt time.Time                      `json:"updatedAt"`
}

// TechnicalIdentityPrincipalView identifies the principal attached to a cluster binding.
type TechnicalIdentityPrincipalView struct {
	Kind   string `json:"kind"`
	ID     string `json:"id"`
	OrgID  string `json:"orgId"`
	TeamID string `json:"teamId,omitempty"`
}

func technicalIdentityView(v identity.Identity) TechnicalIdentityView {
	return TechnicalIdentityView{
		Kind: string(v.Ref.Kind), ID: v.Ref.ID, OrgID: v.Ref.OrgID, TeamID: v.Ref.TeamID,
		OwnerKind: string(v.Owner.Kind), DisplayName: v.DisplayName, State: string(v.State),
		Revision: v.Revision, CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
}

func technicalIdentityBindingView(v identity.CredentialBinding) TechnicalIdentityBindingView {
	return TechnicalIdentityBindingView{
		ID: v.ID,
		Principal: TechnicalIdentityPrincipalView{
			Kind: string(v.Principal.Kind), ID: v.Principal.ID, OrgID: v.Principal.OrgID, TeamID: v.Principal.TeamID,
		},
		ClusterID: v.ClusterID, State: string(v.State), Revision: v.Revision,
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
	}
}

func rejectDesktopProcessorPrincipal(ctx context.Context, svc *identity.Service, ref identity.PrincipalRef) error {
	if ref.Kind != identity.PrincipalService || ref.OrgID != target.LocalOrgID {
		return nil
	}
	if svc == nil || ctx == nil || ctx.Err() != nil {
		return identity.ErrUnavailable
	}
	principal, err := svc.Get(ctx, ref)
	if err != nil {
		return err
	}
	owner, ownerErr := ref.Owner()
	if ownerErr != nil || principal.Validate() != nil || principal.Ref != ref || principal.Owner != owner {
		return identity.ErrUnavailable
	}
	if principal.DisplayName == desktopTriggerProcessorDisplayName {
		return identity.ErrForbidden
	}
	return nil
}

func (a *App) rejectDesktopProcessorPrincipal(ctx context.Context, ref identity.PrincipalRef) error {
	svc, _, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return err
	}
	return rejectDesktopProcessorPrincipal(ctx, svc, ref)
}

func (a *App) technicalIdentityAdmin(ctx context.Context) (*identity.Service, identity.ActorRef, error) {
	if a == nil || ctx == nil || ctx.Err() != nil || a.auth == nil || a.criticalAudit == nil {
		return nil, identity.ActorRef{}, identity.ErrUnavailable
	}
	if !a.sessionView {
		if err := a.authz(auth.PermClusterManage); err != nil {
			return nil, identity.ActorRef{}, identity.ErrForbidden
		}
		graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
		if !ok || graphStore.Phase3Graph() == nil {
			return nil, identity.ActorRef{}, identity.ErrUnavailable
		}
		user, err := a.auth.Current()
		if err != nil || user == nil || user.Disabled || user.MustChangePassword {
			return nil, identity.ActorRef{}, identity.ErrForbidden
		}
		actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
		if actor.Validate() != nil {
			return nil, identity.ActorRef{}, identity.ErrForbidden
		}
		svc, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
		if err != nil {
			return nil, identity.ActorRef{}, identity.ErrUnavailable
		}
		return svc, actor, nil
	}
	pg, ok := a.postgresStore()
	if !ok {
		return nil, identity.ActorRef{}, identity.ErrUnavailable
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return nil, identity.ActorRef{}, identity.ErrForbidden
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	if actor.Validate() != nil {
		return nil, identity.ActorRef{}, identity.ErrForbidden
	}
	owners := store.NewTargetOwnership(a.store)
	svc, err := identity.NewService(
		pg.IdentityBackend(), a.criticalAudit,
		webIdentityAdminAuthorizer{app: a},
		webIdentityClusterOwner{owners: owners},
	)
	if err != nil {
		return nil, identity.ActorRef{}, identity.ErrUnavailable
	}
	return svc, actor, nil
}

func (a *App) authorizeTechnicalIdentityRead(ctx context.Context, actor identity.ActorRef, ref identity.PrincipalRef) error {
	owner, err := ref.Owner()
	if err != nil {
		return identity.ErrNotFound
	}
	var readErr error
	if !a.sessionView {
		readErr = (desktopIdentityAdminAuthorizer{app: a}).AuthorizeIdentityAdmin(ctx, actor, identity.AdminRead, owner)
	} else {
		readErr = (webIdentityAdminAuthorizer{app: a}).AuthorizeIdentityAdmin(ctx, actor, identity.AdminRead, owner)
	}
	if readErr != nil {
		return identity.ErrForbidden
	}
	return nil
}

// TechnicalIdentityOwnerView is an owner scope the authenticated user may administer.
type TechnicalIdentityOwnerView struct {
	Kind   string `json:"kind"`
	OrgID  string `json:"orgId"`
	TeamID string `json:"teamId,omitempty"`
}

// ListTechnicalIdentityOwnerScopes returns only the owner scopes the current session may administer.
func (a *App) ListTechnicalIdentityOwnerScopes() ([]TechnicalIdentityOwnerView, error) {
	if a != nil && !a.sessionView {
		if err := a.authz(auth.PermClusterManage); err != nil {
			return nil, identity.ErrForbidden
		}
		return []TechnicalIdentityOwnerView{{Kind: string(identity.OwnerOrganization), OrgID: target.LocalOrgID}}, nil
	}
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return nil, err
	}
	ctx, cancel := a.planOpCtx(10 * time.Second)
	defer cancel()
	if a == nil || !a.sessionView || a.auth == nil || ctx.Err() != nil {
		return nil, identity.ErrUnavailable
	}
	pg, ok := a.postgresStore()
	if !ok {
		return nil, identity.ErrUnavailable
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return nil, identity.ErrForbidden
	}
	out := make([]TechnicalIdentityOwnerView, 0)
	_, orgAdminErr := a.auth.Check(auth.PermUsersManage)
	if orgAdminErr == nil {
		out = append(out, TechnicalIdentityOwnerView{Kind: string(identity.OwnerOrganization), OrgID: pg.OrgID()})
	} else {
		// Organization administrators cannot administer Team-owned principals or delegations on behalf of a Team.
		for _, teamID := range a.auth.TeamsWith(auth.PermClusterManage) {
			out = append(out, TechnicalIdentityOwnerView{Kind: string(identity.OwnerTeam), OrgID: pg.OrgID(), TeamID: teamID})
		}
	}
	return out, nil
}

// ListTechnicalIdentities lists technical principals only within the explicitly requested owner scope.
func (a *App) ListTechnicalIdentities(owner identity.OwnerScope) ([]TechnicalIdentityView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return nil, err
	}
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return nil, err
	}
	var readErr error
	if !a.sessionView {
		readErr = (desktopIdentityAdminAuthorizer{app: a}).AuthorizeIdentityAdmin(ctx, actor, identity.AdminRead, owner)
	} else {
		readErr = (webIdentityAdminAuthorizer{app: a}).AuthorizeIdentityAdmin(ctx, actor, identity.AdminRead, owner)
	}
	if readErr != nil {
		return nil, identity.ErrForbidden
	}
	items, err := svc.List(ctx, owner)
	if err != nil {
		return nil, err
	}
	out := make([]TechnicalIdentityView, 0, len(items))
	for _, item := range items {
		out = append(out, technicalIdentityView(item))
	}
	return out, nil
}

// GetTechnicalIdentity resolves one principal after deriving and authorizing its owner from the reference.
func (a *App) GetTechnicalIdentity(ref identity.PrincipalRef) (TechnicalIdentityView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return TechnicalIdentityView{}, err
	}
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	if err := a.authorizeTechnicalIdentityRead(ctx, actor, ref); err != nil {
		return TechnicalIdentityView{}, err
	}
	item, err := svc.Get(ctx, ref)
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	return technicalIdentityView(item), nil
}

// CreateTechnicalIdentity creates a TeamPrincipal or ServicePrincipal. It does not create credentials or grants.
func (a *App) CreateTechnicalIdentity(kind, orgID, teamID, displayName, mutationID string) (TechnicalIdentityView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return TechnicalIdentityView{}, err
	}
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	if displayName == desktopTriggerProcessorDisplayName {
		return TechnicalIdentityView{}, identity.ErrForbidden
	}
	svc, actor, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	item, err := svc.Create(ctx, identity.CreateRequest{
		Actor: actor, Kind: identity.PrincipalKind(kind), OrgID: orgID, TeamID: teamID,
		DisplayName: displayName, MutationID: mutationID,
	})
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	return technicalIdentityView(item), nil
}

// UpdateTechnicalIdentityDisplayName uses the expected revision and mutation ID for an audited CAS update.
func (a *App) UpdateTechnicalIdentityDisplayName(ref identity.PrincipalRef, expectedRevision uint64, displayName, mutationID string) (TechnicalIdentityView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return TechnicalIdentityView{}, err
	}
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	if displayName == desktopTriggerProcessorDisplayName {
		return TechnicalIdentityView{}, identity.ErrForbidden
	}
	if err := rejectDesktopProcessorPrincipal(ctx, svc, ref); err != nil {
		return TechnicalIdentityView{}, err
	}
	item, err := svc.UpdateDisplayName(ctx, actor, ref, expectedRevision, displayName, mutationID)
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	return technicalIdentityView(item), nil
}

func (a *App) transitionTechnicalIdentity(ref identity.PrincipalRef, expectedRevision uint64, mutationID string, transition func(context.Context, *identity.Service, identity.TransitionRequest) (identity.Identity, error)) (TechnicalIdentityView, error) {
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	if err := rejectDesktopProcessorPrincipal(ctx, svc, ref); err != nil {
		return TechnicalIdentityView{}, err
	}
	item, err := transition(ctx, svc, identity.TransitionRequest{Actor: actor, Ref: ref, ExpectedRevision: expectedRevision, MutationID: mutationID})
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	return technicalIdentityView(item), nil
}

// SuspendTechnicalIdentity suspends a principal using revision-checked, audited state transition.
func (a *App) SuspendTechnicalIdentity(ref identity.PrincipalRef, expectedRevision uint64, mutationID string) (TechnicalIdentityView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return TechnicalIdentityView{}, err
	}
	return a.transitionTechnicalIdentity(ref, expectedRevision, mutationID, func(ctx context.Context, svc *identity.Service, req identity.TransitionRequest) (identity.Identity, error) {
		return svc.Suspend(ctx, req)
	})
}

// ResumeTechnicalIdentity resumes a suspended principal using revision-checked, audited state transition.
func (a *App) ResumeTechnicalIdentity(ref identity.PrincipalRef, expectedRevision uint64, mutationID string) (TechnicalIdentityView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return TechnicalIdentityView{}, err
	}
	return a.transitionTechnicalIdentity(ref, expectedRevision, mutationID, func(ctx context.Context, svc *identity.Service, req identity.TransitionRequest) (identity.Identity, error) {
		return svc.Resume(ctx, req)
	})
}

// RevokeTechnicalIdentity permanently revokes a principal using revision-checked, audited state transition.
func (a *App) RevokeTechnicalIdentity(ref identity.PrincipalRef, expectedRevision uint64, mutationID string) (TechnicalIdentityView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return TechnicalIdentityView{}, err
	}
	return a.transitionTechnicalIdentity(ref, expectedRevision, mutationID, func(ctx context.Context, svc *identity.Service, req identity.TransitionRequest) (identity.Identity, error) {
		return svc.Revoke(ctx, req)
	})
}

// ListTechnicalIdentityBindings lists logical cluster assignments; it never exposes credential material.
func (a *App) ListTechnicalIdentityBindings(ref identity.PrincipalRef) ([]TechnicalIdentityBindingView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return nil, err
	}
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return nil, err
	}
	if err := a.authorizeTechnicalIdentityRead(ctx, actor, ref); err != nil {
		return nil, err
	}
	items, err := svc.ListBindings(ctx, ref)
	if err != nil {
		return nil, err
	}
	out := make([]TechnicalIdentityBindingView, 0, len(items))
	for _, item := range items {
		out = append(out, technicalIdentityBindingView(item))
	}
	return out, nil
}

// AssignTechnicalIdentityCredentialBinding creates a pending principal-to-cluster assignment without storing credentials.
func (a *App) AssignTechnicalIdentityCredentialBinding(ref identity.PrincipalRef, clusterID, mutationID string) (TechnicalIdentityBindingView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return TechnicalIdentityBindingView{}, err
	}
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return TechnicalIdentityBindingView{}, err
	}
	if err := rejectDesktopProcessorPrincipal(ctx, svc, ref); err != nil {
		return TechnicalIdentityBindingView{}, err
	}
	item, err := svc.AssignBinding(ctx, identity.AssignBindingRequest{Actor: actor, Principal: ref, ClusterID: clusterID, MutationID: mutationID})
	if err != nil {
		return TechnicalIdentityBindingView{}, err
	}
	return technicalIdentityBindingView(item), nil
}

func (a *App) transitionTechnicalIdentityBinding(ref identity.PrincipalRef, clusterID string, expectedRevision uint64, mutationID string, transition func(context.Context, *identity.Service, identity.BindingTransitionRequest) (identity.CredentialBinding, error)) (TechnicalIdentityBindingView, error) {
	ctx, cancel := a.planOpCtx(15 * time.Second)
	defer cancel()
	svc, actor, err := a.technicalIdentityAdmin(ctx)
	if err != nil {
		return TechnicalIdentityBindingView{}, err
	}
	if err := rejectDesktopProcessorPrincipal(ctx, svc, ref); err != nil {
		return TechnicalIdentityBindingView{}, err
	}
	item, err := transition(ctx, svc, identity.BindingTransitionRequest{
		Actor: actor, Principal: ref, ClusterID: clusterID, ExpectedRevision: expectedRevision, MutationID: mutationID,
	})
	if err != nil {
		return TechnicalIdentityBindingView{}, err
	}
	return technicalIdentityBindingView(item), nil
}

// RevokeTechnicalIdentityCredentialBinding permanently revokes a principal-to-cluster assignment.
func (a *App) RevokeTechnicalIdentityCredentialBinding(ref identity.PrincipalRef, clusterID string, expectedRevision uint64, mutationID string) (TechnicalIdentityBindingView, error) {
	if err := a.authzAny(auth.PermClusterManage, auth.PermUsersManage); err != nil {
		return TechnicalIdentityBindingView{}, err
	}
	return a.transitionTechnicalIdentityBinding(ref, clusterID, expectedRevision, mutationID, func(ctx context.Context, svc *identity.Service, req identity.BindingTransitionRequest) (identity.CredentialBinding, error) {
		return svc.RevokeBinding(ctx, req)
	})
}
