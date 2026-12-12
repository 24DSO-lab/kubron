// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package planidentity

import (
	"context"
	"encoding/base64"
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/plan"
	"k8s.io/client-go/kubernetes"
)

type trustedResolverFunc func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error)

func (f trustedResolverFunc) ResolvePlanIdentity(ctx context.Context, owner plan.OwnerScope, binding plan.IdentityBinding) (identity.PrincipalRef, error) {
	return f(ctx, owner, binding)
}

type planManagerSpy struct {
	calls int
	got   k8s.ConnPlan
	conn  *k8s.ClusterConnection
	err   error
}

func (m *planManagerSpy) ConnectionForPlan(p k8s.ConnPlan) (*k8s.ClusterConnection, error) {
	m.calls++
	m.got = p
	return m.conn, m.err
}

func validExecutionIdentity() ExecutionIdentity {
	return ExecutionIdentity{Owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}, ClusterID: "cluster-1", PrincipalRef: base64.RawURLEncoding.EncodeToString([]byte("service\\x00service-1")), PrincipalRevision: 4, CredentialBindingRef: "binding-1", CredentialBindingRevision: 7, CredentialVersion: 12}
}

func TestClientProviderUsesOnlyConnectionForPlan(t *testing.T) {
	id := validExecutionIdentity()
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	manager := &planManagerSpy{conn: &k8s.ClusterConnection{Client: &kubernetes.Clientset{}}}
	provider := &ClientProvider{mgr: manager, identities: trustedResolverFunc(func(_ context.Context, owner plan.OwnerScope, binding plan.IdentityBinding) (identity.PrincipalRef, error) {
		if owner != id.Owner || binding.PrincipalRef != id.PrincipalRef || binding.PrincipalRevision != id.PrincipalRevision ||
			binding.CredentialBindingRef != id.CredentialBindingRef || binding.CredentialBindingRevision != id.CredentialBindingRevision ||
			binding.CredentialVersion != id.CredentialVersion || binding.ClusterID != id.ClusterID {
			t.Fatal("resolver did not receive complete Plan identity")
		}
		return principal, nil
	})}
	provider.planBuilder = func(_ context.Context, _ credential.Broker, got identity.PrincipalRef, binding, cluster string, version uint64) (k8s.ConnPlan, error) {
		if got != principal || binding != id.CredentialBindingRef || cluster != id.ClusterID || version != id.CredentialVersion {
			t.Fatal("plan builder received wrong technical identity")
		}
		return k8s.ConnPlan{ClusterID: cluster, Key: "pool-key-for-binding-1"}, nil
	}
	client, err := provider.ClientForPlanIdentity(context.Background(), id)
	if err != nil {
		t.Fatalf("ClientForPlanIdentity: %v", err)
	}
	if client == nil || manager.calls != 1 || manager.got.Key != "pool-key-for-binding-1" {
		t.Fatalf("unexpected Plan connection: calls=%d key=%q", manager.calls, manager.got.Key)
	}
}

func TestClientProviderFailsClosedBeforeConnection(t *testing.T) {
	cases := map[string]struct {
		resolver TrustedIdentityResolver
		builder  PrincipalPlanBuilder
		want     error
	}{
		"missing resolver": {builder: func(context.Context, credential.Broker, identity.PrincipalRef, string, string, uint64) (k8s.ConnPlan, error) {
			return k8s.ConnPlan{}, nil
		}, want: ErrNoTrustedIdentityResolver},
		"identity mismatch": {resolver: trustedResolverFunc(func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error) {
			return identity.PrincipalRef{}, ErrIdentityMismatch
		}), builder: func(context.Context, credential.Broker, identity.PrincipalRef, string, string, uint64) (k8s.ConnPlan, error) {
			return k8s.ConnPlan{}, nil
		}, want: ErrIdentityMismatch},
		"plan error": {resolver: trustedResolverFunc(func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error) {
			return identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}, nil
		}), builder: func(context.Context, credential.Broker, identity.PrincipalRef, string, string, uint64) (k8s.ConnPlan, error) {
			return k8s.ConnPlan{}, errors.New("unavailable")
		}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			manager := &planManagerSpy{conn: &k8s.ClusterConnection{Client: &kubernetes.Clientset{}}}
			provider := &ClientProvider{mgr: manager, identities: tc.resolver, planBuilder: tc.builder}
			_, err := provider.ClientForPlanIdentity(context.Background(), validExecutionIdentity())
			if err == nil {
				t.Fatal("expected fail-closed error")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("unexpected fail-closed error: %v", err)
			}
			if manager.calls != 0 {
				t.Fatalf("connection created on failure: %d", manager.calls)
			}
		})
	}
}

func TestClientProviderPropagatesPlanConnectionFailure(t *testing.T) {
	id := validExecutionIdentity()
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	want := errors.New("plan connection failed")
	manager := &planManagerSpy{err: want}
	provider := &ClientProvider{mgr: manager, identities: trustedResolverFunc(func(context.Context, plan.OwnerScope, plan.IdentityBinding) (identity.PrincipalRef, error) {
		return principal, nil
	}), planBuilder: func(_ context.Context, _ credential.Broker, _ identity.PrincipalRef, _, _ string, _ uint64) (k8s.ConnPlan, error) {
		return k8s.ConnPlan{ClusterID: id.ClusterID, Key: "technical-key"}, nil
	}}
	if _, err := provider.ClientForPlanIdentity(context.Background(), id); !errors.Is(err, want) {
		t.Fatalf("connection failure must block execution: %v", err)
	}
	if manager.calls != 1 {
		t.Fatalf("expected exactly one Plan-bound connection attempt, got %d", manager.calls)
	}
}
