// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
)

type autonomousPermissionFixtureAuthorizer struct{}

func (autonomousPermissionFixtureAuthorizer) AuthorizeTriggerSourceMutation(context.Context, identity.ActorRef, string, string) error {
	return nil
}

type autonomousPermissionConnections struct {
	connection *k8s.ClusterConnection
	calls      atomic.Int32
}

type autonomousPermissionFixture struct {
	pg                 *pgstore.Store
	keys               *secretbox.Keyring
	dsn                string
	owner              plan.OwnerScope
	catalog            *actioncatalog.Catalog
	processing         trigger.ProcessingContext
	processor          *phase6handoff.Processor
	plans              *plan.AutonomousService
	runs               *run.AutonomousRunService
	boundary           run.AtomicDispatchBoundaryRepository
	runRepo            *pgstore.RunRepository
	connections        *autonomousPermissionConnections
	targets            *AutonomousTargetResolver
	processorPrincipal identity.Identity
	source             trigger.Source
	triggerID          string
	localPermission    authorization.LocalPermissionGrant
}

type autonomousPermissionAdmin struct{}

func (autonomousPermissionAdmin) AuthorizeGrantAdmin(context.Context, identity.ActorRef, identity.PrincipalRef, authorization.AdminAction) error {
	return nil
}
func (autonomousPermissionAdmin) AuthorizeDelegationAdmin(context.Context, identity.ActorRef, string, authorization.AdminAction) error {
	return nil
}
func (autonomousPermissionAdmin) AuthorizeLocalPermissionGrant(context.Context, identity.ActorRef, identity.PrincipalRef, string, string, authorization.LocalPermissionAdminAction, identity.ActorRef) error {
	return nil
}

type autonomousPermissionIdentityState struct{ identities *identity.Service }

func (r autonomousPermissionIdentityState) GetPrincipalState(ctx context.Context, principal identity.PrincipalRef) (identity.IdentityState, error) {
	value, err := r.identities.Resolve(ctx, principal)
	return value.State, err
}
func (r autonomousPermissionIdentityState) GetPrincipalRevision(ctx context.Context, principal identity.PrincipalRef) (uint64, error) {
	value, err := r.identities.Resolve(ctx, principal)
	return value.Revision, err
}
func (r autonomousPermissionIdentityState) GetPrincipalOwner(ctx context.Context, principal identity.PrincipalRef) (identity.OwnerScope, error) {
	value, err := r.identities.Resolve(ctx, principal)
	return value.Owner, err
}

type autonomousPermissionOwners struct{ owners target.OwnershipResolver }

func (r autonomousPermissionOwners) ResolveTargetFacts(ctx context.Context, ref authorization.TargetRef) (authorization.TargetFacts, error) {
	owner, err := r.owners.ResolveClusterOwner(ctx, ref.ClusterID)
	if err != nil {
		return authorization.TargetFacts{}, authorization.ErrNotFound
	}
	scope, err := owner.Scope()
	if err != nil {
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	facts := authorization.TargetFacts{OrgID: owner.OrgID}
	switch scope.Kind {
	case target.OwnerOrganization:
		facts.OwnerKind = identity.OwnerOrganization
	case target.OwnerTeam:
		facts.OwnerKind, facts.TeamID = identity.OwnerTeam, owner.TeamID
	default:
		return authorization.TargetFacts{}, authorization.ErrUnavailable
	}
	return facts, nil
}

type autonomousPermissionApprovalAccess struct{}

func (autonomousPermissionApprovalAccess) ResolveOwnerAndAuthorizePlan(_ context.Context, _ plan.ActorRef, requested plan.OwnerScope, _ string) (plan.OwnerScope, error) {
	return requested, nil
}

type autonomousPermissionUnusedFacts struct{}

func (autonomousPermissionUnusedFacts) ResolvePlanFacts(context.Context, plan.OwnerScope, plan.ActorRef, plan.TargetSelection, plan.OperationPayload) (plan.TrustedPlanFacts, error) {
	return plan.TrustedPlanFacts{}, plan.ErrUnavailable
}

func (m *autonomousPermissionConnections) ConnectionForPlan(k8s.ConnPlan) (*k8s.ClusterConnection, error) {
	m.calls.Add(1)
	return m.connection, nil
}

func recordAutonomousPermissionOutcome(t *testing.T, pg *pgstore.Store, eventID, mutationID, action, resourceType, resourceID string, revision uint64) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := pg.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
		EventID: eventID, MutationID: mutationID, RequestDigest: plan.Digest([]byte(eventID)),
		ActorKind: string(identity.ActorUser), ActorID: "lane-g-admin", OrgID: pg.OrgID(),
		Action: action, ResourceType: resourceType, ResourceID: resourceID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("append %s audit intent: %v", action, err)
	}
	if err := pg.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: revision, CompletedAt: now,
	}); err != nil {
		t.Fatalf("append %s audit outcome: %v", action, err)
	}
}

func createAutonomousPermissionIdentity(t *testing.T, pg *pgstore.Store, id string) identity.Identity {
	t.Helper()
	ctx := context.Background()
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "lane-g-admin"}
	ref := identity.PrincipalRef{Kind: identity.PrincipalService, ID: id, OrgID: pg.OrgID()}
	owner, err := ref.Owner()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	const eventID = "audit-identity-"
	event := eventID + id
	mutation := "mutation-identity-" + id
	if err := pg.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
		EventID: event, MutationID: mutation, RequestDigest: plan.Digest([]byte(event)),
		ActorKind: string(actor.Kind), ActorID: actor.ID, OrgID: pg.OrgID(), Action: "identity.create",
		ResourceType: "identity", ResourceID: id, OccurredAt: now,
	}); err != nil {
		t.Fatalf("append identity intent: %v", err)
	}
	created, err := pg.IdentityBackend().Create(ctx, identity.Identity{
		Ref: ref, Owner: owner, DisplayName: id, State: identity.IdentityActive, CreatedBy: actor,
		CreatedAt: now, UpdatedAt: now, LastMutationID: mutation, LastAuditEventID: event,
	})
	if err != nil {
		t.Fatalf("create ServicePrincipal %s: %v", id, err)
	}
	if err := pg.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: event, Result: audit.CriticalSucceeded, ResourceRevision: created.Revision, CompletedAt: now,
	}); err != nil {
		t.Fatalf("append identity outcome: %v", err)
	}
	return created
}

func createAutonomousPermissionGrant(t *testing.T, pg *pgstore.Store, principal identity.Identity, actions []authorization.OperationAction,
	object authorization.ObjectRef, suffix string) {
	t.Helper()
	ctx := context.Background()
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: "lane-g-admin"}
	now := time.Now().UTC().Truncate(time.Microsecond)
	eventID, mutationID := "audit-grant-"+suffix, "mutation-grant-"+suffix
	grantID := "grant-" + suffix
	if err := pg.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
		EventID: eventID, MutationID: mutationID, RequestDigest: plan.Digest([]byte(eventID)),
		ActorKind: string(actor.Kind), ActorID: actor.ID, OrgID: pg.OrgID(), Action: "authorization.grant.create",
		ResourceType: "authorization-grant", ResourceID: grantID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("append Grant intent %s: %v", suffix, err)
	}
	created, err := pg.AuthorizationBackend().CreateGrant(ctx, authorization.Grant{
		ID: grantID, Principal: principal.Ref, PrincipalRevision: principal.Revision,
		Actions: actions, Targets: authorization.TargetScope{OrgID: pg.OrgID(), Objects: []authorization.ObjectRef{object}},
		State: authorization.GrantActive, ExpiresAt: now.Add(time.Hour), CreatedBy: actor,
		LastMutationID: mutationID, LastAuditEventID: eventID,
	})
	if err != nil {
		t.Fatalf("create real PostgreSQL Grant %s: %v", suffix, err)
	}
	if err := pg.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: created.Revision, CompletedAt: now,
	}); err != nil {
		t.Fatalf("append Grant outcome %s: %v", suffix, err)
	}
}

