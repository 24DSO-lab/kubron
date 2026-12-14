// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/target"
)

// webScaleGrantStub records every Kubron Grant evaluation. The Web resolver has no Kubernetes client
// in its dependencies, so a negative case can only fail before any mutation is reachable.
type webScaleGrantStub struct {
	mu       sync.Mutex
	decision authorization.GrantDecision
	err      error
	// onlyUID, when set, grants only a target with exactly this UID.
	onlyUID  string
	requests []authorization.GrantRequest
}

func (s *webScaleGrantStub) EvaluateKubronGrant(_ context.Context, req authorization.GrantRequest) (authorization.GrantDecision, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	if s.onlyUID != "" && req.Target.UID != s.onlyUID {
		return authorization.GrantDecision{}, nil
	}
	return s.decision, s.err
}

type webScaleOwnerStub struct{ owner target.ClusterOwner }

func (s webScaleOwnerStub) ResolveClusterOwner(context.Context, string) (target.ClusterOwner, error) {
	return s.owner, nil
}

type webScaleFixture struct {
	resolver  *WebTrustedPlanFactsResolver
	operation OperationPayload
	selector  string
	grants    *webScaleGrantStub
	mu        *sync.Mutex
	checked   *[]auth.Permission
	held      map[auth.Permission]bool
}

// newWebScaleFixture builds a Web resolver over an Organization-owned Cluster and a ServicePrincipal.
// Local permissions are served from `held`; every permission the resolver asks for is recorded.
func newWebScaleFixture(t *testing.T, held ...auth.Permission) *webScaleFixture {
	t.Helper()
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	principal := identity.PrincipalRef{Kind: identity.PrincipalService, ID: "svc-principal-1", OrgID: "org-1"}
	meta := credential.Meta{
		Key:  credential.Key{ClusterID: "cluster-1", Scope: credential.ScopePrincipal, Principal: principal, BindingID: "binding-1"},
		Kind: credential.KindStatic, Version: 7, UpdatedAt: now.Add(-time.Hour),
		KeyID: "master-key-1", EncFormat: credential.EncEnvelopeV1, LastAuditEventID: "audit-credential-1",
	}
	base := webFactsTechnicalIdentityFixture(t, principal, meta)

	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	adapter := CatalogAdapter{Catalog: catalog}
	rawInputs, err := json.Marshal(map[string]any{"expectedReplicas": 2, "replicas": 3})
	if err != nil {
		t.Fatal(err)
	}
	operation, _, err := adapter.NormalizeOperation(context.Background(),
		OperationRef{ID: "kubernetes.deployment.scale", Version: 1},
		[]ActionInput{{Action: ActionRef{ID: "kubernetes.deployment.scale", Version: 1}, CanonicalInputs: rawInputs}})
	if err != nil {
		t.Fatalf("scale inputs must normalize without Target Identity fields: %v", err)
	}

	org := target.OrganizationOwner("org-1")
	snapshot := target.TargetSnapshot{
		ID: "snapshot-1", GroupID: "group-1", GroupRevision: 2, Owner: org,
		RequestedBy: target.Actor{Kind: target.ActorUser, ID: "user-1"}, ResolvedAt: now,
		Coverage: []target.ClusterCoverage{{ClusterID: "cluster-1", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: "cluster-1", Owner: org}},
		Targets: []target.ResolvedTarget{{
			Identity: target.TargetIdentity{
				ClusterID: "cluster-1", Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
				Namespace: "default", Name: "web", UID: "uid-1",
			},
			ResourceVersion: "10",
		}},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("fixture snapshot invalid: %v", err)
	}

	fx := &webScaleFixture{
		operation: operation,
		selector:  base64.RawURLEncoding.EncodeToString([]byte("service\x00" + principal.ID)),
		grants: &webScaleGrantStub{decision: authorization.GrantDecision{
			Granted: true, PrincipalRevision: 1, GrantIDs: []string{"grant-1"}, GrantRevisions: []uint64{1},
		}},
		mu: &sync.Mutex{}, checked: &[]auth.Permission{}, held: map[auth.Permission]bool{},
	}
	for _, p := range held {
		fx.held[p] = true
	}
	deps := base.d
	deps.Fence = func(context.Context, string) (uint64, error) { return 5, nil }
	deps.Targets = desktopTargetStub{snapshot: snapshot, group: target.Group{
		ID: "group-1", Owner: org, State: target.GroupActive, Revision: 2,
	}}
	deps.Owners = webScaleOwnerStub{owner: target.ClusterOwner{OrgID: "org-1"}}
	deps.Grants = fx.grants
	deps.Autonomy = desktopAutonomyStub{}
	deps.CurrentUser = func() (*auth.UserInfo, error) { return &auth.UserInfo{ID: "user-1"}, nil }
	deps.AuthorizeCluster = func(p auth.Permission, _ string) error {
		fx.mu.Lock()
		defer fx.mu.Unlock()
		*fx.checked = append(*fx.checked, p)
		if !fx.held[p] {
			return errors.New("permission denied")
		}
		return nil
	}
	deps.Catalog = adapter
	deps.Clock = func() time.Time { return now }
	resolver, err := NewWebTrustedPlanFactsResolver(deps)
	if err != nil {
		t.Fatal(err)
	}
	fx.resolver = resolver
	return fx
}

func (fx *webScaleFixture) resolve(selector string) (TrustedPlanFacts, error) {
	return fx.resolver.ResolvePlanFacts(context.Background(),
		OwnerScope{Kind: OwnerOrganization, OrganizationID: "org-1"},
		ActorRef{Kind: string(identity.ActorUser), ID: "user-1"},
		TargetSelection{SnapshotRef: "snapshot-1", PrincipalRef: selector}, fx.operation)
}

