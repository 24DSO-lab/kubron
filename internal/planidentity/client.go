// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package planidentity provides the shared Plan-bound Execution Identity infrastructure.
package planidentity

import (
	"context"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/credential"
)

// ErrNoK8sManager is returned when no k8s Manager is provided.
var ErrNoK8sManager = errors.New("plan identity: no k8s Manager")

// ErrNoCredentialBroker is returned when no credential Broker is provided.
var ErrNoCredentialBroker = errors.New("plan identity: no credential Broker")

// ErrPrincipalNotTechnical is returned when the principal is not a technical principal (Team/Service).
var ErrPrincipalNotTechnical = errors.New("plan identity: principal is not technical")

// ErrBindingMismatch is returned when the binding doesn't match the identity.
var ErrBindingMismatch = errors.New("plan identity: binding mismatch")

// ErrCredentialUnavailable is returned when the credential cannot be resolved.
var ErrCredentialUnavailable = errors.New("plan identity: credential unavailable")

// BindingResolver resolves a CredentialBinding by its ID.
// This is used by ClientProvider to look up the full PrincipalRef from the binding.
// The resolver should return the binding with its full PrincipalRef (including Kind, OrgID, TeamID).
type BindingResolver func(ctx context.Context, bindingID string) (identity.CredentialBinding, error)

// ClientProvider is the shared Kubernetes client provider that satisfies
// PlanBoundK8sClientGetter. It uses the same connection planning logic as
// k8s.PlanForPrincipal to build a client bound to the exact Plan-bound
// Execution Identity.
type ClientProvider struct {
	mgr            *k8s.Manager
	broker         credential.Broker
	bindingResolver BindingResolver
}

// NewClientProvider creates a new ClientProvider with the given k8s Manager,
// credential Broker, and BindingResolver.
func NewClientProvider(mgr *k8s.Manager, broker credential.Broker, resolver BindingResolver) *ClientProvider {
	return &ClientProvider{mgr: mgr, broker: broker, bindingResolver: resolver}
}

// ClientForPlanIdentity returns a Kubernetes client bound to the exact Plan-bound
// Execution Identity. This replicates the logic in k8s.PlanForPrincipal and
// k8s.ConfigFor to build a technical connection.
//
// The identity must reference a technical principal (Team or Service) with an
// active CredentialBinding. The credential version is validated against the
// stored record's LastAuditEventID via the broker's token acquisition path.
func (p *ClientProvider) ClientForPlanIdentity(ctx context.Context, execIdentity ExecutionIdentity) (scale.K8sClientInterface, error) {
	if p.mgr == nil {
		return nil, ErrNoK8sManager
	}
	if p.broker == nil {
		return nil, ErrNoCredentialBroker
	}
	if p.bindingResolver == nil {
		return nil, errors.New("plan identity: no binding resolver")
	}
	if err := execIdentity.Validate(); err != nil {
		return nil, fmt.Errorf("plan identity: %w", err)
	}

	// Resolve the credential binding by ID to get the full PrincipalRef.
	// The binding contains the complete PrincipalRef with Kind, OrgID, and TeamID.
	binding, err := p.bindingResolver(ctx, execIdentity.CredentialBindingRef)
	if err != nil {
		return nil, fmt.Errorf("plan identity: resolve binding %s: %w", execIdentity.CredentialBindingRef, err)
	}

	// Verify the binding matches the cluster in the execution identity.
	if binding.ClusterID != execIdentity.ClusterID {
		return nil, ErrBindingMismatch
	}

	// Verify the binding's principal is technical (Team or Service).
	principal := binding.Principal
	if !principal.IsTechnical() {
		return nil, ErrPrincipalNotTechnical
	}

	// Build the connection plan using the full PrincipalRef from the binding.
	plan, err := k8s.PlanForPrincipal(p.broker, principal, execIdentity.CredentialBindingRef, execIdentity.ClusterID)
	if err != nil {
		return nil, fmt.Errorf("plan identity: plan for principal: %w", err)
	}

	// Get the connection from the manager's pool.
	conn, err := p.mgr.ConnectionForCluster(plan.Key)
	if err != nil {
		return nil, fmt.Errorf("plan identity: connect to cluster %s: %w", execIdentity.ClusterID, err)
	}
	if conn == nil {
		return nil, errors.New("plan identity: nil client for Plan-bound identity")
	}

	return conn, nil
}

// Ensure ClientProvider implements PlanBoundK8sClientGetter.
var _ PlanBoundK8sClientGetter = (*ClientProvider)(nil)