func newAutonomousPermissionFixture(t *testing.T, localPermissionTTL time.Duration, receiptLease ...time.Duration) *autonomousPermissionFixture {
	pg, keys, dsn := autonomousCompositionPostgresWithDSN(t)
	ctx := context.Background()
	const clusterID = "lane-g-permission-cluster"
	const sourceID = "lane-g-source"
	const processorID = "lane-g-processor"
	const triggerID = "lane-g-trigger"
	const snapshotID = "lane-g-snapshot"
	const bindingID = "lane-g-source-binding"
	const targetUID = "lane-g-deployment-uid"
	const objectName = "lane-g-deployment"
	now := time.Now().UTC().Truncate(time.Microsecond)
	admin := identity.ActorRef{Kind: identity.ActorUser, ID: "lane-g-admin"}

	sourcePrincipal := createAutonomousPermissionIdentity(t, pg, sourceID)
	processorPrincipal := createAutonomousPermissionIdentity(t, pg, processorID)
	if err := pg.Clusters().Save(&pgstore.Cluster{
		ID: clusterID, DisplayName: "Lane G permission test", Environment: "test", Mode: "in-cluster", OrganizationOwned: true,
	}, nil); err != nil {
		t.Fatalf("persist Organization-owned cluster: %v", err)
	}

	pendingBinding, err := pg.IdentityBackend().PutBinding(ctx, identity.CredentialBinding{
		ID: bindingID, Principal: sourcePrincipal.Ref, ClusterID: clusterID, State: identity.BindingPending,
		CreatedBy: admin, CreatedAt: now, UpdatedAt: now,
		LastMutationID: "mutation-binding-create", LastAuditEventID: "audit-binding-create",
	}, 0, "mutation-binding-create", "audit-binding-create")
	if err != nil {
		t.Fatalf("create Source credential binding: %v", err)
	}
	activationEvent := "audit-binding-activate"
	activationMutation := "mutation-binding-activate"
	if err := pg.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
		EventID: activationEvent, MutationID: activationMutation, RequestDigest: plan.Digest([]byte(activationEvent)),
		ActorKind: string(admin.Kind), ActorID: admin.ID, OrgID: pg.OrgID(), PrincipalKind: string(sourcePrincipal.Ref.Kind),
		PrincipalID: sourcePrincipal.Ref.ID, ClusterID: clusterID, Action: "identity.binding.activate",
		ResourceType: "credential-binding", ResourceID: bindingID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("append binding activation intent: %v", err)
	}
	activeBinding, err := pg.IdentityBackend().ActivateBinding(ctx, bindingID, pendingBinding.Revision, activationMutation, activationEvent)
	if err != nil {
		t.Fatalf("activate Source credential binding: %v", err)
	}
	if err := pg.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: activationEvent, Result: audit.CriticalSucceeded, ResourceRevision: activeBinding.Revision, CompletedAt: now,
	}); err != nil {
		t.Fatalf("append binding activation outcome: %v", err)
	}
	credentialEvent := "audit-source-credential"
	recordAutonomousPermissionOutcome(t, pg, credentialEvent, "mutation-source-credential", "credential.put", "credential", bindingID, 1)
	if _, err := pg.Credentials().Put(ctx, credential.Record{
		Meta: credential.Meta{Key: credential.Key{ClusterID: clusterID, Scope: credential.ScopePrincipal,
			Principal: sourcePrincipal.Ref, BindingID: bindingID}, Kind: credential.KindStatic, LastAuditEventID: credentialEvent},
		Secret: []byte("integration-only-source-credential"),
	}, 0); err != nil {
		t.Fatalf("persist Source credential: %v", err)
	}

	object := target.ObjectRef{ClusterID: clusterID, Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments",
		Namespace: "production", Name: objectName}
	group, err := pg.TargetBackend().CreateGroup(ctx, target.Group{
		ID: "lane-g-target-group", Owner: target.OrganizationOwner(pg.OrgID()), CreatedBy: target.Actor{Kind: target.ActorUser, ID: admin.ID},
		CreatedAt: now, GroupContent: target.GroupContent{Name: "lane-g-target", Selector: target.SelectorDefinition{Members: []target.ObjectRef{object}}},
	})
	if err != nil {
		t.Fatalf("create PostgreSQL Target Group: %v", err)
	}
	snapshot := target.TargetSnapshot{
		ID: snapshotID, GroupID: group.ID, GroupRevision: group.Revision, Owner: target.OrganizationOwner(pg.OrgID()),
		RequestedBy: target.Actor{Kind: target.ActorSystem, ID: "lane-g-fixture"}, ResolvedAt: now,
		Owners:   []target.OwnerObservation{{ClusterID: clusterID, Owner: target.OrganizationOwner(pg.OrgID())}},
		Coverage: []target.ClusterCoverage{{ClusterID: clusterID, Outcome: target.OutcomeComplete, Targets: 1}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{ClusterID: clusterID, Group: "apps", Version: "v1",
			Kind: "Deployment", Resource: "deployments", Namespace: "production", Name: objectName, UID: targetUID}, ResourceVersion: "1"}},
	}
	if _, err := pg.TargetBackend().PublishSnapshot(ctx, snapshot); err != nil {
		t.Fatalf("publish PostgreSQL Target Snapshot: %v", err)
	}

	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	scaleFacts, err := catalog.ActionFacts(actioncatalog.Ref{ID: "kubernetes.deployment.scale", Version: 1}, actioncatalog.Ref{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil || scaleFacts.Execution != actioncatalog.ExecutionMutating || len(scaleFacts.RequiredLocalPermissions) != 1 ||
		scaleFacts.RequiredLocalPermissions[0] != "operate" {
		t.Fatalf("test requires the production scale Action's real operate permission: facts=%+v err=%v", scaleFacts, err)
	}
	identities, err := app.NewWebExecutionIdentityService(pg)
	if err != nil {
		t.Fatalf("compose production identity reader: %v", err)
	}
	broker, err := app.BuildBroker(app.BrokerOptions{
		Keyring: keys, Store: pg.Credentials(), Challenges: pg.Challenges(), Identities: identities, Audit: pg.CriticalRecorder(),
	})
	if err != nil {
		t.Fatalf("compose production Credential Broker: %v", err)
	}
	t.Cleanup(func() { _ = broker.Close() })
	objectSchema := runtime.NewScheme()
	objectSchema.AddKnownTypeWithName(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}, &unstructured.Unstructured{})
	objectSchema.AddKnownTypeWithName(schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "DeploymentList"}, &unstructured.UnstructuredList{})
	observed := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment", "metadata": map[string]any{
			"namespace": "production", "name": objectName, "uid": targetUID, "resourceVersion": "1",
		},
	}}
	kube := dynamicfake.NewSimpleDynamicClient(objectSchema, observed)
	connections := &autonomousPermissionConnections{connection: &k8s.ClusterConnection{DynamicClient: kube}}
	objectReader, err := NewPlanBoundPrincipalTargetReader(PlanBoundPrincipalTargetReaderDeps{
		Identities: identities, Credentials: broker, Broker: broker, Connections: connections,
		BuildPlan: func(context.Context, credential.Broker, identity.PrincipalRef, string, string, uint64) (k8s.ConnPlan, error) {
			return k8s.ConnPlan{}, nil
		},
	})
	if err != nil {
		t.Fatalf("compose production Plan-bound target reader: %v", err)
	}
	targets, err := NewAutonomousTargetResolver(AutonomousTargetResolverDeps{
		Snapshots: pg, Owners: store.NewTargetOwnership(store.FromPostgres(pg)), Objects: objectReader,
	})
	if err != nil {
		t.Fatalf("compose production Autonomous Target Resolver: %v", err)
	}

	operations := []authorization.OperationAction{{OperationID: "kubernetes.deployment.scale", ActionID: "kubernetes.deployment.scale"}}
	authorizationObject := authorization.ObjectRef{
		ClusterID: object.ClusterID, Group: object.Group, Version: object.Version,
		Resource: object.Resource, Namespace: object.Namespace, Name: object.Name, UID: targetUID,
	}
	createAutonomousPermissionGrant(t, pg, sourcePrincipal, operations, authorizationObject, "source-action")
	processingGrant := []authorization.OperationAction{{OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID}}
	createAutonomousPermissionGrant(t, pg, processorPrincipal, processingGrant, authorizationObject, "processor-processing")
	processorPrincipals := map[string]string{pg.OrgID(): processorID}
	var localGrant authorization.LocalPermissionGrant
	if localPermissionTTL > 0 {
		owners := store.NewTargetOwnership(store.FromPostgres(pg))
		grantService, grantServiceErr := authorization.NewService(pg.AuthorizationBackend(), pg.AuthorizationBackend(), pg.CriticalRecorder(),
			autonomousPermissionAdmin{}, autonomousPermissionOwners{owners: owners}, autonomousPermissionIdentityState{identities: identities},
			authorization.WithLocalPermissionBackend(pg.AuthorizationBackend()),
			authorization.WithLocalPermissionAdminAuthorizer(autonomousPermissionAdmin{}))
		if grantServiceErr != nil {
			t.Fatalf("compose production LocalPermission authorization service: %v", grantServiceErr)
		}
		localGrant, grantServiceErr = grantService.CreateLocalPermissionGrant(ctx, authorization.CreateLocalPermissionGrantRequest{
			Actor: admin, Principal: sourcePrincipal.Ref, ClusterID: clusterID,
			ExpiresAt: time.Now().UTC().Add(localPermissionTTL).Truncate(time.Microsecond), MutationID: "lane-g-local-permission-create",
		})
		if grantServiceErr != nil {
			t.Fatalf("create LocalPermissionGrant through production authorization service: %v", grantServiceErr)
		}
		if intents, ok := pg.CriticalRecorder().(audit.CriticalIntentReader); !ok {
			t.Fatal("PostgreSQL Critical Audit recorder must expose LocalPermission intent")
		} else if intent, intentErr := intents.GetIntent(ctx, pg.OrgID(), localGrant.LastAuditEventID); intentErr != nil ||
			intent.EventID != localGrant.LastAuditEventID || intent.Action != "local-permission.create" || intent.ResourceID != localGrant.ID {
			t.Fatalf("LocalPermission create must have a durable Critical Audit intent: %+v err=%v", intent, intentErr)
		}
		if outcomes, ok := pg.CriticalRecorder().(authorization.OutcomeReader); !ok {
			t.Fatal("PostgreSQL Critical Audit recorder must expose LocalPermission outcome")
		} else if outcome, outcomeErr := outcomes.GetOutcome(ctx, pg.OrgID(), localGrant.LastAuditEventID); outcomeErr != nil ||
			outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != localGrant.Revision {
			t.Fatalf("LocalPermission create must have a successful Critical Audit outcome: %+v err=%v", outcome, outcomeErr)
		}

		autonomyOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: pg.OrgID()}
		autonomyScope := autonomy.ScopeRef{Kind: autonomy.ScopeAction, OrganizationID: pg.OrgID(), ClusterID: clusterID,
			Namespace: object.Namespace, ObjectUID: targetUID, ActionID: "kubernetes.deployment.scale", ActionVersion: 1, TargetGroupID: group.ID}
		autonomyProvenance := autonomy.Provenance{CreatedByKind: "user", CreatedByID: admin.ID, UpdatedByKind: "user", UpdatedByID: admin.ID,
			CreatedAt: now, UpdatedAt: now}
		profileID, policyID, autonomyBindingID := "lane-g-profile", "lane-g-policy", "lane-g-autonomy-binding"
		attemptRule := autonomy.BudgetRule{SchemaVersion: 1, ID: "lane-g-action-attempts", Owner: autonomyOwner,
			Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: pg.OrgID()}, Dimension: autonomy.BudgetActionAttempts,
			Limit: 3, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, Revision: 1,
			ProfileRef: profileID, ProfileRevision: 1, Lifecycle: autonomy.Active, Provenance: autonomyProvenance}
		autonomyRepos := pg.AutonomyRepositories()
		if err := autonomyRepos.CreatePolicy(ctx, autonomy.Policy{ID: policyID, Owner: autonomyOwner, Scope: autonomyScope,
			Constraints: autonomy.Constraints{ModeCeiling: autonomy.Autonomous, MaxRisk: 100}, Revision: 1,
			Lifecycle: autonomy.Active, Provenance: autonomyProvenance}); err != nil {
			t.Fatalf("seed PostgreSQL Autonomous Policy: %v", err)
		}
		if err := autonomyRepos.CreateProfile(ctx, autonomy.Profile{ID: profileID, Owner: autonomyOwner,
			Constraints: autonomy.Constraints{ModeCeiling: autonomy.Autonomous, MaxRisk: 100, BudgetRules: []autonomy.BudgetRule{attemptRule}},
			Revision:    1, Lifecycle: autonomy.Active, Provenance: autonomyProvenance}); err != nil {
			t.Fatalf("seed PostgreSQL Autonomous Profile and attempt Budget: %v", err)
		}
		if err := autonomyRepos.CreateBinding(ctx, autonomy.Binding{ID: autonomyBindingID, ProfileID: profileID, Owner: autonomyOwner,
			Scope: autonomyScope, Revision: 1, Lifecycle: autonomy.Active, Provenance: autonomyProvenance}); err != nil {
			t.Fatalf("seed PostgreSQL Autonomous Policy/Profile Binding: %v", err)
		}
	}
	if _, err := app.NewWebRunRuntime(pg, catalog, app.RunRuntimeTuning{}); err != nil {
		t.Fatalf("bind production Action Catalog through Web Run runtime: %v", err)
	}
	composition, err := NewRunRuntimeComposition(pg, "lane-g-deployment", pg.OrgID(), AutonomousCompositionDeps{
		Catalog: catalog, Broker: broker, ExecutionIdentities: identities, ProcessorPrincipals: processorPrincipals,
	})
	if err != nil {
		t.Fatalf("compose production CommitDispatchBoundary and Budget ledger: %v", err)
	}
	verifier, err := NewPostgresAutonomousProcessingVerifier(pg, processorPrincipals)
	if err != nil {
		t.Fatalf("compose production PostgreSQL ProcessingVerifier: %v", err)
	}
	plans, runs, err := app.NewWebAutonomousServices(pg, catalog, "lane-g-deployment", processorPrincipals, targets, verifier)
	if err != nil {
		t.Fatalf("compose production Plan and Run services: %v", err)
	}
	processor, err := phase6handoff.New(plans, runs, verifier)
	if err != nil {
		t.Fatalf("compose production receipt processor: %v", err)
	}
	if production.Production().Len() != 0 {
		t.Fatal("test must preserve the empty production Action allowlist")
	}

	publicSource, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	source := trigger.Source{
		ID: "lane-g-source-config", OrganizationID: pg.OrgID(), SourceType: "monitor", Principal: sourcePrincipal.Ref,
		KeyID: "lane-g-source-key", PublicKey: publicSource,
		AllowedEvents: []trigger.EventVersion{{Type: "deployment.changed", Version: "1"}},
		Mappings: map[string][]trigger.ActionCandidate{"deployment.changed@1": {{
			CatalogID: "kubernetes.deployment.scale", Version: 1, OperationID: "kubernetes.deployment.scale", OperationVersion: 1,
			InputTemplate: []byte(`{"expectedReplicas":2,"replicas":3}`),
		}}},
		TargetBindings: map[string]trigger.TargetBinding{"opaque-production-target": {SnapshotRef: snapshotID}},
		MaxEventAge:    time.Hour, RateLimitPerMinute: 60, State: trigger.SourceEnabled, Revision: 1,
		CreatedAt: now, UpdatedAt: now, MutationID: "mutation-source-config", LastAuditEventID: "audit-source-config",
	}
	// This fixture authorizer only seeds Source configuration. All processor, ServicePrincipal,
	// credential and Action authorization exercised below use the production PostgreSQL path.
	registry := trigger.RegistryManager{Authorizer: autonomousPermissionFixtureAuthorizer{}, Repository: pg.TriggerBackend(), Audit: pg.CriticalRecorder()}
	if _, err := registry.Put(ctx, source, 0, admin, source.MutationID, source.LastAuditEventID); err != nil {
		t.Fatalf("persist real Source and static Action mapping: %v", err)
	}
	observedAt := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pg.TriggerBackend().Accept(ctx, trigger.Trigger{
		SourceID: source.ID, SourceType: source.SourceType, OrganizationID: pg.OrgID(), TriggerID: triggerID,
		EventType: "deployment.changed", EventVersion: "1", ObservedAt: observedAt,
		TargetReference: trigger.TargetReference{Reference: "opaque-production-target"}, CorrelationID: "lane-g-correlation",
		PayloadDigest: plan.Digest([]byte("lane-g accepted payload")), SourceRevision: source.Revision, KeyID: source.KeyID, AuthenticatedAt: observedAt,
	}); err != nil {
		t.Fatalf("persist accepted PostgreSQL Receipt: %v", err)
	}
	claimLease := time.Minute
	if len(receiptLease) > 0 {
		claimLease = receiptLease[0]
	}
	claimed, err := pg.TriggerBackend().Claim(ctx, pg.OrgID(), source.ID, triggerID, "lane-g-worker", claimLease)
	if err != nil {
		t.Fatalf("claim PostgreSQL Receipt: %v", err)
	}
	ingress := &trigger.Ingress{Registry: pg.TriggerBackend(), Inbox: pg.TriggerBackend()}
	processing, err := ingress.ProcessingContext(ctx, claimed)
	if err != nil {
		t.Fatalf("build verified ProcessingContext from PostgreSQL Receipt: %v", err)
	}
	runRepo, err := pg.RunRepository()
	if err != nil {
		t.Fatalf("open production Run repository: %v", err)
	}
	return &autonomousPermissionFixture{pg: pg, keys: keys, dsn: dsn, owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()},
		catalog: catalog, processing: processing, processor: processor, plans: plans, runs: runs, boundary: composition.Boundary,
		runRepo: runRepo, connections: connections, targets: targets, processorPrincipal: processorPrincipal,
		source: source, triggerID: triggerID, localPermission: localGrant}
}

