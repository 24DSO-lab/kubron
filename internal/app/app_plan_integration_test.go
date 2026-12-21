// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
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
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/jackc/pgx/v5/pgxpool"
)

const lifecyclePassword = "phase3-lifecycle-password"

func ensureWebPostgresTestAdmin(t *testing.T, a *App, preferred string) string {
	t.Helper()
	if _, err := a.auth.Setup(preferred, lifecyclePassword); err == nil {
		return preferred
	}
	for _, candidate := range []string{"web-plan-org-admin", "web-admin"} {
		if candidate == preferred {
			continue
		}
		if _, err := a.auth.Login(context.Background(), candidate, lifecyclePassword); err == nil {
			return candidate
		}
	}
	t.Fatal("could not initialize or resume the shared PostgreSQL integration-test administrator")
	return ""
}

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
	first.app.shutdown(context.Background())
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

	second.app.shutdown(context.Background())
	third := openProductionPlanApp(t, root, sealer, catalog, "admin", lifecyclePassword)
	a3 := third.app
	reopenedPlan, err := a3.GetPlan(committed.ID)
	if err != nil {
		t.Fatalf("GetPlan after second restart: %v", err)
	}
	reopenedPolicyDigest, err := plan.PolicyDecisionDigest(reopenedPlan.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	committedPolicyDigest, err := plan.PolicyDecisionDigest(committed.Payload.Policy)
	if err != nil {
		t.Fatal(err)
	}
	if reopenedPlan.ID != committed.ID || reopenedPlan.Digest != committed.Digest ||
		reopenedPolicyDigest != committedPolicyDigest ||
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

	third.app.shutdown(context.Background())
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
	fourth.app.shutdown(context.Background())
}

