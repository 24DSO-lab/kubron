// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// revalFixture is the production Desktop composition (real File graph, real auth service, real Target,
// Autonomy and credential repositories, real Plan commit) with one committed Plan. Nothing here is a
// mock of the facts under test: every negative test changes the real source and expects a denial.
type revalFixture struct {
	t           *testing.T
	pa          productionPlanApp
	user        *auth.UserInfo
	plan        plan.Plan
	catalog     *actioncatalog.Catalog
	root        string
	group       target.Group
	credKey     credential.Key
	snapshotRef string
	reval       *DesktopFactRevalidator
	facts       securitygate.Facts
}

func newRevalFixture(t *testing.T) *revalFixture {
	t.Helper()
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	return newRevalFixtureWith(t, catalog)
}

func newRevalFixtureWith(t *testing.T, catalog *actioncatalog.Catalog) *revalFixture {
	t.Helper()
	ctx := context.Background()
	root := t.TempDir()
	k8s.SetKubronDir(root)
	t.Cleanup(func() { k8s.SetKubronDir("") })
	pa := openProductionPlanApp(t, root, rrSealer(t), catalog, "", lifecyclePassword)
	a := pa.app
	user, err := a.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := a.store.Clusters().Save(&k8s.ClusterMeta{ID: "c1"}, nil); err != nil {
		t.Fatal(err)
	}
	owner := target.OrganizationOwner(target.LocalOrgID)
	actor := target.Actor{Kind: target.ActorUser, ID: user.ID}
	group, err := a.target.CreateGroup(ctx, actor, target.CreateGroupInput{Owner: owner, Content: target.GroupContent{
		Name: "reval", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: "c1", Version: "v1", Kind: "Pod", Namespace: "default", Name: "api"}}}}})
	if err != nil {
		t.Fatal(err)
	}
	snapshot := target.TargetSnapshot{
		ID: "reval-snapshot", GroupID: group.ID, GroupRevision: group.Revision, Owner: owner, RequestedBy: actor,
		ResolvedAt: time.Now().UTC(),
		Coverage:   []target.ClusterCoverage{{ClusterID: "c1", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:     []target.OwnerObservation{{ClusterID: "c1", Owner: owner}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{ClusterID: "c1", Version: "v1", Kind: "Pod",
			Resource: "pods", Namespace: "default", Name: "api", UID: "pod-uid-reval"}, ResourceVersion: "1"}},
	}
	if _, err := pa.graph.Target.PublishSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	key := credential.Key{ClusterID: "c1", Scope: credential.ScopeUser, OwnerID: user.ID}
	if _, err := pa.graph.Credentials.Put(ctx, credential.Record{
		Meta: credential.Meta{Key: key, Kind: credential.KindStatic}, Secret: []byte("reval-secret")}, 0); err != nil {
		t.Fatal(err)
	}
	f := &revalFixture{t: t, pa: pa, user: user, catalog: catalog, root: root, group: group, credKey: key, snapshotRef: snapshot.ID}
	f.plan = f.commit("reval-commit")
	f.rebuild()
	return f
}

// draft creates a new Plan Draft over the fixture's snapshot.
func (f *revalFixture) draft() plan.Draft {
	f.t.Helper()
	raw, _ := json.Marshal(map[string]any{"kind": "Pod", "namespace": "default", "name": "api"})
	operation, _, err := (plan.CatalogAdapter{Catalog: f.catalog}).NormalizeOperation(context.Background(),
		plan.OperationRef{ID: "incident.investigate", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "incident.open", Version: 1}, CanonicalInputs: raw}})
	if err != nil {
		f.t.Fatal(err)
	}
	d, err := f.pa.app.CreatePlanDraft(plan.Payload{Operation: operation, Target: plan.TargetBinding{SnapshotRef: f.snapshotRef}})
	if err != nil {
		f.t.Fatal(err)
	}
	return d
}

// commit creates and commits a new Plan.
func (f *revalFixture) commit(key string) plan.Plan {
	f.t.Helper()
	d := f.draft()
	p, err := f.pa.app.CommitPlanDraft(d.ID, d.Revision, key)
	if err != nil {
		f.t.Fatal(err)
	}
	return p
}

// rebuild composes the revalidator exactly as the production Desktop runtime does (desktopRunParts).
func (f *revalFixture) rebuild() {
	f.t.Helper()
	recorder, err := store.OpenCriticalRecorder(store.NewFile(f.root))
	if err != nil {
		f.t.Fatal(err)
	}
	a := f.pa.app
	parts, err := desktopRunParts(DesktopRunRuntimeDeps{
		Graph: f.pa.graph, CurrentUser: func() (*auth.UserInfo, error) { return a.auth.Current() }, UserStore: a.auth,
		Autonomy: f.pa.graph.Autonomy, Profiles: f.pa.graph.Autonomy, Bindings: f.pa.graph.Autonomy,
		Recorder: recorder, Catalog: f.catalog,
		TargetOwners:            store.NewTargetOwnership(a.store),
		ProcessingAuthorization: a.planGrantEvaluator,
	})
	if err != nil {
		f.t.Fatal(err)
	}
	f.facts = parts.Facts
	version, _ := f.catalog.Version()
	f.reval = NewDesktopFactRevalidator(DesktopFactRevalidatorDeps{
		Graph: f.pa.graph, UserStore: a.auth, CatalogVersion: version,
		FenceValidator: plan.SharedFenceRevisionValidator{Coordinator: f.pa.graph.Coord,
			CurrentUser: func() (*auth.UserInfo, error) { return a.auth.Current() }, RequireLocalUser: true,
			CatalogVersion: f.catalog.Version, SkipFenceRevision: true},
		Autonomy: f.pa.graph.Autonomy, Profiles: f.pa.graph.Autonomy, Bindings: f.pa.graph.Autonomy,
		TargetOwners: store.NewTargetOwnership(a.store), Outcomes: recorder,
		ProcessingAuthorization: a.planGrantEvaluator,
	})
}