// TestPostgresAutonomousReceiptWorkerRecoversAfterProcessorProcessRestart proves that a
// process which loses its lease after durable Plan/Run creation can be replaced by a newly
// composed PostgreSQL-backed Worker without duplicating either record.
func TestPostgresAutonomousReceiptWorkerRecoversAfterProcessorProcessRestart(t *testing.T) {
	fx := newAutonomousPermissionFixture(t, time.Hour, 5*time.Second)
	ctx := context.Background()

	// Simulate the old process completing both durable writes, then crashing before
	// Worker.Complete can persist the receipt handoff.
	first := processAutonomousPermissionHandoff(t, fx)
	if first.Validate() != nil {
		t.Fatalf("initial handoff is invalid: %+v", first)
	}

	// Let the real PostgreSQL lease expire naturally. Directly editing LeaseUntil
	// would bypass the trigger inbox state machine and its fencing constraints.
	deadline := time.Now().Add(10 * time.Second)
	for {
		pending, listErr := fx.pg.TriggerBackend().ListPending(ctx, 10)
		if listErr != nil {
			t.Fatalf("list PostgreSQL receipts while waiting for lease expiry: %v", listErr)
		}
		expired := false
		for _, receipt := range pending {
			if receipt.ID == fx.processing.Receipt().ID {
				expired = true
				break
			}
		}
		if expired {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("PostgreSQL did not expose receipt %q after its lease expired", fx.processing.Receipt().ID)
		}
		time.Sleep(25 * time.Millisecond)
	}

	// Reopen the store and rebuild every process-owned service. The new Worker has no
	// in-memory receipt, Plan, Run, or processor state from the first generation.
	restartedPG, err := pgstore.Open(ctx, fx.dsn, fx.keys)
	if err != nil {
		t.Fatalf("reopen PostgreSQL store: %v", err)
	}
	defer restartedPG.Close()
	if err := restartedPG.Init(ctx); err != nil {
		t.Fatalf("initialize reopened PostgreSQL store scope: %v", err)
	}
	if _, err := app.NewWebRunRuntime(restartedPG, fx.catalog, app.RunRuntimeTuning{}); err != nil {
		t.Fatalf("bind Action Catalog to reopened PostgreSQL store: %v", err)
	}
	verifier, err := NewPostgresAutonomousProcessingVerifier(restartedPG,
		map[string]string{fx.owner.OrganizationID: fx.processorPrincipal.Ref.ID})
	if err != nil {
		t.Fatalf("recompose PostgreSQL processing verifier: %v", err)
	}
	identities, err := app.NewWebExecutionIdentityService(restartedPG)
	if err != nil {
		t.Fatalf("recompose execution identities: %v", err)
	}
	broker, err := app.BuildBroker(app.BrokerOptions{
		Keyring: fx.keys, Store: restartedPG.Credentials(), Challenges: restartedPG.Challenges(),
		Identities: identities, Audit: restartedPG.CriticalRecorder(),
	})
	if err != nil {
		t.Fatalf("recompose credential broker: %v", err)
	}
	defer broker.Close()
	objectReader, err := NewPlanBoundPrincipalTargetReader(PlanBoundPrincipalTargetReaderDeps{
		Identities: identities, Credentials: broker, Broker: broker, Connections: fx.connections,
		BuildPlan: func(context.Context, credential.Broker, identity.PrincipalRef, string, string, uint64) (k8s.ConnPlan, error) {
			return k8s.ConnPlan{}, nil
		},
	})
	if err != nil {
		t.Fatalf("recompose Plan-bound target reader: %v", err)
	}
	targets, err := NewAutonomousTargetResolver(AutonomousTargetResolverDeps{
		Snapshots: restartedPG, Owners: store.NewTargetOwnership(store.FromPostgres(restartedPG)), Objects: objectReader,
	})
	if err != nil {
		t.Fatalf("recompose Autonomous Target Resolver: %v", err)
	}
	plans, runs, err := app.NewWebAutonomousServices(restartedPG, fx.catalog, "lane-g-deployment",
		map[string]string{fx.owner.OrganizationID: fx.processorPrincipal.Ref.ID}, targets, verifier)
	if err != nil {
		t.Fatalf("recompose Autonomous Plan/Run services: %v", err)
	}
	processor, err := phase6handoff.New(plans, runs, verifier)
	if err != nil {
		t.Fatalf("recompose receipt processor: %v", err)
	}
	backend := restartedPG.TriggerBackend()
	ingress := &trigger.Ingress{Registry: backend, Inbox: backend}
	worker := &trigger.Worker{
		Ingress: ingress, Pending: backend, Processor: processor,
		WorkerID: "lane-g-worker-restarted", Lease: time.Minute, BatchSize: 10,
	}
	if processed, err := worker.Tick(ctx); err != nil || processed != 1 {
		t.Fatalf("restarted Worker must reclaim and complete the receipt: processed=%d err=%v", processed, err)
	}

	stored, err := backend.GetReceiptByID(ctx, fx.owner.OrganizationID, fx.processing.Receipt().ID)
	if err != nil || stored.State != trigger.ReceiptCompleted || stored.FencingEpoch != fx.processing.FencingEpoch()+1 ||
		stored.PlanID != first.PlanID || stored.PlanDigest != first.PlanDigest || stored.RunID != first.RunID {
		t.Fatalf("recovered receipt must point to the original durable handoff: receipt=%+v err=%v", stored, err)
	}
	restartedRuns, err := restartedPG.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	items, _, err := restartedRuns.ListRuns(ctx, run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: fx.owner.OrganizationID},
		run.RunFilter{}, run.PageCursor{}, 20)
	if err != nil || len(items) != 1 || string(items[0].ID()) != first.RunID {
		t.Fatalf("restart recovery must retain exactly one original Run: runs=%d err=%v", len(items), err)
	}
	commits, err := restartedPG.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	committed, err := commits.GetPlan(ctx, fx.owner, first.PlanID)
	if err != nil || committed.Digest != first.PlanDigest {
		t.Fatalf("restart recovery must retain the original committed Plan: plan=%+v err=%v", committed, err)
	}
}

