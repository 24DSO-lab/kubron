// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/target"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

type autonomousIdentityReaderStub struct {
	current    identity.Identity
	binding    identity.CredentialBinding
	resolveErr error
	bindErr    error
}

func (r autonomousIdentityReaderStub) Resolve(_ context.Context, principal identity.PrincipalRef) (identity.Identity, error) {
	if r.resolveErr != nil {
		return identity.Identity{}, r.resolveErr
	}
	if principal != r.current.Ref {
		return identity.Identity{}, identity.ErrNotFound
	}
	return r.current, nil
}

func (r autonomousIdentityReaderStub) ResolveBinding(_ context.Context, principal identity.PrincipalRef, clusterID string) (identity.CredentialBinding, error) {
	if r.bindErr != nil {
		return identity.CredentialBinding{}, r.bindErr
	}
	if principal != r.binding.Principal || clusterID != r.binding.ClusterID {
		return identity.CredentialBinding{}, identity.ErrNotFound
	}
	return r.binding, nil
}

type autonomousCredentialReaderStub struct {
	metas []credential.Meta
	err   error
}

func (r autonomousCredentialReaderStub) ListPrincipalForCluster(context.Context, identity.PrincipalRef, string, string) ([]credential.Meta, error) {
	return r.metas, r.err
}

type autonomousConnectionManagerStub struct {
	connection *k8s.ClusterConnection
	plan       k8s.ConnPlan
	err        error
}

func (m *autonomousConnectionManagerStub) ConnectionForPlan(p k8s.ConnPlan) (*k8s.ClusterConnection, error) {
	m.plan = p
	return m.connection, m.err
}

func autonomousPrincipalReaderFixture(t *testing.T, object *unstructured.Unstructured) (*PlanBoundPrincipalTargetReader, *autonomousConnectionManagerStub, identity.PrincipalRef) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "service-1", OrgID: "org-1"}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "user-1"}
	current := identity.Identity{
		Ref: principal, Owner: identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: "org-1"},
		DisplayName: "source", State: identity.IdentityActive, Revision: 1, CreatedBy: actor,
		CreatedAt: now.Add(-time.Hour), UpdatedAt: now, LastMutationID: "identity-mutation", LastAuditEventID: "identity-audit",
	}
	binding := identity.CredentialBinding{
		ID: "binding-1", Principal: principal, ClusterID: "cluster-1", State: identity.BindingActive, Revision: 1,
		CreatedBy: actor, CreatedAt: now.Add(-time.Hour), UpdatedAt: now,
		LastMutationID: "binding-mutation", LastAuditEventID: "binding-audit",
	}
	meta := credential.Meta{
		Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: principal, BindingID: binding.ID},
		Kind: credential.KindOIDC, Version: 7, KeyID: "master-key", EncFormat: credential.EncEnvelopeV1,
		LastAuditEventID: "credential-audit", UpdatedAt: now,
	}
	scheme := runtime.NewScheme()
	var client dynamic.Interface
	if object == nil {
		client = dynamicfake.NewSimpleDynamicClient(scheme)
	} else {
		client = dynamicfake.NewSimpleDynamicClient(scheme, object)
	}
	manager := &autonomousConnectionManagerStub{connection: &k8s.ClusterConnection{DynamicClient: client}}
	planBuilder := func(_ context.Context, _ credential.Broker, got identity.PrincipalRef, bindingID, clusterID string, version uint64) (k8s.ConnPlan, error) {
		if got != principal || bindingID != binding.ID || clusterID != "cluster-1" || version != 7 {
			return k8s.ConnPlan{}, errors.New("unexpected technical identity tuple")
		}
		return k8s.ConnPlan{ClusterID: clusterID, Subject: credential.Subject{
			ClusterID: clusterID, Scope: credential.ScopePrincipal, Principal: got, BindingID: bindingID,
		}}, nil
	}
	reader, err := NewPlanBoundPrincipalTargetReader(PlanBoundPrincipalTargetReaderDeps{
		Identities:  autonomousIdentityReaderStub{current: current, binding: binding},
		Credentials: autonomousCredentialReaderStub{metas: []credential.Meta{meta}},
		Broker:      &credential.Service{}, Connections: manager, BuildPlan: planBuilder, Timeout: 2 * time.Second,
	})
	if err != nil {
		t.Fatal(err)
	}
	return reader, manager, principal
}