type desktopTestTriggerAuthorizer struct{}

func (desktopTestTriggerAuthorizer) AuthorizeTriggerSourceMutation(context.Context, identity.ActorRef, string, string) error {
	return nil
}

type desktopTestProcessingVerifier struct{ facts run.AutonomousProcessingFacts }

func (v desktopTestProcessingVerifier) VerifyProcessing(context.Context, run.OwnerScope, string) (run.AutonomousProcessingFacts, error) {
	return v.facts, nil
}

type desktopTestExactTarget struct{ target trigger.ExactTarget }

func (r desktopTestExactTarget) ResolveFresh(context.Context, trigger.ProcessingContext) (trigger.ExactTarget, error) {
	return r.target, nil
}

type desktopTestScheduledRevalidator struct{}

func (desktopTestScheduledRevalidator) ValidateScheduledForExecution(context.Context, plan.OwnerScope, plan.Plan) error {
	return nil
}

func TestDesktopPlanAndRunCommitValidatorsRecheckProcessingGrant(t *testing.T) {
	f := newRevalFixture(t)
	a := f.pa.app
	recorder, err := store.OpenCriticalRecorder(store.NewFile(f.root))
	if err != nil {
		t.Fatal(err)
	}
	identities, err := a.newDesktopIdentityService(f.pa.graph, recorder)
	if err != nil {
		t.Fatal(err)
	}
	outcomes, ok := recorder.(authorization.OutcomeReader)
	if !ok {
		t.Fatal("production Critical Audit recorder does not expose outcomes")
	}
	owners := store.NewTargetOwnership(a.store)
	evaluator, err := authorization.NewEvaluator(authorization.Deps{
		Grants: f.pa.graph.Authorization, Delegations: f.pa.graph.Authorization,
		Owners:          desktopAuthorizationOwners{clusters: a.store.Clusters(), owners: owners, coord: f.pa.graph.Coord},
		Principals:      desktopIdentityStateReader{identities: identities},
		PrincipalOwners: desktopPrincipalOwners{identities: identities},
		Actions:         desktopActionFactsResolver{catalog: a.planCatalog},
		Outcomes:        outcomes, Clock: authorization.ClockFunc(time.Now),
	})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := a.CreateDesktopTriggerProcessorPrincipal("processing-grant-principal")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.pa.graph.OpenTriggers(recorder); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	principalRef := identity.PrincipalRef{Kind: identity.PrincipalService, ID: principal.ID, OrgID: target.LocalOrgID}
	source := trigger.Source{ID: "commit-fence-source", OrganizationID: target.LocalOrgID, SourceType: "webhook",
		Principal: principalRef, KeyID: "commit-fence-key", PublicKey: make([]byte, ed25519.PublicKeySize),
		AllowedEvents: []trigger.EventVersion{{Type: "deployment.changed", Version: "1"}},
		Mappings: map[string][]trigger.ActionCandidate{"deployment.changed@1": {{CatalogID: "incident.open", Version: 1,
			OperationID: "incident.investigate", OperationVersion: 1, InputTemplate: json.RawMessage(`{}`)}}},
		TargetBindings: map[string]trigger.TargetBinding{"target-ref": {SnapshotRef: f.snapshotRef}},
		MaxEventAge:    time.Hour, RateLimitPerMinute: 10, State: trigger.SourceEnabled, Revision: 1,
		CreatedAt: now, UpdatedAt: now, MutationID: "commit-fence-source-create", LastAuditEventID: "commit-fence-source-audit"}
	manager := trigger.RegistryManager{Authorizer: desktopTestTriggerAuthorizer{}, Repository: f.pa.graph.Triggers, Audit: recorder}
	if _, err := manager.Put(context.Background(), source, 0, identity.ActorRef{Kind: identity.ActorUser, ID: f.user.ID},
		source.MutationID, source.LastAuditEventID); err != nil {
		t.Fatal(err)
	}
	payloadHash := sha256.Sum256([]byte("payload"))
	event := trigger.Trigger{SourceID: source.ID, SourceType: source.SourceType, OrganizationID: source.OrganizationID,
		TriggerID: "commit-fence-receipt", EventType: "deployment.changed", EventVersion: "1", ObservedAt: now,
		TargetReference: trigger.TargetReference{Reference: "target-ref"}, CorrelationID: "commit-fence-correlation",
		PayloadDigest:  "sha256:" + hex.EncodeToString(payloadHash[:]),
		SourceRevision: source.Revision, KeyID: source.KeyID, AuthenticatedAt: now}
	if _, err := f.pa.graph.Triggers.Accept(context.Background(), event); err != nil {
		t.Fatal(err)
	}
	var receipt trigger.Receipt
	receipt, err = f.pa.graph.Triggers.Claim(context.Background(), target.LocalOrgID, source.ID, event.TriggerID, "commit-fence-worker", time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	ingress := &trigger.Ingress{Registry: f.pa.graph.Triggers, Inbox: f.pa.graph.Triggers}
	processing, err := ingress.ProcessingContext(context.Background(), receipt)
	if err != nil {
		t.Fatal(err)
	}
	grant, err := a.CreateDesktopTriggerProcessingGrant(principal.ID, "c1",
		time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "processing-grant-active")
	if err != nil {
		t.Fatal(err)
	}
	processor := plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: principal.ID, Revision: principal.Revision}
	expected := plan.ProcessingAuthorizationProvenance{
		OperationID: authorization.ProcessingOperationID, ActionID: authorization.ProcessingActionID,
		PrincipalRevision: principal.Revision, Grants: []plan.AuthorizationRevision{{ID: grant.ID, Revision: grant.Revision}},
	}
	targetFacts := trigger.ExactTarget{SnapshotRef: f.snapshotRef, ClusterID: "c1", APIVersion: "v1", Kind: "Pod",
		Resource: "pods", Namespace: "default", Name: "api", UID: "pod-uid-reval"}
	receiptDigest, err := trigger.ReceiptDigest(receipt)
	if err != nil {
		t.Fatal(err)
	}
	facts := run.AutonomousProcessingFacts{Owner: run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID},
		TriggerID: receipt.TriggerID, SourceID: receipt.SourceID, SourceType: receipt.SourceType, SourceEnabled: true,
		SourceRevision: receipt.SourceRevision, MappingDigest: processing.MappingDigest(), ReceiptID: receipt.ID,
		ReceiptDigest: receiptDigest, ReceiptState: string(trigger.ReceiptProcessing), FencingEpoch: receipt.FencingEpoch,
		Processor: processor, ProcessorAuthorized: true}
	resolve := desktopTestExactTarget{target: targetFacts}
	planRecord := f.plan
	planRecord.Payload.Autonomous = &plan.AutonomousProvenance{
		SchemaVersion: plan.AutonomousProvenanceVersion,
		Source: plan.SourceProvenance{ID: receipt.SourceID, Type: receipt.SourceType, OrganizationID: receipt.OrganizationID,
			Revision: receipt.SourceRevision, MappingDigest: processing.MappingDigest()},
		Trigger: plan.TriggerProvenance{ID: receipt.TriggerID, EventType: receipt.EventType, EventVersion: 1,
			ObservedAt: receipt.ObservedAt, CorrelationID: receipt.CorrelationID, PayloadDigest: receipt.PayloadDigest},
		SourcePrincipal: processor, ProcessorPrincipal: processor,
		Receipt: plan.ReceiptProvenance{ID: receipt.ID, Digest: receiptDigest, State: string(trigger.ReceiptProcessing), FencingEpoch: receipt.FencingEpoch},
		Target: autonomy.TargetRef{ClusterID: targetFacts.ClusterID, APIVersion: targetFacts.APIVersion, Kind: targetFacts.Kind,
			APIResource: targetFacts.Resource, Namespace: targetFacts.Namespace, Name: targetFacts.Name, UID: targetFacts.UID},
		ProcessingAuthorization: expected,
	}
	planRecord.Payload.Provenance.TriggerKind = plan.TriggerKindAutonomous
	planRecord.Payload.Provenance.TriggerRef = receipt.TriggerID
	planRecord.Payload.Autonomous.ProcessingAuthorization = expected
	planValidator := desktopAutonomousPlanCommitValidator{verifier: desktopTestProcessingVerifier{facts}, targets: resolve, authorization: evaluator}
	runBinding := &run.AutonomousRunBinding{SourceID: receipt.SourceID, SourceRevision: receipt.SourceRevision,
		MappingDigest: processing.MappingDigest(), ReceiptID: receipt.ID, ReceiptDigest: receiptDigest,
		FencingEpoch: receipt.FencingEpoch, Processor: processor, ProcessingAuthorization: expected}
	runValidator := desktopAutonomousRunCommitValidator{verifier: desktopTestProcessingVerifier{facts}, targets: resolve,
		authorization: evaluator, ingress: ingress, receipts: f.pa.graph.Triggers, revalidator: desktopTestScheduledRevalidator{}}
	checkBoth := func(wantErr bool) {
		t.Helper()
		planErr := f.pa.graph.Coord.WithExclusive(context.Background(), func(ctx context.Context) error {
			return planValidator.ValidateAutonomousPlan(ctx, plan.AutonomousCommitRequest{
				CommitRequest: plan.CommitRequest{Plan: planRecord}, Processing: processing, Processor: processor,
			})
		})
		if (planErr != nil) != wantErr {
			t.Fatalf("Plan commit validator error = %v, wantErr=%t", planErr, wantErr)
		}
		runErr := f.pa.graph.Coord.WithExclusive(context.Background(), func(ctx context.Context) error {
			return runValidator.ValidateAutonomousRun(ctx, run.CreateRunRequest{Plan: planRecord, Autonomous: runBinding})
		})
		if (runErr != nil) != wantErr {
			t.Fatalf("Run commit validator error = %v, wantErr=%t", runErr, wantErr)
		}
	}
	checkBoth(false)
	if _, err := a.RevokeDesktopTriggerProcessingGrant(grant.ID, grant.Revision, "processing-grant-revoke"); err != nil {
		t.Fatal(err)
	}
	checkBoth(true)

	expiresAt := time.Now().UTC().Add(4 * time.Second).Truncate(time.Second)
	expiring, err := a.CreateDesktopTriggerProcessingGrant(principal.ID, "c1", expiresAt.Format(time.RFC3339), "processing-grant-expiring")
	if err != nil {
		t.Fatal(err)
	}
	expected.Grants = []plan.AuthorizationRevision{{ID: expiring.ID, Revision: expiring.Revision}}
	planRecord.Payload.Autonomous.ProcessingAuthorization = expected
	runBinding.ProcessingAuthorization = expected
	checkBoth(false)
	time.Sleep(time.Until(expiresAt) + 25*time.Millisecond)
	checkBoth(true)
}

