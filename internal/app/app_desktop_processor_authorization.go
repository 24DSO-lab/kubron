// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"os"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const desktopTriggerProcessorDisplayName = "Kubron Desktop Trigger Processor"

// DesktopLocalPermissionGrantView excludes the Critical Audit and mutation identifiers.
type DesktopLocalPermissionGrantView struct {
	ID                string                `json:"id"`
	Revision          uint64                `json:"revision"`
	Principal         identity.PrincipalRef `json:"principal"`
	PrincipalRevision uint64                `json:"principalRevision"`
	Permission        string                `json:"permission"`
	ClusterID         string                `json:"clusterId"`
	TeamID            string                `json:"teamId"`
	State             string                `json:"state"`
	ExpiresAt         time.Time             `json:"expiresAt"`
	CreatedBy         identity.ActorRef     `json:"createdBy"`
}

func desktopLocalPermissionGrantView(g authorization.LocalPermissionGrant) DesktopLocalPermissionGrantView {
	return DesktopLocalPermissionGrantView{ID: g.ID, Revision: g.Revision, Principal: g.Principal,
		PrincipalRevision: g.PrincipalRevision, Permission: string(g.Permission), ClusterID: g.ClusterID,
		TeamID: g.TeamID, State: string(g.State), ExpiresAt: g.ExpiresAt, CreatedBy: g.CreatedBy}
}

type desktopProcessorAuthorizationAdmin struct{ app *App }

func (a desktopProcessorAuthorizationAdmin) authorize(ctx context.Context, actor identity.ActorRef, principal identity.PrincipalRef) error {
	if a.app == nil || a.app.auth == nil || ctx == nil || ctx.Err() != nil || actor.Kind != identity.ActorUser ||
		principal.Validate() != nil || principal.OrgID != target.LocalOrgID || principal.TeamID != "" {
		return authorization.ErrForbidden
	}
	user, err := a.app.auth.Current()
	if err != nil || user == nil || user.ID != actor.ID || user.Disabled || user.MustChangePassword || !user.Role.Has(auth.PermClusterManage) {
		return authorization.ErrForbidden
	}
	return nil
}

func (a desktopProcessorAuthorizationAdmin) AuthorizeGrantAdmin(ctx context.Context, actor identity.ActorRef,
	principal identity.PrincipalRef, _ authorization.AdminAction) error {
	return a.authorize(ctx, actor, principal)
}

func (a desktopProcessorAuthorizationAdmin) AuthorizeDelegationAdmin(context.Context, identity.ActorRef, string, authorization.AdminAction) error {
	return authorization.ErrForbidden
}

func (a desktopProcessorAuthorizationAdmin) AuthorizeLocalPermissionGrant(ctx context.Context, actor identity.ActorRef,
	principal identity.PrincipalRef, clusterID, ownerTeamID string, _ authorization.LocalPermissionAdminAction, createdBy identity.ActorRef) error {
	if err := a.authorize(ctx, actor, principal); err != nil || !identity.ValidID(clusterID) || ownerTeamID != "" {
		return authorization.ErrForbidden
	}
	if createdBy.Kind != "" && createdBy.Validate() != nil {
		return authorization.ErrForbidden
	}
	if a.app.store == nil || store.NewTargetOwnership(a.app.store) == nil {
		return authorization.ErrUnavailable
	}
	owner, err := store.NewTargetOwnership(a.app.store).ResolveClusterOwner(ctx, clusterID)
	if err != nil || owner.OrgID != target.LocalOrgID || owner.TeamID != "" {
		return authorization.ErrForbidden
	}
	return nil
}