func autonomousCommitKey(owner plan.OwnerScope, receiptID string) string {
	sum := sha256.Sum256([]byte(owner.OrganizationID + "\x00" + owner.TeamID + "\x00" + receiptID))
	return "acm-" + hex.EncodeToString(sum[:16])
}

func approveAutonomousPlanForTest(t *testing.T, fx *autonomousPermissionFixture, committed plan.Plan) {
	t.Helper()
	if committed.Payload.Approvals.Quorum == 0 {
		return
	}
	drafts, err := fx.pg.PlanDraftRepository()
	if err != nil {
		t.Fatal(err)
	}
	commits, err := fx.pg.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	service, err := plan.NewService(plan.ServiceDeps{
		Drafts: drafts, Commits: commits, Catalog: plan.CatalogAdapter{Catalog: fx.catalog},
		Facts: autonomousPermissionUnusedFacts{}, Access: autonomousPermissionApprovalAccess{}, Audit: fx.pg.CriticalRecorder(),
	})
	if err != nil {
		t.Fatalf("compose production Plan approval service: %v", err)
	}
	event := plan.ApprovalEvent{
		PlanID: committed.ID, PlanDigest: committed.Digest, Decision: plan.DecisionApprove,
		Scope:        append([]string(nil), committed.Payload.Approvals.RequiredScopes...),
		TargetDigest: committed.Payload.Target.SnapshotDigest, Risk: committed.Payload.Policy.Risk,
	}
	if committed.Payload.Policy.Version == plan.PolicyDecisionVersion {
		event.PolicyDecisionVersion = plan.PolicyDecisionVersion
		event.PolicyDecisionDigest, err = plan.PolicyDecisionDigest(committed.Payload.Policy)
		if err != nil {
			t.Fatalf("digest approval policy: %v", err)
		}
	} else {
		event.PolicyRef = committed.Payload.Policy.PolicyRef
		event.PolicyRevision = committed.Payload.Policy.PolicyRevision
	}
	if _, err := service.AppendApproval(context.Background(), plan.ActorRef{Kind: string(identity.ActorUser), ID: "lane-g-approver"},
		committed.Owner, "lane-g-approval-"+committed.ID, event); err != nil {
		t.Fatalf("append approval through production Plan service: %v", err)
	}
}