func TestDesktopAutonomousLocalPermissionIsRevalidated(t *testing.T) {
	f := newRevalFixture(t)
	a := f.pa.app
	principal, err := a.CreateDesktopTriggerProcessorPrincipal("local-perm-principal")
	if err != nil {
		t.Fatal(err)
	}
	grant, err := a.CreateDesktopLocalPermissionGrant(principal.ID, "c1", time.Now().UTC().Add(time.Hour).Format(time.RFC3339), "local-perm-create")
	if err != nil {
		t.Fatal(err)
	}
	p := f.plan
	p.Payload.Autonomous = &plan.AutonomousProvenance{
		SourcePrincipal: plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: principal.ID, Revision: principal.Revision},
		Target:          autonomy.TargetRef{ClusterID: "c1"},
	}
	check := func(revision uint64) error {
		return f.pa.graph.Coord.WithExclusive(context.Background(), func(ctx context.Context) error {
			return f.reval.validateAutonomousLocalPermission(ctx, p, grant.ID, revision)
		})
	}
	if err := check(grant.Revision); err != nil {
		t.Fatalf("active, audited grant should validate: %v", err)
	}
	revoked, err := a.RevokeDesktopLocalPermissionGrant(grant.ID, grant.Revision, "local-perm-revoke")
	if err != nil {
		t.Fatal(err)
	}
	if err := check(grant.Revision); err == nil {
		t.Fatal("revoked or revision-changed LocalPermissionGrant was accepted")
	}
	if err := check(revoked.Revision); err == nil {
		t.Fatal("revoked LocalPermissionGrant was accepted at its new revision")
	}

	expired, err := a.CreateDesktopLocalPermissionGrant(principal.ID, "c1", time.Now().UTC().Add(-time.Hour).Format(time.RFC3339), "local-perm-expired")
	if err == nil {
		t.Fatalf("expired grant creation should fail closed at service: %+v", expired)
	}
}