func (a *App) desktopProcessorAuthorizationService(ctx context.Context) (*authorization.Service, identity.ActorRef, error) {
	if a == nil || a.auth == nil || ctx == nil || ctx.Err() != nil || a.store == nil || a.criticalAudit == nil {
		return nil, identity.ActorRef{}, authorization.ErrUnavailable
	}
	if err := a.authz(auth.PermClusterManage); err != nil {
		return nil, identity.ActorRef{}, authorization.ErrForbidden
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return nil, identity.ActorRef{}, authorization.ErrForbidden
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	if actor.Validate() != nil {
		return nil, identity.ActorRef{}, authorization.ErrForbidden
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return nil, identity.ActorRef{}, authorization.ErrUnavailable
	}
	graph := graphStore.Phase3Graph()
	if graph.Authorization == nil || graph.Identity == nil || graph.Coord == nil {
		return nil, identity.ActorRef{}, authorization.ErrUnavailable
	}
	ids, err := a.newDesktopIdentityService(graph, a.criticalAudit)
	if err != nil {
		return nil, identity.ActorRef{}, authorization.ErrUnavailable
	}
	owners := desktopAuthorizationOwners{clusters: a.store.Clusters(), owners: store.NewTargetOwnership(a.store), coord: graph.Coord}
	admin := desktopProcessorAuthorizationAdmin{app: a}
	svc, err := authorization.NewService(graph.Authorization, graph.Authorization, a.criticalAudit, admin, owners,
		desktopIdentityStateReader{identities: ids}, authorization.WithLocalPermissionBackend(graph.Authorization),
		authorization.WithLocalPermissionAdminAuthorizer(admin))
	if err != nil {
		return nil, identity.ActorRef{}, err
	}
	return svc, actor, nil
}

// CreateDesktopTriggerProcessorPrincipal creates a real, audited Organization-owned ServicePrincipal.
// The returned ID can be set as KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID after its processing grant is issued.
func (a *App) CreateDesktopTriggerProcessorPrincipal(mutationID string) (TechnicalIdentityView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return TechnicalIdentityView{}, identity.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil || a.criticalAudit == nil {
		return TechnicalIdentityView{}, identity.ErrUnavailable
	}
	ids, actor, err := a.desktopProcessorIdentityService(ctx, graphStore.Phase3Graph())
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	created, err := ids.Create(ctx, identity.CreateRequest{Actor: actor, Kind: identity.PrincipalService,
		OrgID: target.LocalOrgID, DisplayName: desktopTriggerProcessorDisplayName, MutationID: mutationID})
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	return technicalIdentityView(created), nil
}

// RevokeDesktopTriggerProcessorPrincipal permanently revokes one exact processor identity with Critical Audit and CAS.
func (a *App) RevokeDesktopTriggerProcessorPrincipal(principalID string, expectedRevision uint64, mutationID string) (TechnicalIdentityView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return TechnicalIdentityView{}, identity.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil || a.criticalAudit == nil {
		return TechnicalIdentityView{}, identity.ErrUnavailable
	}
	ids, actor, err := a.desktopProcessorIdentityService(ctx, graphStore.Phase3Graph())
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principalID, OrgID: target.LocalOrgID}
	principal, err := ids.Resolve(ctx, ref)
	if err != nil || principal.Ref != ref ||
		principal.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		principal.DisplayName != desktopTriggerProcessorDisplayName {
		return TechnicalIdentityView{}, identity.ErrForbidden
	}
	revoked, err := ids.Revoke(ctx, identity.TransitionRequest{Actor: actor, Ref: ref,
		ExpectedRevision: expectedRevision, MutationID: mutationID})
	if err != nil {
		return TechnicalIdentityView{}, err
	}
	if principalID == a.triggerProcessorActiveID {
		a.stopDesktopTriggerRuntime()
		a.triggerLifecycleLock().Lock()
		a.triggerProcessorReason = "processor_identity_invalid"
		a.triggerLifecycleLock().Unlock()
	}
	return technicalIdentityView(revoked), nil
}