func processAutonomousPermissionHandoff(t *testing.T, fx *autonomousPermissionFixture) trigger.Handoff {
	t.Helper()
	ctx := context.Background()
	handoff, err := fx.processor.ProcessReceipt(ctx, fx.processing)
	if err == nil {
		if handoff.Validate() != nil {
			t.Fatalf("production handoff returned invalid result: %+v", handoff)
		}
		return handoff
	}
	var processorFailure *trigger.ProcessorFailure
	if !errors.Is(err, run.ErrApprovalPending) && errors.As(err, &processorFailure) && processorFailure != nil && processorFailure.Cause != nil {
		t.Fatalf("production Autonomous Plan/Run handoff: stage=%s reason=%s cause=%v", processorFailure.Stage, processorFailure.Reason, processorFailure.Cause)
	}
	if !errors.Is(err, run.ErrApprovalPending) {
		t.Fatalf("production Autonomous Plan/Run handoff: handoff=%+v err=%v", handoff, err)
	}
	commits, repoErr := fx.pg.PlanRepository()
	if repoErr != nil {
		t.Fatal(repoErr)
	}
	committed, repoErr := commits.GetCommitByIdempotency(ctx, fx.owner, autonomousCommitKey(fx.owner, fx.processing.Receipt().ID))
	if repoErr != nil {
		t.Fatalf("read Plan committed before required approval: %v", repoErr)
	}
	approveAutonomousPlanForTest(t, fx, committed.Plan)
	handoff, err = fx.processor.ProcessReceipt(ctx, fx.processing)
	if err != nil || handoff.Validate() != nil {
		t.Fatalf("production handoff after production approval: handoff=%+v err=%v", handoff, err)
	}
	return handoff
}