func (f *revalFixture) full() error {
	return f.facts.ValidateExecutionFacts(context.Background(), desktopLocalOwner, f.plan)
}

func (f *revalFixture) direct(owner plan.OwnerScope, p plan.Plan) error {
	return f.pa.graph.Coord.WithExclusive(context.Background(), func(locked context.Context) error {
		return f.reval.ValidateForExecution(locked, owner, p)
	})
}

func TestDesktopFactRevalidatorAcceptsTheUntouchedCommittedPlan(t *testing.T) {
	f := newRevalFixture(t)
	if err := f.full(); err != nil {
		t.Fatalf("a fresh committed Plan must validate through the production fact chain: %v", err)
	}
	if err := f.direct(desktopLocalOwner, f.plan); err != nil {
		t.Fatalf("direct revalidation of the committed Plan: %v", err)
	}
}

// asSecondAdmin signs the plan's user out and signs in as another administrator, who may then change the
// plan user. The plan user stays the Plan's identity.
func (f *revalFixture) asSecondAdmin() {
	f.t.Helper()
	a := f.pa.app
	const pw = "second-admin-password-1"
	if _, err := a.auth.CreateUser("ops", lifecyclePassword, auth.RoleAdmin); err != nil {
		f.t.Fatal(err)
	}
	a.auth.Logout()
	if _, err := a.auth.Login(context.Background(), "ops", lifecyclePassword); err != nil {
		f.t.Fatal(err)
	}
	if err := a.auth.ChangePassword(context.Background(), lifecyclePassword, pw); err != nil {
		f.t.Fatal(err)
	}
}

