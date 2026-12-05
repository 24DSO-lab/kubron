// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

const lifecyclePassword = "phase3-lifecycle-password"

type productionPlanApp struct {
	app   *App
	graph *phase3file.Store
}

func openProductionPlanApp(t *testing.T, root string, sealer *credential.Sealer, catalog *actioncatalog.Catalog, login string, password string) productionPlanApp {
	t.Helper()
	graph, err := phase3file.OpenRepositories(root, sealer)
	if err != nil {
		t.Fatalf("OpenRepositories: %v", err)
	}
	st := store.WithPhase3Graph(store.NewFile(root), graph)
	if st == nil {
		t.Fatal("could not compose the production Phase 3 store graph")
	}
	a := NewApp(nil)
	SetStore(a, st)
	SetPlanCatalog(a, catalog)
	a.initAuthWith(st)
	if a.authErr != nil {
		t.Fatalf("initialize authentication: %v", a.authErr)
	}
	if login == "" {
		if _, err := a.auth.Setup("admin", password); err != nil {
			t.Fatalf("setup local administrator: %v", err)
		}
	} else if _, err := a.auth.Login(context.Background(), login, password); err != nil {
		t.Fatalf("login %q: %v", login, err)
	}
	current := func() (*auth.UserInfo, error) { return a.auth.Current() }
	validator := plan.SharedFenceRevisionValidator{
		Coordinator: graph.Coord, CurrentUser: current, RequireLocalUser: true,
		CatalogVersion: catalog.Version,
	}
	if err := graph.OpenPlans(validator, time.Now); err != nil {
		t.Fatalf("OpenPlans with production SharedFenceRevisionValidator: %v", err)
	}
	// Verify the production dependencies before invoking the same initializers as App.startup.
	if graph.Autonomy == nil || graph.Credentials == nil || graph.Identity == nil || graph.Authorization == nil || graph.Plans == nil {
		t.Fatalf("production Phase 3 graph is incomplete: %+v", graph)
	}
	a.initTarget()
	if a.targetErr != nil {
		t.Fatalf("compose production Target Service: %v", a.targetErr)
	}
	a.initAutonomy()
	if a.autonomyErr != nil {
		t.Fatalf("compose production Autonomy Service initializer: %v", a.autonomyErr)
	}
	a.initPlan()
	if a.planErr != nil || a.planService == nil {
		t.Fatalf("production Plan initialization failed: %v", a.planErr)
	}
	return productionPlanApp{app: a, graph: graph}
}