func (a *App) desktopProcessorIdentityService(ctx context.Context, graph *phase3file.Store) (*identity.Service, identity.ActorRef, error) {
	if a == nil || graph == nil || a.auth == nil || a.criticalAudit == nil {
		return nil, identity.ActorRef{}, identity.ErrUnavailable
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword || !user.Role.Has(auth.PermClusterManage) {
		return nil, identity.ActorRef{}, identity.ErrForbidden
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	ids, err := a.newDesktopIdentityService(graph, a.criticalAudit)
	return ids, actor, err
}

// CreateDesktopTriggerProcessingGrant explicitly authorizes one processor principal for receipt processing on one cluster.
func (a *App) CreateDesktopTriggerProcessingGrant(principalID, clusterID string, expiresAt string, mutationID string) (AuthorizationGrantView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	svc, actor, err := a.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principalID, OrgID: target.LocalOrgID}
	if principal.Validate() != nil {
		return AuthorizationGrantView{}, authorization.ErrInvalid
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return AuthorizationGrantView{}, authorization.ErrUnavailable
	}
	ids, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	processor, err := ids.Resolve(ctx, principal)
	if err != nil || processor.Ref != principal ||
		processor.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		processor.State != identity.IdentityActive || processor.DisplayName != desktopTriggerProcessorDisplayName {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	cluster, err := a.store.Clusters().Get(clusterID)
	if err != nil || cluster == nil || cluster.ID != clusterID || cluster.TeamID != "" {
		return AuthorizationGrantView{}, authorization.ErrInvalid
	}
	expiry, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return AuthorizationGrantView{}, authorization.ErrInvalid
	}
	grant, err := svc.CreateGrant(ctx, authorization.CreateGrantRequest{Actor: actor, Principal: principal,
		Actions:   []authorization.OperationAction{{OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID}},
		Targets:   authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{clusterID}},
		ExpiresAt: expiry, MutationID: mutationID})
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	return authorizationGrantView(grant), nil
}

// RevokeDesktopTriggerProcessingGrant revokes the exact processing grant through the audited CAS service.
func (a *App) RevokeDesktopTriggerProcessingGrant(id string, expectedRevision uint64, mutationID string) (AuthorizationGrantView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	svc, actor, err := a.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	grant, err := svc.GetGrant(ctx, id)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	principal := grant.Principal
	if principal.Kind != identity.PrincipalService || principal.OrgID != target.LocalOrgID || principal.TeamID != "" ||
		grant.Targets.OrgID != target.LocalOrgID || len(grant.Targets.TeamIDs) != 0 ||
		len(grant.Targets.ClusterIDs) != 1 || len(grant.Targets.Namespaces) != 0 || len(grant.Targets.Objects) != 0 ||
		len(grant.Actions) != 1 || grant.Actions[0].OperationID != authorization.ProcessingOperationID ||
		grant.Actions[0].ActionID != authorization.ProcessingActionID {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return AuthorizationGrantView{}, authorization.ErrUnavailable
	}
	ids, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	processor, err := ids.Resolve(ctx, principal)
	if err != nil || processor.Ref != principal ||
		processor.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		processor.DisplayName != desktopTriggerProcessorDisplayName {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	grant, err = svc.RevokeGrant(ctx, authorization.RevokeGrantRequest{Actor: actor, ID: id,
		ExpectedRevision: expectedRevision, MutationID: mutationID})
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	if principal.ID == a.triggerProcessorActiveID {
		if outcomes, ok := a.criticalAudit.(authorization.OutcomeReader); !ok ||
			verifyDesktopTriggerProcessorProcessingGrant(ctx, graphStore.Phase3Graph().Authorization, outcomes, principal.ID, time.Now()) != nil {
			a.stopDesktopTriggerRuntime()
			a.triggerLifecycleLock().Lock()
			a.triggerProcessorReason = "processing_grant_unavailable"
			a.triggerLifecycleLock().Unlock()
		}
	}
	return authorizationGrantView(grant), nil
}

// desktopSourceExecutionPrincipal resolves only an active local Organization Source principal.
// The reserved Processor identity is deliberately excluded from every Source-only permission flow.
func (a *App) desktopSourceExecutionPrincipal(ctx context.Context, principalID string) (identity.PrincipalRef, error) {
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principalID, OrgID: target.LocalOrgID}
	if ref.Validate() != nil {
		return identity.PrincipalRef{}, authorization.ErrInvalid
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return identity.PrincipalRef{}, authorization.ErrUnavailable
	}
	ids, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
	if err != nil {
		return identity.PrincipalRef{}, err
	}
	principal, err := ids.Resolve(ctx, ref)
	if err != nil || principal.Ref != ref ||
		principal.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		principal.State != identity.IdentityActive || principal.DisplayName == desktopTriggerProcessorDisplayName {
		return identity.PrincipalRef{}, authorization.ErrForbidden
	}
	return ref, nil
}