// sessionlessRevalidator builds a revalidator whose fence validator reads the plan user from the user
// directory instead of the UI session, so the per-fact checks themselves are what is exercised.
func (f *revalFixture) sessionlessDirect() error {
	a := f.pa.app
	lookup := func() (*auth.UserInfo, error) {
		users, err := a.auth.ListUsers()
		if err != nil {
			return nil, err
		}
		for i := range users {
			if users[i].ID == f.user.ID {
				return &users[i], nil
			}
		}
		return nil, auth.ErrUserNotFound
	}
	version, _ := f.catalog.Version()
	r := NewDesktopFactRevalidator(DesktopFactRevalidatorDeps{
		Graph: f.pa.graph, UserStore: a.auth, CatalogVersion: version,
		FenceValidator: plan.SharedFenceRevisionValidator{Coordinator: f.pa.graph.Coord, CurrentUser: lookup,
			RequireLocalUser: true, CatalogVersion: f.catalog.Version, SkipFenceRevision: true},
		Autonomy: f.pa.graph.Autonomy, Profiles: f.pa.graph.Autonomy, Bindings: f.pa.graph.Autonomy,
		TargetOwners: store.NewTargetOwnership(a.store),
	})
	return f.pa.graph.Coord.WithExclusive(context.Background(), func(locked context.Context) error {
		return r.ValidateForExecution(locked, desktopLocalOwner, f.plan)
	})
}

func mustDeny(t *testing.T, what string, err error) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: execution facts were accepted; the check must fail closed", what)
	}
}

func TestDesktopRevalidatorDeniesChangedLocalUser(t *testing.T) {
	ctx := context.Background()
	t.Run("disabled user", func(t *testing.T) {
		f := newRevalFixture(t)
		f.asSecondAdmin()
		if err := f.sessionlessDirect(); err != nil {
			t.Fatalf("baseline with the plan user in the directory: %v", err)
		}
		if _, err := f.pa.app.auth.SetDisabled(f.user.ID, true); err != nil {
			t.Fatal(err)
		}
		mustDeny(t, "inactive user", f.sessionlessDirect())
		mustDeny(t, "inactive user fact", f.reval.ValidateFact(ctx, securitygate.LocalUserFact{UserID: f.user.ID}))
	})
	t.Run("deleted user", func(t *testing.T) {
		f := newRevalFixture(t)
		f.asSecondAdmin()
		if err := f.pa.app.auth.DeleteUser(f.user.ID); err != nil {
			t.Fatal(err)
		}
		mustDeny(t, "deleted user", f.reval.ValidateFact(ctx, securitygate.LocalUserFact{UserID: f.user.ID}))
		mustDeny(t, "deleted user RBAC", f.reval.ValidateFact(ctx, securitygate.LocalUserRBACFact{UserID: f.user.ID, ExpectedDigest: "sha256:x"}))
		mustDeny(t, "deleted user plan", f.sessionlessDirect())
	})
	t.Run("logout", func(t *testing.T) {
		f := newRevalFixture(t)
		if err := f.full(); err != nil {
			t.Fatal(err)
		}
		f.pa.app.auth.Logout()
		// The per-fact source is session independent, but the production chain keeps the sign-in
		// fence: after logout nothing continues on a stale identity.
		mustDeny(t, "logout", f.full())
		if err := f.reval.ValidateFact(ctx, securitygate.LocalUserFact{UserID: f.user.ID}); err != nil {
			t.Fatalf("the user directory lookup must not depend on the UI session: %v", err)
		}
	})
	t.Run("different user id", func(t *testing.T) {
		f := newRevalFixture(t)
		mustDeny(t, "other user", f.reval.ValidateFact(ctx, securitygate.LocalUserFact{UserID: "somebody-else"}))
		mustDeny(t, "empty user", f.reval.ValidateFact(ctx, securitygate.LocalUserFact{}))
	})
}

func TestDesktopRevalidatorDeniesChangedRBAC(t *testing.T) {
	ctx := context.Background()
	t.Run("role downgrade changes the digest", func(t *testing.T) {
		f := newRevalFixture(t)
		f.asSecondAdmin()
		if err := f.sessionlessDirect(); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pa.app.auth.UpdateRole(f.user.ID, auth.RoleOperator); err != nil { // permissions revoked
			t.Fatal(err)
		}
		mustDeny(t, "revoked permissions", f.sessionlessDirect())
	})
	t.Run("wrong, empty and missing digest", func(t *testing.T) {
		f := newRevalFixture(t)
		mustDeny(t, "foreign digest", f.reval.ValidateFact(ctx, securitygate.LocalUserRBACFact{UserID: f.user.ID, ExpectedDigest: "sha256:deadbeef"}))
		mustDeny(t, "empty digest", f.reval.ValidateFact(ctx, securitygate.LocalUserRBACFact{UserID: f.user.ID}))
		mustDeny(t, "constant 1 is not a digest", f.reval.ValidateFact(ctx, securitygate.LocalUserRBACFact{UserID: f.user.ID, ExpectedDigest: "1"}))
	})
	t.Run("authorization source failure", func(t *testing.T) {
		f := newRevalFixture(t)
		if err := f.full(); err != nil {
			t.Fatal(err)
		}
		f.reval.userStore = failingUserStore{}
		mustDeny(t, "source failure after a successful check", f.direct(desktopLocalOwner, f.plan))
	})
}