func TestDesktopPlanDraftReadAndLifecycleUseProductionAppComposition(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	k8s.SetKubronDir(root)
	t.Cleanup(func() { k8s.SetKubronDir("") })

	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "production-plan-lifecycle-key"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	sealer := credential.NewSealer(envelope)
	baseCatalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	// The shipped read-only action intentionally has no approval quorum. Derive a
	// test-only catalog from the built-in definitions to exercise the public Approval
	// API without changing production action metadata or its domain contract.
	action, err := baseCatalog.Action(actioncatalog.Ref{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	builtinOperation, err := baseCatalog.Operation(actioncatalog.Ref{ID: "incident.investigate", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	action.Approvals = &actioncatalog.ApprovalRequirements{
		Quorum: 1, RequireApproverDistinctFromInitiator: true, AllowedApproverKinds: []string{"user"},
	}
	catalog, err := actioncatalog.New(
		actioncatalog.Definition{Action: &action},
		actioncatalog.Definition{Operation: &builtinOperation},
	)
	if err != nil {
		t.Fatalf("derive approval-enabled test catalog from built-ins: %v", err)
	}

	first := openProductionPlanApp(t, root, sealer, catalog, "", lifecyclePassword)
	a := first.app
	user, err := a.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	clusterStore := a.store.Clusters() // WithPhase3Graph supplies the revisioned cluster store.
	if err := clusterStore.Save(&k8s.ClusterMeta{ID: "c1"}, nil); err != nil {
		t.Fatalf("save cluster through revisioned store: %v", err)
	}
	owner := target.OrganizationOwner(target.LocalOrgID)
	targetActor := target.Actor{Kind: target.ActorUser, ID: user.ID}
	group, err := a.target.CreateGroup(ctx, targetActor, target.CreateGroupInput{
		Owner: owner,
		Content: target.GroupContent{Name: "plan-lifecycle", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: "c1", Version: "v1", Kind: "Pod", Namespace: "default", Name: "api",
		}}}},
	})
	if err != nil {
		t.Fatalf("create group through production Target Service: %v", err)
	}
	now := time.Now().UTC()
	snapshot := target.TargetSnapshot{
		ID: "production-plan-snapshot", GroupID: group.ID, GroupRevision: group.Revision,
		Owner: owner, RequestedBy: targetActor, ResolvedAt: now,
		Coverage: []target.ClusterCoverage{{ClusterID: "c1", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: "c1", Owner: owner}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{
			ClusterID: "c1", Version: "v1", Kind: "Pod", Resource: "pods",
			Namespace: "default", Name: "api", UID: "pod-uid-production",
		}, ResourceVersion: "1"}},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("validate target snapshot: %v", err)
	}
	if _, err := first.graph.Target.PublishSnapshot(ctx, snapshot); err != nil {
		t.Fatalf("seed immutable snapshot in production Target backend: %v", err)
	}
	if _, err := a.target.GetSnapshot(ctx, targetActor, snapshot.ID); err != nil {
		t.Fatalf("read snapshot through production Target Service: %v", err)
	}
	credentialKey := credential.Key{ClusterID: "c1", Scope: credential.ScopeUser, OwnerID: user.ID}
	if _, err := first.graph.Credentials.Put(ctx, credential.Record{
		Meta: credential.Meta{Key: credentialKey, Kind: credential.KindStatic}, Secret: []byte("integration-secret"),
	}, 0); err != nil {
		t.Fatalf("persist credential in production credential store: %v", err)
	}

	raw, err := json.Marshal(map[string]any{"kind": "Pod", "namespace": "default", "name": "api"})
	if err != nil {
		t.Fatal(err)
	}
	operation, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(ctx,
		plan.OperationRef{ID: "incident.investigate", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "incident.open", Version: 1}, CanonicalInputs: raw}})
	if err != nil {
		t.Fatalf("normalize built-in catalog operation: %v", err)
	}
	payload := plan.Payload{Operation: operation, Target: plan.TargetBinding{SnapshotRef: snapshot.ID}}
	draft, err := a.CreatePlanDraft(payload)
	if err != nil {
		t.Fatalf("CreatePlanDraft: %v", err)
	}
	readDraft, err := a.GetPlanDraft(draft.ID)
	if err != nil || readDraft.ID != draft.ID || readDraft.Revision != draft.Revision {
		t.Fatalf("GetPlanDraft = %+v, %v", readDraft, err)
	}
	updated, err := a.UpdatePlanDraft(draft.ID, draft.Revision, payload)
	if err != nil || updated.Revision != draft.Revision+1 {
		t.Fatalf("revision-checked UpdatePlanDraft = %+v, %v", updated, err)
	}

	// Reopen every Phase 3 repository and the App composition before reading the Draft again.
	second := openProductionPlanApp(t, root, sealer, catalog, "admin", lifecyclePassword)
	a2 := second.app
	reopenedDraft, err := a2.GetPlanDraft(draft.ID)
	if err != nil || reopenedDraft.Revision != updated.Revision || reopenedDraft.Payload.Target.SnapshotDigest != updated.Payload.Target.SnapshotDigest {
		t.Fatalf("GetPlanDraft after restart = %+v, %v", reopenedDraft, err)
	}
	committed, err := a2.CommitPlanDraft(draft.ID, reopenedDraft.Revision, "production-plan-commit")
	if err != nil {
		t.Fatalf("CommitPlanDraft: %v", err)
	}
	readPlan, err := a2.GetPlan(committed.ID)
	if err != nil {
		t.Fatalf("GetPlan: %v", err)
	}

	third := openProductionPlanApp(t, root, sealer, catalog, "admin", lifecyclePassword)
	a3 := third.app
	reopenedPlan, err := a3.GetPlan(committed.ID)
	if err != nil {
		t.Fatalf("GetPlan after second restart: %v", err)
	}
	if reopenedPlan.ID != committed.ID || reopenedPlan.Digest != committed.Digest ||
		!reflect.DeepEqual(reopenedPlan.Payload.Policy, committed.Payload.Policy) ||
		!reflect.DeepEqual(reopenedPlan.Payload.Revisions, committed.Payload.Revisions) {
		t.Fatalf("committed Plan changed across restart: got=%+v want=%+v", reopenedPlan, committed)
	}
	if readPlan.ID != reopenedPlan.ID || readPlan.Digest != reopenedPlan.Digest {
		t.Fatal("committed Plan changed between consecutive authorized reads")
	}

	if _, err := a3.auth.CreateUser("reviewer", lifecyclePassword, auth.RoleOperator); err != nil {
		t.Fatalf("create reviewer: %v", err)
	}
	a3.auth.Logout()
	if _, err := a3.auth.Login(ctx, "reviewer", lifecyclePassword); err != nil {
		t.Fatalf("login reviewer: %v", err)
	}
	if err := a3.auth.ChangePassword(ctx, lifecyclePassword, "phase3-reviewer-password"); err != nil {
		t.Fatalf("complete reviewer first login: %v", err)
	}
	input := PlanApprovalInput{PlanID: reopenedPlan.ID, Decision: plan.DecisionApprove, Scope: []string{}, IdempotencyKey: "production-plan-approval"}
	approval, err := a3.AppendPlanApproval(input)
	if err != nil {
		t.Fatalf("AppendPlanApproval: %v", err)
	}

	fourth := openProductionPlanApp(t, root, sealer, catalog, "reviewer", "phase3-reviewer-password")
	a4 := fourth.app
	state, err := a4.GetPlanApprovalState(reopenedPlan.ID)
	if err != nil || state.State != plan.ApprovalApproved || state.ApprovedCount != 1 {
		t.Fatalf("GetPlanApprovalState after restart = %+v, %v", state, err)
	}
	replayed, err := a4.AppendPlanApproval(input)
	if err != nil || replayed.ID != approval.ID || replayed.AuditEventID != approval.AuditEventID {
		t.Fatalf("idempotent Approval replay after restart = %+v, %v", replayed, err)
	}
	events, err := fourth.graph.Plans.ListApprovals(ctx, plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}, reopenedPlan.ID)
	if err != nil || len(events) != 1 {
		t.Fatalf("approval idempotency produced duplicate records: %+v, %v", events, err)
	}
}