// CreateDesktopLocalPermissionGrant issues a short-lived operate grant through the existing LocalPermissionGrant service.
func (a *App) CreateDesktopLocalPermissionGrant(principalID, clusterID string, expiresAt string, mutationID string) (DesktopLocalPermissionGrantView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopLocalPermissionGrantView{}, authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	svc, actor, err := a.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		return DesktopLocalPermissionGrantView{}, err
	}
	principal, err := a.desktopSourceExecutionPrincipal(ctx, principalID)
	if err != nil {
		return DesktopLocalPermissionGrantView{}, err
	}
	expiry, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return DesktopLocalPermissionGrantView{}, authorization.ErrInvalid
	}
	grant, err := svc.CreateLocalPermissionGrant(ctx, authorization.CreateLocalPermissionGrantRequest{
		Actor: actor, Principal: principal,
		ClusterID: clusterID, ExpiresAt: expiry, MutationID: mutationID,
	})
	if err != nil {
		return DesktopLocalPermissionGrantView{}, err
	}
	return desktopLocalPermissionGrantView(grant), nil
}

// RevokeDesktopLocalPermissionGrant revokes one exact grant using the existing durable CAS and Critical Audit lifecycle.
func (a *App) RevokeDesktopLocalPermissionGrant(principalID, id string, expectedRevision uint64, mutationID string) (DesktopLocalPermissionGrantView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopLocalPermissionGrantView{}, authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	svc, actor, err := a.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		return DesktopLocalPermissionGrantView{}, err
	}
	principal, err := a.desktopSourceExecutionPrincipal(ctx, principalID)
	if err != nil {
		return DesktopLocalPermissionGrantView{}, err
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil || graphStore.Phase3Graph().Authorization == nil {
		return DesktopLocalPermissionGrantView{}, authorization.ErrUnavailable
	}
	items, err := graphStore.Phase3Graph().Authorization.ListLocalPermissionGrants(ctx, principal)
	if err != nil {
		return DesktopLocalPermissionGrantView{}, err
	}
	found := false
	for _, item := range items {
		if item.ID == id && item.Principal == principal && item.Permission == auth.PermOperate && item.TeamID == "" {
			found = true
			break
		}
	}
	if !found {
		return DesktopLocalPermissionGrantView{}, authorization.ErrForbidden
	}
	grant, err := svc.RevokeLocalPermissionGrant(ctx, authorization.RevokeLocalPermissionGrantRequest{
		Actor: actor, ID: id, ExpectedRevision: expectedRevision, MutationID: mutationID,
	})
	if err != nil {
		return DesktopLocalPermissionGrantView{}, err
	}
	return desktopLocalPermissionGrantView(grant), nil
}

var _ authorization.LocalPermissionAdminAuthorizer = desktopProcessorAuthorizationAdmin{}
var _ authorization.AdminAuthorizer = desktopProcessorAuthorizationAdmin{}

// DesktopAutonomousProvisioningView is a safe, read-only snapshot for the native Desktop settings screen.
type DesktopAutonomousProvisioningView struct {
	ConfiguredProcessorPrincipalID string                   `json:"configuredProcessorPrincipalId"`
	ActiveProcessorPrincipalID     string                   `json:"activeProcessorPrincipalId"`
	RestartRequired                bool                     `json:"restartRequired"`
	WorkerRunning                  bool                     `json:"workerRunning"`
	WorkerReason                   string                   `json:"workerReason"`
	ProcessorIdentities            []TechnicalIdentityView  `json:"processorIdentities"`
	ProcessingGrants               []AuthorizationGrantView `json:"processingGrants"`
}

