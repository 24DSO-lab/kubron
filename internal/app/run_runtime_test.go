// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/run/worker"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/testsupport/pgtest"
	"github.com/24DSO-lab/kubron/internal/testsupport/planseed"
)

// ---- test-only doubles; none are reachable from production code ----

type rrPlans struct{ value plan.Plan }

func (p rrPlans) GetPlan(_ context.Context, o plan.OwnerScope, id string) (plan.Plan, error) {
	if p.value.ID != id || !p.value.Owner.Equal(o) {
		return plan.Plan{}, run.ErrNotFound
	}
	return p.value, nil
}
func (p rrPlans) ListApprovals(context.Context, plan.OwnerScope, string) ([]plan.ApprovalEvent, error) {
	return nil, nil
}

type rrAllowCreate struct{}

func (rrAllowCreate) AuthorizeCreateRun(context.Context, plan.ActorRef, run.OwnerScope, string) error {
	return nil
}
func (rrAllowCreate) ValidateAction(context.Context, string, plan.OperationRef, plan.ActionRef) error {
	return nil
}

type rrAdapter struct {
	dispatches atomic.Int32
	block      chan struct{} // when set: signal entry, then wait for cancellation
	entered    atomic.Bool
}

func (a *rrAdapter) Observe(_ context.Context, c engine.ActionCall) (engine.Observation, error) {
	return engine.Observation{ObservedAt: time.Now().UTC(), TargetRevision: "1", SnapshotDigest: c.Target.SnapshotDigest, SafeCode: "observed"}, nil
}
func (a *rrAdapter) Dispatch(ctx context.Context, _ engine.ActionCall) (engine.InvocationResult, error) {
	a.dispatches.Add(1)
	if a.block != nil && a.entered.CompareAndSwap(false, true) {
		close(a.block)
		<-ctx.Done()
		return engine.InvocationResult{}, ctx.Err()
	}
	return engine.InvocationResult{Completed: true, SafeCode: "done", ProviderRevision: "1"}, nil
}
func (a *rrAdapter) VerifyFresh(_ context.Context, _ engine.ActionCall, o engine.Observation, _ engine.InvocationResult) (engine.Verification, error) {
	return engine.Verification{Verified: true, Definitive: true, ObservedAt: time.Now().UTC(), TargetRevision: o.TargetRevision, SafeCode: "verified"}, nil
}
func (a *rrAdapter) ReconcileFresh(context.Context, engine.ActionCall) (engine.Verification, error) {
	return engine.Verification{Verified: true, Definitive: true, ObservedAt: time.Now().UTC(), TargetRevision: "1", SafeCode: "verified"}, nil
}

var rrAction = plan.ActionRef{ID: "test.read", Version: 1}