func TestWebPostgresPlanServicesAreSessionBoundInProductionApp(t *testing.T) {
	dsn := os.Getenv("KUBRON_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("KUBRON_TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "web-postgres-plan-session-key"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := pgstore.Open(ctx, dsn, keyring)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	if _, err := pg.Migrate(ctx); err != nil {
		t.Fatalf("migrate PostgreSQL 16: %v", err)
	}
	if err := pg.Init(ctx); err != nil {
		t.Fatalf("initialize PostgreSQL organization: %v", err)
	}

	st := store.FromPostgres(pg)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	root := NewApp(nil)
	SetStore(root, st)
	SetPlanCatalog(root, catalog)
	root.initAuthWith(st)
	if root.authErr != nil {
		t.Fatalf("initialize production PostgreSQL auth: %v", root.authErr)
	}
	root.initTarget()
	if root.targetErr != nil {
		t.Fatalf("initialize production Target Service: %v", root.targetErr)
	}
	root.initAutonomy()
	if root.autonomyErr != nil {
		t.Fatalf("initialize production Autonomy Service: %v", root.autonomyErr)
	}
	root.initPlan()
	if root.criticalAudit == nil || root.planService != nil {
		t.Fatalf("PostgreSQL root must hold shared audit infrastructure but no global Plan Service: audit=%v plan=%v", root.criticalAudit != nil, root.planService != nil)
	}
	if _, err := root.auth.Setup("web-admin", lifecyclePassword); err != nil {
		t.Fatalf("setup Organization Admin: %v", err)
	}

	first := NewSessionView(root, "web-plan-session-one")
	if first == nil || first.planErr != nil || first.planService == nil || !first.webPlan {
		t.Fatalf("first Web view did not compose production Plan Service: err=%v", first.planErr)
	}
	if _, err := first.Login("web-admin", lifecyclePassword); err != nil {
		t.Fatalf("login first Web view: %v", err)
	}
	second := NewSessionView(root, "web-plan-session-two")
	if second == nil || second.planErr != nil || second.planService == nil || !second.webPlan {
		t.Fatalf("second Web view did not compose production Plan Service: err=%v", second.planErr)
	}
	if _, err := second.Login("web-admin", lifecyclePassword); err != nil {
		t.Fatalf("login second Web view: %v", err)
	}
	if first.planService == second.planService || first.planCtx == second.planCtx || first.auth == second.auth {
		t.Fatal("Web views share session-bound Plan Service, context, or auth session")
	}
	if first.criticalAudit != second.criticalAudit || first.store != second.store {
		t.Fatal("Web views must share PostgreSQL repositories and the Critical Audit recorder")
	}
	if _, err := first.GetPlanDraft("missing-web-plan-draft"); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("authorized Draft read should reach the owner-scoped PostgreSQL repository: %v", err)
	}
	inFlightPlanCtx, cancelInFlightPlan := first.planOpCtx(time.Minute)
	defer cancelInFlightPlan()
	first.Logout()
	if !errors.Is(inFlightPlanCtx.Err(), context.Canceled) {
		t.Fatalf("logging out a Web view must cancel in-flight Plan operations: %v", inFlightPlanCtx.Err())
	}
	if _, err := first.GetPlanDraft("missing-web-plan-draft"); err == nil {
		t.Fatal("closed session continued Plan operations")
	}
	if _, err := second.GetPlanDraft("missing-web-plan-draft"); !errors.Is(err, plan.ErrNotFound) {
		t.Fatalf("logging out one view must not invalidate another view: %v", err)
	}
	anonymous := NewSessionView(root, "web-plan-session-anonymous")
	if anonymous == nil {
		t.Fatal("anonymous Web view was not created")
	}
	if _, err := anonymous.GetPlanDraft("missing-web-plan-draft"); err == nil {
		t.Fatal("unauthenticated Web view reached Plan Draft read")
	}
	// Every public Plan RPC must reject an unauthenticated session before reaching
	// trusted-facts resolution or a persistent repository.
	if _, err := anonymous.CreatePlanDraft(plan.Payload{}); err == nil {
		t.Fatal("unauthenticated Web view created a Plan Draft")
	}
	if _, err := anonymous.UpdatePlanDraft("missing-web-plan-draft", 1, plan.Payload{}); err == nil {
		t.Fatal("unauthenticated Web view updated a Plan Draft")
	}
	if _, err := anonymous.CommitPlanDraft("missing-web-plan-draft", 1, "anonymous-commit"); err == nil {
		t.Fatal("unauthenticated Web view committed a Plan Draft")
	}
	if _, err := anonymous.GetPlan("missing-web-plan"); err == nil {
		t.Fatal("unauthenticated Web view read a committed Plan")
	}
	if _, err := anonymous.AppendPlanApproval(PlanApprovalInput{PlanID: "missing-web-plan", Decision: plan.DecisionApprove, IdempotencyKey: "anonymous-approval"}); err == nil {
		t.Fatal("unauthenticated Web view appended a Plan approval")
	}
	if _, err := anonymous.GetPlanApprovalState("missing-web-plan"); err == nil {
		t.Fatal("unauthenticated Web view read Plan approval state")
	}

	// Logout invalidates the entire Plan RPC surface, not only Draft reads.
	if _, err := first.CreatePlanDraft(plan.Payload{}); err == nil {
		t.Fatal("logged-out Web view created a Plan Draft")
	}
	if _, err := first.UpdatePlanDraft("missing-web-plan-draft", 1, plan.Payload{}); err == nil {
		t.Fatal("logged-out Web view updated a Plan Draft")
	}
	if _, err := first.CommitPlanDraft("missing-web-plan-draft", 1, "logged-out-commit"); err == nil {
		t.Fatal("logged-out Web view committed a Plan Draft")
	}
	if _, err := first.GetPlan("missing-web-plan"); err == nil {
		t.Fatal("logged-out Web view read a committed Plan")
	}
	if _, err := first.AppendPlanApproval(PlanApprovalInput{PlanID: "missing-web-plan", Decision: plan.DecisionApprove, IdempotencyKey: "logged-out-approval"}); err == nil {
		t.Fatal("logged-out Web view appended a Plan approval")
	}
	if _, err := first.GetPlanApprovalState("missing-web-plan"); err == nil {
		t.Fatal("logged-out Web view read Plan approval state")
	}
	ReleaseView(anonymous)
	ReleaseView(first)
	ReleaseView(second)
}