func (a *App) GetDesktopAutonomousProvisioning() (DesktopAutonomousProvisioningView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopAutonomousProvisioningView{}, authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	svc, _, err := a.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		return DesktopAutonomousProvisioningView{}, err
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return DesktopAutonomousProvisioningView{}, identity.ErrUnavailable
	}
	ids, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
	if err != nil {
		return DesktopAutonomousProvisioningView{}, err
	}
	items, err := ids.List(ctx, identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID})
	if err != nil {
		return DesktopAutonomousProvisioningView{}, err
	}
	out := DesktopAutonomousProvisioningView{ProcessorIdentities: make([]TechnicalIdentityView, 0), ProcessingGrants: make([]AuthorizationGrantView, 0)}
	for _, item := range items {
		if item.Ref.Kind != identity.PrincipalService || item.Ref.OrgID != target.LocalOrgID || item.Ref.TeamID != "" ||
			item.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
			item.DisplayName != desktopTriggerProcessorDisplayName {
			continue
		}
		out.ProcessorIdentities = append(out.ProcessorIdentities, technicalIdentityView(item))
		grants, listErr := svc.ListGrants(ctx, item.Ref)
		if listErr != nil {
			return DesktopAutonomousProvisioningView{}, listErr
		}
		for _, grant := range grants {
			for _, action := range grant.Actions {
				if action.OperationID == authorization.ProcessingOperationID && action.ActionID == authorization.ProcessingActionID {
					out.ProcessingGrants = append(out.ProcessingGrants, authorizationGrantView(grant))
					break
				}
			}
		}
	}
	lifecycleMu := a.triggerLifecycleLock()
	lifecycleMu.Lock()
	out.ConfiguredProcessorPrincipalID = a.triggerProcessorConfiguredID
	out.ActiveProcessorPrincipalID = a.triggerProcessorActiveID
	out.RestartRequired = out.ConfiguredProcessorPrincipalID != out.ActiveProcessorPrincipalID
	if runtime := a.triggerRuntime; runtime != nil {
		select {
		case <-runtime.done:
		default:
			out.WorkerRunning = true
		}
	}
	out.WorkerReason = a.triggerProcessorReason
	lifecycleMu.Unlock()
	if out.ActiveProcessorPrincipalID != "" {
		recorder, auditOK := a.criticalAudit.(authorization.OutcomeReader)
		graphStore, graphOK := a.store.(interface{ Phase3Graph() *phase3file.Store })
		var trustErr error
		if !auditOK || !graphOK || graphStore.Phase3Graph() == nil {
			trustErr = desktopTriggerReasonError{reason: "processor_dependencies_unavailable", cause: trigger.ErrUnavailable}
		} else {
			trustErr = verifyDesktopTriggerProcessorPrincipal(ctx, ids, recorder, out.ActiveProcessorPrincipalID)
			if trustErr == nil {
				trustErr = verifyDesktopTriggerProcessorProcessingGrant(ctx, graphStore.Phase3Graph().Authorization,
					recorder, out.ActiveProcessorPrincipalID, time.Now())
			}
		}
		if trustErr != nil {
			out.WorkerReason = desktopTriggerWorkerReason(trustErr)
		} else if !out.WorkerRunning && out.WorkerReason == "processing_grant_unavailable" {
			// The identity was loaded at startup, but the worker could not be composed
			// because its grant was missing/expired. Creating a grant does not hot-start
			// the worker: make the required full restart explicit in the Desktop UI.
			out.RestartRequired = true
			out.WorkerReason = "restart_required"
		}
	}
	if out.WorkerReason == "" && !out.WorkerRunning {
		switch {
		case out.ActiveProcessorPrincipalID == "":
			out.WorkerReason = "processor_not_configured"
		case out.RestartRequired:
			out.WorkerReason = "restart_required"
		default:
			out.WorkerReason = "worker_not_started"
		}
	}
	return out, nil
}

// SetDesktopTriggerProcessorPrincipal saves only a currently active local Organization ServicePrincipal.
// The active process identity is immutable; changing the selection requires a full restart.
func (a *App) SetDesktopTriggerProcessorPrincipal(principalID string) error {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if principalID != "" {
		graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
		if !ok || graphStore.Phase3Graph() == nil {
			return identity.ErrUnavailable
		}
		ids, _, err := a.desktopProcessorIdentityService(ctx, graphStore.Phase3Graph())
		if err != nil {
			return err
		}
		ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principalID, OrgID: target.LocalOrgID}
		principal, err := ids.Resolve(ctx, ref)
		if err != nil || principal.Ref != ref || principal.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
			principal.State != identity.IdentityActive || principal.DisplayName != desktopTriggerProcessorDisplayName || principal.Revision == 0 {
			return identity.ErrForbidden
		}
	}
	if err := writeDesktopTriggerProcessorConfiguration(principalID); err != nil {
		return err
	}
	lifecycleMu := a.triggerLifecycleLock()
	lifecycleMu.Lock()
	previous := a.triggerProcessorConfiguredID
	a.triggerProcessorConfiguredID = principalID
	a.triggerProcessorConfigLoaded = true
	env := strings.TrimSpace(os.Getenv(desktopTriggerProcessorPrincipalEnv))
	changed := previous != principalID && a.triggerProcessorActiveID != principalID && env == ""
	lifecycleMu.Unlock()
	if changed {
		a.stopDesktopTriggerRuntime()
		lifecycleMu.Lock()
		a.triggerProcessorReason = "restart_required"
		lifecycleMu.Unlock()
	}
	return nil
}

