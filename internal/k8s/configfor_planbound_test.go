// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
)

type planVersionBroker struct {
	credential.Broker
	version uint64
	calls   atomic.Int32
}

func (b *planVersionBroker) Describe([]byte, string) (credential.Descriptor, error) {
	return credential.Descriptor{Kind: credential.KindOIDC}, nil
}
func (b *planVersionBroker) TokenAtVersion(_ context.Context, _ credential.Subject, _ credential.Descriptor, version uint64) (credential.Token, error) {
	b.calls.Add(1)
	if version != b.version {
		return credential.Token{}, credential.ErrVersionConflict
	}
	return credential.Token{Value: "pinned"}, nil
}

func TestPlanForPrincipalVersionPinsCredentialAndPoolIdentity(t *testing.T) {
	cluster := storedCluster(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	broker := &planVersionBroker{version: 17}
	p, err := PlanForPrincipalVersion(context.Background(), broker, principal, "binding-1", cluster, 17)
	if err != nil {
		t.Fatalf("PlanForPrincipalVersion: %v", err)
	}
	want := credential.Subject{ClusterID: cluster, Scope: credential.ScopePrincipal, Principal: principal, BindingID: "binding-1"}
	if p.Subject != want || p.Key != principalPoolKey(cluster, principal, "binding-1", 17) || p.principal == nil || p.credentialVersion != 17 {
		t.Fatalf("wrong technical plan: %+v", p)
	}
	if broker.calls.Load() != 1 {
		t.Fatalf("preflight calls=%d", broker.calls.Load())
	}
	if _, err := p.token(context.Background()); err != nil {
		t.Fatalf("pinned transport token: %v", err)
	}
	if broker.calls.Load() != 2 {
		t.Fatalf("transport did not enforce pinned version: calls=%d", broker.calls.Load())
	}
}

func TestPlanForPrincipalVersionRejectsUnsupportedOrMismatchedBroker(t *testing.T) {
	cluster := storedCluster(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	if _, err := PlanForPrincipalVersion(context.Background(), unversionedPlanBroker{}, principal, "binding-1", cluster, 17); !errors.Is(err, ErrPrincipalPlan) {
		t.Fatalf("unversioned broker accepted: %v", err)
	}
	broker := &planVersionBroker{version: 16}
	if _, err := PlanForPrincipalVersion(context.Background(), broker, principal, "binding-1", cluster, 17); !errors.Is(err, ErrPrincipalPlan) {
		t.Fatalf("mismatched version accepted: %v", err)
	}
}

type unversionedPlanBroker struct{ credential.Broker }

func (unversionedPlanBroker) Describe([]byte, string) (credential.Descriptor, error) {
	return credential.Descriptor{Kind: credential.KindOIDC}, nil
}