type failingUserStore struct{}

func (failingUserStore) GetLocalUserForBackgroundCheck(string) (*auth.LocalUserInfo, error) {
	return nil, errors.New("directory unavailable")
}

func TestDesktopRevalidatorDeniesChangedTargetGroup(t *testing.T) {
	ctx := context.Background()
	actor := target.Actor{Kind: target.ActorUser}
	t.Run("revision change", func(t *testing.T) {
		f := newRevalFixture(t)
		actor.ID = f.user.ID
		content := target.GroupContent{Name: "reval-2", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: "c1", Version: "v1", Kind: "Pod", Namespace: "default", Name: "api"}}}}
		if _, err := f.pa.app.target.UpdateGroup(ctx, actor, f.group.ID, f.group.Revision, content); err != nil {
			t.Fatal(err)
		}
		mustDeny(t, "target group revision changed", f.full())
		mustDeny(t, "target group revision changed (direct)", f.direct(desktopLocalOwner, f.plan))
	})
	t.Run("deactivation", func(t *testing.T) {
		f := newRevalFixture(t)
		actor.ID = f.user.ID
		if _, err := f.pa.app.target.DeactivateGroup(ctx, actor, f.group.ID, f.group.Revision); err != nil {
			t.Fatal(err)
		}
		mustDeny(t, "target group deactivated", f.full())
	})
	t.Run("missing expected revision and foreign group", func(t *testing.T) {
		f := newRevalFixture(t)
		mustDeny(t, "zero revision never skips the comparison",
			f.reval.ValidateFact(ctx, securitygate.ClusterFact{ClusterID: f.group.ID, Revision: 0}))
		mustDeny(t, "off-by-one revision",
			f.reval.ValidateFact(ctx, securitygate.ClusterFact{ClusterID: f.group.ID, Revision: f.group.Revision + 1}))
		mustDeny(t, "unknown group",
			f.reval.ValidateFact(ctx, securitygate.ClusterFact{ClusterID: "no-such-group", Revision: 1}))
		if err := f.reval.ValidateFact(ctx, securitygate.ClusterFact{ClusterID: f.group.ID, Revision: f.group.Revision}); err != nil {
			t.Fatalf("the exact revision must be accepted: %v", err)
		}
	})
}

func TestDesktopRevalidatorDeniesChangedCredentialBinding(t *testing.T) {
	ctx := context.Background()
	put := func(f *revalFixture, key credential.Key, exp *time.Time) {
		f.t.Helper()
		if _, err := f.pa.graph.Credentials.Put(ctx, credential.Record{
			Meta: credential.Meta{Key: key, Kind: credential.KindStatic, ExpiresAt: exp}, Secret: []byte("x")}, credential.AnyVersion); err != nil {
			f.t.Fatal(err)
		}
	}
	t.Run("rotated version", func(t *testing.T) {
		f := newRevalFixture(t)
		put(f, f.credKey, nil)
		mustDeny(t, "credential version changed", f.full())
	})
	t.Run("revoked", func(t *testing.T) {
		f := newRevalFixture(t)
		if _, err := f.pa.graph.Credentials.Revoke(ctx, credential.RevokeFilter{ClusterID: "c1", OwnerID: f.user.ID, Scope: credential.ScopeUser}); err != nil {
			t.Fatal(err)
		}
		mustDeny(t, "credential revoked", f.full())
	})
	t.Run("another cluster or another owner is not evidence", func(t *testing.T) {
		f := newRevalFixture(t)
		if err := f.pa.graph.Credentials.Delete(ctx, f.credKey); err != nil {
			t.Fatal(err)
		}
		put(f, credential.Key{ClusterID: "c2", Scope: credential.ScopeUser, OwnerID: f.user.ID}, nil)
		put(f, credential.Key{ClusterID: "c1", Scope: credential.ScopeUser, OwnerID: "someone-else"}, nil)
		put(f, credential.Key{ClusterID: "c1", Scope: credential.ScopeTeam, OwnerID: f.user.ID}, nil)
		mustDeny(t, "valid credentials that are not the Plan's credential", f.full())
	})
	t.Run("expired", func(t *testing.T) {
		f := newRevalFixture(t)
		exp := time.Now().Add(-time.Hour)
		if _, err := f.pa.graph.Credentials.Put(ctx, credential.Record{
			Meta: credential.Meta{Key: f.credKey, Kind: credential.KindStatic, ExpiresAt: &exp}, Secret: []byte("x")}, credential.AnyVersion); err != nil {
			t.Skipf("the store refuses an already expired record, covered by the version check: %v", err)
		}
		mustDeny(t, "expired credential", f.full())
	})
	t.Run("zero or wrong expected version", func(t *testing.T) {
		f := newRevalFixture(t)
		mustDeny(t, "zero version", f.reval.ValidateFact(ctx, securitygate.ClusterCredentialsFact{ClusterID: "c1", LocalUserID: f.user.ID}))
		mustDeny(t, "no user", f.reval.ValidateFact(ctx, securitygate.ClusterCredentialsFact{ClusterID: "c1", CredentialVersion: 1}))
		mustDeny(t, "wrong version", f.reval.ValidateFact(ctx, securitygate.ClusterCredentialsFact{ClusterID: "c1", LocalUserID: f.user.ID, CredentialVersion: 99}))
		mustDeny(t, "wrong cluster", f.reval.ValidateFact(ctx, securitygate.ClusterCredentialsFact{ClusterID: "c2", LocalUserID: f.user.ID, CredentialVersion: 1}))
	})
}

