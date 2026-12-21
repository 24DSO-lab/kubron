// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"k8s.io/client-go/kubernetes"
)

type versionRecordingBroker struct {
	credential.Broker
	mu       sync.Mutex
	versions []uint64
}

func (b *versionRecordingBroker) Describe([]byte, string) (credential.Descriptor, error) {
	return credential.Descriptor{Kind: credential.KindOIDC}, nil
}

func (b *versionRecordingBroker) TokenAtVersion(_ context.Context, _ credential.Subject, _ credential.Descriptor, version uint64) (credential.Token, error) {
	b.mu.Lock()
	b.versions = append(b.versions, version)
	b.mu.Unlock()
	return credential.Token{Value: fmt.Sprintf("credential-version-%d", version)}, nil
}

func (b *versionRecordingBroker) requestedVersions() []uint64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]uint64(nil), b.versions...)
}

func TestConnectionForPlanIsolatesCredentialVersionsAndDropRemovesAllVersions(t *testing.T) {
	cluster := storedCluster(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	broker := &versionRecordingBroker{}
	plan12, err := PlanForPrincipalVersion(context.Background(), broker, principal, "binding-1", cluster, 12)
	if err != nil {
		t.Fatal(err)
	}
	plan13, err := PlanForPrincipalVersion(context.Background(), broker, principal, "binding-1", cluster, 13)
	if err != nil {
		t.Fatal(err)
	}
	if plan12.Key == plan13.Key {
		t.Fatal("credential versions share a pool key")
	}

	m := NewManager()
	var builds, closes atomic.Int32
	m.pool.closeFn = func(*ClusterConnection) { closes.Add(1) }
	m.build = func(p ConnPlan) (*ClusterConnection, error) {
		builds.Add(1)
		return &ClusterConnection{Name: p.ClusterID, key: p.Key, Client: &kubernetes.Clientset{}}, nil
	}
	conn12, err := m.ConnectionForPlan(plan12)
	if err != nil {
		t.Fatal(err)
	}
	conn13, err := m.ConnectionForPlan(plan13)
	if err != nil {
		t.Fatal(err)
	}
	if conn12 == conn13 || builds.Load() != 2 {
		t.Fatalf("credential versions shared a transport: conn12=%p conn13=%p builds=%d", conn12, conn13, builds.Load())
	}

	for _, tc := range []struct {
		plan    ConnPlan
		version uint64
	}{{plan12, 12}, {plan13, 13}} {
		var authorization string
		rt := brokerTransport(tc.plan)(rtFunc(func(req *http.Request) (*http.Response, error) {
			authorization = req.Header.Get("Authorization")
			return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
		}))
		req, _ := http.NewRequest(http.MethodGet, "https://203.0.113.10/api", nil)
		if _, err := rt.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("Bearer credential-version-%d", tc.version)
		if authorization != want {
			t.Fatalf("version %d sent %q, want %q", tc.version, authorization, want)
		}
	}
	versions := broker.requestedVersions()
	// Two Plan preflights plus one actual request through each version-specific transport.
	if len(versions) != 4 || versions[0] != 12 || versions[1] != 13 || versions[2] != 12 || versions[3] != 13 {
		t.Fatalf("TokenAtVersion calls = %v, want [12 13 12 13]", versions)
	}

	m.DropPrincipalConnection(cluster, principal, "binding-1")
	if m.pool.has(plan12.Key) || m.pool.has(plan13.Key) {
		t.Fatal("DropPrincipalConnection must remove every credential version")
	}
	if closes.Load() != 2 {
		t.Fatalf("DropPrincipalConnection closed %d connections, want 2", closes.Load())
	}
	fresh, err := m.ConnectionForPlan(plan12)
	if err != nil {
		t.Fatal(err)
	}
	if fresh == conn12 || builds.Load() != 3 {
		t.Fatal("connection was not rebuilt after principal cleanup")
	}
}

func TestConnectionForPlanRejectsMissingCredentialVersion(t *testing.T) {
	m := NewManager()
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "svc", OrgID: "org"}
	subject := credential.Subject{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: principal, BindingID: "binding"}
	p := ConnPlan{ClusterID: "cluster-1", Subject: subject, Key: principalPoolKey("cluster-1", principal, "binding", 0), principal: &principalPlan{}}
	if _, err := m.ConnectionForPlan(p); err == nil {
		t.Fatal("Plan-bound connection accepted missing CredentialVersion")
	}
	p.credentialVersion = 13
	p.Key = principalPoolKey("cluster-1", principal, "binding", 12)
	if _, err := m.ConnectionForPlan(p); err == nil {
		t.Fatal("Plan-bound connection accepted a pool key for another credential version")
	}
}

func TestConnectionForPlanConcurrentCredentialVersionsDoNotShareConnection(t *testing.T) {
	cluster := storedCluster(t)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	broker := &versionRecordingBroker{}
	plans := make([]ConnPlan, 2)
	var err error
	plans[0], err = PlanForPrincipalVersion(context.Background(), broker, principal, "binding-1", cluster, 12)
	if err != nil {
		t.Fatal(err)
	}
	plans[1], err = PlanForPrincipalVersion(context.Background(), broker, principal, "binding-1", cluster, 13)
	if err != nil {
		t.Fatal(err)
	}

	m := NewManager()
	var builds atomic.Int32
	m.build = func(p ConnPlan) (*ClusterConnection, error) {
		builds.Add(1)
		return &ClusterConnection{Name: p.ClusterID, key: p.Key, Client: &kubernetes.Clientset{}}, nil
	}
	var wg sync.WaitGroup
	results := make([]*ClusterConnection, 2)
	errs := make([]error, 2)
	for i := range plans {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			results[i], errs[i] = m.ConnectionForPlan(plans[i])
		}(i)
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if results[0] == nil || results[1] == nil || results[0] == results[1] || builds.Load() != 2 {
		t.Fatalf("parallel credential versions shared connection: %p %p builds=%d", results[0], results[1], builds.Load())
	}
}
