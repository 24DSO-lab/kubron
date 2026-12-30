// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

// DesktopPrincipalProvisioningSession contains non-secret challenge provenance and exact identity/binding revisions.
// Credential tokens are persisted by the local Broker and are never returned to the frontend.
type DesktopPrincipalProvisioningSession struct {
	SessionID         string `json:"sessionId"`
	EventID           string `json:"eventId"`
	PrincipalID       string `json:"principalId"`
	PrincipalRevision uint64 `json:"principalRevision"`
	ClusterID         string `json:"clusterId"`
	BindingID         string `json:"bindingId"`
	BindingRevision   uint64 `json:"bindingRevision"`
}

type DesktopPrincipalProvisioningResult struct {
	Session   DesktopPrincipalProvisioningSession `json:"session"`
	Challenge *credential.Challenge               `json:"challenge,omitempty"`
	Complete  bool                                `json:"complete"`
}

func desktopProvisioningSession(sessionID, eventID, principalID string, principalRevision uint64, clusterID, bindingID string, bindingRevision uint64) DesktopPrincipalProvisioningSession {
	return DesktopPrincipalProvisioningSession{
		SessionID: sessionID, EventID: eventID, PrincipalID: principalID, PrincipalRevision: principalRevision,
		ClusterID: clusterID, BindingID: bindingID, BindingRevision: bindingRevision,
	}
}

func (a *App) desktopPrincipalProvisioningDeps(ctx context.Context, session DesktopPrincipalProvisioningSession) (credential.Subject, credential.ProvisioningContext, error) {
	if a == nil || ctx == nil || ctx.Err() != nil || a.auth == nil || a.store == nil || a.broker == nil {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrNotConfigured
	}
	if err := a.authz(auth.PermClusterManage); err != nil {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrProvisioningDenied
	}
	user, err := a.auth.Current()
	if err != nil || user == nil || user.Disabled || user.MustChangePassword {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrProvisioningDenied
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	if actor.Validate() != nil || !identity.ValidID(session.SessionID) || !identity.ValidID(session.EventID) ||
		!identity.ValidID(session.PrincipalID) || session.PrincipalRevision == 0 || !identity.ValidID(session.ClusterID) ||
		!identity.ValidID(session.BindingID) || session.BindingRevision == 0 || session.PrincipalID == a.triggerProcessorActiveID {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrProvisioningDenied
	}
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: session.PrincipalID, OrgID: target.LocalOrgID}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrNotConfigured
	}
	ids, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
	if err != nil {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrNotConfigured
	}
	principal, err := ids.Resolve(ctx, ref)
	if err != nil || principal.State != identity.IdentityActive || principal.Revision != session.PrincipalRevision ||
		principal.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		principal.DisplayName == desktopTriggerProcessorDisplayName {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrProvisioningDenied
	}
	bindings, err := ids.ListBindings(ctx, ref)
	if err != nil {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrBindingUnusable
	}
	bindingOK := false
	for _, binding := range bindings {
		if binding.ID == session.BindingID && binding.ClusterID == session.ClusterID &&
			binding.Revision == session.BindingRevision &&
			(binding.State == identity.BindingPending || binding.State == identity.BindingActive) {
			bindingOK = true
			break
		}
	}
	if !bindingOK {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrBindingUnusable
	}
	meta, err := a.store.Clusters().Get(session.ClusterID)
	if err != nil || meta == nil || meta.ID != session.ClusterID || meta.TeamID != "" {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrBindingUnusable
	}
	subject := credential.Subject{ClusterID: session.ClusterID, Scope: credential.ScopePrincipal, Principal: ref, BindingID: session.BindingID}
	by := credential.ProvisioningContext{Actor: actor, SessionID: session.SessionID, EventID: session.EventID}
	return subject, by, nil
}