// rrCatalog is a test catalog with exactly one read-only Action. The builtin catalog has no
// executable Action in Phase 4 (ADR-0065), so lifecycle tests need their own.
func rrCatalog(t *testing.T) *actioncatalog.Catalog {
	t.Helper()
	builtin, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	base, err := builtin.Action(actioncatalog.Ref{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	operation, err := builtin.Operation(actioncatalog.Ref{ID: "incident.investigate", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	operation.ActionRefs = []actioncatalog.Ref{{ID: rrAction.ID, Version: rrAction.Version}}
	a := base
	a.ID, a.Version, a.Execution, a.Approvals = rrAction.ID, rrAction.Version, actioncatalog.ExecutionReadOnly, nil
	a.Retry, a.Idempotency, a.Verification, a.Recovery = "", nil, nil, nil // non-mutating contract
	a.Budget = &actioncatalog.ExecutionBudget{TimeoutMillis: 5000, MaxTargets: 1, MaxRequests: 1}
	c, err := actioncatalog.New(actioncatalog.Definition{Action: &a}, actioncatalog.Definition{Operation: &operation})
	if err != nil {
		t.Fatalf("cannot derive a test catalog from the builtin one: %v", err)
	}
	return c
}

func rrPlan(t *testing.T, owner plan.OwnerScope) plan.Plan {
	t.Helper()
	catalogVersion, err := rrCatalog(t).Version()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	snapshot, targetBinding, err := planseed.Target(owner, "cluster-1")
	if err != nil {
		t.Fatal(err)
	}
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "incident.investigate", Version: 1}, Actions: []plan.ActionInput{{
			Action: rrAction, SchemaVersion: 1,
			CanonicalInputs: []byte(`{"cluster_id":"cluster-1","safe":true}`), InputDigest: plan.Digest([]byte("input")),
		}}},
		CatalogVersion: catalogVersion,
		Target:         targetBinding,
		Identities:     []plan.IdentityBinding{{PrincipalRef: "principal-1", PrincipalRevision: 1, CredentialBindingRef: "credential-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}},
		Provenance:     plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "creator"}, TriggerKind: "manual", CreatedAt: now},
		Revisions:      plan.RevisionVector{FenceDomain: "organization", FenceRevision: 1, Items: []plan.Revision{{Domain: "target", Ref: "snapshot-1", Value: 1}}},
		Policy:         plan.PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Expiry:         plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour)},
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	p := plan.Plan{ID: "plan-1", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now, AuditEventID: "audit-plan-1"}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	// A Plan used to create PostgreSQL-backed Runs must be committed like in production:
	// Run reads validate the Run against its committed Plan and TargetSnapshot.
	if seed, ok := rrSeedTargets.Load(owner.OrganizationID); ok {
		target := seed.(rrSeedTarget)
		if err := planseed.Seed(context.Background(), target.dsn, target.pg, p, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	return p
}

// rrSeedTargets maps an Organization of a private test database to the means of committing
// synthetic Plans into it.
var rrSeedTargets sync.Map

type rrSeedTarget struct {
	dsn string
	pg  *pgstore.Store
}

// testDatabase returns the URL of a private migrated database that is dropped after the test.
func testDatabase(t *testing.T, baseURL string) string {
	t.Helper()
	migrations, err := pgstore.Migrations()
	if err != nil {
		t.Fatal(err)
	}
	return pgtest.NewDB(t, baseURL, migrations)
}

func rrPostgres(t *testing.T) *pgstore.Store {
	t.Helper()
	pg, _, _ := rrPostgresDB(t)
	return pg
}

// rrPostgresDB is rrPostgres that also returns the URL of the private database and its keyring,
// so that a test can open a second pool on it (for example through a proxy it controls).
func rrPostgresDB(t *testing.T) (*pgstore.Store, string, *secretbox.Keyring) {
	t.Helper()
	url := os.Getenv("KUBRON_TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("KUBRON_REQUIRE_POSTGRES") != "" {
			t.Fatal("KUBRON_TEST_DATABASE_URL is required but not set")
		}
		t.Skip("KUBRON_TEST_DATABASE_URL is not set")
	}
	if !strings.Contains(url[strings.LastIndex(url, "/"):], "test") {
		t.Fatal(`the test database name must contain "test": the schema is dropped`)
	}
	raw := make([]byte, secretbox.KeySize)
	_, _ = rand.Read(raw)
	keys, err := secretbox.ParseKeyring("k1:" + base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	url = testDatabase(t, url)
	pg, err := pgstore.Open(ctx, url, keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pg.Close)
	if _, err := pg.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := pg.Init(ctx); err != nil {
		t.Fatal(err)
	}
	rrSeedTargets.Store(pg.OrgID(), rrSeedTarget{dsn: url, pg: pg})
	t.Cleanup(func() { rrSeedTargets.Delete(pg.OrgID()) })
	return pg, url, keys
}

// rrReplica composes one Web replica from the real PostgreSQL run store and critical audit, the
// shared builder and the given execution allowlist. Only the Plan/facts sources are test doubles.
func rrReplica(t *testing.T, pg *pgstore.Store, catalog *actioncatalog.Catalog, p plan.Plan, registry *production.Registry, tuning RunRuntimeTuning, outageAdapters ...*rrOutageAdapter) *RunRuntime {
	t.Helper()
	if tuning.RecoveryLease == 0 && tuning.LeaseDuration > 0 {
		tuning.RecoveryLease = tuning.LeaseDuration
	}
	if tuning.MaxBackoff == 0 && tuning.LeaseDuration > 0 {
		tuning.MaxBackoff = 5 * tuning.LeaseDuration
	}
	runs, err := pg.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	parts := runRuntimeParts{
		Mode: "web", Runs: runs, Plans: rrPlans{p}, Audit: pg.CriticalRecorder(), Catalog: catalog,
		Facts: securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error { return nil }),
	}
	if len(outageAdapters) > 0 && outageAdapters[0] != nil {
		adapter := outageAdapters[0]
		parts.WrapRepository = func(repository engine.Repository) engine.Repository {
			return &rrOutageRepository{Repository: repository, adapter: adapter}
		}
		parts.WrapAudit = func(recorder audit.CriticalRecorder) audit.CriticalRecorder {
			return &rrOutageAudit{CriticalRecorder: recorder, adapter: adapter}
		}
		parts.WrapInspector = func(inspector worker.Inspector) worker.Inspector {
			return &rrOutageInspector{Inspector: inspector, adapter: adapter}
		}
	}
	rt, err := buildRunRuntime(parts, registry, tuning)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func rrCreateRun(t *testing.T, pg *pgstore.Store, p plan.Plan) (run.RunRepository, string) {
	t.Helper()
	runs, err := pg.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: rrPlans{p}, Authorizer: rrAllowCreate{}, Actions: rrAllowCreate{}, Runs: runs, Clock: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: p.Owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "rr-key"})
	if err != nil {
		t.Fatal(err)
	}
	return runs, string(created.Run().ID())
}

