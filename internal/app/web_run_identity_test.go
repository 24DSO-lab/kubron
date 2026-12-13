// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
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


// TestWebRunRuntimeD3ProductionCompositionDispatchesTypedAdapterOnce proves that the Web
// Worker reloads a committed PostgreSQL Plan, re-resolves its technical identity and credential,
// performs the Plan-bound Kubernetes RBAC review, confirms Critical Audit intent, and dispatches
// the typed Scale Adapter exactly once. The test registry and connection manager are private
// test seams; production constructors and the production allowlist remain unchanged.
func TestWebRunRuntimeD3ProductionCompositionDispatchesTypedAdapterOnce(t *testing.T) {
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
	planActor := plan.ActorRef{Kind: string(identity.ActorUser), ID: user.ID}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	targetActor := target.Actor{Kind: target.ActorUser, ID: user.ID}

	if err := initiator.store.Clusters().Save(&k8s.ClusterMeta{ID: d3ClusterID, Environment: "test"}, nil); err != nil {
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
		Meta: credential.Meta{Key: credentialKey, Kind: credential.KindOIDC, LastAuditEventID: credentialEvent},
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
		Owners: []target.OwnerObservation{{ClusterID: d3ClusterID, Owner: target.OrganizationOwner(pg.OrgID())}},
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
		Actions: []authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}},
		Targets: authorization.TargetScope{OrgID: pg.OrgID(), ClusterIDs: []string{d3ClusterID}},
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
	draft, err := initiator.planService.CreateDraft(ctx, planActor, owner, "web-d3-plan-draft",
		plan.Payload{Operation: operation, Target: plan.TargetBinding{SnapshotRef: snapshot.ID},
			Identities: []plan.IdentityBinding{{Kind: plan.IdentityBindingTechnical, PrincipalRef: selector}}})
	if err != nil {
		t.Fatalf("create Web PostgreSQL Plan Draft: %v", err)
	}
	committed, err := initiator.planService.CommitDraft(ctx, planActor, owner, draft.ID, draft.Revision, "web-d3-plan-commit")
	if err != nil {
		t.Fatalf("commit Web PostgreSQL Plan: %v", err)
	}

	if _, err := root.auth.CreateUser("web-d3-reviewer", d3ReviewerTempPassword, auth.RoleAdmin); err != nil {
		t.Fatalf("create distinct Web Plan approver: %v", err)
	}
	approver := NewSessionView(root, "web-d3-reviewer")
	if _, err := approver.Login("web-d3-reviewer", d3ReviewerTempPassword); err != nil {
		t.Fatalf("login Web Plan approver: %v", err)
	}
	if err := approver.auth.ChangePassword(ctx, d3ReviewerTempPassword, d3ReviewerPassword); err != nil {
		t.Fatalf("complete Web approver first-login password change: %v", err)
	}
	t.Cleanup(func() { ReleaseView(approver) })
	if _, err := approver.AppendPlanApproval(PlanApprovalInput{
		PlanID: committed.ID, Decision: plan.DecisionApprove, IdempotencyKey: "web-d3-plan-approval",
	}); err != nil {
		t.Fatalf("append distinct Web human Plan approval: %v", err)
	}

	created, err := initiator.CreateRun(ctx, committed.ID, run.Digest(committed.Digest),
		run.IdempotencyKey("web-d3-run-create"), "web-d3-run-create")
	if err != nil {
		t.Fatalf("create Web Run from persisted Plan: %v", err)
	}
	if created.Run().State() != run.RunQueued || len(created.Steps()) != 1 {
		t.Fatalf("Web Run was not durably queued with one Step: state=%s steps=%d",
			created.Run().State(), len(created.Steps()))
	}

	brokerService := webRuntimeBroker(t, pg, identities)
	defer brokerService.Close()
	broker := &d3Broker{Service: brokerService}
	recorder := &d3RecordingAudit{CriticalRecorder: pg.CriticalRecorder()}
	server, client, kubeState := newD3KubeAPI(t, recorder.actionConfirmed.Load)
	defer server.Close()
	manager := &d3PlanManager{conn: &k8s.ClusterConnection{Name: d3ClusterID, Client: client}}
	trusted := planidentity.NewTrustedResolver(identities, broker)
	provider := planidentity.NewClientProvider(manager, broker, trusted)
	recordingProvider := &d3RecordingClientProvider{inner: provider}
	adapter := &d3CountingScaleAdapter{
		auditConfirmed: recorder.actionConfirmed.Load, clients: recordingProvider,
		ScaleAdapter: scale.NewScaleAdapter(recordingProvider, webWorkerSnapshots{pg: pg}),
	}
	registry, err := production.NewRegistry(production.Entry{
		Action: plan.ActionRef{ID: engine.KubernetesDeploymentScaleActionID, Version: engine.KubernetesDeploymentScaleActionVersion},
		Adapter: adapter,
	})
	if err != nil {
		t.Fatalf("create isolated Web Scale Adapter registry: %v", err)
	}
	reviewRecorder := &d3RecordingReviewer{auditConfirmed: recorder.actionConfirmed.Load}
	runtime, err := newWebPlanBoundRunRuntimeWithDependencies(pg, catalog, broker, identities,
		registry, manager, recorder, func(inner engineReviewer) engineReviewer {
			reviewRecorder.inner = inner
			return reviewRecorder
		}, RunRuntimeTuning{PollInterval: 20 * time.Millisecond})
	if err != nil {
		t.Fatalf("compose Web Plan-bound Run runtime: %v", err)
	}
	if production.Production().Len() != 0 {
		t.Fatal("Web integration test mutated the empty production execution allowlist")
	}
	if err := runtime.Start(ctx); err != nil {
		t.Fatalf("start Web Plan-bound Run runtime: %v", err)
	}
	runs, err := pg.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	deadline := time.NewTimer(20 * time.Second)
	defer deadline.Stop()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		current, err := runs.GetRun(ctx, committed.Owner, run.RunID(string(created.Run().ID())))
		if err != nil {
			t.Fatalf("read Web Run: %v", err)
		}
		if current.State() == run.RunSucceeded {
			break
		}
		select {
		case <-ticker.C:
		case <-deadline.C:
			_ = runtime.Stop(context.Background())
			t.Fatalf("timed out waiting for Web Run: state=%s adapter_preflights=%d dispatches=%d kube_updates=%d RBAC_checks=%d manager_plans=%+v",
				current.State(), adapter.preflights.Load(), adapter.dispatches.Load(),
				kubeState.updates.Load(), kubeState.rbacChecks.Load(), manager.snapshot())
		}
	}
	if err := runtime.Stop(context.Background()); err != nil {
		t.Fatalf("stop Web Run runtime: %v", err)
	}
	if got := adapter.preflights.Load(); got != 1 {
		t.Fatalf("Web ActionPreflight calls = %d, want one", got)
	}
	if got := adapter.dispatches.Load(); got != 1 {
		t.Fatalf("Web typed Scale Adapter dispatches = %d, want one", got)
	}
	if got := adapter.orderViolations.Load(); got != 0 {
		t.Fatalf("Web adapter ordering violations = %d", got)
	}
	if got := kubeState.updates.Load(); got != 1 {
		t.Fatalf("Web Kubernetes Scale updates = %d, want one", got)
	}
	if got := kubeState.unconfirmedDispatch.Load(); got != 0 {
		t.Fatalf("Web adapter dispatched before Critical Audit confirmation %d time(s)", got)
	}
	if got := kubeState.rbacChecks.Load(); got < 5 {
		t.Fatalf("Web Plan-bound RBAC reviewer performed %d checks, want at least five", got)
	}
	identityBinding := committed.Payload.Identities[0]
	reviews := reviewRecorder.snapshot()
	if len(reviews) < 2 {
		t.Fatalf("Web Security Gate did not revalidate Plan-bound RBAC at both boundaries: %d review(s)", len(reviews))
	}
	for _, review := range reviews {
		if !review.AllAllowed || len(review.Checks) != 5 {
			t.Fatalf("Web Plan-bound Reviewer did not approve the complete five-permission set: %+v", review)
		}
		if review.ClusterID != d3ClusterID || review.PrincipalRef != principal.Ref ||
			review.PrincipalRevision != identityBinding.PrincipalRevision ||
			review.CredentialBindingRef != binding.ID || review.CredentialBindingRevision != binding.Revision ||
			review.CredentialVersion != identityBinding.CredentialVersion {
			t.Fatalf("Web Reviewer used identity outside the committed Plan: %+v", review)
		}
	}
	identitiesUsed := recordingProvider.snapshot()
	if len(identitiesUsed) == 0 {
		t.Fatal("Web typed Adapter did not request a Plan-bound Kubernetes client")
	}
	planConnections := manager.snapshot()
	if len(planConnections) == 0 {
		t.Fatal("Web RBAC Reviewer and Adapter never requested a Plan-bound Kubernetes connection")
	}
	for _, connection := range planConnections {
		if connection.ClusterID != d3ClusterID || connection.Subject.Scope != credential.ScopePrincipal ||
			connection.Subject.Principal != principal.Ref || connection.Subject.BindingID != binding.ID ||
			!strings.HasSuffix(connection.Key, "\x00v\x001") {
			t.Fatalf("Web runtime used connection outside the committed Plan identity: %+v", connection)
		}
	}
	for _, used := range identitiesUsed {
		if used.ClusterID != d3ClusterID || used.PrincipalRef != principal.Ref ||
			used.PrincipalRevision != identityBinding.PrincipalRevision ||
			used.CredentialBindingRef != binding.ID || used.CredentialBindingRevision != binding.Revision ||
			used.CredentialVersion != identityBinding.CredentialVersion {
			t.Fatalf("Web typed Adapter used identity outside committed Plan: %+v", used)
		}
	}
	if committed.Payload.Provenance.Initiator.ID != user.ID ||
		committed.Payload.Identities[0].PrincipalRef == user.ID {
		t.Fatal("Web Plan did not preserve the human initiator separately from technical execution identity")
	}
	if current, err := runs.GetRun(ctx, committed.Owner, run.RunID(string(created.Run().ID()))); err != nil ||
		current.State() != run.RunSucceeded {
		t.Fatalf("Web Run final state = %v, %v; want succeeded", current.State(), err)
	}
}
