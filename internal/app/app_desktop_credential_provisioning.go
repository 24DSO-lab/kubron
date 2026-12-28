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

// DesktopPrincipalProvisioningSession contains only non-secret challenge provenance.
// The credential token is always stored by the Broker and is never returned to the frontend.
type DesktopPrincipalProvisioningSession struct {
	SessionID string                `json:"sessionId"`
	EventID   string                `json:"eventId"`
	Principal identity.PrincipalRef `json:"principal"`
	ClusterID string                `json:"clusterId"`
	BindingID string                `json:"bindingId"`
}

type DesktopPrincipalProvisioningResult struct {
	Session   DesktopPrincipalProvisioningSession `json:"session"`
	Challenge *credential.Challenge               `json:"challenge,omitempty"`
	Complete  bool                                `json:"complete"`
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
		session.Principal.Validate() != nil || session.Principal.Kind != identity.PrincipalService ||
		session.Principal.OrgID != target.LocalOrgID || session.Principal.TeamID != "" ||
		session.Principal.ID == a.triggerProcessorActiveID || !identity.ValidID(session.ClusterID) ||
		!identity.ValidID(session.BindingID) {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrProvisioningDenied
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok || graphStore.Phase3Graph() == nil {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrNotConfigured
	}
	ids, err := a.newDesktopIdentityService(graphStore.Phase3Graph(), a.criticalAudit)
	if err != nil {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrNotConfigured
	}
	principal, err := ids.Resolve(ctx, session.Principal)
	if err != nil || principal.State != identity.IdentityActive ||
		principal.Owner != (identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: target.LocalOrgID}) ||
		principal.DisplayName == desktopTriggerProcessorDisplayName {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrProvisioningDenied
	}
	bindings, err := ids.ListBindings(ctx, session.Principal)
	if err != nil {
		return credential.Subject{}, credential.ProvisioningContext{}, credential.ErrBindingUnusable
	}
	bindingOK := false
	for _, binding := range bindings {
		if binding.ID == session.BindingID && binding.ClusterID == session.ClusterID &&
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
	subject := credential.Subject{ClusterID: session.ClusterID, Scope: credential.ScopePrincipal, Principal: session.Principal, BindingID: session.BindingID}
	by := credential.ProvisioningContext{Actor: actor, SessionID: session.SessionID, EventID: session.EventID}
	return subject, by, nil
}

func (a *App) BeginDesktopPrincipalCredentialProvisioning(principal identity.PrincipalRef, clusterID string) (DesktopPrincipalProvisioningResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if principal.Kind != identity.PrincipalService || principal.OrgID != target.LocalOrgID || principal.TeamID != "" {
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
	bindings, err := ids.ListBindings(ctx, principal)
	if err != nil {
		return DesktopPrincipalProvisioningResult{}, credential.ErrBindingUnusable
	}
	var bindingID string
	for _, binding := range bindings {
		if binding.ClusterID == clusterID && (binding.State == identity.BindingPending || binding.State == identity.BindingActive) {
			bindingID = binding.ID
			break
		}
	}
	if bindingID == "" {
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
	session := DesktopPrincipalProvisioningSession{SessionID: sessionID, EventID: eventID, Principal: principal, ClusterID: clusterID, BindingID: bindingID}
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

func (a *App) AnswerDesktopPrincipalCredentialProvisioning(session DesktopPrincipalProvisioningSession, challengeID string, answer credential.Answer) (DesktopPrincipalProvisioningResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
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

func (a *App) PollDesktopPrincipalCredentialProvisioning(session DesktopPrincipalProvisioningSession, challengeID string) (DesktopPrincipalProvisioningResult, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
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

func (a *App) CancelDesktopPrincipalCredentialProvisioning(session DesktopPrincipalProvisioningSession, challengeID string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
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