func rrStart(t *testing.T, rt *RunRuntime) {
	t.Helper()
	if err := rt.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func rrStop(t *testing.T, rt *RunRuntime) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := rt.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

func rrRunState(t *testing.T, runs run.RunRepository, owner plan.OwnerScope, id string) run.RunState {
	t.Helper()
	r, err := runs.GetRun(context.Background(), owner, run.RunID(id))
	if err != nil {
		t.Fatal(err)
	}
	return r.State()
}

func rrEventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.NewTimer(20 * time.Second)
	defer timeout.Stop()
	for {
		if cond() {
			return
		}
		select {
		case <-ticker.C:
		case <-timeout.C:
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// ---- tests ----

func TestWebRunCreationPersistsKnownActionWithEmptyProductionAllowlist(t *testing.T) {
	t.Parallel()
	pg := rrPostgres(t)
	catalog := rrCatalog(t)
	st := store.FromPostgres(pg)
	a := NewApp(nil)
	SetStore(a, st)
	a.initAuthWith(st)
	if a.authErr != nil || a.auth == nil {
		t.Fatalf("initialize Web auth service: %v", a.authErr)
	}
	if _, err := a.auth.Setup("web-run-admin", lifecyclePassword); err != nil {
		t.Fatalf("setup Web administrator: %v", err)
	}
	if _, err := a.auth.Login(context.Background(), "web-run-admin", lifecyclePassword); err != nil {
		t.Fatalf("login Web administrator: %v", err)
	}
	a.webPlan = true
	user, err := a.auth.Current()
	if err != nil || user == nil {
		t.Fatalf("resolve authenticated Web actor: %v", err)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	p := rrPlan(t, owner)
	runs, err := pg.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{
		Plans: rrPlans{p}, Authorizer: webRunAuthorizer{app: a}, Actions: runActionCatalogValidator{catalog: catalog}, Runs: runs,
	})
	if err != nil {
		t.Fatal(err)
	}
	command := run.CreateRunCommand{
		Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: user.ID}, IdempotencyKey: "web-empty-production-allowlist",
	}
	unauthorized := command
	unauthorized.RequestedBy = plan.ActorRef{Kind: "user", ID: "different-actor"}
	if _, err := svc.CreateRun(context.Background(), unauthorized); err == nil {
		t.Fatal("Web Run creation accepted a requester different from the authenticated actor")
	}
	foreignTenant := command
	foreignTenant.Owner.OrganizationID = "another-tenant"
	if _, err := svc.CreateRun(context.Background(), foreignTenant); err == nil {
		t.Fatal("Web Run creation accepted a foreign tenant")
	}
	first, err := svc.CreateRun(context.Background(), command)
	if err != nil {
		t.Fatalf("Web Run creation must not depend on execution allowlist: %v", err)
	}
	if first.Run().State() != run.RunQueued || len(first.Steps()) != 1 || first.Steps()[0].State() != run.StepPending {
		t.Fatalf("Web Run/Step state is not honestly pending: Run=%s Steps=%+v", first.Run().State(), first.Steps())
	}
	replay, err := svc.CreateRun(context.Background(), command)
	if err != nil || replay.Run().ID() != first.Run().ID() || !replay.Replayed() {
		t.Fatalf("Web idempotent replay = %+v, %v", replay, err)
	}
}

func TestWebRunRuntimeUsesTheEmptyProductionAllowlistAndFailsClosedWithoutDependencies(t *testing.T) {
	t.Parallel()
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := NewWebRunRuntime(nil, catalog, RunRuntimeTuning{}); err == nil {
		t.Fatal("a Web runtime must not be built without PostgreSQL")
	}
	pg := rrPostgres(t)
	if _, err := NewWebRunRuntime(pg, nil, RunRuntimeTuning{}); err == nil {
		t.Fatal("a Web runtime must not be built without the Action Catalog")
	}
	rt, err := NewWebRunRuntime(pg, catalog, RunRuntimeTuning{PollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if rt.AllowedActions() != 0 {
		t.Fatalf("Phase 4 production allowlist must be empty, has %d entries", rt.AllowedActions())
	}
	other, err := NewWebRunRuntime(pg, catalog, RunRuntimeTuning{})
	if err != nil {
		t.Fatal(err)
	}
	if rt.WorkerID() == other.WorkerID() || !strings.HasPrefix(rt.WorkerID(), "web-") {
		t.Fatalf("each replica needs a unique worker identity: %q %q", rt.WorkerID(), other.WorkerID())
	}
}

func TestWebRunRuntimeStartAndStopAreDeterministic(t *testing.T) {
	t.Parallel()
	pg := rrPostgres(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	rt, err := NewWebRunRuntime(pg, catalog, RunRuntimeTuning{PollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	// A caller that is already cancelled starts nothing and the runtime stays stoppable.
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rt.Start(cancelled); err == nil {
		t.Fatal("start with a cancelled caller must fail")
	}
	rrStop(t, rt)
	// Fresh replicas start and stop in any order without a fixed synchronization delay.
	a, _ := NewWebRunRuntime(pg, catalog, RunRuntimeTuning{PollInterval: 50 * time.Millisecond})
	b, _ := NewWebRunRuntime(pg, catalog, RunRuntimeTuning{PollInterval: 50 * time.Millisecond})
	rrStart(t, a)
	rrStart(t, b)
	rrStop(t, a)
	rrStop(t, a) // idempotent
	rrStop(t, b)
}

func TestRunRuntimeStartFailureReleasesResourcesAndLeavesNothingRunning(t *testing.T) {
	t.Parallel()
	pg := rrPostgres(t)
	catalog := rrCatalog(t)
	runs, err := pg.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	var released atomic.Int32
	rt, err := buildRunRuntime(runRuntimeParts{
		Mode: "web", Runs: runs, Plans: rrPlans{rrPlan(t, plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()})},
		Audit: pg.CriticalRecorder(), Catalog: catalog, Release: func() error { released.Add(1); return nil },
		Facts: securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error { return nil }),
	}, production.Production(), RunRuntimeTuning{})
	if err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := rt.Start(cancelled); err == nil {
		t.Fatal("start must fail")
	}
	if released.Load() != 1 {
		t.Fatalf("a failed start must release held resources exactly once, released %d times", released.Load())
	}
	rrStop(t, rt)
	if released.Load() != 1 {
		t.Fatalf("resources were released twice: %d", released.Load())
	}
}

func TestBuildRunRuntimeRejectsEveryMissingDependency(t *testing.T) {
	t.Parallel()
	pg := rrPostgres(t)
	catalog := rrCatalog(t)
	runs, _ := pg.RunRepository()
	p := rrPlan(t, plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()})
	full := func() runRuntimeParts {
		return runRuntimeParts{Mode: "web", Runs: runs, Plans: rrPlans{p}, Audit: pg.CriticalRecorder(), Catalog: catalog,
			Facts: securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error { return nil })}
	}
	for name, mutate := range map[string]func(*runRuntimeParts){
		"runs":    func(r *runRuntimeParts) { r.Runs = nil },
		"plans":   func(r *runRuntimeParts) { r.Plans = nil },
		"facts":   func(r *runRuntimeParts) { r.Facts = nil },
		"audit":   func(r *runRuntimeParts) { r.Audit = nil },
		"catalog": func(r *runRuntimeParts) { r.Catalog = nil },
	} {
		parts := full()
		mutate(&parts)
		if rt, err := buildRunRuntime(parts, production.Production(), RunRuntimeTuning{}); err == nil || rt != nil {
			t.Fatalf("%s: a runtime must not be built without every production dependency", name)
		}
	}
	if rt, err := buildRunRuntime(full(), nil, RunRuntimeTuning{}); err == nil || rt != nil {
		t.Fatal("a runtime must not be built without an execution allowlist")
	}
}

func TestProductionAllowlistBlocksKnownActionBeforeDispatchInWebRuntime(t *testing.T) {
	t.Parallel()
	pg := rrPostgres(t)
	catalog := rrCatalog(t)
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	p := rrPlan(t, owner)
	runs, runID := rrCreateRun(t, pg, p)

	rt := rrReplica(t, pg, catalog, p, production.Production(), RunRuntimeTuning{PollInterval: 30 * time.Millisecond})
	if rt.AllowedActions() != 0 {
		t.Fatalf("production allowlist must remain empty, got %d", rt.AllowedActions())
	}
	rrStart(t, rt)
	rrEventually(t, "the Run to be durably blocked by the empty production allowlist", func() bool {
		return rrRunState(t, runs, owner, runID) == run.RunBlocked
	})
	rrStop(t, rt)
	stepsRepo, ok := runs.(run.StepRepository)
	if !ok {
		t.Fatal("production Run repository must expose Steps")
	}
	steps, _, err := stepsRepo.ListSteps(context.Background(), owner, run.RunID(runID), run.PageCursor{}, 10)
	if err != nil || len(steps) != 1 {
		t.Fatalf("Steps: %v %v", steps, err)
	}
	step := steps[0]
	if step.State() != run.StepBlocked || step.DispatchCommitted() || step.Attempt() != 1 || step.IntentAuditEventID() != "" {
		t.Fatalf("disallowed Action crossed the dispatch boundary: state=%s dispatch=%v attempt=%d intent=%q",
			step.State(), step.DispatchCommitted(), step.Attempt(), step.IntentAuditEventID())
	}
}

func TestTwoWebReplicasExecuteARunExactlyOnce(t *testing.T) {
	t.Parallel()
	pg := rrPostgres(t)
	catalog := rrCatalog(t)
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	p := rrPlan(t, owner)
	runs, runID := rrCreateRun(t, pg, p)

	adapter := &rrAdapter{}
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: adapter})
	if err != nil {
		t.Fatal(err)
	}
	a := rrReplica(t, pg, catalog, p, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, Concurrency: 3})
	b := rrReplica(t, pg, catalog, p, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, Concurrency: 3})
	rrStart(t, a)
	rrStart(t, b)
	rrEventually(t, "the Run to reach a terminal state", func() bool { return rrRunState(t, runs, owner, runID) == run.RunSucceeded })
	rrStop(t, a)
	rrStop(t, b)
	if n := adapter.dispatches.Load(); n != 1 {
		t.Fatalf("two competing replicas dispatched the Action %d times, want exactly 1", n)
	}
	outcome, err := pg.CriticalRecorder().GetOutcome(context.Background(), owner.OrganizationID, rrIntentEvent(t, runs, owner, runID))
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("critical audit outcome: %+v %v", outcome, err)
	}
}