func TestDesktopRevalidatorEnforcesTenantAndPlanBinding(t *testing.T) {
	ctx := context.Background()
	f := newRevalFixture(t)
	other := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "other-org"}
	team := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: target.LocalOrgID, TeamID: "t1"}
	mustDeny(t, "owner argument of another organization", f.direct(other, f.plan))
	mustDeny(t, "owner argument is a team", f.direct(team, f.plan))
	mustDeny(t, "empty owner argument", f.direct(plan.OwnerScope{}, f.plan))
	foreign := f.plan
	foreign.Owner = other
	mustDeny(t, "Plan of another tenant", f.direct(desktopLocalOwner, foreign))
	tampered := f.plan
	tampered.Digest = "sha256:" + string(make([]byte, 0)) + "0000000000000000000000000000000000000000000000000000000000000000"
	mustDeny(t, "wrong Plan digest", f.direct(desktopLocalOwner, tampered))
	revs := f.plan
	revs.Payload.Revisions.Items = revs.Payload.Revisions.Items[1:]
	mustDeny(t, "revision vector with a removed item", f.direct(desktopLocalOwner, revs))
	unknown := plan.Plan{ID: "no-such-plan", Owner: desktopLocalOwner}
	mustDeny(t, "Plan absent from the repository", f.direct(desktopLocalOwner, unknown))

	ident := f.plan.Payload.Identities[0]
	for name, fact := range map[string]securitygate.PlanBindingFact{
		"other local user": {PlanID: f.plan.ID, LocalUserID: "x", ClusterID: ident.ClusterID, CredentialVersion: ident.CredentialVersion},
		"other cluster":    {PlanID: f.plan.ID, LocalUserID: ident.LocalUserID, ClusterID: "c2", CredentialVersion: ident.CredentialVersion},
		"other version":    {PlanID: f.plan.ID, LocalUserID: ident.LocalUserID, ClusterID: ident.ClusterID, CredentialVersion: ident.CredentialVersion + 1},
		"zero version":     {PlanID: f.plan.ID, LocalUserID: ident.LocalUserID, ClusterID: ident.ClusterID},
		"missing cluster":  {PlanID: f.plan.ID, LocalUserID: ident.LocalUserID, CredentialVersion: ident.CredentialVersion},
		"other plan":       {PlanID: "nope", LocalUserID: ident.LocalUserID, ClusterID: ident.ClusterID, CredentialVersion: ident.CredentialVersion},
	} {
		mustDeny(t, "plan binding: "+name, f.reval.ValidateFact(ctx, fact))
	}
	if err := f.reval.ValidateFact(ctx, securitygate.PlanBindingFact{PlanID: f.plan.ID, LocalUserID: ident.LocalUserID,
		ClusterID: ident.ClusterID, CredentialVersion: ident.CredentialVersion}); err != nil {
		t.Fatalf("the exact binding must be accepted: %v", err)
	}
	mustDeny(t, "unknown fact kind", f.reval.ValidateFact(ctx, unknownFact{}))
	mustDeny(t, "fence fact without a vector", f.reval.ValidateFact(ctx, securitygate.PlanRevisionFenceFact{PlanID: f.plan.ID, Revision: 1}))
}

type unknownFact struct{}

func (unknownFact) Kind() securitygate.FactKind { return "mystery" }
func (unknownFact) Key() string                 { return "mystery" }