func (fx *webScaleFixture) checkedPermissions() map[auth.Permission]bool {
	fx.mu.Lock()
	defer fx.mu.Unlock()
	out := map[auth.Permission]bool{}
	for _, p := range *fx.checked {
		out[p] = true
	}
	return out
}

func TestWebScalePlanAllowedByExistingOperateOnly(t *testing.T) {
	fx := newWebScaleFixture(t, auth.PermRead, auth.PermOperate)
	facts, err := fx.resolve(fx.selector)
	if err != nil {
		t.Fatalf("operate + read + Grant must yield Scale facts: %v", err)
	}
	if len(facts.Identities) != 1 || facts.Identities[0].Kind != IdentityBindingTechnical ||
		facts.Identities[0].CredentialVersion != 7 {
		t.Fatalf("Scale Plan must bind the Plan-bound technical identity: %+v", facts.Identities)
	}
	checked := fx.checkedPermissions()
	if !checked[auth.PermOperate] {
		t.Fatal("operate must be checked")
	}
	for _, forbidden := range []auth.Permission{auth.PermWrite, auth.PermClusterManage} {
		if checked[forbidden] {
			t.Fatalf("permission %q must not be consulted for Scale", forbidden)
		}
	}
	if len(fx.grants.requests) != 1 {
		t.Fatalf("exactly one technical Grant evaluation expected, got %d", len(fx.grants.requests))
	}
	req := fx.grants.requests[0]
	if req.OperationID != "kubernetes.deployment.scale" || req.ActionID != "kubernetes.deployment.scale" ||
		req.Target.Group != "apps" || req.Target.Resource != "deployments" || req.Target.UID != "uid-1" ||
		req.Target.Namespace != "default" || req.Target.Name != "web" {
		t.Fatalf("Grant must be evaluated for the exact Action and Snapshot target: %+v", req)
	}
}

func TestWebScalePlanDeniedWithoutOperate(t *testing.T) {
	// write and clusters.manage are held, operate is not: neither may substitute for it.
	fx := newWebScaleFixture(t, auth.PermRead, auth.PermWrite, auth.PermClusterManage)
	if _, err := fx.resolve(fx.selector); !errors.Is(err, ErrForbidden) {
		t.Fatalf("missing operate must forbid Scale Plan, got %v", err)
	}
	if len(fx.grants.requests) != 0 {
		t.Fatal("technical Grant must not be evaluated before local authorization succeeds")
	}
}

func TestWebScalePlanDoesNotRequireWriteOrClusterManage(t *testing.T) {
	fx := newWebScaleFixture(t, auth.PermRead, auth.PermOperate)
	if fx.held[auth.PermWrite] || fx.held[auth.PermClusterManage] {
		t.Fatal("fixture must not hold write or clusters.manage")
	}
	if _, err := fx.resolve(fx.selector); err != nil {
		t.Fatalf("operate alone (without write/clusters.manage) must suffice: %v", err)
	}
}

func TestWebScalePlanDeniedWithoutTechnicalGrant(t *testing.T) {
	cases := map[string]authorization.GrantDecision{
		"no grant":           {Granted: false, ReasonCode: "no_grant"},
		"stale principal":    {Granted: true, PrincipalRevision: 99, GrantIDs: []string{"g"}, GrantRevisions: []uint64{1}},
		"missing delegation": {Granted: true, PrincipalRevision: 1, GrantIDs: []string{"g"}, GrantRevisions: []uint64{1}, DelegationID: "d"},
		"revoked revision":   {Granted: true, PrincipalRevision: 1, GrantIDs: []string{"g"}, GrantRevisions: []uint64{0}},
	}
	for name, decision := range cases {
		t.Run(name, func(t *testing.T) {
			fx := newWebScaleFixture(t, auth.PermRead, auth.PermOperate)
			fx.grants.decision = decision
			if _, err := fx.resolve(fx.selector); !errors.Is(err, ErrForbidden) {
				t.Fatalf("Grant/Delegation denial must forbid the Plan, got %v", err)
			}
		})
	}
	t.Run("evaluator unavailable", func(t *testing.T) {
		fx := newWebScaleFixture(t, auth.PermRead, auth.PermOperate)
		fx.grants.err = errors.New("unavailable")
		if _, err := fx.resolve(fx.selector); !errors.Is(err, ErrForbidden) {
			t.Fatalf("evaluator failure must fail closed, got %v", err)
		}
	})
}

func TestWebScaleRequiresExplicitAssistedIntent(t *testing.T) {
	fx := newWebScaleFixture(t, auth.PermRead, auth.PermOperate)
	if _, err := fx.resolve(""); !errors.Is(err, ErrForbidden) {
		t.Fatalf("mutating Scale without explicit principal selector must be forbidden, got %v", err)
	}
	if len(fx.grants.requests) != 0 {
		t.Fatal("Grant must not be evaluated without Assisted intent")
	}
}

func TestWebScaleEligibilityIsNotGeneralMutating(t *testing.T) {
	// A mutating Action other than the exact Scale ref must not become eligible just because
	// a selector is present.
	fx := newWebScaleFixture(t, auth.PermRead, auth.PermOperate)
	fx.operation.Actions[0].Action = ActionRef{ID: "kubernetes.deployment.restart", Version: 1}
	if _, err := fx.resolve(fx.selector); err == nil {
		t.Fatal("non-Scale Action must not be eligible")
	}
}