func rrIntentEvent(t *testing.T, runs run.RunRepository, owner plan.OwnerScope, runID string) string {
	t.Helper()
	steps, ok := runs.(run.StepRepository)
	if !ok {
		t.Fatal("store must also be a StepRepository")
	}
	list, _, err := steps.ListSteps(context.Background(), owner, run.RunID(runID), run.PageCursor{}, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("steps: %v %v", list, err)
	}
	return list[0].IntentAuditEventID()
}

func TestRestartRecoversAnInterruptedRunWithoutRepeatingTheAction(t *testing.T) {
	t.Parallel()
	pg := rrPostgres(t)
	catalog := rrCatalog(t)
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	p := rrPlan(t, owner)
	runs, runID := rrCreateRun(t, pg, p)

	// Process 1: the Action is in flight when the process is told to stop and its grace ends.
	adapter := &rrAdapter{block: make(chan struct{})}
	registry, _ := production.NewRegistry(production.Entry{Action: rrAction, Adapter: adapter})
	first := rrReplica(t, pg, catalog, p, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: time.Second})
	rrStart(t, first)
	select {
	case <-adapter.block:
	case <-time.After(15 * time.Second):
		t.Fatal("the first process never dispatched")
	}
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := first.Stop(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a forced stop must report its deadline, got %v", err)
	}
	if got := rrRunState(t, runs, owner, runID); got.Terminal() {
		t.Fatalf("an interrupted Run must not look finished: %s", got)
	}

	// Process 2 starts later, finds the abandoned Step after its lease expired and recovers it.
	second := rrReplica(t, pg, catalog, p, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: time.Second})
	rrStart(t, second)
	rrEventually(t, "restart recovery to finish the Run", func() bool { return rrRunState(t, runs, owner, runID) == run.RunSucceeded })
	rrStop(t, second)
	if n := adapter.dispatches.Load(); n != 1 {
		t.Fatalf("recovery repeated the Action: %d dispatches", n)
	}
}

