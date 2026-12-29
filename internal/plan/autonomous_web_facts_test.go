// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
)

type autonomousIdentityBackend struct {
	identity.Backend
	principal identity.PrincipalRef
	item      identity.Identity
	binding   identity.CredentialBinding
	noBinding bool
}

func (b *autonomousIdentityBackend) Get(_ context.Context, ref identity.PrincipalRef) (identity.Identity, error) {
	if ref != b.principal {
		return identity.Identity{}, identity.ErrNotFound
	}
	return b.item, nil
}
func (b *autonomousIdentityBackend) List(_ context.Context, owner identity.OwnerScope) ([]identity.Identity, error) {
	if owner != b.item.Owner {
		return nil, nil
	}
	return []identity.Identity{b.item}, nil
}
func (b *autonomousIdentityBackend) ListBindings(_ context.Context, principal identity.PrincipalRef) ([]identity.CredentialBinding, error) {
	if principal != b.principal || b.noBinding {
		return nil, nil
	}
	return []identity.CredentialBinding{b.binding}, nil
}
func (b *autonomousIdentityBackend) GetBinding(_ context.Context, principal identity.PrincipalRef, clusterID string) (identity.CredentialBinding, error) {
	if principal != b.principal || clusterID != b.binding.ClusterID || b.noBinding {
		return identity.CredentialBinding{}, identity.ErrNotFound
	}
	return b.binding, nil
}

type autonomousCredentialStore struct {
	credential.PrincipalStore
	metas []credential.Meta
}

func (s autonomousCredentialStore) ListPrincipal(_ context.Context, _ identity.PrincipalRef) ([]credential.Meta, error) {
	return append([]credential.Meta(nil), s.metas...), nil
}

type autonomousAuditRecorder struct{}

func (autonomousAuditRecorder) AppendIntent(context.Context, audit.CriticalIntent) error { return nil }
func (autonomousAuditRecorder) AppendOutcome(context.Context, audit.CriticalOutcome) error {
	return nil
}
func (autonomousAuditRecorder) ListPending(context.Context, string, int) ([]audit.CriticalIntent, error) {
	return nil, nil
}
func (autonomousAuditRecorder) GetOutcome(_ context.Context, _ string, eventID string) (audit.CriticalOutcome, error) {
	return audit.CriticalOutcome{EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: time.Now().UTC()}, nil
}

type autonomousIdentityAdminDeny struct{}

func (autonomousIdentityAdminDeny) AuthorizeIdentityAdmin(context.Context, identity.ActorRef, identity.AdminAction, identity.OwnerScope) error {
	return identity.ErrForbidden
}

type autonomousIdentityClusterOwner struct{}

func (autonomousIdentityClusterOwner) ResolveClusterOwner(_ context.Context, clusterID string) (identity.OwnerScope, error) {
	return identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: "org-1"}, nil
}

type autonomousGrantEvaluator struct {
	granted   bool
	principal identity.PrincipalRef
}