func TestWebPostgresPlanServicesAreSessionBoundInProductionApp(t *testing.T) {
	dsn := os.Getenv("KUBRON_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("KUBRON_TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	// The app package runs independently of pgstore's per-test schema reset. Start
	// from an isolated public schema so earlier app tests cannot contribute stale
	// organization-wide Autonomy policies or trusted identities to this resolver.
	resetPool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := resetPool.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		resetPool.Close()
		t.Fatalf("reset PostgreSQL integration schema: %v", err)
	}
	resetPool.Close()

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
	adminLogin := ensureWebPostgresTestAdmin(t, root, "web-admin")

	first := NewSessionView(root, "web-plan-session-one")
	if first == nil || first.planErr != nil || first.planService == nil || !first.webPlan {
		t.Fatalf("first Web view did not compose production Plan Service: err=%v", first.planErr)
	}
	if _, err := first.Login(adminLogin, lifecyclePassword); err != nil {
		t.Fatalf("login first Web view: %v", err)
	}
	second := NewSessionView(root, "web-plan-session-two")
	if second == nil || second.planErr != nil || second.planService == nil || !second.webPlan {
		t.Fatalf("second Web view did not compose production Plan Service: err=%v", second.planErr)
	}
	if _, err := second.Login(adminLogin, lifecyclePassword); err != nil {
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

type webPlanTestGrantAdminAuthorizer struct{ access *auth.Service }

func (a webPlanTestGrantAdminAuthorizer) AuthorizeGrantAdmin(ctx context.Context, actor identity.ActorRef,
	principal identity.PrincipalRef, _ authorization.AdminAction) error {
	if ctx.Err() != nil || a.access == nil {
		return authorization.ErrUnavailable
	}
	user, err := a.access.Current()
	if err != nil || user == nil || user.ID != actor.ID {
		return authorization.ErrForbidden
	}
	owner, err := principal.Owner()
	if err != nil {
		return authorization.ErrForbidden
	}
	if owner.Kind == identity.OwnerTeam {
		if err := a.access.AuthorizeTeam(auth.PermClusterManage, owner.TeamID); err != nil {
			return authorization.ErrForbidden
		}
		return nil
	}
	if _, err := a.access.Check(auth.PermUsersManage); err != nil {
		return authorization.ErrForbidden
	}
	return nil
}

func (a webPlanTestGrantAdminAuthorizer) AuthorizeDelegationAdmin(ctx context.Context, actor identity.ActorRef,
	ownerTeamID string, _ authorization.AdminAction) error {
	if ctx.Err() != nil || a.access == nil {
		return authorization.ErrUnavailable
	}
	user, err := a.access.Current()
	if err != nil || user == nil || user.ID != actor.ID ||
		a.access.AuthorizeTeam(auth.PermClusterManage, ownerTeamID) != nil {
		return authorization.ErrForbidden
	}
	return nil
}

func webPlanIntegrationKubeconfig(serverURL, clusterID string) []byte {
	return []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- cluster:
    server: %s
    insecure-skip-tls-verify: true
  name: %s
contexts:
- context:
    cluster: %s
    user: %s-user
  name: %s
current-context: %s
users:
- name: %s-user
  user:
    token: phase3-test-token
`, serverURL, clusterID, clusterID, clusterID, clusterID, clusterID, clusterID))
}

func TestWebPostgresPlanLifecycleThroughProductionSessionsAndStores(t *testing.T) {
	dsn := os.Getenv("KUBRON_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("KUBRON_TEST_DATABASE_URL is not configured")
	}
	ctx := context.Background()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "web-postgres-plan-lifecycle-key"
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
		t.Fatal(err)
	}
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	action, err := catalog.Action(actioncatalog.Ref{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	operationDef, err := catalog.Operation(actioncatalog.Ref{ID: "incident.investigate", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	action.Approvals = &actioncatalog.ApprovalRequirements{
		Quorum: 1, RequireApproverDistinctFromInitiator: true, AllowedApproverKinds: []string{"user"},
	}
	catalog, err = actioncatalog.New(
		actioncatalog.Definition{Action: &action},
		actioncatalog.Definition{Operation: &operationDef},
	)
	if err != nil {
		t.Fatal(err)
	}

	root := NewApp(nil)
	SetStore(root, store.FromPostgres(pg))
	SetPlanCatalog(root, catalog)
	root.initAuthWith(root.store)
	if root.authErr != nil {
		t.Fatal(root.authErr)
	}
	root.initTarget()
	if root.targetErr != nil {
		t.Fatal(root.targetErr)
	}
	root.initAutonomy()
	if root.autonomyErr != nil {
		t.Fatal(root.autonomyErr)
	}
	root.initPlan()
	if root.planService != nil || root.criticalAudit == nil {
		t.Fatalf("PostgreSQL root must retain shared audit infrastructure without a global Plan Service: plan=%v audit=%v", root.planService != nil, root.criticalAudit != nil)
	}
	adminLogin := ensureWebPostgresTestAdmin(t, root, "web-plan-org-admin")
	team, err := root.CreateTeam("plan-lifecycle-team")
	if err != nil {
		t.Fatalf("create team: %v", err)
	}
	if _, err := root.auth.CreateUser("plan-initiator", lifecyclePassword, auth.RoleOperator); err != nil {
		t.Fatal(err)
	}
	if _, err := root.auth.CreateUser("plan-reviewer", lifecyclePassword, auth.RoleOperator); err != nil {
		t.Fatal(err)
	}
	var initiatorID, reviewerID string
	for _, user := range root.auth.UserBriefs() {
		switch user.Username {
		case "plan-initiator":
			initiatorID = user.ID
		case "plan-reviewer":
			reviewerID = user.ID
		}
	}
	if initiatorID == "" || reviewerID == "" {
		t.Fatal("created Plan users are missing from the trusted user directory")
	}
	if err := root.SetTeamMember(team.ID, initiatorID, string(auth.RoleAdmin)); err != nil {
		t.Fatalf("assign initiator Team Admin: %v", err)
	}
	if err := root.SetTeamMember(team.ID, reviewerID, string(auth.RoleOperator)); err != nil {
		t.Fatalf("assign reviewer Team Operator: %v", err)
	}
	if err := root.store.Clusters().Save(&k8s.ClusterMeta{
		ID: "web-plan-cluster", TeamID: team.ID, DisplayName: "web-plan-lifecycle-cluster", Mode: k8s.ModeInCluster, Environment: "test",
	}, nil); err != nil {
		t.Fatalf("persist Team-owned PostgreSQL cluster: %v", err)
	}

	initiator := NewSessionView(root, "web-plan-initiator")
	if initiator == nil || initiator.planErr != nil || !initiator.webPlan {
		t.Fatalf("compose initiator Web Plan view: %v", initiator.planErr)
	}
	if _, err := initiator.Login("plan-initiator", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	if err := initiator.auth.ChangePassword(ctx, lifecyclePassword, "phase3-initiator-password"); err != nil {
		t.Fatalf("complete initiator first login: %v", err)
	}
	initiatorUser, err := initiator.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	actor := identity.ActorRef{Kind: identity.ActorUser, ID: initiatorUser.ID}
	owner := target.OwnerScope{Kind: target.OwnerTeam, OrgID: pg.OrgID(), TeamID: team.ID}
	targetActor := target.Actor{Kind: target.ActorUser, ID: initiatorUser.ID}
	group, err := initiator.target.CreateGroup(ctx, targetActor, target.CreateGroupInput{
		Owner: owner,
		Content: target.GroupContent{Name: "web-plan-lifecycle", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: "web-plan-cluster", Version: "v1", Kind: "Pod", Namespace: "default", Name: "api",
		}}}},
	})
	if err != nil {
		t.Fatalf("create Team Target Group: %v", err)
	}
	now := time.Now().UTC()
	snapshot := target.TargetSnapshot{
		ID: "web-plan-lifecycle-snapshot", GroupID: group.ID, GroupRevision: group.Revision,
		Owner: owner, RequestedBy: targetActor, ResolvedAt: now,
		Coverage: []target.ClusterCoverage{{ClusterID: "web-plan-cluster", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: "web-plan-cluster", Owner: owner}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{
			ClusterID: "web-plan-cluster", Version: "v1", Kind: "Pod", Resource: "pods",
			Namespace: "default", Name: "api", UID: "web-plan-pod-uid",
		}, ResourceVersion: "1"}},
	}
	if err := snapshot.Validate(); err != nil {
		t.Fatalf("validate Web Target Snapshot: %v", err)
	}
	if _, err := pg.TargetBackend().PublishSnapshot(ctx, snapshot); err != nil {
		t.Fatalf("publish Web Target Snapshot in PostgreSQL: %v", err)
	}

	// An Organization Admin's Team A operate role must not authorize a Team B
	// target where the same user has only read. Exercise the production auth
	// directory and trusted Target Snapshot path, not a client IdentityBinding.
	adminUser, err := root.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	if err := root.SetTeamMember(team.ID, adminUser.ID, string(auth.RoleOperator)); err != nil {
		t.Fatalf("grant Organization Admin Team A Operator: %v", err)
	}
	teamB, err := root.CreateTeam("plan-lifecycle-team-b")
	if err != nil {
		t.Fatalf("create Team B: %v", err)
	}
	if err := root.SetTeamMember(teamB.ID, adminUser.ID, string(auth.RoleUser)); err != nil {
		t.Fatalf("grant Organization Admin Team B read-only membership: %v", err)
	}
	targetAPIServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/namespaces/default/pods/api" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"apiVersion":"v1","kind":"Pod","metadata":{"namespace":"default","name":"api","uid":"web-plan-team-b-pod-uid","resourceVersion":"1"}}`))
	}))
	defer targetAPIServer.Close()
	if err := root.store.Clusters().Save(&k8s.ClusterMeta{
		ID: "web-plan-team-b-cluster", TeamID: teamB.ID, DisplayName: "web-plan-team-b-cluster",
		Mode: k8s.ModeKubeconfig, Environment: "test",
	}, webPlanIntegrationKubeconfig(targetAPIServer.URL, "web-plan-team-b-cluster")); err != nil {
		t.Fatalf("persist Team B PostgreSQL cluster and test kubeconfig: %v", err)
	}
	if err := root.auth.AuthorizeCluster(auth.PermOperate, "web-plan-cluster"); err != nil {
		t.Fatalf("Organization Admin should retain Team A operate: %v", err)
	}
	if err := root.auth.AuthorizeCluster(auth.PermRead, "web-plan-team-b-cluster"); err != nil {
		t.Fatalf("Organization Admin should retain Team B read: %v", err)
	}
	if err := root.auth.AuthorizeCluster(auth.PermOperate, "web-plan-team-b-cluster"); err == nil {
		t.Fatal("Organization Admin Team A operate incorrectly authorized Team B cluster")
	}
	if err := root.auth.AuthorizeCluster(auth.PermDiagnosticsLogs, "web-plan-cluster"); err != nil {
		t.Fatalf("Team A diagnostics.logs should be available to Operator: %v", err)
	}
	if err := root.auth.AuthorizeCluster(auth.PermDiagnosticsLogs, "web-plan-team-b-cluster"); err == nil {
		t.Fatal("Team A diagnostics.logs incorrectly authorized Team B cluster")
	}

	if _, err := root.auth.CreateUser("plan-team-b-admin", lifecyclePassword, auth.RoleUser); err != nil {
		t.Fatalf("create Team B administrator: %v", err)
	}
	var teamBAdminID string
	for _, user := range root.auth.UserBriefs() {
		if user.Username == "plan-team-b-admin" {
			teamBAdminID = user.ID
			break
		}
	}
	if teamBAdminID == "" {
		t.Fatal("Team B administrator missing from trusted user directory")
	}
	if err := root.SetTeamMember(teamB.ID, teamBAdminID, string(auth.RoleAdmin)); err != nil {
		t.Fatalf("assign Team B administrator role: %v", err)
	}
	teamBAdmin := NewSessionView(root, "web-plan-team-b-admin")
	if _, err := teamBAdmin.Login("plan-team-b-admin", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	if err := teamBAdmin.auth.ChangePassword(ctx, lifecyclePassword, "phase3-team-b-admin-password"); err != nil {
		t.Fatalf("complete Team B administrator first login: %v", err)
	}
	teamBAdminUser, err := teamBAdmin.auth.Current()
	if err != nil || teamBAdminUser.ID != teamBAdminID || teamBAdminUser.MustChangePassword || teamBAdminUser.Disabled {
		t.Fatalf("Team B admin session identity is not current: user=%+v err=%v", teamBAdminUser, err)
	}
	teamBAdminClusterActor, err := teamBAdmin.auth.CheckCluster(auth.PermRead, "web-plan-team-b-cluster")
	if err != nil || teamBAdminClusterActor.TeamID != teamB.ID {
		t.Fatalf("Team B admin exact-cluster authorization scope = %+v err=%v, want TeamID %s", teamBAdminClusterActor, err, teamB.ID)
	}
	teamBActor := target.Actor{Kind: target.ActorUser, ID: teamBAdminID}
	productionReader, ok := newTargetClusterReader(teamBAdmin).(targetClusterReader)
	if !ok {
		t.Fatal("production Target reader did not compose")
	}
	readerUser, err := productionReader.currentUser()
	if err != nil || readerUser == nil || readerUser.ID != teamBAdminID || readerUser.Disabled || readerUser.MustChangePassword {
		t.Fatalf("production Target reader session identity mismatch: user=%+v err=%v", readerUser, err)
	}
	observedTeamB, err := productionReader.GetObject(ctx, target.GetObjectRequest{
		Requester: teamBActor,
		Ref:       target.ObjectRef{ClusterID: "web-plan-team-b-cluster", Version: "v1", Kind: "Pod", Namespace: "default", Name: "api"},
	})
	if err != nil || observedTeamB.UID != "web-plan-team-b-pod-uid" {
		t.Fatalf("production Target reader could not read exact Team B object identity: observed=%+v err=%v", observedTeamB, err)
	}
	teamBOwner := target.OwnerScope{Kind: target.OwnerTeam, OrgID: pg.OrgID(), TeamID: teamB.ID}
	teamBGroup, err := teamBAdmin.target.CreateGroup(ctx, teamBActor, target.CreateGroupInput{
		Owner: teamBOwner,
		Content: target.GroupContent{Name: "web-plan-team-b", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: "web-plan-team-b-cluster", Version: "v1", Kind: "Pod", Namespace: "default", Name: "api",
		}}}},
	})
	if err != nil {
		t.Fatalf("create Team B Target Group through production Target Service: %v", err)
	}
	teamBSnapshot, teamBReport, err := teamBAdmin.target.CreateSnapshot(ctx, target.ResolveRequest{
		Actor: teamBActor, GroupID: teamBGroup.ID, ExpectedRevision: teamBGroup.Revision,
	})
	if err != nil || !teamBReport.IsComplete() || len(teamBSnapshot.Targets) != 1 ||
		teamBSnapshot.Targets[0].Identity.ClusterID != "web-plan-team-b-cluster" ||
		teamBSnapshot.Targets[0].Identity.UID != "web-plan-team-b-pod-uid" {
		t.Fatalf("create Team B Target Snapshot through production Target resolver and Kubernetes reader: snapshot=%+v report=%+v err=%v",
			teamBSnapshot, teamBReport, err)
	}

	// Regression: the Web session's active cluster is A, where this user has read
	// but not operate. The immutable Target Snapshot names B, where the same user
	// has operate. Every Plan RPC must authorize B, never the active cluster.
	if _, err := root.auth.CreateUser("web-plan-target-b-operator", lifecyclePassword, auth.RoleUser); err != nil {
		t.Fatalf("create target-B-only operator: %v", err)
	}
	var targetBOperatorID string
	for _, user := range root.auth.UserBriefs() {
		if user.Username == "web-plan-target-b-operator" {
			targetBOperatorID = user.ID
			break
		}
	}
	if targetBOperatorID == "" {
		t.Fatal("target-B-only operator is missing from trusted user directory")
	}
	if err := root.SetTeamMember(team.ID, targetBOperatorID, string(auth.RoleUser)); err != nil {
		t.Fatalf("grant read-only access to unrelated active cluster A: %v", err)
	}
	if err := root.SetTeamMember(teamB.ID, targetBOperatorID, string(auth.RoleOperator)); err != nil {
		t.Fatalf("grant operate only on target cluster B: %v", err)
	}
	for _, activeID := range []string{"web-plan-active-cluster-a", "web-plan-active-cluster-c"} {
		if err := root.store.Clusters().Save(&k8s.ClusterMeta{
			ID: activeID, TeamID: team.ID, DisplayName: activeID, Mode: k8s.ModeKubeconfig, Environment: "test",
		}, webPlanIntegrationKubeconfig(targetAPIServer.URL, activeID)); err != nil {
			t.Fatalf("persist unrelated active cluster %s: %v", activeID, err)
		}
	}
	targetBOperator := NewSessionView(root, "web-plan-target-b-operator")
	if targetBOperator == nil || targetBOperator.planErr != nil || !targetBOperator.webPlan {
		t.Fatalf("compose target-B operator Web Plan session: %v", targetBOperator.planErr)
	}
	if _, err := targetBOperator.Login("web-plan-target-b-operator", lifecyclePassword); err != nil {
		t.Fatalf("login target-B-only operator: %v", err)
	}
	if err := targetBOperator.auth.ChangePassword(ctx, lifecyclePassword, "phase3-target-b-operator-password"); err != nil {
		t.Fatalf("complete target-B-only operator first login: %v", err)
	}
	if err := RestoreActiveCluster(targetBOperator, "web-plan-active-cluster-a"); err != nil {
		t.Fatalf("select active session cluster A (read-only): %v", err)
	}
	if ViewActiveCluster(targetBOperator) != "web-plan-active-cluster-a" {
		t.Fatalf("active session cluster = %q, want A", ViewActiveCluster(targetBOperator))
	}
	if err := targetBOperator.auth.AuthorizeCluster(auth.PermOperate, "web-plan-active-cluster-a"); err == nil {
		t.Fatal("target-B-only operator unexpectedly has PermOperate on active cluster A")
	}
	if err := targetBOperator.auth.AuthorizeCluster(auth.PermOperate, "web-plan-team-b-cluster"); err != nil {
		t.Fatalf("target-B-only operator lacks PermOperate on target cluster B: %v", err)
	}

	// Provision the real Team B technical identity, credential binding, credential
	// record, Critical Audit outcome, and action-specific Grant required by the
	// production Web Plan resolver. The Plan resolver and Plan authorizer are the real
	// Web composition; setup adapters delegate to the real session authorization and owner stores.
	// No mock Target Snapshot is used.
	targetOwners := store.NewTargetOwnership(targetBOperator.store)
	teamBIdentities, err := identity.NewService(pg.IdentityBackend(), teamBAdmin.criticalAudit,
		webIdentityAdminAuthorizer{app: teamBAdmin}, webIdentityClusterOwner{owners: targetOwners})
	if err != nil {
		t.Fatalf("compose Team B technical Identity service: %v", err)
	}
	teamBAdminActor := identity.ActorRef{Kind: identity.ActorUser, ID: teamBAdminID}
	teamBPrincipal, err := teamBIdentities.Create(ctx, identity.CreateRequest{
		Actor: teamBAdminActor, Kind: identity.PrincipalTeam, OrgID: pg.OrgID(), TeamID: teamB.ID,
		DisplayName: "web-plan-target-b-principal", MutationID: "web-plan-target-b-principal-create",
	})
	if err != nil {
		t.Fatalf("create Team B technical principal: %v", err)
	}
	teamBBinding, err := teamBIdentities.AssignBinding(ctx, identity.AssignBindingRequest{
		Actor: teamBAdminActor, Principal: teamBPrincipal.Ref, ClusterID: "web-plan-team-b-cluster",
		MutationID: "web-plan-target-b-binding-create",
	})
	if err != nil {
		t.Fatalf("assign Team B technical credential binding: %v", err)
	}
	teamBCredentialEventID := "evt-web-plan-target-b-credential"
	if err := teamBAdmin.criticalAudit.AppendIntent(ctx, audit.CriticalIntent{
		EventID: teamBCredentialEventID, MutationID: "web-plan-target-b-credential-seed",
		RequestDigest: plan.Digest([]byte("web-plan-target-b-credential-seed")), ActorKind: string(identity.ActorUser),
		ActorID: teamBAdminID, OrgID: pg.OrgID(), TeamID: teamB.ID, ClusterID: "web-plan-team-b-cluster",
		Action: "credential.provision", ResourceType: "principal-credential", ResourceID: teamBBinding.ID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("append Team B credential intent: %v", err)
	}
	if err := teamBAdmin.criticalAudit.AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: teamBCredentialEventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now,
	}); err != nil {
		t.Fatalf("append Team B credential outcome: %v", err)
	}
	teamBCredentialKey := credential.Key{ClusterID: "web-plan-team-b-cluster", Scope: credential.ScopePrincipal,
		Principal: teamBPrincipal.Ref, BindingID: teamBBinding.ID}
	if _, err := pg.Credentials().Put(ctx, credential.Record{
		Meta:   credential.Meta{Key: teamBCredentialKey, Kind: credential.KindStatic, LastAuditEventID: teamBCredentialEventID},
		Secret: []byte("web-plan-target-b-integration-secret"),
	}, 0); err != nil {
		t.Fatalf("persist Team B technical credential: %v", err)
	}
	if _, err := teamBIdentities.ActivateBinding(ctx, identity.BindingTransitionRequest{
		Actor: teamBAdminActor, Principal: teamBPrincipal.Ref, ClusterID: "web-plan-team-b-cluster",
		ExpectedRevision: teamBBinding.Revision, MutationID: "web-plan-target-b-binding-activate",
	}); err != nil {
		t.Fatalf("activate Team B technical binding: %v", err)
	}
	teamBGrantBackend := pg.AuthorizationBackend()
	teamBGrantService, err := authorization.NewService(teamBGrantBackend, teamBGrantBackend, teamBAdmin.criticalAudit,
		webPlanTestGrantAdminAuthorizer{access: teamBAdmin.auth},
		webAuthorizationOwners{app: teamBAdmin, owners: targetOwners},
		webIdentityStateReader{identities: teamBIdentities})
	if err != nil {
		t.Fatalf("compose Team B Grant service: %v", err)
	}
	if _, err := teamBGrantService.CreateGrant(ctx, authorization.CreateGrantRequest{
		Actor: teamBAdminActor, Principal: teamBPrincipal.Ref,
		Actions:   []authorization.OperationAction{{OperationID: "incident.investigate", ActionID: "incident.open"}},
		Targets:   authorization.TargetScope{OrgID: pg.OrgID(), ClusterIDs: []string{"web-plan-team-b-cluster"}},
		ExpiresAt: now.Add(time.Hour), MutationID: "web-plan-target-b-grant-create",
	}); err != nil {
		t.Fatalf("create Team B action-specific Grant: %v", err)
	}

	teamBInputs, err := json.Marshal(map[string]any{"kind": "Pod", "namespace": "default", "name": "api"})
	if err != nil {
		t.Fatal(err)
	}
	teamBOperation, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(ctx,
		plan.OperationRef{ID: "incident.investigate", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "incident.open", Version: 1}, CanonicalInputs: teamBInputs}})
	if err != nil {
		t.Fatalf("normalize target-B Plan operation: %v", err)
	}
	targetBPlanPayload := plan.Payload{Operation: teamBOperation, Target: plan.TargetBinding{SnapshotRef: teamBSnapshot.ID}}
	targetBDraft, err := targetBOperator.CreatePlanDraft(targetBPlanPayload)
	if err != nil {
		t.Fatalf("CreatePlanDraft for target B while active cluster is A: %v", err)
	}
	if err := RestoreActiveCluster(targetBOperator, "web-plan-active-cluster-c"); err != nil {
		t.Fatalf("change active session cluster from A to unrelated C: %v", err)
	}
	if ViewActiveCluster(targetBOperator) != "web-plan-active-cluster-c" {
		t.Fatalf("active session cluster = %q, want C", ViewActiveCluster(targetBOperator))
	}
	if err := targetBOperator.auth.AuthorizeCluster(auth.PermOperate, "web-plan-active-cluster-c"); err == nil {
		t.Fatal("changing active cluster granted PermOperate on unrelated cluster C")
	}
	if err := targetBOperator.auth.AuthorizeCluster(auth.PermOperate, "web-plan-team-b-cluster"); err != nil {
		t.Fatalf("changing active cluster revoked PermOperate on target cluster B: %v", err)
	}
	targetBUpdated, err := targetBOperator.UpdatePlanDraft(targetBDraft.ID, targetBDraft.Revision, targetBPlanPayload)
	if err != nil || targetBUpdated.Revision != targetBDraft.Revision+1 {
		t.Fatalf("UpdatePlanDraft for target B after active cluster switch: draft=%+v err=%v", targetBUpdated, err)
	}
	targetBCommitted, err := targetBOperator.CommitPlanDraft(targetBDraft.ID, targetBUpdated.Revision, "web-plan-target-b-commit")
	if err != nil || targetBCommitted.ID == "" || targetBCommitted.Digest == "" {
		t.Fatalf("CommitPlanDraft for target B after active cluster switch: plan=%+v err=%v", targetBCommitted, err)
	}
	if err := root.SetTeamMember(teamB.ID, targetBOperatorID, string(auth.RoleUser)); err != nil {
		t.Fatalf("revoke target-B PermOperate: %v", err)
	}
	if err := targetBOperator.auth.AuthorizeCluster(auth.PermOperate, "web-plan-team-b-cluster"); err == nil {
		t.Fatal("target-B operator retained PermOperate after revocation")
	}
	if _, err := targetBOperator.UpdatePlanDraft(targetBDraft.ID, targetBUpdated.Revision, targetBPlanPayload); !errors.Is(err, plan.ErrForbidden) {
		t.Fatalf("next protected Web Plan operation after target-B revocation = %v, want plan.ErrForbidden", err)
	}
	ReleaseView(targetBOperator)
	adminActor := plan.ActorRef{Kind: string(identity.ActorUser), ID: adminUser.ID}
	if err := root.webPlanCheckSnapshotClusters(ctx, adminActor, plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: teamB.ID}, auth.PermRead, teamBSnapshot.ID); err != nil {
		t.Fatalf("Organization Admin should read exact Team B Target Snapshot: %v", err)
	}
	if err := root.webPlanCheckSnapshotClusters(ctx, adminActor, plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: teamB.ID}, auth.PermOperate, teamBSnapshot.ID); !errors.Is(err, plan.ErrForbidden) {
		t.Fatalf("Organization Admin Team A operate must not authorize Team B Target Snapshot: %v", err)
	}
	adminView := NewSessionView(root, "web-plan-cross-team-admin")
	if _, err := adminView.Login(adminLogin, lifecyclePassword); err != nil {
		t.Fatalf("login cross-Team Organization Admin session: %v", err)
	}
	owners := store.NewTargetOwnership(initiator.store)
	identities, err := identity.NewService(pg.IdentityBackend(), initiator.criticalAudit,
		webIdentityAdminAuthorizer{app: initiator}, webIdentityClusterOwner{owners: owners})
	if err != nil {
		t.Fatal(err)
	}
	principal, err := identities.Create(ctx, identity.CreateRequest{
		Actor: actor, Kind: identity.PrincipalTeam, OrgID: pg.OrgID(), TeamID: team.ID,
		DisplayName: "web-plan-principal", MutationID: "web-plan-principal-create",
	})
	if err != nil {
		t.Fatalf("create technical TeamPrincipal: %v", err)
	}
	binding, err := identities.AssignBinding(ctx, identity.AssignBindingRequest{
		Actor: actor, Principal: principal.Ref, ClusterID: "web-plan-cluster", MutationID: "web-plan-binding-create",
	})
	if err != nil {
		t.Fatalf("assign technical credential binding: %v", err)
	}
	credentialEventID := "evt-web-plan-credential"
	if err := initiator.criticalAudit.AppendIntent(ctx, audit.CriticalIntent{
		EventID: credentialEventID, MutationID: "web-plan-credential-seed",
		RequestDigest: plan.Digest([]byte("web-plan-credential-seed")), ActorKind: string(identity.ActorUser),
		ActorID: actor.ID, OrgID: pg.OrgID(), TeamID: team.ID, ClusterID: "web-plan-cluster",
		Action: "credential.provision", ResourceType: "principal-credential", ResourceID: binding.ID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("append credential assignment intent: %v", err)
	}
	if err := initiator.criticalAudit.AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: credentialEventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now,
	}); err != nil {
		t.Fatalf("append credential assignment outcome: %v", err)
	}
	credentialKey := credential.Key{ClusterID: "web-plan-cluster", Scope: credential.ScopePrincipal,
		Principal: principal.Ref, BindingID: binding.ID}
	if _, err := pg.Credentials().Put(ctx, credential.Record{
		Meta:   credential.Meta{Key: credentialKey, Kind: credential.KindStatic, LastAuditEventID: credentialEventID},
		Secret: []byte("web-plan-integration-secret"),
	}, 0); err != nil {
		t.Fatalf("persist technical principal credential: %v", err)
	}
	if _, err := identities.ActivateBinding(ctx, identity.BindingTransitionRequest{
		Actor: actor, Principal: principal.Ref, ClusterID: "web-plan-cluster", ExpectedRevision: binding.Revision,
		MutationID: "web-plan-binding-activate",
	}); err != nil {
		t.Fatalf("activate technical credential binding: %v", err)
	}

	grantBackend := pg.AuthorizationBackend()
	grantService, err := authorization.NewService(grantBackend, grantBackend, initiator.criticalAudit,
		webPlanTestGrantAdminAuthorizer{access: initiator.auth},
		webAuthorizationOwners{app: initiator, owners: owners}, webIdentityStateReader{identities: identities})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := grantService.CreateGrant(ctx, authorization.CreateGrantRequest{
		Actor: actor, Principal: principal.Ref,
		Actions:   []authorization.OperationAction{{OperationID: "incident.investigate", ActionID: "incident.open"}},
		Targets:   authorization.TargetScope{OrgID: pg.OrgID(), ClusterIDs: []string{"web-plan-cluster"}},
		ExpiresAt: now.Add(time.Hour), MutationID: "web-plan-grant-create",
	}); err != nil {
		t.Fatalf("create action-specific technical Grant: %v", err)
	}

	// Assert each trusted source before invoking the resolver. These checks make
	// failures in the full app-suite run actionable instead of hiding them behind
	// the resolver's fail-closed ErrUnavailable result.
	if initiator.autonomyErr != nil || initiator.autonomy == nil {
		t.Fatalf("session Autonomy service unavailable: %v", initiator.autonomyErr)
	}
	if fence, err := pg.OrganizationRevision(ctx, pg.OrgID()); err != nil || fence == 0 {
		t.Fatalf("Organization revision fence unavailable: revision=%d err=%v", fence, err)
	}
	if _, err := initiator.target.GetSnapshot(ctx, targetActor, snapshot.ID); err != nil {
		t.Fatalf("session Target snapshot read unavailable: %v", err)
	}
	if _, err := initiator.target.GetGroup(ctx, targetActor, group.ID); err != nil {
		t.Fatalf("session Target Group read unavailable: %v", err)
	}
	if _, err := owners.ResolveClusterOwner(ctx, "web-plan-cluster"); err != nil {
		t.Fatalf("trusted cluster owner resolution unavailable: %v", err)
	}
	if err := initiator.auth.AuthorizeCluster(auth.PermRead, "web-plan-cluster"); err != nil {
		t.Fatalf("session cluster read authorization unavailable: %v", err)
	}
	for _, autonomyOwner := range []autonomy.OwnerScope{
		{Kind: autonomy.OwnerOrganization, OrganizationID: pg.OrgID()},
		{Kind: autonomy.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: team.ID},
	} {
		if _, err := initiator.autonomy.ListPolicies(ctx, autonomyOwner, true); err != nil {
			t.Fatalf("trusted Autonomy Policy listing unavailable for %s: %v", autonomyOwner.Kind, err)
		}
		if _, err := initiator.autonomy.ListProfiles(ctx, autonomyOwner, true); err != nil {
			t.Fatalf("trusted Autonomy Profile listing unavailable for %s: %v", autonomyOwner.Kind, err)
		}
		if _, err := initiator.autonomy.ListBindings(ctx, autonomyOwner, true); err != nil {
			t.Fatalf("trusted Autonomy Binding listing unavailable for %s: %v", autonomyOwner.Kind, err)
		}
	}
	if _, err := identities.Resolve(ctx, principal.Ref); err != nil {
		t.Fatalf("trusted technical identity resolution unavailable: %v", err)
	}
	if _, err := identities.ResolveBinding(ctx, principal.Ref, "web-plan-cluster"); err != nil {
		t.Fatalf("trusted technical credential binding resolution unavailable: %v", err)
	}
	if _, err := pg.Credentials().ListPrincipal(ctx, principal.Ref); err != nil {
		t.Fatalf("trusted principal credential listing unavailable: %v", err)
	}
	outcomes, ok := initiator.criticalAudit.(authorization.OutcomeReader)
	if !ok {
		t.Fatal("production critical recorder does not implement OutcomeReader")
	}
	authzBackend := pg.AuthorizationBackend()
	grantEvaluator, err := authorization.NewEvaluator(authorization.Deps{
		Grants: authzBackend, Delegations: authzBackend,
		Owners:          webAuthorizationOwners{app: initiator, owners: owners},
		Principals:      webIdentityStateReader{identities: identities},
		PrincipalOwners: webIdentityStateReader{identities: identities},
		Actions:         webActionFactsResolver{catalog: catalog}, Outcomes: outcomes,
		Clock: authorization.ClockFunc(time.Now),
	})
	if err != nil {
		t.Fatalf("compose production grant evaluator: %v", err)
	}
	factsResolver, err := plan.NewWebTrustedPlanFactsResolver(plan.WebTrustedPlanFactsDeps{
		Fence: pg.OrganizationRevision, Targets: initiator.target, Owners: owners,
		Identities: identities, Credentials: pg.Credentials(), Grants: grantEvaluator,
		Autonomy: initiator.autonomy, Outcomes: outcomes,
		CurrentUser: initiator.auth.Current, AuthorizeCluster: initiator.auth.AuthorizeCluster,
		Catalog: plan.CatalogAdapter{Catalog: catalog}, Clock: time.Now,
	})
	if err != nil {
		t.Fatalf("compose production trusted facts resolver: %v", err)
	}

	planActor := plan.ActorRef{Kind: string(identity.ActorUser), ID: initiatorUser.ID}
	planOwner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: team.ID}

	inputs, err := json.Marshal(map[string]any{"kind": "Pod", "namespace": "default", "name": "api"})
	if err != nil {
		t.Fatal(err)
	}
	normalizedOperation, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(ctx,
		plan.OperationRef{ID: "incident.investigate", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "incident.open", Version: 1}, CanonicalInputs: inputs}})
	if err != nil {
		t.Fatalf("normalize built-in Web Plan operation: %v", err)
	}

	// The production Web resolver must combine both permitted owner namespaces
	// for a Team-owned Plan and preserve each exact Policy revision.
	orgPolicy, err := adminView.autonomy.CreatePolicy(ctx,
		autonomy.Actor{Kind: autonomy.ActorUser, ID: adminUser.ID},
		autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: pg.OrgID()},
		autonomy.PolicyInput{
			Scope:       autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: pg.OrgID()},
			Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe},
		})
	if err != nil {
		t.Fatalf("create applicable Organization Policy through production Autonomy Service: %v", err)
	}
	teamPolicy, err := initiator.autonomy.CreatePolicy(ctx,
		autonomy.Actor{Kind: autonomy.ActorUser, ID: initiatorUser.ID},
		autonomy.OwnerScope{Kind: autonomy.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: team.ID},
		autonomy.PolicyInput{
			Scope: autonomy.ScopeRef{
				Kind: autonomy.ScopeAction, OrganizationID: pg.OrgID(), TeamID: team.ID,
				ClusterID: "web-plan-cluster", ObjectUID: "web-plan-pod-uid",
				ActionID: "incident.open", ActionVersion: 1,
			},
			Constraints: autonomy.Constraints{ModeCeiling: autonomy.Observe},
		})
	if err != nil {
		t.Fatalf("create applicable Team Policy through production Autonomy Service: %v", err)
	}
	resolvedPolicies, err := factsResolver.ResolvePlanFacts(ctx, planOwner, planActor,
		plan.TargetSelection{SnapshotRef: snapshot.ID}, normalizedOperation)
	if err != nil {
		t.Fatalf("resolve Organization and Team Policies through production Web resolver: %v", err)
	}
	if len(resolvedPolicies.Policy.Policies) != 2 || len(resolvedPolicies.Policy.ActionDecisions) != 1 ||
		len(resolvedPolicies.Policy.ActionDecisions[0].Policies) != 2 {
		t.Fatalf("Team Plan resolver did not include both Policy references: %#v", resolvedPolicies.Policy)
	}
	policyRevisions := make(map[string]uint64, len(resolvedPolicies.Policy.Policies))
	for _, ref := range resolvedPolicies.Policy.Policies {
		policyRevisions[ref.Ref] = ref.Revision
	}
	if policyRevisions[orgPolicy.ID] != orgPolicy.Revision || policyRevisions[teamPolicy.ID] != teamPolicy.Revision {
		t.Fatalf("Team Plan resolver lost exact Organization/Team Policy revisions: %#v", policyRevisions)
	}
	if resolvedPolicies.Policy.ActionDecisions[0].Policies[0].Ref != resolvedPolicies.Policy.Policies[0].Ref ||
		resolvedPolicies.Policy.ActionDecisions[0].Policies[1].Ref != resolvedPolicies.Policy.Policies[1].Ref {
		t.Fatalf("per-Action Policy references differ from the complete Policy union: %#v", resolvedPolicies.Policy.ActionDecisions)
	}

	// Exercise the Web resolver's independent diagnostics-log gate with the real
	// PostgreSQL-backed sources and current session. The injected deny is limited
	// to diagnostics.logs so the test isolates that permission from operate/read.
	denyDiagnosticsResolver, err := plan.NewWebTrustedPlanFactsResolver(plan.WebTrustedPlanFactsDeps{
		Fence: pg.OrganizationRevision, Targets: initiator.target, Owners: owners,
		Identities: identities, Credentials: pg.Credentials(), Grants: grantEvaluator,
		Autonomy: initiator.autonomy, Outcomes: outcomes,
		CurrentUser: initiator.auth.Current,
		AuthorizeCluster: func(permission auth.Permission, clusterID string) error {
			if permission == auth.PermDiagnosticsLogs {
				return auth.ErrForbidden
			}
			return initiator.auth.AuthorizeCluster(permission, clusterID)
		},
		Catalog: plan.CatalogAdapter{Catalog: catalog}, Clock: time.Now,
	})
	if err != nil {
		t.Fatalf("compose diagnostics-denying production resolver: %v", err)
	}
	for _, disableLogs := range []bool{true, false} {
		raw, err := json.Marshal(map[string]any{
			"kind": "Pod", "namespace": "default", "name": "api", "disableLogs": disableLogs,
		})
		if err != nil {
			t.Fatal(err)
		}
		operationWithLogs, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(ctx,
			plan.OperationRef{ID: "incident.investigate", Version: 1},
			[]plan.ActionInput{{Action: plan.ActionRef{ID: "incident.open", Version: 1}, CanonicalInputs: raw}})
		if err != nil {
			t.Fatalf("normalize incident.open disableLogs=%t: %v", disableLogs, err)
		}
		_, resolveErr := denyDiagnosticsResolver.ResolvePlanFacts(ctx, planOwner, plan.ActorRef{Kind: string(identity.ActorUser), ID: initiatorUser.ID},
			plan.TargetSelection{SnapshotRef: snapshot.ID}, operationWithLogs)
		if disableLogs && resolveErr != nil {
			t.Fatalf("disableLogs=true unexpectedly required diagnostics.logs: %v", resolveErr)
		}
		if !disableLogs && !errors.Is(resolveErr, plan.ErrForbidden) {
			t.Fatalf("disableLogs=false without diagnostics.logs = %v, want forbidden", resolveErr)
		}
		if !disableLogs {
			if _, err := factsResolver.ResolvePlanFacts(ctx, planOwner,
				plan.ActorRef{Kind: string(identity.ActorUser), ID: initiatorUser.ID},
				plan.TargetSelection{SnapshotRef: snapshot.ID}, operationWithLogs); err != nil {
				t.Fatalf("disableLogs=false with target-cluster diagnostics.logs should resolve: %v", err)
			}
		}
	}
	malformedOperation := normalizedOperation
	malformedOperation.Actions = append([]plan.ActionInput(nil), normalizedOperation.Actions...)
	malformedInputs, err := json.Marshal(map[string]any{
		"kind": "Pod", "namespace": "default", "name": "api", "disableLogs": "false",
	})
	if err != nil {
		t.Fatal(err)
	}
	malformedOperation.Actions[0].CanonicalInputs = malformedInputs
	malformedOperation.Actions[0].InputDigest = plan.Digest(malformedInputs)
	if _, err := denyDiagnosticsResolver.ResolvePlanFacts(ctx, planOwner,
		plan.ActorRef{Kind: string(identity.ActorUser), ID: initiatorUser.ID},
		plan.TargetSelection{SnapshotRef: snapshot.ID}, malformedOperation); !errors.Is(err, plan.ErrInvalid) {
		t.Fatalf("non-boolean disableLogs must remain invalid: %v", err)
	}

	teamBPayload := plan.Payload{
		Operation: normalizedOperation,
		Target:    plan.TargetBinding{SnapshotRef: teamBSnapshot.ID},
	}
	if _, err := adminView.CreatePlanDraft(teamBPayload); err == nil {
		t.Fatal("Organization Admin with Team A operate and Team B read created a Team B Plan Draft")
	}
	selection := plan.TargetSelection{SnapshotRef: snapshot.ID}
	if _, err := factsResolver.ResolvePlanFacts(ctx, planOwner, planActor, selection, normalizedOperation); err != nil {
		t.Fatalf("production trusted facts resolution before Draft create: %v", err)
	}
	// The Web resolver must not reuse a valid snapshot across owner scopes or
	// turn a missing snapshot into an empty/partially trusted fact set.
	foreignOwner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: "other-team"}
	if _, err := factsResolver.ResolvePlanFacts(ctx, foreignOwner, planActor, selection, normalizedOperation); !errors.Is(err, plan.ErrForbidden) {
		t.Fatalf("Web resolver must reject a snapshot owned by another Team, got %v", err)
	}
	missingSelection := plan.TargetSelection{SnapshotRef: "missing-web-plan-snapshot"}
	if _, err := factsResolver.ResolvePlanFacts(ctx, planOwner, planActor, missingSelection, normalizedOperation); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("Web resolver must fail closed for a missing Target Snapshot, got %v", err)
	}
	payload := plan.Payload{Operation: normalizedOperation, Target: plan.TargetBinding{SnapshotRef: snapshot.ID}}
	draft, err := initiator.CreatePlanDraft(payload)
	if err != nil {
		t.Fatalf("Web CreatePlanDraft: %v", err)
	}
	// The client-side IdentityBinding deliberately still names Team A. Authorization
	// must use the trusted Team B Target Snapshot instead.
	teamBPayload.Identities = append([]plan.IdentityBinding(nil), draft.Payload.Identities...)

	// Seed an owner-scoped Draft in Team B using the production PostgreSQL Draft
	// repository. The Organization Admin can read that Draft, but Team A operate
	// must not substitute for operate on the Draft's exact Team B target cluster.
	teamBDrafts, err := pg.PlanDraftRepository()
	if err != nil {
		t.Fatal(err)
	}
	crossTeamDraft := draft
	crossTeamDraft.ID = "cross-team-target-draft"
	crossTeamDraft.Owner = plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: teamB.ID}
	crossTeamDraft.Payload.Target.SnapshotRef = teamBSnapshot.ID
	crossTeamDraft.Payload.Target.TargetGroupID = teamBGroup.ID
	crossTeamDraft.Payload.Target.TargetGroupRevision = teamBGroup.Revision
	teamBSnapshotBytes, err := json.Marshal(teamBSnapshot.Canonical())
	if err != nil {
		t.Fatal(err)
	}
	crossTeamDraft.Payload.Target.SnapshotDigest = plan.Digest(teamBSnapshotBytes)
	crossTeamDraft.Revision = 1
	crossTeamDraft.UpdatedAt = time.Now().UTC().Truncate(time.Microsecond)
	if err := crossTeamDraft.Validate(); err != nil {
		t.Fatalf("validate owner-scoped Team B Draft fixture: %v", err)
	}
	if err := teamBDrafts.CreateDraft(ctx, crossTeamDraft); err != nil {
		t.Fatalf("persist owner-scoped Team B Draft fixture: %v", err)
	}
	if _, err := adminView.UpdatePlanDraft(crossTeamDraft.ID, crossTeamDraft.Revision, teamBPayload); !errors.Is(err, plan.ErrForbidden) {
		t.Fatalf("Organization Admin Team A operate must not update Team B Draft: %v", err)
	}
	if _, err := adminView.CommitPlanDraft(crossTeamDraft.ID, crossTeamDraft.Revision, "cross-team-target-commit"); !errors.Is(err, plan.ErrForbidden) {
		t.Fatalf("Organization Admin Team A operate must not commit Team B Draft: %v", err)
	}

	if draft.UpdatedAt.Nanosecond()%1_000 != 0 {
		t.Fatalf("Web Draft timestamp must match PostgreSQL microsecond precision: %s", draft.UpdatedAt)
	}
	readDraft, err := initiator.GetPlanDraft(draft.ID)
	if err != nil || readDraft.Revision != draft.Revision {
		t.Fatalf("Web GetPlanDraft: %+v, %v", readDraft, err)
	}
	if _, err := factsResolver.ResolvePlanFacts(ctx, planOwner, planActor, selection, normalizedOperation); err != nil {
		t.Fatalf("production trusted facts re-resolution after Draft create: %v", err)
	}
	updated, err := initiator.UpdatePlanDraft(draft.ID, draft.Revision, payload)
	if err != nil || updated.Revision != draft.Revision+1 {
		t.Fatalf("Web CAS UpdatePlanDraft: %+v, %v", updated, err)
	}
	if _, err := initiator.UpdatePlanDraft(draft.ID, draft.Revision, payload); !errors.Is(err, plan.ErrConflict) {
		t.Fatalf("stale Web Draft revision must conflict: %v", err)
	}

	if _, err := root.auth.CreateUser("plan-read-only", lifecyclePassword, auth.RoleUser); err != nil {
		t.Fatalf("create read-only Plan user: %v", err)
	}
	var readOnlyUserID string
	for _, user := range root.auth.UserBriefs() {
		if user.Username == "plan-read-only" {
			readOnlyUserID = user.ID
			break
		}
	}
	if readOnlyUserID == "" {
		t.Fatal("read-only Plan user missing from trusted user directory")
	}
	if err := root.SetTeamMember(team.ID, readOnlyUserID, string(auth.RoleUser)); err != nil {
		t.Fatalf("assign read-only Team membership: %v", err)
	}
	readOnly := NewSessionView(root, "web-plan-read-only")
	if _, err := readOnly.Login("plan-read-only", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	if err := readOnly.auth.ChangePassword(ctx, lifecyclePassword, "phase3-read-only-password"); err != nil {
		t.Fatalf("complete read-only user first login: %v", err)
	}
	if err := readOnly.auth.AuthorizeCluster(auth.PermRead, "web-plan-cluster"); err != nil {
		t.Fatalf("read-only user should retain target-cluster read: %v", err)
	}
	if err := readOnly.auth.AuthorizeCluster(auth.PermOperate, "web-plan-cluster"); err == nil {
		t.Fatal("read-only user unexpectedly has target-cluster operate")
	}
	readOnlyInputs, err := json.Marshal(map[string]any{
		"kind": "Pod", "namespace": "default", "name": "api", "disableLogs": false,
	})
	if err != nil {
		t.Fatal(err)
	}
	readOnlyOperation, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(ctx,
		plan.OperationRef{ID: "incident.investigate", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "incident.open", Version: 1}, CanonicalInputs: readOnlyInputs}})
	if err != nil {
		t.Fatalf("normalize read-only disableLogs=false operation: %v", err)
	}
	readOnlyPayload := plan.Payload{Operation: readOnlyOperation, Target: plan.TargetBinding{SnapshotRef: snapshot.ID}}
	if _, err := readOnly.CreatePlanDraft(readOnlyPayload); err == nil {
		t.Fatal("read-only user created a Draft with disableLogs=false")
	}
	if _, err := readOnly.UpdatePlanDraft(draft.ID, updated.Revision, readOnlyPayload); err == nil {
		t.Fatal("read-only user updated a Draft with disableLogs=false")
	}
	if _, err := readOnly.CommitPlanDraft(draft.ID, updated.Revision, "read-only-plan-commit"); err == nil {
		t.Fatal("read-only user committed a Draft")
	}

	if _, err := root.auth.CreateUser("plan-revoked-operator", lifecyclePassword, auth.RoleUser); err != nil {
		t.Fatalf("create revocation-test user: %v", err)
	}
	var revokedUserID string
	for _, user := range root.auth.UserBriefs() {
		if user.Username == "plan-revoked-operator" {
			revokedUserID = user.ID
			break
		}
	}
	if revokedUserID == "" {
		t.Fatal("revocation-test user missing from trusted user directory")
	}
	if err := root.SetTeamMember(team.ID, revokedUserID, string(auth.RoleOperator)); err != nil {
		t.Fatalf("grant temporary Team Operator: %v", err)
	}
	revoked := NewSessionView(root, "web-plan-revoked-operator")
	if _, err := revoked.Login("plan-revoked-operator", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	if err := revoked.auth.ChangePassword(ctx, lifecyclePassword, "phase3-revoked-operator-password"); err != nil {
		t.Fatalf("complete revocation-test user first login: %v", err)
	}
	revokedDraft, err := revoked.CreatePlanDraft(payload)
	if err != nil {
		t.Fatalf("create Draft while exact target-cluster operate is present: %v", err)
	}
	if err := root.SetTeamMember(team.ID, revokedUserID, string(auth.RoleUser)); err != nil {
		t.Fatalf("revoke target Team Operator: %v", err)
	}
	if err := revoked.auth.AuthorizeCluster(auth.PermOperate, "web-plan-cluster"); err == nil {
		t.Fatal("revoked session retained target-cluster operate")
	}
	if _, err := revoked.CommitPlanDraft(revokedDraft.ID, revokedDraft.Revision, "revoked-before-commit"); err == nil {
		t.Fatal("CommitPlanDraft succeeded after target-cluster operate was revoked")
	}
	// Membership changes above advance the Organization fence. Refresh the
	// independent main Draft after those changes before its successful commit.
	updated, err = initiator.UpdatePlanDraft(draft.ID, updated.Revision, payload)
	if err != nil {
		t.Fatalf("refresh main Draft after authorization membership changes: %v", err)
	}

	commitKey := "web-plan-commit-idempotency"
	committed, err := initiator.CommitPlanDraft(draft.ID, updated.Revision, commitKey)
	if err != nil {
		t.Fatalf("Web CommitPlanDraft: %v", err)
	}
	replayedCommit, err := initiator.CommitPlanDraft(draft.ID, updated.Revision, commitKey)
	if err != nil || replayedCommit.ID != committed.ID || replayedCommit.Digest != committed.Digest {
		t.Fatalf("idempotent Web Commit replay changed the Plan: got=%+v want=%+v err=%v", replayedCommit, committed, err)
	}
	readPlan, err := initiator.GetPlan(committed.ID)
	if err != nil || readPlan.Digest != committed.Digest {
		t.Fatalf("Web GetPlan after commit: %+v, %v", readPlan, err)
	}

	// A second independent PostgreSQL Store and App/session composition must observe
	// the same committed Plan, without sharing repository instances or Plan Services.
	pg2, err := pgstore.Open(ctx, dsn, keyring)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg2.Close)
	if err := pg2.Init(ctx); err != nil {
		t.Fatal(err)
	}
	root2 := NewApp(nil)
	SetStore(root2, store.FromPostgres(pg2))
	SetPlanCatalog(root2, catalog)
	root2.initAuthWith(root2.store)
	if root2.authErr != nil {
		t.Fatal(root2.authErr)
	}
	root2.initTarget()
	root2.initAutonomy()
	root2.initPlan()
	if root2.planService != nil || root2.criticalAudit == nil {
		t.Fatalf("second PostgreSQL root must not own a global Plan Service: plan=%v audit=%v", root2.planService != nil, root2.criticalAudit != nil)
	}
	reader := NewSessionView(root2, "web-plan-second-store-reader")
	if _, err := reader.Login("plan-initiator", "phase3-initiator-password"); err != nil {
		t.Fatal(err)
	}
	crossStorePlan, err := reader.GetPlan(committed.ID)
	if err != nil || crossStorePlan.Digest != committed.Digest ||
		!reflect.DeepEqual(crossStorePlan.Payload.Revisions, committed.Payload.Revisions) {
		t.Fatalf("second Store could not read the same committed Plan: %+v, %v", crossStorePlan, err)
	}
	crossStoreReplay, err := reader.CommitPlanDraft(draft.ID, updated.Revision, commitKey)
	if err != nil || crossStoreReplay.ID != committed.ID || crossStoreReplay.Digest != committed.Digest {
		t.Fatalf("second Store idempotent Commit replay changed the Plan: got=%+v want=%+v err=%v", crossStoreReplay, committed, err)
	}

	reviewer := NewSessionView(root2, "web-plan-reviewer")
	if _, err := reviewer.Login("plan-reviewer", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	if err := reviewer.auth.ChangePassword(ctx, lifecyclePassword, "phase3-reviewer-password"); err != nil {
		t.Fatalf("complete reviewer first login: %v", err)
	}
	approvalInput := PlanApprovalInput{
		PlanID: committed.ID, Decision: plan.DecisionApprove, Scope: []string{}, IdempotencyKey: "web-plan-approval-idempotency",
	}
	approval, err := reviewer.AppendPlanApproval(approvalInput)
	if err != nil {
		t.Fatalf("Web AppendPlanApproval: %v", err)
	}
	ReleaseView(reviewer)
	reviewerAfterRestart := NewSessionView(root2, "web-plan-reviewer-reopened")
	if _, err := reviewerAfterRestart.Login("plan-reviewer", "phase3-reviewer-password"); err != nil {
		t.Fatal(err)
	}
	state, err := reviewerAfterRestart.GetPlanApprovalState(committed.ID)
	if err != nil || state.State != plan.ApprovalApproved || state.ApprovedCount != 1 {
		t.Fatalf("Web approval state after session recreation: %+v, %v", state, err)
	}
	replayed, err := reviewerAfterRestart.AppendPlanApproval(approvalInput)
	if err != nil || replayed.ID != approval.ID || replayed.AuditEventID != approval.AuditEventID {
		t.Fatalf("Web Approval idempotency replay: %+v, %v", replayed, err)
	}

	// Exercise the actual Web App.CreateRun path with the committed PostgreSQL Plan,
	// durable Approval, current session actor, immutable Catalog and production RunRepository.
	// The production allowlist is empty, so the Run must persist first and the worker
	// must subsequently block its Step before dispatch.
	runKey := run.IdempotencyKey("web-production-run-create")
	createdRun, err := reviewerAfterRestart.CreateRun(ctx, committed.ID, run.Digest(committed.Digest), runKey, "web-production-run")
	if err != nil {
		t.Fatalf("production Web CreateRun: %v", err)
	}
	if createdRun.Run().State() != run.RunQueued || len(createdRun.Steps()) != 1 ||
		createdRun.Steps()[0].State() != run.StepPending {
		t.Fatalf("production Web CreateRun did not persist a queued Run and pending Step: run=%s steps=%+v",
			createdRun.Run().State(), createdRun.Steps())
	}
	replayedRun, err := reviewerAfterRestart.CreateRun(ctx, committed.ID, run.Digest(committed.Digest), runKey, "web-production-run")
	if err != nil || !replayedRun.Replayed() || replayedRun.Run().ID() != createdRun.Run().ID() {
		t.Fatalf("production Web CreateRun idempotency replay: receipt=%+v err=%v", replayedRun, err)
	}
	productionRunRepository, err := pg2.RunRepository()
	if err != nil {
		t.Fatalf("production Web RunRepository: %v", err)
	}
	// Keep the test coupled to the domain ports, not the concrete PostgreSQL type.
	var productionRuns run.RunRepository = productionRunRepository
	var productionSteps run.StepRepository = productionRunRepository
	webRuntime, err := NewWebRunRuntime(pg2, catalog, RunRuntimeTuning{PollInterval: 30 * time.Millisecond})
	if err != nil {
		t.Fatalf("compose production Web Run runtime: %v", err)
	}
	if webRuntime.AllowedActions() != 0 {
		t.Fatalf("production Web allowlist must remain empty, got %d", webRuntime.AllowedActions())
	}
	rrStart(t, webRuntime)
	rrEventually(t, "production Web Run to become durably blocked by the empty allowlist", func() bool {
		return rrRunState(t, productionRuns, committed.Owner, string(createdRun.Run().ID())) == run.RunBlocked
	})
	rrStop(t, webRuntime)
	blockedSteps, _, err := productionSteps.ListSteps(ctx, committed.Owner, createdRun.Run().ID(), run.PageCursor{}, 10)
	if err != nil || len(blockedSteps) != 1 {
		t.Fatalf("read production Web Run Steps: %+v err=%v", blockedSteps, err)
	}
	blockedStep := blockedSteps[0]
	if blockedStep.State() != run.StepBlocked || blockedStep.DispatchCommitted() ||
		blockedStep.Attempt() != 1 || blockedStep.IntentAuditEventID() != "" {
		t.Fatalf("production Web disallowed Action crossed dispatch boundary: state=%s dispatch=%v attempt=%d intent=%q",
			blockedStep.State(), blockedStep.DispatchCommitted(), blockedStep.Attempt(), blockedStep.IntentAuditEventID())
	}

	// Exercise the Organization-owned ServicePrincipal path separately. It is
	// bound to a second Team-owned cluster and may act only through an explicit
	// Team delegation plus an action-specific technical Grant.
	if err := root.store.Clusters().Save(&k8s.ClusterMeta{
		ID: "web-plan-service-cluster", TeamID: team.ID, DisplayName: "web-plan-service-cluster",
		Mode: k8s.ModeInCluster, Environment: "test",
	}, nil); err != nil {
		t.Fatalf("persist ServicePrincipal target cluster: %v", err)
	}
	serviceGroup, err := initiator.target.CreateGroup(ctx, targetActor, target.CreateGroupInput{
		Owner: owner,
		Content: target.GroupContent{Name: "web-plan-service-target", Selector: target.SelectorDefinition{Members: []target.ObjectRef{{
			ClusterID: "web-plan-service-cluster", Version: "v1", Kind: "Pod", Namespace: "default", Name: "worker",
		}}}},
	})
	if err != nil {
		t.Fatalf("create ServicePrincipal Target Group: %v", err)
	}
	serviceSnapshot := target.TargetSnapshot{
		ID: "web-plan-service-snapshot", GroupID: serviceGroup.ID, GroupRevision: serviceGroup.Revision,
		Owner: owner, RequestedBy: targetActor, ResolvedAt: now,
		Coverage: []target.ClusterCoverage{{ClusterID: "web-plan-service-cluster", Outcome: target.OutcomeComplete, Targets: 1}},
		Owners:   []target.OwnerObservation{{ClusterID: "web-plan-service-cluster", Owner: owner}},
		Targets: []target.ResolvedTarget{{Identity: target.TargetIdentity{
			ClusterID: "web-plan-service-cluster", Version: "v1", Kind: "Pod", Resource: "pods",
			Namespace: "default", Name: "worker", UID: "web-plan-service-pod-uid",
		}, ResourceVersion: "1"}},
	}
	if err := serviceSnapshot.Validate(); err != nil {
		t.Fatalf("validate ServicePrincipal Target Snapshot: %v", err)
	}
	if _, err := pg.TargetBackend().PublishSnapshot(ctx, serviceSnapshot); err != nil {
		t.Fatalf("publish ServicePrincipal Target Snapshot: %v", err)
	}
	rootUser, err := root.auth.Current()
	if err != nil {
		t.Fatal(err)
	}
	rootActor := identity.ActorRef{Kind: identity.ActorUser, ID: rootUser.ID}
	serviceIdentities, err := identity.NewService(pg.IdentityBackend(), root.criticalAudit,
		webIdentityAdminAuthorizer{app: root}, webIdentityClusterOwner{owners: owners})
	if err != nil {
		t.Fatal(err)
	}
	servicePrincipal, err := serviceIdentities.Create(ctx, identity.CreateRequest{
		Actor: rootActor, Kind: identity.PrincipalService, OrgID: pg.OrgID(),
		DisplayName: "web-plan-service-principal", MutationID: "web-plan-service-principal-create",
	})
	if err != nil {
		t.Fatalf("create Organization ServicePrincipal: %v", err)
	}
	serviceBinding, err := serviceIdentities.AssignBinding(ctx, identity.AssignBindingRequest{
		Actor: rootActor, Principal: servicePrincipal.Ref, ClusterID: "web-plan-service-cluster",
		MutationID: "web-plan-service-binding-create",
	})
	if err != nil {
		t.Fatalf("bind ServicePrincipal to Team-owned cluster: %v", err)
	}
	serviceCredentialEventID := "evt-web-plan-service-credential"
	if err := root.criticalAudit.AppendIntent(ctx, audit.CriticalIntent{
		EventID: serviceCredentialEventID, MutationID: "web-plan-service-credential-seed",
		RequestDigest: plan.Digest([]byte("web-plan-service-credential-seed")), ActorKind: string(identity.ActorUser),
		ActorID: rootActor.ID, PrincipalKind: string(identity.PrincipalService), PrincipalID: servicePrincipal.Ref.ID,
		OrgID: pg.OrgID(), TeamID: team.ID, ClusterID: "web-plan-service-cluster",
		Action: "credential.provision", ResourceType: "principal-credential", ResourceID: serviceBinding.ID, OccurredAt: now,
	}); err != nil {
		t.Fatalf("append ServicePrincipal credential intent: %v", err)
	}
	if err := root.criticalAudit.AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: serviceCredentialEventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: now,
	}); err != nil {
		t.Fatalf("append ServicePrincipal credential outcome: %v", err)
	}
	serviceCredentialKey := credential.Key{ClusterID: "web-plan-service-cluster", Scope: credential.ScopePrincipal,
		Principal: servicePrincipal.Ref, BindingID: serviceBinding.ID}
	if _, err := pg.Credentials().Put(ctx, credential.Record{
		Meta:   credential.Meta{Key: serviceCredentialKey, Kind: credential.KindStatic, LastAuditEventID: serviceCredentialEventID},
		Secret: []byte("web-plan-service-integration-secret"),
	}, 0); err != nil {
		t.Fatalf("persist ServicePrincipal credential: %v", err)
	}
	if _, err := serviceIdentities.ActivateBinding(ctx, identity.BindingTransitionRequest{
		Actor: rootActor, Principal: servicePrincipal.Ref, ClusterID: "web-plan-service-cluster",
		ExpectedRevision: serviceBinding.Revision, MutationID: "web-plan-service-binding-activate",
	}); err != nil {
		t.Fatalf("activate ServicePrincipal binding: %v", err)
	}
	if _, err := grantService.CreateDelegation(ctx, authorization.CreateDelegationRequest{
		Actor: actor, OrgID: pg.OrgID(), OwnerTeamID: team.ID, ServicePrincipal: servicePrincipal.Ref,
		Actions:   []authorization.OperationAction{{OperationID: "incident.investigate", ActionID: "incident.open"}},
		Targets:   authorization.TargetScope{OrgID: pg.OrgID(), ClusterIDs: []string{"web-plan-service-cluster"}},
		ExpiresAt: now.Add(time.Hour), MutationID: "web-plan-service-delegation",
	}); err != nil {
		t.Fatalf("create Team delegation to ServicePrincipal: %v", err)
	}
	rootGrantService, err := authorization.NewService(grantBackend, grantBackend, root.criticalAudit,
		webPlanTestGrantAdminAuthorizer{access: root.auth},
		webAuthorizationOwners{app: root, owners: owners}, webIdentityStateReader{identities: serviceIdentities})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rootGrantService.CreateGrant(ctx, authorization.CreateGrantRequest{
		Actor: rootActor, Principal: servicePrincipal.Ref,
		Actions:   []authorization.OperationAction{{OperationID: "incident.investigate", ActionID: "incident.open"}},
		Targets:   authorization.TargetScope{OrgID: pg.OrgID(), ClusterIDs: []string{"web-plan-service-cluster"}},
		ExpiresAt: now.Add(time.Hour), MutationID: "web-plan-service-grant",
	}); err != nil {
		t.Fatalf("create ServicePrincipal action-specific Grant: %v", err)
	}
	// The Action inputs must describe the ServicePrincipal target itself: the resolver
	// rejects inputs that do not match the snapshot's resolved object.
	serviceInputs, err := json.Marshal(map[string]any{"kind": "Pod", "namespace": "default", "name": "worker"})
	if err != nil {
		t.Fatal(err)
	}
	serviceOperation, _, err := (plan.CatalogAdapter{Catalog: catalog}).NormalizeOperation(ctx,
		plan.OperationRef{ID: "incident.investigate", Version: 1},
		[]plan.ActionInput{{Action: plan.ActionRef{ID: "incident.open", Version: 1}, CanonicalInputs: serviceInputs}})
	if err != nil {
		t.Fatalf("normalize ServicePrincipal target operation: %v", err)
	}
	serviceFacts, err := factsResolver.ResolvePlanFacts(ctx, planOwner, planActor,
		plan.TargetSelection{SnapshotRef: serviceSnapshot.ID}, serviceOperation)
	if err != nil {
		t.Fatalf("resolve ServicePrincipal facts through Team delegation: %v", err)
	}
	servicePrincipalRef := base64.RawURLEncoding.EncodeToString([]byte(string(identity.PrincipalService) + "\x00" + servicePrincipal.Ref.ID))
	if len(serviceFacts.Identities) != 1 || serviceFacts.Identities[0].PrincipalRef != servicePrincipalRef {
		t.Fatalf("ServicePrincipal delegation resolved an unexpected technical identity: %+v", serviceFacts.Identities)
	}

	ReleaseView(reviewerAfterRestart)
	ReleaseView(reader)
	ReleaseView(initiator)
}