func TestWebRunAuthorizerRechecksLiveTeamMembershipAndRole(t *testing.T) {
	pg := rrPostgres(t)
	a := NewApp(nil)
	SetStore(a, store.FromPostgres(pg))
	a.initAuthWith(store.FromPostgres(pg))
	if a.authErr != nil || a.auth == nil {
		t.Fatalf("initialize Web auth service: %v", a.authErr)
	}
	if _, err := a.auth.Setup("visibility-org-admin", lifecyclePassword); err != nil {
		t.Fatalf("setup Organization Admin: %v", err)
	}
	teamAdminPassword := "visibility-team-admin-password-1"
	teamUserPassword := "visibility-team-user-password-1"
	if _, err := a.auth.CreateUser("visibility-team-admin", lifecyclePassword, auth.RoleUser); err != nil {
		t.Fatalf("create Team Admin principal: %v", err)
	}
	if _, err := a.auth.Login(context.Background(), "visibility-team-admin", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	if err := a.auth.ChangePassword(context.Background(), lifecyclePassword, teamAdminPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := a.auth.Login(context.Background(), "visibility-org-admin", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	if _, err := a.auth.CreateUser("visibility-team-user", lifecyclePassword, auth.RoleUser); err != nil {
		t.Fatalf("create Team user principal: %v", err)
	}
	if _, err := a.auth.Login(context.Background(), "visibility-team-user", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	if err := a.auth.ChangePassword(context.Background(), lifecyclePassword, teamUserPassword); err != nil {
		t.Fatal(err)
	}
	if _, err := a.auth.Login(context.Background(), "visibility-team-admin", teamAdminPassword); err != nil {
		t.Fatal(err)
	}
	teamAdmin, err := a.auth.Current()
	if err != nil || teamAdmin == nil {
		t.Fatalf("resolve Team Admin: %v", err)
	}
	if _, err := a.auth.Login(context.Background(), "visibility-team-user", teamUserPassword); err != nil {
		t.Fatal(err)
	}
	teamUser, err := a.auth.Current()
	if err != nil || teamUser == nil {
		t.Fatalf("resolve Team user: %v", err)
	}
	team, err := pg.Directory().CreateTeam("Run visibility team")
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.Directory().SetMember(team.ID, teamAdmin.ID, auth.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	if err := pg.Directory().SetMember(team.ID, teamUser.ID, auth.RoleUser); err != nil {
		t.Fatal(err)
	}
	owner := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: pg.OrgID(), TeamID: team.ID}
	authorizer := webRunAuthorizer{app: a}

	if _, err := a.auth.Login(context.Background(), "visibility-team-admin", teamAdminPassword); err != nil {
		t.Fatal(err)
	}
	requester := plan.ActorRef{Kind: string(identity.ActorUser), ID: teamAdmin.ID}
	if err := authorizer.AuthorizeCreateRun(context.Background(), requester, owner, "plan-1"); err != nil {
		t.Fatalf("current Team Admin membership was denied: %v", err)
	}

	if _, err := a.auth.Login(context.Background(), "visibility-team-user", teamUserPassword); err != nil {
		t.Fatal(err)
	}
	requester = plan.ActorRef{Kind: string(identity.ActorUser), ID: teamUser.ID}
	if err := authorizer.AuthorizeCreateRun(context.Background(), requester, owner, "plan-1"); !errors.Is(err, run.ErrForbidden) {
		t.Fatalf("ordinary Team user gained Run operate permission: %v", err)
	}

	if _, err := a.auth.Login(context.Background(), "visibility-org-admin", lifecyclePassword); err != nil {
		t.Fatal(err)
	}
	orgAdmin, err := a.auth.Current()
	if err != nil || orgAdmin == nil {
		t.Fatalf("resolve Organization Admin: %v", err)
	}
	if err := authorizer.AuthorizeCreateRun(context.Background(), plan.ActorRef{Kind: string(identity.ActorUser), ID: orgAdmin.ID}, owner, "plan-1"); !errors.Is(err, run.ErrForbidden) {
		t.Fatalf("Organization Admin inherited Team Run creation: %v", err)
	}

	if err := pg.Directory().RemoveMember(team.ID, teamAdmin.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := a.auth.Login(context.Background(), "visibility-team-admin", teamAdminPassword); err != nil {
		t.Fatal(err)
	}
	if err := authorizer.AuthorizeCreateRun(context.Background(), plan.ActorRef{Kind: string(identity.ActorUser), ID: teamAdmin.ID}, owner, "plan-1"); !errors.Is(err, run.ErrForbidden) {
		t.Fatalf("revoked Team Admin membership retained Run creation: %v", err)
	}
	if err := authorizer.AuthorizeCreateRun(context.Background(), plan.ActorRef{Kind: "service_principal", ID: "sp-1"}, owner, "plan-1"); !errors.Is(err, run.ErrForbidden) {
		t.Fatalf("ServicePrincipal created a user-owned Run: %v", err)
	}
}