func autonomousDeploymentObject(uid string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{"name": "workload", "namespace": "default", "uid": uid, "resourceVersion": "42"},
	}}
}

func TestPlanBoundPrincipalTargetReaderUsesExactVersionAndFreshGet(t *testing.T) {
	reader, manager, principal := autonomousPrincipalReaderFixture(t, autonomousDeploymentObject("uid-1"))
	expected := target.TargetIdentity{
		ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
		Namespace: "default", Name: "workload", UID: "uid-1",
	}
	got, err := reader.GetObjectForPrincipal(context.Background(), principal, "identity-audit", expected)
	if err != nil {
		t.Fatalf("fresh Plan-bound GET: %v", err)
	}
	if got.Group != expected.Group || got.Version != expected.Version || got.Kind != expected.Kind ||
		got.Resource != expected.Resource || got.Namespace != expected.Namespace || got.Name != expected.Name ||
		got.UID != expected.UID || got.ResourceVersion != "42" {
		t.Fatalf("observed identity = %+v", got)
	}
	if manager.plan.ClusterID != expected.ClusterID || manager.plan.Subject.BindingID != "binding-1" {
		t.Fatalf("connection did not use the exact principal binding: %+v", manager.plan)
	}
}

func TestPlanBoundPrincipalTargetReaderRejectsDeletedAndRecreatedObjects(t *testing.T) {
	expected := target.TargetIdentity{
		ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
		Namespace: "default", Name: "workload", UID: "uid-1",
	}
	t.Run("deleted", func(t *testing.T) {
		reader, _, principal := autonomousPrincipalReaderFixture(t, nil)
		if _, err := reader.GetObjectForPrincipal(context.Background(), principal, "identity-audit", expected); !errors.Is(err, target.ErrNotFound) {
			t.Fatalf("deleted object error = %v, want ErrNotFound", err)
		}
	})
	t.Run("recreated with same name", func(t *testing.T) {
		reader, _, principal := autonomousPrincipalReaderFixture(t, autonomousDeploymentObject("uid-recreated"))
		if _, err := reader.GetObjectForPrincipal(context.Background(), principal, "identity-audit", expected); !errors.Is(err, target.ErrConflict) {
			t.Fatalf("UID mismatch error = %v, want ErrConflict", err)
		}
	})
}

func TestPlanBoundPrincipalTargetReaderFailsClosedOnIdentityAndCredentialFailures(t *testing.T) {
	reader, _, principal := autonomousPrincipalReaderFixture(t, autonomousDeploymentObject("uid-1"))
	expected := target.TargetIdentity{
		ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
		Namespace: "default", Name: "workload", UID: "uid-1",
	}
	base := reader
	reader = &PlanBoundPrincipalTargetReader{
		identities:  autonomousIdentityReaderStub{resolveErr: identity.ErrUnavailable},
		credentials: base.credentials, broker: base.broker, connections: base.connections,
		buildPlan: base.buildPlan, timeout: base.timeout,
	}
	if _, err := reader.GetObjectForPrincipal(context.Background(), principal, "identity-audit", expected); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("identity store outage error = %v, want ErrUnavailable", err)
	}
	reader = base
	reader.credentials = autonomousCredentialReaderStub{err: credential.ErrAuditUnavailable}
	if _, err := reader.GetObjectForPrincipal(context.Background(), principal, "identity-audit", expected); !errors.Is(err, target.ErrUnavailable) {
		t.Fatalf("credential audit outage error = %v, want ErrUnavailable", err)
	}
}

func TestPlanBoundPrincipalTargetReaderRejectsPrincipalRevisionAfterReceipt(t *testing.T) {
	reader, _, principal := autonomousPrincipalReaderFixture(t, autonomousDeploymentObject("uid-1"))
	expected := target.TargetIdentity{
		ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
		Namespace: "default", Name: "workload", UID: "uid-1",
	}
	if _, err := reader.GetObjectForPrincipal(context.Background(), principal, "stale-principal-audit", expected); !errors.Is(err, target.ErrForbidden) {
		t.Fatalf("stale principal audit error = %v, want ErrForbidden", err)
	}
}
