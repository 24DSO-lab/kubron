// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package planidentity provides the shared Plan-bound Execution Identity infrastructure.
package planidentity

import (
	"context"
	"errors"
	"fmt"
	"reflect"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/plan"
)

var (
	ErrNoK8sManager              = errors.New("plan identity: no k8s Manager")
	ErrNoCredentialBroker        = errors.New("plan identity: no credential Broker")
	ErrNoTrustedIdentityResolver = errors.New("plan identity: no trusted identity resolver")
	ErrPlanIdentityMismatch      = errors.New("plan identity: Plan-bound identity mismatch")
)

// ClientProvider is the sole Plan-bound Kubernetes connection provider shared by Lane B and Lane C.
// It resolves trusted records before creating a connection and never uses an interactive connection path.
type PlanConnectionManager interface {
	ConnectionForPlan(k8s.ConnPlan) (*k8s.ClusterConnection, error)
}

type PrincipalPlanBuilder func(context.Context, credential.Broker, identity.PrincipalRef, string, string, uint64) (k8s.ConnPlan, error)

type ClientProvider struct {
	mgr         PlanConnectionManager
	broker      credential.Broker
	identities  TrustedIdentityResolver
	planBuilder PrincipalPlanBuilder
}

func NewClientProvider(mgr PlanConnectionManager, broker credential.Broker, identities TrustedIdentityResolver) *ClientProvider {
	return &ClientProvider{mgr: mgr, broker: broker, identities: identities}
}

func (p *ClientProvider) ClientForPlanIdentity(ctx context.Context, execIdentity ExecutionIdentity) (scale.K8sClientInterface, error) {
	if p == nil || nilDependency(p.mgr) {
		return nil, ErrNoK8sManager
	}
	if nilDependency(p.broker) && p.planBuilder == nil {
		return nil, ErrNoCredentialBroker
	}
	if nilDependency(p.identities) {
		return nil, ErrNoTrustedIdentityResolver
	}
	if execIdentity.Owner.Validate() != nil || execIdentity.ClusterID == "" || execIdentity.PrincipalRef == "" || execIdentity.PrincipalRevision == 0 ||
		execIdentity.CredentialBindingRef == "" || execIdentity.CredentialBindingRevision == 0 || execIdentity.CredentialVersion == 0 {
		return nil, ErrPlanIdentityMismatch
	}

	binding := plan.IdentityBinding{
		Kind:                      plan.IdentityBindingTechnical,
		PrincipalRef:              execIdentity.PrincipalRef,
		PrincipalRevision:         execIdentity.PrincipalRevision,
		CredentialBindingRef:      execIdentity.CredentialBindingRef,
		CredentialBindingRevision: execIdentity.CredentialBindingRevision,
		CredentialVersion:         execIdentity.CredentialVersion,
		ClusterID:                 execIdentity.ClusterID,
	}
	principal, err := p.identities.ResolvePlanIdentity(ctx, execIdentity.Owner, binding)
	if err != nil {
		return nil, fmt.Errorf("plan identity: verify current execution identity: %w", err)
	}
	if !principal.IsTechnical() || principal.ID != execIdentity.PrincipalRef {
		return nil, ErrPlanIdentityMismatch
	}

	builder := p.planBuilder
	if builder == nil {
		builder = k8s.PlanForPrincipalVersion
	}
	connPlan, err := builder(ctx, p.broker, principal, execIdentity.CredentialBindingRef,
		execIdentity.ClusterID, execIdentity.CredentialVersion)
	if err != nil {
		return nil, fmt.Errorf("plan identity: create Plan-bound connection plan: %w", err)
	}
	conn, err := p.mgr.ConnectionForPlan(connPlan)
	if err != nil {
		return nil, fmt.Errorf("plan identity: create Plan-bound Kubernetes connection: %w", err)
	}
	if conn == nil || conn.Client == nil {
		return nil, errors.New("plan identity: nil Plan-bound Kubernetes connection")
	}
	return conn, nil
}

var (
	_ PlanBoundK8sClientGetter       = (*ClientProvider)(nil)
	_ scale.PlanBoundK8sClientGetter = (*ClientProvider)(nil)
	_ PlanConnectionManager          = (*k8s.Manager)(nil)
)

func nilDependency(value any) bool {
	if value == nil {
		return true
	}
	v := reflect.ValueOf(value)
	switch v.Kind() {
	case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
		return v.IsNil()
	default:
		return false
	}
}