// ListDesktopLocalPermissionGrants returns audited LocalPermissionGrant metadata for one local source principal.
func (a *App) ListDesktopLocalPermissionGrants(principalID string) ([]DesktopLocalPermissionGrantView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return nil, authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil || graphStore.Phase3Graph().Authorization == nil {
		return nil, authorization.ErrUnavailable
	}
	principal, err := a.desktopSourceExecutionPrincipal(ctx, principalID)
	if err != nil {
		return nil, err
	}
	items, err := graphStore.Phase3Graph().Authorization.ListLocalPermissionGrants(ctx, principal)
	if err != nil {
		return nil, err
	}
	out := make([]DesktopLocalPermissionGrantView, 0, len(items))
	for _, item := range items {
		out = append(out, desktopLocalPermissionGrantView(item))
	}
	return out, nil
}

// ListDesktopSourceScaleGrants returns the active kubernetes.deployment.scale Action Grants
// for one local Organization ServicePrincipal.
func (a *App) ListDesktopSourceScaleGrants(principalID string) ([]AuthorizationGrantView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return nil, authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	_, _, err := a.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		return nil, err
	}
	principal, err := a.desktopSourceExecutionPrincipal(ctx, principalID)
	if err != nil {
		return nil, err
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil || graphStore.Phase3Graph().Authorization == nil {
		return nil, authorization.ErrUnavailable
	}
	items, err := graphStore.Phase3Graph().Authorization.ListGrants(ctx, principal)
	if err != nil {
		return nil, err
	}
	out := make([]AuthorizationGrantView, 0, len(items))
	for _, grant := range items {
		for _, action := range grant.Actions {
			if action.OperationID == "kubernetes.deployment.scale" && action.ActionID == "kubernetes.deployment.scale" {
				out = append(out, authorizationGrantView(grant))
				break
			}
		}
	}
	return out, nil
}

// CreateDesktopSourceScaleGrant issues the single currently enabled Source Action grant through the existing
// audited authorization service. The UI cannot choose arbitrary Actions or broaden the target scope.
func (a *App) CreateDesktopSourceScaleGrant(principalID, clusterID, expiresAt, mutationID string) (AuthorizationGrantView, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	svc, actor, err := a.desktopProcessorAuthorizationService(ctx)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principalID, OrgID: target.LocalOrgID}
	if ref.Validate() != nil {
		return AuthorizationGrantView{}, authorization.ErrInvalid
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return AuthorizationGrantView{}, authorization.ErrUnavailable
	}
	ids, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	principal, err := ids.Resolve(ctx, ref)
	if err != nil || principal.Ref != ref ||
		principal.State != identity.IdentityActive ||
		principal.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		principal.DisplayName == desktopTriggerProcessorDisplayName {
		return AuthorizationGrantView{}, authorization.ErrForbidden
	}
	expiry, err := time.Parse(time.RFC3339, expiresAt)
	if err != nil {
		return AuthorizationGrantView{}, authorization.ErrInvalid
	}
	grant, err := svc.CreateGrant(ctx, authorization.CreateGrantRequest{
		Actor: actor, Principal: ref,
		Actions:   []authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}},
		Targets:   authorization.TargetScope{OrgID: target.LocalOrgID, ClusterIDs: []string{clusterID}},
		ExpiresAt: expiry, MutationID: mutationID,
	})
	if err != nil {
		return AuthorizationGrantView{}, err
	}
	return authorizationGrantView(grant), nil
}
