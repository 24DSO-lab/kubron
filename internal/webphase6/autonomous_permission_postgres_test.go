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

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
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

func TestPostgresAutonomousReceiptRejectsRequiredLocalOperate(t *testing.T) {
	pg, keys := autonomousCompositionPostgres(t)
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
	defer broker.Close()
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
	claimed, err := pg.TriggerBackend().Claim(ctx, pg.OrgID(), source.ID, triggerID, "lane-g-worker", time.Minute)
	if err != nil {
		t.Fatalf("claim PostgreSQL Receipt: %v", err)
	}
	ingress := &trigger.Ingress{Registry: pg.TriggerBackend(), Inbox: pg.TriggerBackend()}
	processing, err := ingress.ProcessingContext(ctx, claimed)
	if err != nil {
		t.Fatalf("build verified ProcessingContext from PostgreSQL Receipt: %v", err)
	}
	var permanent *trigger.PermanentError
	for attempt := 1; attempt <= 2; attempt++ {
		handoff, processErr := processor.ProcessReceipt(ctx, processing)
		if handoff.Validate() == nil || !errors.Is(processErr, plan.ErrForbidden) || !errors.As(processErr, &permanent) {
			t.Fatalf("attempt %d must be a classified RequiredLocalPermissions denial, handoff=%+v err=%v", attempt, handoff, processErr)
		}
	}
	if got := connections.calls.Load(); got != 2 {
		t.Fatalf("production target resolution GET count = %d, want one per processing attempt (2)", got)
	}
	if _, err := pg.TriggerBackend().Reject(ctx, pg.OrgID(), source.ID, triggerID, "lane-g-worker", claimed.FencingEpoch, permanent.ReasonCode); err != nil {
		t.Fatalf("persist permanent fail-closed Receipt rejection: %v", err)
	}

	stored, err := pg.TriggerBackend().GetReceiptByID(ctx, pg.OrgID(), claimed.ID)
	if err != nil || stored.State != trigger.ReceiptRejected || stored.ReasonCode != "autonomous_handoff_rejected" ||
		stored.PlanID != "" || stored.PlanDigest != "" || stored.RunID != "" {
		t.Fatalf("Receipt must remain non-completed with a permanent rejection: %+v err=%v", stored, err)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	keyBytes := sha256.Sum256([]byte(pg.OrgID() + "\x00\x00" + stored.ID))
	commitKey := "acm-" + hex.EncodeToString(keyBytes[:16])
	plansRepo, err := pg.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plansRepo.GetCommitByIdempotency(ctx, owner, commitKey); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("failed authorization unexpectedly committed a Plan: %v", err)
	}
	drafts, err := pg.PlanDraftRepository()
	if err != nil {
		t.Fatal(err)
	}
	draftKey := "adr-" + hex.EncodeToString(keyBytes[:16])
	if _, err := drafts.GetDraft(ctx, owner, draftKey); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("failed authorization unexpectedly persisted a Plan draft: %v", err)
	}
	runRepo, err := pg.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	runOwner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	storedRuns, _, err := runRepo.ListRuns(ctx, runOwner, run.RunFilter{}, run.PageCursor{}, 20)
	if err != nil {
		t.Fatalf("list durable Runs after authorization refusal: %v", err)
	}
	if len(storedRuns) != 0 {
		t.Fatalf("authorization refusal wrote %d durable Runs", len(storedRuns))
	}
}
