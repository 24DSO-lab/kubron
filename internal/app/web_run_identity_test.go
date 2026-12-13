// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
)

func webRuntimeBroker(t *testing.T, pgStore *pgstore.Store, identities *identity.Service) *credential.Service {
	t.Helper()
	raw := make([]byte, secretbox.KeySize)
	if _, err := rand.Read(raw); err != nil {
		t.Fatal(err)
	}
	keys, err := secretbox.ParseKeyring("k1:" + base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	// BuildBroker is the production constructor; the broker receives the exact process-owned
	// identity service and critical audit used by the Web Worker.
	broker, err := BuildBroker(BrokerOptions{
		Keyring: keys, Store: pgStore.Credentials(), Challenges: pgStore.Challenges(),
		Identities: identities, Audit: pgStore.CriticalRecorder(),
	})
	if err != nil {
		t.Fatal(err)
	}
	return broker
}

func TestNewWebPlanBoundRunRuntimeComposesProductionDependenciesAndKeepsScaleDisabled(t *testing.T) {
	pgStore := rrPostgres(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	identities, err := NewWebExecutionIdentityService(pgStore)
	if err != nil {
		t.Fatalf("NewWebExecutionIdentityService: %v", err)
	}
	broker := webRuntimeBroker(t, pgStore, identities)
	defer broker.Close()

	runtime, err := NewWebPlanBoundRunRuntime(pgStore, catalog, broker, identities, RunRuntimeTuning{})
	if err != nil {
		t.Fatalf("NewWebPlanBoundRunRuntime: %v", err)
	}
	if runtime.AllowedActions() != 0 || production.Production().Len() != 0 {
		t.Fatalf("Web production execution allowlist must remain empty: runtime=%d production=%d",
			runtime.AllowedActions(), production.Production().Len())
	}
	scale := plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1}
	if runtime.registry.Allowed(scale) {
		t.Fatal("Scale must remain absent from the Web production registry")
	}
	if err := runtime.Start(context.Background()); err != nil {
		t.Fatalf("start composed Web runtime: %v", err)
	}
	rrStop(t, runtime)
}

func TestNewWebPlanBoundRunRuntimeRejectsMissingTopLevelDependencies(t *testing.T) {
	pgStore := rrPostgres(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	identities, err := NewWebExecutionIdentityService(pgStore)
	if err != nil {
		t.Fatal(err)
	}
	broker := webRuntimeBroker(t, pgStore, identities)
	defer broker.Close()

	cases := map[string]struct {
		pg         *pgstore.Store
		catalog    *actioncatalog.Catalog
		broker     *credential.Service
		identities *identity.Service
	}{
		"PostgreSQL":                  {nil, catalog, broker, identities},
		"Action Catalog":              {pgStore, nil, broker, identities},
		"credential broker":           {pgStore, catalog, nil, identities},
		"Execution Identity Resolver": {pgStore, catalog, broker, nil},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			runtime, err := NewWebPlanBoundRunRuntime(tc.pg, tc.catalog, tc.broker, tc.identities, RunRuntimeTuning{})
			if err == nil || runtime != nil {
				t.Fatalf("constructor accepted missing %s: runtime=%v err=%v", name, runtime, err)
			}
		})
	}
}

func TestWebCredentialProvisioningAndRotationRemainUnavailableWithoutProvisioningAuthorizer(t *testing.T) {
	pgStore := rrPostgres(t)
	identities, err := NewWebExecutionIdentityService(pgStore)
	if err != nil {
		t.Fatal(err)
	}
	broker := webRuntimeBroker(t, pgStore, identities)
	defer broker.Close()

	// Web intentionally injects the read/execution identity resolver and critical audit only.
	// It does not inject ProvisioningAuthorizer, so the existing credential use cases must
	// reject setup, activation recovery and revocation at provisioningStore.
	subject := credential.Subject{}
	by := credential.ProvisioningContext{}
	if _, err := broker.BeginProvisioning(context.Background(), subject, by, credential.Descriptor{Kind: credential.KindOIDC}); !errors.Is(err, credential.ErrNotConfigured) {
		t.Fatalf("initial setup/rotation without provisioning authorization = %v, want ErrNotConfigured", err)
	}
	if err := broker.ActivateProvisionedBinding(context.Background(), subject, by); !errors.Is(err, credential.ErrNotConfigured) {
		t.Fatalf("technical credential activation without provisioning authorization = %v, want ErrNotConfigured", err)
	}
	if err := broker.RevokePrincipal(context.Background(), subject, by); !errors.Is(err, credential.ErrNotConfigured) {
		t.Fatalf("technical credential revocation without provisioning authorization = %v, want ErrNotConfigured", err)
	}
}