func TestBuiltinCatalogSeparatesManualAndAutonomousScaleApprovalContracts(t *testing.T) {
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	incident, err := catalog.ActionFacts(actioncatalog.Ref{ID: "incident.investigate", Version: 1},
		actioncatalog.Ref{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if incident.AutonomousApprovals != nil {
		t.Fatal("planning-only incident Action must not acquire an Autonomous execution contract")
	}
	scale, err := catalog.ActionFacts(actioncatalog.Ref{ID: "kubernetes.deployment.scale", Version: 1},
		actioncatalog.Ref{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if scale.Execution != actioncatalog.ExecutionMutating ||
		len(scale.RequiredLocalPermissions) != 1 || scale.RequiredLocalPermissions[0] != "operate" {
		t.Fatalf("Scale Action contract changed unexpectedly: %+v", scale)
	}
	if scale.Approvals == nil || scale.Approvals.Quorum != 1 ||
		!scale.Approvals.RequireApproverDistinctFromInitiator {
		t.Fatalf("manual Scale must retain its separate-human approval floor: %+v", scale.Approvals)
	}
	if scale.AutonomousApprovals == nil || scale.AutonomousApprovals.Quorum != 1 ||
		!scale.AutonomousApprovals.RequireApproverDistinctFromInitiator ||
		scale.AutonomousApprovals.RequireDistinctApprovers {
		t.Fatalf("Scale Autonomous contract must be explicitly cataloged and independently bounded: %+v", scale.AutonomousApprovals)
	}
}
func (e *autonomousGrantEvaluator) EvaluateKubronGrant(_ context.Context, req authorization.GrantRequest) (authorization.GrantDecision, error) {
	e.principal = req.Principal
	if !e.granted {
		return authorization.GrantDecision{Granted: false}, nil
	}
	return authorization.GrantDecision{Granted: true, PrincipalRevision: 7,
		GrantIDs: []string{"action-grant-1"}, GrantRevisions: []uint64{3}}, nil
}

func autonomousExecutionFixture(t *testing.T, grant bool, credentialMode string) (*AutonomousWebFactsResolver, identity.PrincipalRef, target.OwnerScope, *autonomousGrantEvaluator) {
	t.Helper()
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "source-service", OrgID: "org-1"}
	now := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	owner := identity.OwnerScope{Kind: identity.OwnerOrganization, OrgID: "org-1"}
	createdBy := identity.ActorRef{Kind: identity.ActorSystem, ID: "system"}
	item := identity.Identity{Ref: principal, Owner: owner, DisplayName: "Source", State: identity.IdentityActive,
		Revision: 7, CreatedBy: createdBy, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "identity-mutation", LastAuditEventID: "identity-audit"}
	binding := identity.CredentialBinding{ID: "source-binding", Principal: principal, ClusterID: "cluster-1",
		State: identity.BindingActive, Revision: 5, CreatedBy: createdBy, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "binding-mutation", LastAuditEventID: "binding-audit"}
	backend := &autonomousIdentityBackend{principal: principal, item: item, binding: binding}
	if credentialMode == "binding-missing" {
		backend.noBinding = true
	}
	if credentialMode == "binding-mismatch" {
		backend.binding.ID = "other-binding"
	}
	if credentialMode == "binding-other-principal" {
		backend.binding.Principal = identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor", OrgID: "org-1"}
	}
	if credentialMode == "identity-disabled" {
		backend.item.State = identity.IdentitySuspended
	}
	identities, err := identity.NewService(backend, autonomousAuditRecorder{}, autonomousIdentityAdminDeny{}, autonomousIdentityClusterOwner{})
	if err != nil {
		t.Fatal(err)
	}
	metas := []credential.Meta{{Key: credential.Key{ClusterID: "cluster-1", Scope: credential.ScopePrincipal,
		Principal: principal, BindingID: "source-binding"}, Kind: credential.KindStatic, Version: 2,
		UpdatedAt: now, KeyID: "key-1", EncFormat: credential.EncEnvelopeV1, LastAuditEventID: "credential-audit"}}
	switch credentialMode {
	case "missing":
		metas = nil
	case "mismatch":
		metas[0].BindingID = "other-binding"
	case "wrong-principal":
		metas[0].Key.Principal = identity.PrincipalRef{Kind: identity.PrincipalService, ID: "processor", OrgID: "org-1"}
	}
	evaluator := &autonomousGrantEvaluator{granted: grant}
	resolver := &AutonomousWebFactsResolver{d: AutonomousWebFactsDeps{
		Identities: identities, Credentials: autonomousCredentialStore{metas: metas},
		Outcomes: autonomousAuditRecorder{}, Grants: evaluator,
	}}
	return resolver, principal, target.OrganizationOwner("org-1"), evaluator
}

func TestAutonomousExecutionIdentityUsesSourcePrincipalGrantAndCredential(t *testing.T) {
	resolver, source, owner, evaluator := autonomousExecutionFixture(t, true, "valid")
	binding, gotPrincipal, revisions, grant, err := resolver.resolveSourceExecutionIdentity(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}, owner, "cluster-1", source,
		OperationRef{ID: "kubernetes.deployment.scale", Version: 1}, ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
		authorization.TargetRef{ClusterID: "cluster-1", Group: "apps", Version: "v1", Resource: "deployments",
			Namespace: "prod", Name: "api", UID: "uid-1"}, time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("resolve Source execution identity: %v", err)
	}
	if gotPrincipal != source || evaluator.principal != source || binding.PrincipalRevision != 7 ||
		binding.CredentialBindingRef != "source-binding" || binding.CredentialVersion != 2 || len(revisions) != 3 ||
		!grant.Granted || len(grant.GrantIDs) != 1 {
		t.Fatalf("execution identity did not bind exact Source principal, Grant and credential: binding=%+v principal=%+v revisions=%+v grant=%+v", binding, gotPrincipal, revisions, grant)
	}
}

func TestAutonomousExecutionIdentityFailsClosedOnActionGrantRevocation(t *testing.T) {
	resolver, source, owner, _ := autonomousExecutionFixture(t, false, "valid")
	_, _, _, _, err := resolver.resolveSourceExecutionIdentity(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}, owner, "cluster-1", source,
		OperationRef{ID: "kubernetes.deployment.scale", Version: 1}, ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
		authorization.TargetRef{ClusterID: "cluster-1", Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"}, time.Now().UTC())
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("missing/revoked Action Grant must fail closed, got %v", err)
	}
}

func TestAutonomousExecutionIdentityFailsClosedWithoutActiveIdentityAndExactCredentialBinding(t *testing.T) {
	for _, mode := range []string{"missing", "mismatch", "wrong-principal", "binding-missing", "binding-mismatch", "binding-other-principal", "identity-disabled"} {
		t.Run(mode, func(t *testing.T) {
			resolver, source, owner, _ := autonomousExecutionFixture(t, true, mode)
			_, _, _, _, err := resolver.resolveSourceExecutionIdentity(context.Background(),
				OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"}, owner, "cluster-1", source,
				OperationRef{ID: "kubernetes.deployment.scale", Version: 1}, ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
				authorization.TargetRef{ClusterID: "cluster-1", Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"}, time.Now().UTC())
			if !errors.Is(err, ErrForbidden) {
				t.Fatalf("invalid credential binding must fail closed, got %v", err)
			}
		})
	}
}

func TestAutonomousExecutionIdentityRejectsForeignOrganization(t *testing.T) {
	resolver, source, owner, _ := autonomousExecutionFixture(t, true, "valid")
	_, _, _, _, err := resolver.resolveSourceExecutionIdentity(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-2"}, owner, "cluster-1", source,
		OperationRef{ID: "kubernetes.deployment.scale", Version: 1}, ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
		authorization.TargetRef{ClusterID: "cluster-1", Group: "apps", Version: "v1", Resource: "deployments", Namespace: "prod", Name: "api", UID: "uid-1"}, time.Now().UTC())
	if !errors.Is(err, ErrForbidden) {
		t.Fatalf("foreign Organization must fail closed, got %v", err)
	}
}

func TestAutonomousFenceDomainValidation(t *testing.T) {
	for _, tc := range []struct {
		input string
		want  string
		ok    bool
	}{
		{input: "", want: "organization", ok: true},
		{input: "organization", want: "organization", ok: true},
		{input: "local", want: "local", ok: true},
		{input: "unknown", ok: false},
	} {
		got, err := normalizeAutonomousFenceDomain(tc.input)
		if (err == nil) != tc.ok || got != tc.want {
			t.Fatalf("normalizeAutonomousFenceDomain(%q) = %q, %v; want %q, ok=%v", tc.input, got, err, tc.want, tc.ok)
		}
	}
}

func TestActionFactsForIDsCannotMutateTrustedAutonomousApprovalContract(t *testing.T) {
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	facts, err := catalog.ActionFactsForIDs("kubernetes.deployment.scale", "kubernetes.deployment.scale")
	if err != nil {
		t.Fatal(err)
	}
	if facts.AutonomousApprovals == nil {
		t.Fatal("Scale Action must expose its explicit Autonomous approval contract")
	}
	facts.AutonomousApprovals.Quorum = 99
	fresh, err := catalog.ActionFacts(actioncatalog.Ref{ID: "kubernetes.deployment.scale", Version: 1},
		actioncatalog.Ref{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if fresh.AutonomousApprovals == nil || fresh.AutonomousApprovals.Quorum != 1 {
		t.Fatalf("caller mutated the trusted catalog's Autonomous approval floor: %+v", fresh.AutonomousApprovals)
	}
	if fresh.Approvals == nil || fresh.Approvals.Quorum != 1 {
		t.Fatalf("caller mutation changed the ordinary manual approval floor: %+v", fresh.Approvals)
	}
}