func (a *App) BeginDesktopPrincipalCredentialProvisioning(principalID, clusterID string) (DesktopPrincipalProvisioningResult, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrProvisioningDenied
	}
	if a.store == nil || a.broker == nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrNotConfigured
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principalID, OrgID: target.LocalOrgID}
	if ref.Validate() != nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrProvisioningDenied
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrNotConfigured
	}
	ids, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrNotConfigured
	}
	principal, err := ids.Resolve(ctx, ref)
	if err != nil || principal.State != identity.IdentityActive ||
		principal.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		principal.DisplayName == desktopTriggerProcessorDisplayName {
		return DesktopPrincipalProvisioningResult{}, credential.ErrProvisioningDenied
	}
	bindings, err := ids.ListBindings(ctx, ref)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrBindingUnusable
	}
	var bindingID string
	var bindingRevision uint64
	for _, binding := range bindings {
		if binding.ClusterID == clusterID && (binding.State == identity.BindingPending || binding.State == identity.BindingActive) {
			bindingID, bindingRevision = binding.ID, binding.Revision
			break
		}
	}
	if bindingID == "" || bindingRevision == 0 {
		return DesktopPrincipalProvisioningResult{}, credential.ErrBindingUnusable
	}
	sessionID, err := desktopTriggerID("desktop-session-")
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	eventID, err := desktopTriggerID("evt-")
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	session := desktopProvisioningSession(sessionID, eventID, principalID, principal.Revision, clusterID, bindingID, bindingRevision)
	subject, by, err := a.desktopPrincipalProvisioningDeps(ctx, session)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	provisioner, ok := a.broker.(credential.ProvisioningBroker)
	if !ok {
		return DesktopPrincipalProvisioningResult{}, credential.ErrNotConfigured
	}
	meta, err := a.store.Clusters().Get(clusterID)
	if err != nil || meta == nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrBindingUnusable
	}
	kubeconfig, err := a.store.Clusters().Kubeconfig(clusterID)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrBindingUnusable
	}
	descriptor, err := a.broker.Describe(kubeconfig, meta.ContextName)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	result, err := provisioner.BeginProvisioning(ctx, subject, by, descriptor)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	return DesktopPrincipalProvisioningResult{Session: session, Challenge: result.Challenge, Complete: result.Challenge == nil}, nil
}

func (a *App) AnswerDesktopPrincipalCredentialProvisioning(sessionID, eventID, principalID string, principalRevision uint64, clusterID, bindingID string, bindingRevision uint64, challengeID string, answer credential.Answer) (DesktopPrincipalProvisioningResult, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrProvisioningDenied
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session := desktopProvisioningSession(sessionID, eventID, principalID, principalRevision, clusterID, bindingID, bindingRevision)
	subject, by, err := a.desktopPrincipalProvisioningDeps(ctx, session)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	provisioner, ok := a.broker.(credential.ProvisioningBroker)
	if !ok {
		return DesktopPrincipalProvisioningResult{}, credential.ErrNotConfigured
	}
	result, err := provisioner.AnswerProvisioning(ctx, subject, by, challengeID, answer)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	return DesktopPrincipalProvisioningResult{Session: session, Challenge: result.Challenge, Complete: result.Challenge == nil}, nil
}

func (a *App) PollDesktopPrincipalCredentialProvisioning(sessionID, eventID, principalID string, principalRevision uint64, clusterID, bindingID string, bindingRevision uint64, challengeID string) (DesktopPrincipalProvisioningResult, error) {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrProvisioningDenied
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session := desktopProvisioningSession(sessionID, eventID, principalID, principalRevision, clusterID, bindingID, bindingRevision)
	subject, by, err := a.desktopPrincipalProvisioningDeps(ctx, session)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	poller, ok := a.broker.(interface {
		PollProvisioning(context.Context, credential.Subject, credential.ProvisioningContext, string) (credential.Result, error)
	})
	if !ok {
		return DesktopPrincipalProvisioningResult{}, credential.ErrNotConfigured
	}
	result, err := poller.PollProvisioning(ctx, subject, by, challengeID)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, err
	}
	return DesktopPrincipalProvisioningResult{Session: session, Challenge: result.Challenge, Complete: result.Challenge == nil}, nil
}

func (a *App) CancelDesktopPrincipalCredentialProvisioning(sessionID, eventID, principalID string, principalRevision uint64, clusterID, bindingID string, bindingRevision uint64, challengeID string) error {
	if err := a.authz(auth.PermClusterManage); err != nil {
		return credential.ErrProvisioningDenied
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	session := desktopProvisioningSession(sessionID, eventID, principalID, principalRevision, clusterID, bindingID, bindingRevision)
	subject, by, err := a.desktopPrincipalProvisioningDeps(ctx, session)
	if err != nil {
		return err
	}
	provisioner, ok := a.broker.(credential.ProvisioningBroker)
	if !ok {
		return credential.ErrNotConfigured
	}
	return provisioner.CancelProvisioning(ctx, subject, by, challengeID)
}