// The expected-revision derivation is the completeness rule: unknown, missing, duplicate and
// zero-valued items, multiple users, technical identities and duplicate clusters are all refused.
func TestDesktopExpectedRevisionDerivationFailsClosed(t *testing.T) {
	f := newRevalFixture(t)
	version, _ := f.catalog.Version()
	if _, _, _, err := expectedDesktopRevisions(f.plan, version, false); err != nil {
		t.Fatalf("the real Plan must derive a complete set: %v", err)
	}
	clone := func() plan.Plan {
		p := f.plan
		p.Payload.Identities = append([]plan.IdentityBinding(nil), p.Payload.Identities...)
		p.Payload.Revisions.Items = append([]plan.Revision(nil), p.Payload.Revisions.Items...)
		return p
	}
	cases := map[string]func(*plan.Plan){
		"zero target revision":       func(p *plan.Plan) { p.Payload.Target.TargetGroupRevision = 0 },
		"missing target group":       func(p *plan.Plan) { p.Payload.Target.TargetGroupID = "" },
		"zero credential version":    func(p *plan.Plan) { p.Payload.Identities[0].CredentialVersion = 0 },
		"no identity":                func(p *plan.Plan) { p.Payload.Identities = nil },
		"technical identity":         func(p *plan.Plan) { p.Payload.Identities[0].Kind = plan.IdentityBindingTechnical },
		"duplicate cluster identity": func(p *plan.Plan) { p.Payload.Identities = append(p.Payload.Identities, p.Payload.Identities[0]) },
		"second local user": func(p *plan.Plan) {
			second := p.Payload.Identities[0]
			second.ClusterID, second.LocalUserID = "c2", "another-user"
			p.Payload.Identities = append(p.Payload.Identities, second)
		},
		"missing rbac item": func(p *plan.Plan) {
			var kept []plan.Revision
			for _, it := range p.Payload.Revisions.Items {
				if it.Domain != "local-user-rbac" {
					kept = append(kept, it)
				}
			}
			p.Payload.Revisions.Items = kept
		},
		"rbac value is not 1": func(p *plan.Plan) {
			for i := range p.Payload.Revisions.Items {
				if p.Payload.Revisions.Items[i].Domain == "local-user-rbac" {
					p.Payload.Revisions.Items[i].Value = 2
				}
			}
		},
		"missing fence":   func(p *plan.Plan) { p.Payload.Revisions.FenceRevision = 0 },
		"foreign catalog": func(p *plan.Plan) { p.Payload.CatalogVersion = "other-catalog" },
	}
	for name, mutate := range cases {
		p := clone()
		mutate(&p)
		if _, _, _, err := expectedDesktopRevisions(p, version, false); err == nil {
			t.Errorf("%s: an incomplete or contradictory Plan produced an expected-revision set", name)
		}
	}
}

func TestDesktopRevalidatorDeniesMissingCommittedTargetSnapshot(t *testing.T) {
	f := newRevalFixture(t)
	sum := sha256.Sum256([]byte(f.snapshotRef))
	path := filepath.Join(f.root, "target", "target-snapshots", hex.EncodeToString(sum[:])+".json")
	if err := os.Remove(path); err != nil {
		t.Fatalf("remove target snapshot fixture: %v", err)
	}
	mustDeny(t, "missing immutable target snapshot", f.full())
}

func TestExpectedDesktopRevisionsAcceptsTechnicalIdentityAndGrantBinding(t *testing.T) {
	p := plan.Plan{Payload: plan.Payload{
		CatalogVersion: "catalog-1",
		Provenance:     plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "user-1"}},
		Target:         plan.TargetBinding{TargetGroupID: "group-1", TargetGroupRevision: 2},
		Identities: []plan.IdentityBinding{{
			Kind: plan.IdentityBindingTechnical, PrincipalRef: "c2VydmljZQBzZXJ2aWNlLTE",
			PrincipalRevision: 3, CredentialBindingRef: "binding-1", CredentialBindingRevision: 4,
			CredentialVersion: 5, ClusterID: "cluster-1",
		}},
		Revisions: plan.RevisionVector{
			FenceDomain: "local", FenceRevision: 7,
			Items: []plan.Revision{
				{Domain: "local-user", Ref: "user-1", Value: 1},
				{Domain: "local-user-rbac", Ref: "rbac-digest", Value: 1},
				{Domain: "grant", Ref: "grant-1", Value: 9},
				{Domain: "delegation", Ref: "delegation-1", Value: 10},
			},
		},
	}}
	expected, userID, rbacDigest, err := expectedDesktopRevisions(p, "catalog-1", false)
	if err != nil {
		t.Fatalf("expectedDesktopRevisions: %v", err)
	}
	if userID != "user-1" || rbacDigest != "rbac-digest" {
		t.Fatalf("technical Plan lost initiator RBAC facts: user=%q rbac=%q", userID, rbacDigest)
	}
	scheduled, scheduledUser, scheduledRBAC, err := expectedDesktopRevisions(p, "catalog-1", true)
	if err != nil {
		t.Fatalf("scheduled technical Plan: %v", err)
	}
	if scheduledUser != "" || scheduledRBAC != "" || scheduled["local-user/user-1"] != 0 || scheduled["local-user-rbac/rbac-digest"] != 0 || scheduled["grant/grant-1"] != 9 {
		t.Fatalf("scheduled revisions retained creator authority or lost grant checks: user=%q rbac=%q facts=%v", scheduledUser, scheduledRBAC, scheduled)
	}
	for key, want := range map[string]uint64{
		"local-user/user-1":                           1,
		"local-user-rbac/rbac-digest":                 1,
		"technical-principal/c2VydmljZQBzZXJ2aWNlLTE": 3,
		"technical-binding/binding-1":                 4,
		"technical-credential/cluster-1":              5,
		"grant/grant-1":                               9,
		"delegation/delegation-1":                     10,
	} {
		if expected[key] != want {
			t.Fatalf("revision %s = %d, want %d", key, expected[key], want)
		}
	}
	p.Payload.Revisions.Items = []plan.Revision{
		{Domain: "local-user", Ref: "user-1", Value: 1},
		{Domain: "local-user-rbac", Ref: "rbac-digest", Value: 1},
		{Domain: "delegation", Ref: "delegation-1", Value: 10},
	}
	if _, _, _, err := expectedDesktopRevisions(p, "catalog-1", false); err == nil {
		t.Fatal("technical Plan without a grant revision was accepted")
	}
}
