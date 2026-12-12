// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package k8s

import (
	"errors"
	"testing"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"k8s.io/client-go/kubernetes"
)

func TestConnectionForPlanUsesExactPlanAndIsolatesTechnicalPoolKeys(t *testing.T) {
	m := NewManager()
	var got []ConnPlan
	m.build = func(p ConnPlan) (*ClusterConnection, error) {
		got = append(got, p)
		return &ClusterConnection{Client: &kubernetes.Clientset{}}, nil
	}
	firstPrincipal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "one", OrgID: "org"}
	secondPrincipal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "two", OrgID: "org"}
	firstSubject := credential.Subject{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: firstPrincipal, BindingID: "binding-one"}
	secondSubject := credential.Subject{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: secondPrincipal, BindingID: "binding-two"}
	first := ConnPlan{ClusterID: "cluster-1", Subject: firstSubject, Key: principalPoolKey("cluster-1", firstPrincipal, "binding-one", 12), principal: &principalPlan{}, credentialVersion: 12}
	second := ConnPlan{ClusterID: "cluster-1", Subject: secondSubject, Key: principalPoolKey("cluster-1", secondPrincipal, "binding-two", 13), principal: &principalPlan{}, credentialVersion: 13}
	c1, err := m.ConnectionForPlan(first)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := m.ConnectionForPlan(second)
	if err != nil {
		t.Fatal(err)
	}
	c1Again, err := m.ConnectionForPlan(first)
	if err != nil {
		t.Fatal(err)
	}
	if c1 == c2 || c1 != c1Again || len(got) != 2 {
		t.Fatalf("pool isolation/reuse failed: c1=%p c2=%p again=%p builds=%d", c1, c2, c1Again, len(got))
	}
	if got[0].ClusterID != first.ClusterID || got[0].Key != first.Key || got[1].ClusterID != second.ClusterID || got[1].Key != second.Key {
		t.Fatalf("manager did not receive exact ConnPlan values: %+v", got)
	}
}

func TestConnectionForPlanRejectsMissingKeyAndProviderErrors(t *testing.T) {
	m := NewManager()
	if _, err := m.ConnectionForPlan(ConnPlan{ClusterID: "cluster-1"}); err == nil {
		t.Fatal("missing technical pool key accepted")
	}
	want := errors.New("connection build failed")
	m.build = func(ConnPlan) (*ClusterConnection, error) { return nil, want }
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "svc", OrgID: "org"}
	subject := credential.Subject{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: principal, BindingID: "binding"}
	p := ConnPlan{ClusterID: "cluster-1", Subject: subject, Key: principalPoolKey("cluster-1", principal, "binding", 1), principal: &principalPlan{}, credentialVersion: 1}
	if _, err := m.ConnectionForPlan(p); !errors.Is(err, want) {
		t.Fatalf("provider error was not propagated: %v", err)
	}
}

func TestConnectionForPlanRejectsInteractiveConnectionPlan(t *testing.T) {
	m := NewManager()
	interactive := ConnPlan{
		ClusterID: "cluster-1",
		Subject:   credential.Subject{ClusterID: "cluster-1", Scope: credential.ScopeUser, OwnerID: "user-1"},
		Key:       "cluster-1\x00u\x00user-1",
	}
	if _, err := m.ConnectionForPlan(interactive); err == nil {
		t.Fatal("interactive identity must not enter the Plan-bound connection path")
	}
}