func assertAutonomousFactsDiscoverLocalPermission(t *testing.T, fx *autonomousPermissionFixture) {
	t.Helper()
	ctx := context.Background()
	resolver, err := app.NewWebAutonomousFactsResolver(fx.pg, fx.catalog, "lane-g-deployment")
	if err != nil {
		t.Fatalf("compose production Autonomous Facts Resolver: %v", err)
	}
	exactTarget, err := fx.targets.ResolveFresh(ctx, fx.processing)
	if err != nil {
		t.Fatalf("resolve exact target through production resolver: %v", err)
	}
	facts, err := resolver.ResolveAutonomousPlanFacts(ctx, plan.AutonomousFactsRequest{
		Owner: fx.owner, Processing: fx.processing,
		Processor: plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: fx.processorPrincipal.Ref.ID,
			Revision: fx.processorPrincipal.Revision}, Target: exactTarget,
	})
	if err != nil {
		t.Fatalf("production Autonomous Facts Resolver did not accept audited LocalPermissionGrant: %v", err)
	}
	if facts.Autonomous == nil {
		t.Fatal("production facts resolver omitted Autonomous provenance")
	}
	var found bool
	for _, revision := range facts.Revisions.Items {
		if revision.Domain == "local-permission" {
			if revision.Ref != fx.localPermission.ID || revision.Value != fx.localPermission.Revision {
				t.Fatalf("facts resolver returned a different LocalPermission revision: %+v", revision)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("facts resolver did not independently discover LocalPermission revision: %+v", facts.Revisions.Items)
	}
}

type autonomousDispatchSetup struct {
	plan        plan.Plan
	runID       run.RunID
	stepID      run.StepID
	attemptID   run.AttemptID
	step        run.Step
	attempt     run.Attempt
	command     run.DispatchBoundaryCommand
	reservation guardrails.ReservationKey
}

func prepareAutonomousDispatch(t *testing.T, fx *autonomousPermissionFixture, handoff trigger.Handoff) autonomousDispatchSetup {
	t.Helper()
	ctx := context.Background()
	runID := run.RunID(handoff.RunID)
	runOwner := fx.owner
	commits, err := fx.pg.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	committed, err := commits.GetPlan(ctx, fx.owner, handoff.PlanID)
	if err != nil {
		t.Fatalf("read handoff Plan: %v", err)
	}
	steps, _, err := fx.runRepo.ListSteps(ctx, runOwner, runID, run.PageCursor{}, 10)
	if err != nil || len(steps) != 1 {
		t.Fatalf("Run must have one production Step: steps=%d err=%v", len(steps), err)
	}
	step := steps[0]
	claim := run.ClaimStepCommand{Owner: runOwner, RunID: runID, StepID: step.ID(), WorkerID: "lane-g-dispatch-worker",
		ExpectedVersion: step.Version(), CommandID: "lane-g-step-claim", LeaseDuration: time.Minute, Purpose: run.LeaseExecution}
	if claim.CommandDigest, err = run.ClaimStepCommandDigest(claim); err != nil {
		t.Fatal(err)
	}
	claimed, err := fx.runRepo.ClaimStep(ctx, claim)
	if err != nil {
		t.Fatalf("claim durable Step through Run repository: %v", err)
	}
	precondition, err := run.NewStepTransition(run.StepPreconditionCheck, "", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	preCmd := run.TransitionStepCommand{Owner: runOwner, StepID: step.ID(), ExpectedVersion: claimed.Step().Version(),
		CommandID: "lane-g-precondition", WorkerID: claimed.Lease().Owner(), FencingToken: claimed.Lease().FencingToken(),
		LeaseRevision: claimed.Lease().Revision(), Transition: precondition}
	if preCmd.CommandDigest, err = run.TransitionStepCommandDigest(preCmd); err != nil {
		t.Fatal(err)
	}
	preReceipt, err := fx.runRepo.TransitionStep(ctx, preCmd)
	if err != nil {
		t.Fatalf("move Step to precondition_check through Run repository: %v", err)
	}
	intentAt := time.Now().UTC()
	attemptID := run.AttemptID("lane-g-dispatch-attempt")
	attempt, err := run.NewAttempt(preReceipt.Step(), attemptID, claimed.Lease().Owner(), claimed.Lease().FencingToken(), intentAt)
	if err != nil {
		t.Fatal(err)
	}
	const auditID = "audit-lane-g-dispatch-intent"
	recordAutonomousPermissionOutcome(t, fx.pg, auditID, "mutation-lane-g-dispatch-intent", "run.step.dispatch-intent", "run-step", string(step.ID()), 1)
	intent := run.RecordStepIntentCommand{Owner: runOwner, StepID: step.ID(), ExpectedVersion: preReceipt.Step().Version(),
		CommandID: "lane-g-step-intent", WorkerID: claimed.Lease().Owner(), FencingToken: claimed.Lease().FencingToken(),
		LeaseRevision: claimed.Lease().Revision(), Attempt: attempt, AuditEventID: auditID, RecordedAt: intentAt.Add(time.Millisecond)}
	if intent.CommandDigest, err = run.RecordStepIntentCommandDigest(intent); err != nil {
		t.Fatal(err)
	}
	intentReceipt, err := fx.runRepo.RecordStepIntent(ctx, intent)
	if err != nil {
		t.Fatalf("record durable Step Attempt intent through Run repository: %v", err)
	}
	step, err = fx.runRepo.GetStep(ctx, runOwner, step.ID())
	if err != nil || step.State() != run.StepPreconditionCheck || step.Version() != intentReceipt.Step().Version() {
		t.Fatalf("Step must be dispatch ready before boundary: state=%s version=%d err=%v", step.State(), step.Version(), err)
	}
	attempt, err = fx.runRepo.GetAttempt(ctx, runOwner, step.ID(), attemptID)
	if err != nil || !attempt.DispatchCommittedAt().IsZero() {
		t.Fatalf("Attempt must not be consumed before boundary: %+v err=%v", attempt, err)
	}
	storedRun, err := fx.runRepo.GetRun(ctx, runOwner, runID)
	if err != nil {
		t.Fatalf("read durable Run: %v", err)
	}
	engineRun := engine.Run{ID: string(storedRun.ID()), Owner: fx.owner, PlanID: storedRun.PlanID(), PlanDigest: string(storedRun.PlanDigest())}
	engineStep := engine.Step{ID: string(step.ID()), Owner: fx.owner, RunID: string(step.RunID()), Ordinal: step.Ordinal(),
		Action: plan.ActionRef{ID: step.ActionID(), Version: step.ActionVersion()}, InputDigest: string(step.InputDigest())}
	engineAttempt := engine.Attempt{ID: string(attempt.ID()), StepID: string(attempt.StepID()),
		Action: plan.ActionRef{ID: attempt.ActionID(), Version: attempt.ActionVersion()}, InputDigest: string(attempt.InputDigest())}
	reservationCommand, err := (planAttemptChargeResolver{}).ResolveAttemptReservation(ctx, engine.AttemptBudgetRequest{
		Owner: fx.owner, Plan: committed, Run: engineRun, Step: engineStep, Attempt: engineAttempt,
	})
	if err != nil {
		t.Fatalf("resolve Attempt budget from committed Plan and durable records: %v", err)
	}
	reserved, err := fx.pg.BudgetRepositories().ReserveAtDatabaseTime(ctx, reservationCommand)
	if err != nil || len(reserved.Reservations) != 1 {
		t.Fatalf("reserve production Action-attempt Budget: reservations=%+v err=%v", reserved.Reservations, err)
	}
	if len(committed.Payload.Policy.Profiles) != 1 {
		t.Fatalf("expected one committed Autonomous Profile: %+v", committed.Payload.Policy.Profiles)
	}
	if committed.Payload.Autonomous == nil || len(committed.Payload.Operation.Actions) != 1 {
		t.Fatal("committed Plan is missing exact Autonomous Action facts")
	}
	auto := committed.Payload.Autonomous
	action := committed.Payload.Operation.Actions[0].Action
	facts := autonomy.DispatchFacts{DeploymentID: auto.DeploymentID, Organization: fx.owner.OrganizationID,
		Cluster: auto.Target.ClusterID, ActionID: action.ID, ActionVersion: action.Version,
		Target: auto.Target, ProfileID: committed.Payload.Policy.Profiles[0].Ref, ProfileRevision: committed.Payload.Policy.Profiles[0].Revision}
	command := run.DispatchBoundaryCommand{
		Owner: runOwner, RunID: runID, StepID: step.ID(), AttemptID: attemptID,
		WorkerID: string(step.Lease().Owner()), FencingToken: step.Lease().FencingToken(), LeaseRevision: step.Lease().Revision(),
		ExpectedStepVersion: step.Version(), CommandID: "lane-g-dispatch-boundary", PlanID: committed.ID,
		PlanDigest: run.Digest(committed.Digest), Facts: facts, BudgetKeys: []guardrails.ReservationKey{reserved.Reservations[0].Key},
		RequireBudget: true, Autonomous: true, IntentAuditEventID: auditID,
	}
	if err := command.Validate(); err != nil {
		t.Fatalf("build dispatch command from committed Plan and durable records: %v", err)
	}
	return autonomousDispatchSetup{plan: committed, runID: runID, stepID: step.ID(), attemptID: attemptID,
		step: step, attempt: attempt, command: command, reservation: reserved.Reservations[0].Key}
}

func enableAutonomousPermissionCanary(t *testing.T, fx *autonomousPermissionFixture, committed plan.Plan) {
	t.Helper()
	auto := committed.Payload.Autonomous
	if auto == nil || len(committed.Payload.Policy.Profiles) != 1 || len(committed.Payload.Operation.Actions) != 1 {
		t.Fatal("cannot seed exact production Autonomous canary from committed Plan")
	}
	scope := autonomy.RolloutScope{DeploymentID: auto.DeploymentID, OrganizationID: fx.owner.OrganizationID, ClusterID: auto.Target.ClusterID}
	config := autonomy.RolloutConfig{
		Scope: scope, Stage: autonomy.RolloutCanary,
		Actions: []autonomy.ActionRef{{ID: committed.Payload.Operation.Actions[0].Action.ID, Version: committed.Payload.Operation.Actions[0].Action.Version}},
		Targets: []autonomy.TargetRef{{ClusterID: auto.Target.ClusterID, APIGroup: auto.Target.APIGroup, APIVersion: auto.Target.APIVersion,
			Kind: auto.Target.Kind, APIResource: auto.Target.APIResource, Namespace: auto.Target.Namespace, Name: auto.Target.Name, UID: auto.Target.UID}},
		Stop: autonomy.StopCriteria{MaxFailedSteps: 1, MaxUnknownOutcomes: 1, WindowSeconds: 600},
	}
	if _, err := fx.pg.AutonomyControls().Rollouts.Apply(context.Background(), autonomy.RolloutCommand{
		Config: config, ExpectedRevision: 0, Actor: autonomy.Actor{Kind: autonomy.ActorUser, ID: "lane-g-admin"},
		ReasonCode: "integration", EventID: "lane-g-rollout-" + committed.ID,
	}); err != nil {
		t.Fatalf("enable exact PostgreSQL Autonomous canary through rollout repository: %v", err)
	}
}

func TestPostgresAutonomousLocalPermissionDispatchEndToEnd(t *testing.T) {
	fx := newAutonomousPermissionFixture(t, time.Minute)
	assertAutonomousFactsDiscoverLocalPermission(t, fx)
	handoff := processAutonomousPermissionHandoff(t, fx)
	commits, err := fx.pg.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	committed, err := commits.GetPlan(context.Background(), fx.owner, handoff.PlanID)
	if err != nil {
		t.Fatalf("read production committed Plan: %v", err)
	}
	if committed.Payload.Approvals.Quorum == 0 {
		t.Fatal("positive integration Plan must require the production approval path")
	}
	approvalEvents, err := commits.ListApprovals(context.Background(), fx.owner, committed.ID)
	if err != nil || len(approvalEvents) != 1 || approvalEvents[0].Decision != plan.DecisionApprove {
		t.Fatalf("production Plan approval service must persist one approval event: events=%+v err=%v", approvalEvents, err)
	}
	approval, err := plan.EffectiveApproval(committed, approvalEvents, time.Now().UTC())
	if err != nil || approval.State != plan.ApprovalApproved {
		t.Fatalf("production approval contract must report the committed Plan approved: state=%s err=%v", approval.State, err)
	}
	foundLocalPermissionRevision := false
	for _, revision := range committed.Payload.Revisions.Items {
		if revision.Domain == "local-permission" && revision.Ref == fx.localPermission.ID && revision.Value == fx.localPermission.Revision {
			foundLocalPermissionRevision = true
		}
	}
	if !foundLocalPermissionRevision {
		t.Fatalf("committed Plan did not carry resolver-produced LocalPermission revision: %+v", committed.Payload.Revisions.Items)
	}
	enableAutonomousPermissionCanary(t, fx, committed)
	setup := prepareAutonomousDispatch(t, fx, handoff)
	before, err := fx.runRepo.GetStep(context.Background(), setup.step.Owner(), setup.stepID)
	if err != nil || before.State() != run.StepPreconditionCheck {
		t.Fatalf("Step must remain precondition_check until boundary commits: state=%s err=%v", before.State(), err)
	}
	if err := commits.ValidateForExecution(context.Background(), setup.command.Owner, setup.plan); err != nil {
		t.Fatalf("production Plan execution revalidation before boundary: %v", err)
	}
	result, err := fx.boundary.CommitDispatchBoundary(context.Background(), setup.command)
	if err != nil || !result.AuthorizesRunner() || result.Step.State() != run.StepExecuting {
		t.Fatalf("production CommitDispatchBoundary should authorize fresh dispatch: kind=%d state=%s err=%v", result.Kind, result.Step.State(), err)
	}
	step, err := fx.runRepo.GetStep(context.Background(), setup.command.Owner, setup.stepID)
	attempt, attemptErr := fx.runRepo.GetAttempt(context.Background(), setup.command.Owner, setup.stepID, setup.attemptID)
	if err != nil || attemptErr != nil || step.State() != run.StepExecuting || attempt.DispatchCommittedAt().IsZero() {
		t.Fatalf("successful boundary must atomically execute Step and commit Attempt: state=%s attempt=%+v err=%v attemptErr=%v",
			step.State(), attempt, err, attemptErr)
	}
	receipt, found, err := fx.boundary.ReadDispatchBoundary(context.Background(), setup.command.Owner, setup.command.CommandID)
	if err != nil || !found || receipt.Kind != run.DispatchBoundaryReplay || receipt.Evidence.CommandID != setup.command.CommandID ||
		receipt.Step.State() != run.StepExecuting || receipt.Evidence.BudgetOutcome != "consumed" {
		t.Fatalf("successful Dispatch receipt missing: receipt=%+v found=%v err=%v", receipt, found, err)
	}
	replayedHandoff, err := fx.processor.ProcessReceipt(context.Background(), fx.processing)
	if err != nil || replayedHandoff != handoff {
		t.Fatalf("reprocessing the receipt must return the original Plan/Run handoff: handoff=%+v want=%+v err=%v", replayedHandoff, handoff, err)
	}
	runs, _, err := fx.runRepo.ListRuns(context.Background(), setup.command.Owner, run.RunFilter{}, run.PageCursor{}, 20)
	if err != nil || len(runs) != 1 || runs[0].ID() != setup.runID {
		t.Fatalf("receipt replay must not create another durable Run: runs=%d err=%v", len(runs), err)
	}
	replay, err := fx.boundary.CommitDispatchBoundary(context.Background(), setup.command)
	if err != nil || replay.Kind != run.DispatchBoundaryReplay || replay.AuthorizesRunner() {
		t.Fatalf("repeated dispatch command must return acknowledgement only: kind=%d fresh=%v err=%v", replay.Kind, replay.AuthorizesRunner(), err)
	}
	step, err = fx.runRepo.GetStep(context.Background(), setup.command.Owner, setup.stepID)
	if err != nil || step.State() != run.StepExecuting || !step.DispatchCommitted() {
		t.Fatalf("dispatch replay must preserve the original single Executing transition: state=%s committed=%v err=%v", step.State(), step.DispatchCommitted(), err)
	}
}

func waitForPostgresBlockedDispatch(t *testing.T, pool *pgxpool.Pool, blockerPID int32) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	for {
		var blocked bool
		err := pool.QueryRow(ctx, `SELECT EXISTS (
			SELECT 1 FROM pg_stat_activity a WHERE a.datname=current_database() AND a.wait_event_type='Lock'
			AND $1::int = ANY(pg_blocking_pids(a.pid)) AND a.query ILIKE '%durable_runs%FOR UPDATE%')`, blockerPID).Scan(&blocked)
		if err != nil {
			t.Fatalf("observe PostgreSQL Dispatch lock wait: %v", err)
		}
		if blocked {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("CommitDispatchBoundary never waited on the held durable Run row")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func waitForPostgresGrantExpiry(t *testing.T, pool *pgxpool.Pool, expiresAt time.Time) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
	defer cancel()
	for {
		var expired bool
		if err := pool.QueryRow(ctx, `SELECT clock_timestamp() >= $1::timestamptz`, expiresAt).Scan(&expired); err != nil {
			t.Fatalf("check PostgreSQL Grant expiry time: %v", err)
		}
		if expired {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatal("PostgreSQL clock did not reach LocalPermissionGrant expiry")
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func TestPostgresAutonomousLocalPermissionExpiryWhileDispatchWaitsForRunLock(t *testing.T) {
	fx := newAutonomousPermissionFixture(t, 12*time.Second)
	assertAutonomousFactsDiscoverLocalPermission(t, fx)
	handoff := processAutonomousPermissionHandoff(t, fx)
	setup := prepareAutonomousDispatch(t, fx, handoff)
	enableAutonomousPermissionCanary(t, fx, setup.plan)
	if !fx.localPermission.ExpiresAt.After(time.Now().UTC()) {
		t.Fatal("LocalPermissionGrant expired before the dispatch lock race was prepared")
	}
	plans, err := fx.pg.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	// The default production timeout is three seconds. This test deliberately holds the
	// Run row longer than the Grant TTL so the boundary reaches its final database-time
	// check after all decision locks have been acquired.
	fx.boundary, err = fx.pg.DispatchBoundaryRepository(pgstore.DispatchBoundaryConfig{
		Plans: plans, Budgets: fx.pg.BudgetRepositories(),
		AuditTrust:  pgstore.DispatchAuditTrust{DeploymentOrganizationID: fx.owner.OrganizationID},
		LockTimeout: 20 * time.Second, StatementTimeout: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("compose PostgreSQL Dispatch boundary with bounded race wait: %v", err)
	}
	pool, err := pgxpool.New(context.Background(), fx.dsn)
	if err != nil {
		t.Fatalf("open separate PostgreSQL lock connection: %v", err)
	}
	defer pool.Close()
	ctx := context.Background()
	var grantActiveAtPostgresTime bool
	if err := pool.QueryRow(ctx, `SELECT state='active' AND (document->>'ExpiresAt')::timestamptz > clock_timestamp()
		FROM local_permission_grants WHERE grant_id=$1`, fx.localPermission.ID).Scan(&grantActiveAtPostgresTime); err != nil || !grantActiveAtPostgresTime {
		t.Fatalf("LocalPermissionGrant must be active according to PostgreSQL before the lock race: active=%v err=%v", grantActiveAtPostgresTime, err)
	}
	blocker, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin PostgreSQL lock holder transaction: %v", err)
	}
	defer func() { _ = blocker.Rollback(context.Background()) }()
	var blockerPID int32
	if err := blocker.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blockerPID); err != nil {
		t.Fatalf("read lock holder backend PID: %v", err)
	}
	var lockedSnapshot []byte
	if err := blocker.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1 FOR UPDATE`, string(setup.runID)).Scan(&lockedSnapshot); err != nil {
		t.Fatalf("hold decision-relevant durable Run row lock: %v", err)
	}
	type boundaryResult struct {
		result run.DispatchBoundaryResult
		err    error
	}
	completed := make(chan boundaryResult, 1)
	go func() {
		result, boundaryErr := fx.boundary.CommitDispatchBoundary(ctx, setup.command)
		completed <- boundaryResult{result: result, err: boundaryErr}
	}()
	waitForPostgresBlockedDispatch(t, pool, blockerPID)
	waitForPostgresGrantExpiry(t, pool, fx.localPermission.ExpiresAt)
	var databaseAfterExpiry bool
	if err := pool.QueryRow(ctx, `SELECT clock_timestamp() >= $1::timestamptz`, fx.localPermission.ExpiresAt).Scan(&databaseAfterExpiry); err != nil || !databaseAfterExpiry {
		t.Fatalf("race must release the actual PostgreSQL lock after database time reaches Grant expiry: expired=%v err=%v", databaseAfterExpiry, err)
	}
	if err := blocker.Commit(ctx); err != nil {
		t.Fatalf("release held durable Run row lock: %v", err)
	}
	select {
	case outcome := <-completed:
		if outcome.err == nil || !errors.Is(outcome.err, run.ErrDispatchDenied) || !errors.Is(outcome.err, plan.ErrConflict) || outcome.result.AuthorizesRunner() {
			t.Fatalf("expired LocalPermissionGrant must deny waiting Dispatch: result=%+v err=%v", outcome.result, outcome.err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("CommitDispatchBoundary did not finish after releasing the Run lock")
	}
	step, err := fx.runRepo.GetStep(ctx, setup.command.Owner, setup.stepID)
	if err != nil || step.State() != run.StepPreconditionCheck || step.DispatchCommitted() || step.Version() != setup.step.Version() {
		t.Fatalf("denied boundary changed Step: state=%s committed=%v version=%d err=%v", step.State(), step.DispatchCommitted(), step.Version(), err)
	}
	attempt, err := fx.runRepo.GetAttempt(ctx, setup.command.Owner, setup.stepID, setup.attemptID)
	if err != nil || !attempt.DispatchCommittedAt().IsZero() {
		t.Fatalf("denied boundary consumed Attempt: %+v err=%v", attempt, err)
	}
	if _, found, err := fx.boundary.ReadDispatchBoundary(ctx, setup.command.Owner, setup.command.CommandID); err != nil || found {
		t.Fatalf("denied boundary left a successful Dispatch receipt: found=%v err=%v", found, err)
	}
	reservations, err := fx.pg.BudgetRepositories().Get(ctx, []guardrails.ReservationKey{setup.reservation})
	if err != nil || len(reservations.Reservations) != 1 || reservations.Reservations[0].State != guardrails.ReservationReserved {
		t.Fatalf("rollback did not restore the unconsumed Attempt reservation: rows=%+v err=%v", reservations.Reservations, err)
	}
}

func TestPostgresAutonomousReceiptRejectsRequiredLocalOperate(t *testing.T) {
	fx := newAutonomousPermissionFixture(t, 0)
	ctx := context.Background()
	var permanent *trigger.PermanentError
	for attempt := 1; attempt <= 2; attempt++ {
		handoff, err := fx.processor.ProcessReceipt(ctx, fx.processing)
		if handoff.Validate() == nil || !errors.Is(err, plan.ErrForbidden) || !errors.As(err, &permanent) {
			t.Fatalf("attempt %d must be a classified RequiredLocalPermissions denial, handoff=%+v err=%v", attempt, handoff, err)
		}
	}
	if got := fx.connections.calls.Load(); got != 2 {
		t.Fatalf("production target resolution GET count = %d, want one per processing attempt (2)", got)
	}
	if _, err := fx.pg.TriggerBackend().Reject(ctx, fx.owner.OrganizationID, fx.source.ID, fx.triggerID,
		"lane-g-worker", fx.processing.FencingEpoch(), permanent.ReasonCode); err != nil {
		t.Fatalf("persist permanent fail-closed Receipt rejection: %v", err)
	}
	stored, err := fx.pg.TriggerBackend().GetReceiptByID(ctx, fx.owner.OrganizationID, fx.processing.Receipt().ID)
	if err != nil || stored.State != trigger.ReceiptRejected || stored.ReasonCode != "autonomous_handoff_rejected" ||
		stored.PlanID != "" || stored.PlanDigest != "" || stored.RunID != "" {
		t.Fatalf("Receipt must remain non-completed with a permanent rejection: %+v err=%v", stored, err)
	}
	keyBytes := sha256.Sum256([]byte(fx.owner.OrganizationID + "\x00\x00" + stored.ID))
	commits, err := fx.pg.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := commits.GetCommitByIdempotency(ctx, fx.owner, "acm-"+hex.EncodeToString(keyBytes[:16])); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("failed authorization unexpectedly committed a Plan: %v", err)
	}
	drafts, err := fx.pg.PlanDraftRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := drafts.GetDraft(ctx, fx.owner, "adr-"+hex.EncodeToString(keyBytes[:16])); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("failed authorization unexpectedly persisted a Plan draft: %v", err)
	}
	runs, _, err := fx.runRepo.ListRuns(ctx, fx.owner, run.RunFilter{}, run.PageCursor{}, 20)
	if err != nil || len(runs) != 0 {
		t.Fatalf("authorization refusal wrote %d durable Runs: %v", len(runs), err)
	}
}