// TestNewWebPlanBoundRunRuntimeUsesOnlyTheTestRegistrySeam exercises the complete Web
// Plan-bound dependency composition with an isolated registry. Production constructors above
// continue to use production.Production(); the seam is package-private and test-only.
func TestNewWebPlanBoundRunRuntimeUsesOnlyTheTestRegistrySeam(t *testing.T) {
	pgStore := rrPostgres(t)
	catalog := rrCatalog(t)
	identities, err := NewWebExecutionIdentityService(pgStore)
	if err != nil {
		t.Fatal(err)
	}
	broker := webRuntimeBroker(t, pgStore, identities)
	defer broker.Close()

	adapter := &rrAdapter{}
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: adapter})
	if err != nil {
		t.Fatalf("create isolated test registry: %v", err)
	}
	runtime, err := newWebPlanBoundRunRuntime(pgStore, catalog, broker, identities, registry, RunRuntimeTuning{})
	if err != nil {
		t.Fatalf("compose Web Plan-bound runtime with test-only registry: %v", err)
	}
	if runtime.registry != registry || runtime.AllowedActions() != 1 || !runtime.registry.Allowed(rrAction) {
		t.Fatalf("Web runtime did not retain the isolated test registry: runtime=%p registry=%p allowed=%d",
			runtime.registry, registry, runtime.AllowedActions())
	}
	if production.Production().Len() != 0 {
		t.Fatal("test composition must not mutate the empty production registry")
	}
}

// TestWebRunRuntimeD3ScalePlanFailsClosedUntilWebParity pins the current Web boundary. The
// Web trusted-facts resolver does not yet carry the Desktop Scale carve-out, so a PostgreSQL
// Plan for the mutating Scale Action cannot be drafted even when a Grant, an Assisted autonomy
// Policy/Profile/Binding, a technical identity and a Target Snapshot all exist. The Plan is
// refused with plan.ErrForbidden and the production allowlist stays empty. The positive Web
// dispatch proof (Plan, approval, Run, typed Adapter dispatched once) is outstanding Web
// parity work; Desktop already has it.
func TestWebRunRuntimeD3ScalePlanFailsClosedUntilWebParity(t *testing.T) {
	ctx := context.Background()
	pg := rrPostgres(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	root := NewApp(nil)
	SetStore(root, store.FromPostgres(pg))
	SetPlanCatalog(root, catalog)
	root.initAuthWith(root.store)
	if root.authErr != nil {
		t.Fatalf("initialize Web PostgreSQL auth: %v", root.authErr)
	}
	if _, err := root.auth.Setup("web-d3-admin", d3AdminPassword); err != nil {
		t.Fatalf("setup Web integration administrator: %v", err)
	}
	root.initTarget()
	if root.targetErr != nil {
		t.Fatalf("initialize Web Target service: %v", root.targetErr)
	}
	root.initAutonomy()
	if root.autonomyErr != nil {
		t.Fatalf("initialize Web Autonomy service: %v", root.autonomyErr)
	}
	root.initPlan()
	initiator := NewSessionView(root, "web-d3-initiator")
	if _, err := initiator.Login("web-d3-admin", d3AdminPassword); err != nil {
		t.Fatalf("login Web Plan initiator: %v", err)
	}
	t.Cleanup(func() { ReleaseView(initiator) })

	user, err := initiator.auth.Current()
	if err != nil || user == nil {
		t.Fatalf("read Web Plan initiator: %v", err)
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: user.ID}
	targetActor := target.Actor{Kind: target.ActorUser, ID: user.ID}

	if err := initiator.store.Clusters().Save(&k8s.ClusterMeta{ID: d3ClusterID, Environment: "test", Mode: k8s.ModeInCluster, OrganizationOwned: true}, nil); err != nil {
		t.Fatalf("persist Web test cluster: %v", err)
	}
	owners := store.NewTargetOwnership(initiator.store)
	identities, err := identity.NewService(pg.IdentityBackend(), initiator.criticalAudit,
		webIdentityAdminAuthorizer{app: initiator}, webIdentityClusterOwner{owners: owners})
	if err != nil {
		t.Fatalf("compose Web identity service: %v", err)
	}
	principal, err := identities.Create(ctx, identity.CreateRequest{
		Actor: actor, Kind: identity.PrincipalService, OrgID: pg.OrgID(),
		DisplayName: "web-d3-service", MutationID: "web-d3-principal-create",
	})
	if err != nil {
		t.Fatalf("create Web technical principal: %v", err)
	}
	binding, err := identities.AssignBinding(ctx, identity.AssignBindingRequest{
		Actor: actor, Principal: principal.Ref, ClusterID: d3ClusterID, MutationID: "web-d3-binding-create",
	})
	if err != nil {
		t.Fatalf("assign Web technical identity binding: %v", err)
	}
	credentialEvent := "evt-web-d3-credential"
	if err := initiator.criticalAudit.AppendIntent(ctx, audit.CriticalIntent{
		EventID: credentialEvent, MutationID: "web-d3-credential-seed",
		RequestDigest: plan.Digest([]byte("web-d3-credential-seed")), ActorKind: string(identity.ActorUser),
		ActorID: user.ID, PrincipalKind: string(identity.PrincipalService), PrincipalID: principal.Ref.ID,
		OrgID: pg.OrgID(), ClusterID: d3ClusterID, Action: "credential.provision",
		ResourceType: "principal-credential", ResourceID: binding.ID, OccurredAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("append Web credential audit intent: %v", err)
	}
	if err := initiator.criticalAudit.AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: credentialEvent, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("append Web credential audit outcome: %v", err)
	}
	credentialKey := credential.Key{ClusterID: d3ClusterID, Scope: credential.ScopePrincipal,
		Principal: principal.Ref, BindingID: binding.ID}
	if _, err := pg.Credentials().Put(ctx, credential.Record{
		Meta:   credential.Meta{Key: credentialKey, Kind: credential.KindOIDC, LastAuditEventID: credentialEvent},
		Secret: []byte("web-d3-static-credential"),
	}, 0); err != nil {
		t.Fatalf("persist Web technical credential: %v", err)
	}
	binding, err = identities.ActivateBinding(ctx, identity.BindingTransitionRequest{
		Actor: actor, Principal: principal.Ref, ClusterID: d3ClusterID,
		ExpectedRevision: binding.Revision, MutationID: "web-d3-binding-activate",
	})
	if err != nil {
		t.Fatalf("activate Web technical identity binding: %v", err)
	}

	group, err := initiator.target.CreateGroup(ctx, targetActor, target.CreateGroupInput{
		Owner: target.OrganizationOwner(pg.OrgID()),
		Content: target.GroupContent{Name: "web-d3-target", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: d3ClusterID, Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: "production", Name: "api",
		}}}},
	})
	if err != nil {
		t.Fatalf("create Web Target Group: %v", err)
	}
	snapshot := target.TargetSnapshot{
		ID: "web-d3-snapshot", GroupID: group.ID, GroupRevision: group.Revision,
		Owner: target.OrganizationOwner(pg.OrgID()), RequestedBy: targetActor, ResolvedAt: time.Now().UTC(),
		Coverage: []target.ClusterCoverage{{ClusterID: d3ClusterID, Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: d3ClusterID, Owner: target.OrganizationOwner(pg.OrgID())}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{
			ClusterID: d3ClusterID, Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
			Namespace: "production", Name: "api", UID: "deployment-uid-d3",
		}, ResourceVersion: "41"}},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("validate Web Target Snapshot: %v", err)
	}
	if _, err := pg.TargetBackend().PublishSnapshot(ctx, snapshot); err != nil {
		t.Fatalf("persist Web Target Snapshot: %v", err)
	}

	autonomyActor := autonomy.Actor{Kind: autonomy.ActorUser, ID: user.ID}
	autonomyOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: pg.OrgID()}
	scope := autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: pg.OrgID(), ClusterID: d3ClusterID,
		Namespace: "production", ObjectUID: "deployment-uid-d3",
		ActionID: "kubernetes.deployment.scale", ActionVersion: 1, TargetGroupID: group.ID}
	assisted := autonomy.Constraints{ModeCeiling: autonomy.Assisted, MaxRisk: 100,
		RequireVerification: true, RequireRecovery: true, RequireAudit: true}
	if _, err := initiator.autonomy.CreatePolicy(ctx, autonomyActor, autonomyOwner,
		autonomy.PolicyInput{Scope: scope, Constraints: assisted}); err != nil {
		t.Fatalf("create Web Assisted autonomy policy: %v", err)
	}
	profile, err := initiator.autonomy.CreateProfile(ctx, autonomyActor, autonomyOwner,
		autonomy.ProfileInput{Constraints: assisted})
	if err != nil {
		t.Fatalf("create Web Assisted autonomy profile: %v", err)
	}
	if _, err := initiator.autonomy.CreateBinding(ctx, autonomyActor, autonomyOwner,
		autonomy.BindingInput{ProfileID: profile.ID, Scope: scope}); err != nil {
		t.Fatalf("bind Web Assisted autonomy profile: %v", err)
	}

	grantService, err := authorization.NewService(pg.AuthorizationBackend(), pg.AuthorizationBackend(),
		initiator.criticalAudit, webPlanTestGrantAdminAuthorizer{access: initiator.auth},
		webAuthorizationOwners{app: initiator, owners: owners}, webIdentityStateReader{identities: identities})
	if err != nil {
		t.Fatalf("compose Web technical Grant service: %v", err)
	}
	if _, err := grantService.CreateGrant(ctx, authorization.CreateGrantRequest{
		Actor: actor, Principal: principal.Ref,
		Actions:   []authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}},
		Targets:   authorization.TargetScope{OrgID: pg.OrgID(), ClusterIDs: []string{d3ClusterID}},
		ExpiresAt: time.Now().UTC().Add(time.Hour), MutationID: "web-d3-grant-create",
	}); err != nil {
		t.Fatalf("create Web action-specific technical Grant: %v", err)
	}

	operation, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(ctx,
		plan.OperationRef{ID: "kubernetes.deployment.scale", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "kubernetes.deployment.scale", Version: 1},
			CanonicalInputs: []byte(`{"expectedReplicas":2,"replicas":3}`)}})
	if err != nil {
		t.Fatalf("normalize Web Scale operation: %v", err)
	}
	selector := base64.RawURLEncoding.EncodeToString([]byte(string(principal.Ref.Kind) + "\x00" + principal.Ref.ID))
	draft, err := initiator.CreatePlanDraft(plan.Payload{Operation: operation, Target: plan.TargetBinding{SnapshotRef: snapshot.ID},
		Identities: []plan.IdentityBinding{{Kind: plan.IdentityBindingTechnical, PrincipalRef: selector}}})
	if !errors.Is(err, plan.ErrForbidden) {
		t.Fatalf("Web Scale Plan Draft = %+v, %v; want plan.ErrForbidden until Web Scale parity exists", draft, err)
	}
	if production.Production().Len() != 0 {
		t.Fatalf("Web fail-closed Plan check mutated the production allowlist: %d action(s)", production.Production().Len())
	}
}
