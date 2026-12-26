// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

var rrLocalOwner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: target.LocalOrgID}

func rrSealer(t *testing.T) *credential.Sealer {
	t.Helper()
	key, err := secrets.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	key.ID = "run-runtime-desktop-key"
	keyring, err := secretbox.NewKeyring(key)
	if err != nil {
		t.Fatal(err)
	}
	env, err := secrets.NewEnvelope(keyring)
	if err != nil {
		t.Fatal(err)
	}
	return credential.NewSealer(env)
}

func rrNoSession() (*auth.UserInfo, error) { return nil, auth.ErrNotAuthenticated }

// rrDesktopProcess is one application process: the data-root lock plus the File graph, opened as
// the application does. closeProcess models the process ending.
type rrDesktopProcess struct {
	root  string
	lock  *fileprocesslock.Lock
	graph *phase3file.Store
	deps  DesktopRunRuntimeDeps
}

// rrAutonomy is a minimal autonomy lister+repository for tests.
type rrAutonomy struct{}

func (rrAutonomy) ListPolicies(ctx context.Context, owner autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Policy, error) {
	return nil, nil
}
func (rrAutonomy) ListProfiles(ctx context.Context, owner autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Profile, error) {
	return nil, nil
}
func (rrAutonomy) ListBindings(ctx context.Context, owner autonomy.OwnerScope, includeDeactivated bool) ([]autonomy.Binding, error) {
	return nil, nil
}

// Repository methods (return unavailable for test stub)
func (rrAutonomy) CreatePolicy(ctx context.Context, v autonomy.Policy) error {
	return autonomy.ErrUnavailable
}
func (rrAutonomy) GetPolicy(ctx context.Context, owner autonomy.OwnerScope, id string) (autonomy.Policy, error) {
	return autonomy.Policy{}, autonomy.ErrUnavailable
}
func (rrAutonomy) GetPolicyRevision(ctx context.Context, owner autonomy.OwnerScope, id string, revision uint64) (autonomy.Policy, error) {
	return autonomy.Policy{}, autonomy.ErrUnavailable
}
func (rrAutonomy) UpdatePolicy(ctx context.Context, owner autonomy.OwnerScope, id string, expectedRevision uint64, next autonomy.Policy) (autonomy.Policy, error) {
	return autonomy.Policy{}, autonomy.ErrUnavailable
}
func (rrAutonomy) DeactivatePolicy(ctx context.Context, owner autonomy.OwnerScope, id string, expectedRevision uint64, meta autonomy.MutationMeta) (autonomy.Policy, error) {
	return autonomy.Policy{}, autonomy.ErrUnavailable
}
func (rrAutonomy) CreateProfile(ctx context.Context, v autonomy.Profile) error {
	return autonomy.ErrUnavailable
}
func (rrAutonomy) GetProfile(ctx context.Context, owner autonomy.OwnerScope, id string) (autonomy.Profile, error) {
	return autonomy.Profile{}, autonomy.ErrUnavailable
}
func (rrAutonomy) GetProfileRevision(ctx context.Context, owner autonomy.OwnerScope, id string, revision uint64) (autonomy.Profile, error) {
	return autonomy.Profile{}, autonomy.ErrUnavailable
}
func (rrAutonomy) UpdateProfile(ctx context.Context, owner autonomy.OwnerScope, id string, expectedRevision uint64, next autonomy.Profile) (autonomy.Profile, error) {
	return autonomy.Profile{}, autonomy.ErrUnavailable
}
func (rrAutonomy) DeactivateProfile(ctx context.Context, owner autonomy.OwnerScope, id string, expectedRevision uint64, meta autonomy.MutationMeta) (autonomy.Profile, error) {
	return autonomy.Profile{}, autonomy.ErrUnavailable
}
func (rrAutonomy) CreateBinding(ctx context.Context, v autonomy.Binding) error {
	return autonomy.ErrUnavailable
}
func (rrAutonomy) GetBinding(ctx context.Context, owner autonomy.OwnerScope, id string) (autonomy.Binding, error) {
	return autonomy.Binding{}, autonomy.ErrUnavailable
}
func (rrAutonomy) GetBindingRevision(ctx context.Context, owner autonomy.OwnerScope, id string, revision uint64) (autonomy.Binding, error) {
	return autonomy.Binding{}, autonomy.ErrUnavailable
}
func (rrAutonomy) UpdateBinding(ctx context.Context, owner autonomy.OwnerScope, id string, expectedRevision uint64, next autonomy.Binding) (autonomy.Binding, error) {
	return autonomy.Binding{}, autonomy.ErrUnavailable
}
func (rrAutonomy) DeactivateBinding(ctx context.Context, owner autonomy.OwnerScope, id string, expectedRevision uint64, meta autonomy.MutationMeta) (autonomy.Binding, error) {
	return autonomy.Binding{}, autonomy.ErrUnavailable
}

func rrOpenDesktop(t *testing.T, root string, sealer *credential.Sealer, catalog *actioncatalog.Catalog) *rrDesktopProcess {
	t.Helper()
	lock, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatalf("open the data-root lock: %v", err)
	}
	graph, err := phase3file.OpenRepositoriesWithLock(root, sealer, lock)
	if err != nil {
		_ = lock.Close()
		t.Fatal(err)
	}
	validator := plan.SharedFenceRevisionValidator{Coordinator: graph.Coord, CurrentUser: rrNoSession, CatalogVersion: catalog.Version}
	if err := graph.OpenPlans(validator, time.Now); err != nil {
		t.Fatal(err)
	}
	recorder, err := store.OpenCriticalRecorder(store.NewFile(root))
	if err != nil {
		t.Fatal(err)
	}
	// UserStore for background fact revalidation (local-user/local-user-rbac checks).
	authDir := root + "/auth"
	authSvc, err := auth.NewService(authDir)
	if err != nil {
		t.Fatal(err)
	}
	// Autonomy listers for autonomy fact revalidation.
	autonomyLister := rrAutonomy{}
	p := &rrDesktopProcess{root: root, lock: lock, graph: graph,
		deps: DesktopRunRuntimeDeps{
			Graph:       graph,
			CurrentUser: rrNoSession,
			UserStore:   authSvc,
			Autonomy:    autonomyLister,
			Profiles:    autonomyLister,
			Bindings:    autonomyLister,
			Recorder:    recorder,
			Catalog:     catalog,
		}}
	t.Cleanup(p.closeProcess)
	return p
}

func (p *rrDesktopProcess) closeProcess() {
	_ = p.graph.Close()
	_ = store.CloseCriticalRecorder(store.NewFile(p.root))
	_ = p.lock.Close()
}

// rrDesktopReplica composes a Desktop runtime on the real File graph, lock and critical audit.
// plans and facts replace the corresponding parts only when non-nil (see each test).
func rrDesktopReplica(t *testing.T, p *rrDesktopProcess, registry *production.Registry, plans runRuntimePlans, facts securitygate.Facts, tuning RunRuntimeTuning) *RunRuntime {
	t.Helper()
	parts, err := desktopRunParts(p.deps)
	if err != nil {
		t.Fatal(err)
	}
	if plans != nil {
		parts.Plans = plans
	}
	if facts != nil {
		parts.Facts = facts
	}
	rt, err := buildRunRuntime(parts, registry, tuning)
	if err != nil {
		t.Fatal(err)
	}
	return rt
}

func rrCreateRunIn(t *testing.T, runs run.RunRepository, p plan.Plan) string {
	t.Helper()
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: rrPlans{p}, Authorizer: rrAllowCreate{}, Actions: rrAllowCreate{}, Runs: runs, Clock: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: p.Owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "rr-key"})
	if err != nil {
		t.Fatal(err)
	}
	return string(created.Run().ID())
}

var rrAllowFacts = securitygate.FactsFunc(func(context.Context, plan.OwnerScope, plan.Plan) error {
	return nil
})

// ---- Desktop lifecycle tests ----

func TestDesktopRunRuntimeIsProcessOwnedAndHoldsTheDataRootLockWhileRunning(t *testing.T) {
	root := t.TempDir()
	sealer := rrSealer(t)
	catalog := rrCatalog(t)
	proc := rrOpenDesktop(t, root, sealer, catalog)

	rt, err := NewDesktopRunRuntime(proc.deps, RunRuntimeTuning{PollInterval: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	if rt.AllowedActions() != 0 || !strings.HasPrefix(rt.WorkerID(), "desktop-") {
		t.Fatalf("allowlist=%d worker=%q", rt.AllowedActions(), rt.WorkerID())
	}
	rrStart(t, rt)
	time.Sleep(150 * time.Millisecond)

	// A second process cannot own the same File runtime while this one is alive.
	if l, err := fileprocesslock.Open(root); err == nil {
		_ = l.Close()
		t.Fatal("a second process opened the File runtime while the workers were running")
	}
	if _, err := phase3file.OpenRepositories(root, sealer); err == nil {
		t.Fatal("a second process opened the File graph while the workers were running")
	}

	// Stopping the workers does not release the lock: the process still owns the data root
	// until it ends, so repositories are never used by another process in between.
	rrStop(t, rt)
	if l, err := fileprocesslock.Open(root); err == nil {
		_ = l.Close()
		t.Fatal("the lock must be held until the process releases the graph")
	}
	proc.closeProcess() // the process ends
	l, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatalf("the lock must be released when the process ends: %v", err)
	}
	_ = l.Close()
}

func TestDesktopRunRuntimeRejectsMissingDependencies(t *testing.T) {
	proc := rrOpenDesktop(t, t.TempDir(), rrSealer(t), rrCatalog(t))
	for name, mutate := range map[string]func(*DesktopRunRuntimeDeps){
		"graph":     func(d *DesktopRunRuntimeDeps) { d.Graph = nil },
		"session":   func(d *DesktopRunRuntimeDeps) { d.CurrentUser = nil },
		"userstore": func(d *DesktopRunRuntimeDeps) { d.UserStore = nil },
		"autonomy":  func(d *DesktopRunRuntimeDeps) { d.Autonomy = nil },
		"profiles":  func(d *DesktopRunRuntimeDeps) { d.Profiles = nil },
		"bindings":  func(d *DesktopRunRuntimeDeps) { d.Bindings = nil },
		"recorder":  func(d *DesktopRunRuntimeDeps) { d.Recorder = nil },
		"catalog":   func(d *DesktopRunRuntimeDeps) { d.Catalog = nil },
	} {
		d := proc.deps
		mutate(&d)
		if rt, err := NewDesktopRunRuntime(d, RunRuntimeTuning{}); err == nil || rt != nil {
			t.Fatalf("%s: a Desktop runtime must not be built without every dependency", name)
		}
	}
}

func TestDesktopWorkerBlocksKnownActionWithEmptyProductionAllowlist(t *testing.T) {
	proc := rrOpenDesktop(t, t.TempDir(), rrSealer(t), rrCatalog(t))
	p := rrPlan(t, rrLocalOwner)
	runID := rrCreateRunIn(t, proc.graph.Runs, p)
	rt := rrDesktopReplica(t, proc, production.Production(), rrPlans{p}, rrAllowFacts, RunRuntimeTuning{PollInterval: 30 * time.Millisecond})
	if rt.AllowedActions() != 0 {
		t.Fatalf("production allowlist must remain empty, got %d", rt.AllowedActions())
	}
	rrStart(t, rt)
	rrEventually(t, "the Run to be durably blocked by the empty production allowlist", func() bool {
		return rrRunState(t, proc.graph.Runs, rrLocalOwner, runID) == run.RunBlocked
	})
	rrStop(t, rt)
	steps, _, err := proc.graph.Runs.ListSteps(context.Background(), rrLocalOwner, run.RunID(runID), run.PageCursor{}, 10)
	if err != nil || len(steps) != 1 {
		t.Fatalf("Steps: %v %v", steps, err)
	}
	step := steps[0]
	if step.State() != run.StepBlocked || step.DispatchCommitted() || step.Attempt() != 1 || step.IntentAuditEventID() != "" {
		t.Fatalf("disallowed Action crossed dispatch boundary: state=%s dispatch=%v attempt=%d intent=%q",
			step.State(), step.DispatchCommitted(), step.Attempt(), step.IntentAuditEventID())
	}
}

func TestDesktopWorkersOutliveTheStartContextAndCompleteARun(t *testing.T) {
	proc := rrOpenDesktop(t, t.TempDir(), rrSealer(t), rrCatalog(t))
	p := rrPlan(t, rrLocalOwner)
	runID := rrCreateRunIn(t, proc.graph.Runs, p)
	adapter := &rrAdapter{}
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: adapter})
	if err != nil {
		t.Fatal(err)
	}
	rt := rrDesktopReplica(t, proc, registry, rrPlans{p}, rrAllowFacts, RunRuntimeTuning{PollInterval: 30 * time.Millisecond})

	// The context handed to Start stands for the window/startup context. Ending it (a closed
	// window, a hidden app) must not stop the workers: only process shutdown does.
	window, closeWindow := context.WithCancel(context.Background())
	if err := rt.Start(window); err != nil {
		t.Fatal(err)
	}
	closeWindow()
	rrEventually(t, "the Run to complete after the window context ended", func() bool {
		return rrRunState(t, proc.graph.Runs, rrLocalOwner, runID) == run.RunSucceeded
	})
	rrStop(t, rt)
	if n := adapter.dispatches.Load(); n != 1 {
		t.Fatalf("the Action was dispatched %d times, want 1", n)
	}
}

func TestDesktopRestartRecoversAnInterruptedRunWithoutRepeatingTheAction(t *testing.T) {
	root := t.TempDir()
	sealer := rrSealer(t)
	catalog := rrCatalog(t)
	p := rrPlan(t, rrLocalOwner)

	// Process 1: the Action is in flight when the process is stopped and its grace period ends.
	first := rrOpenDesktop(t, root, sealer, catalog)
	runID := rrCreateRunIn(t, first.graph.Runs, p)
	adapter := &rrAdapter{block: make(chan struct{})}
	registry, _ := production.NewRegistry(production.Entry{Action: rrAction, Adapter: adapter})
	rt := rrDesktopReplica(t, first, registry, rrPlans{p}, rrAllowFacts, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: time.Second})
	rrStart(t, rt)
	select {
	case <-adapter.block:
	case <-time.After(15 * time.Second):
		t.Fatal("the first process never dispatched")
	}
	short, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := rt.Stop(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a forced stop must report its deadline, got %v", err)
	}
	if got := rrRunState(t, first.graph.Runs, rrLocalOwner, runID); got.Terminal() {
		t.Fatalf("an interrupted Run must not look finished: %s", got)
	}
	first.closeProcess() // the process exits

	// Process 2: the next launch recovers the abandoned Step with its first sweep.
	second := rrOpenDesktop(t, root, sealer, catalog)
	rt2 := rrDesktopReplica(t, second, registry, rrPlans{p}, rrAllowFacts, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: time.Second})
	rrStart(t, rt2)
	rrEventually(t, "restart recovery to finish the Run", func() bool {
		return rrRunState(t, second.graph.Runs, rrLocalOwner, runID) == run.RunSucceeded
	})
	rrStop(t, rt2)
	if n := adapter.dispatches.Load(); n != 1 {
		t.Fatalf("recovery repeated the Action: %d dispatches", n)
	}
}

// The production Desktop gate depends on the shared File fence and the local sign-in. With no
// signed-in local user, or a Plan that is not bound to the local fence domain, it must deny:
// nothing is dispatched and nothing is reported successful.
func TestDesktopProductionGateFailsClosed(t *testing.T) {
	proc := rrOpenDesktop(t, t.TempDir(), rrSealer(t), rrCatalog(t))
	p := rrPlan(t, rrLocalOwner) // fence domain "organization", not "local"
	runID := rrCreateRunIn(t, proc.graph.Runs, p)
	adapter := &rrAdapter{}
	registry, _ := production.NewRegistry(production.Entry{Action: rrAction, Adapter: adapter})
	rt := rrDesktopReplica(t, proc, registry, rrPlans{p}, nil /* the real Desktop gate */, RunRuntimeTuning{PollInterval: 30 * time.Millisecond})
	rrStart(t, rt)
	rrEventually(t, "the Run to be blocked by the gate", func() bool {
		return rrRunState(t, proc.graph.Runs, rrLocalOwner, runID) == run.RunBlocked
	})
	rrStop(t, rt)
	if n := adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times although the security gate denied it", n)
	}
}

// Web and Desktop share one builder, one allowlist and one gate contract. The same Run, registry
// and unavailable security facts must produce the same observable result on both: nothing is
// dispatched and the Run does not succeed.
func TestWebAndDesktopProductionGatesFailClosedIdentically(t *testing.T) {
	t.Parallel()
	catalog := rrCatalog(t)

	desktop := rrOpenDesktop(t, t.TempDir(), rrSealer(t), catalog)
	dPlan := rrPlan(t, rrLocalOwner)
	dRun := rrCreateRunIn(t, desktop.graph.Runs, dPlan)
	dAdapter := &rrAdapter{}
	dRegistry, _ := production.NewRegistry(production.Entry{Action: rrAction, Adapter: dAdapter})
	dRT := rrDesktopReplica(t, desktop, dRegistry, rrPlans{dPlan}, nil, RunRuntimeTuning{PollInterval: 30 * time.Millisecond})

	pg := rrPostgres(t)
	wOwner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: pg.OrgID()}
	wPlan := rrPlan(t, wOwner) // never committed in PostgreSQL: its durable facts do not exist
	wRuns, wRun := rrCreateRun(t, pg, wPlan)
	wAdapter := &rrAdapter{}
	wRegistry, _ := production.NewRegistry(production.Entry{Action: rrAction, Adapter: wAdapter})
	wRT, err := newWebRunRuntime(pg, catalog, wRegistry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}

	rrStart(t, dRT)
	rrStart(t, wRT)
	time.Sleep(1500 * time.Millisecond)
	rrStop(t, dRT)
	rrStop(t, wRT)

	for name, c := range map[string]struct {
		dispatches int32
		state      run.RunState
	}{
		"desktop": {dAdapter.dispatches.Load(), rrRunState(t, desktop.graph.Runs, rrLocalOwner, dRun)},
		"web":     {wAdapter.dispatches.Load(), rrRunState(t, wRuns, wOwner, wRun)},
	} {
		if c.dispatches != 0 || c.state == run.RunSucceeded {
			t.Fatalf("%s: dispatches=%d state=%s, want no dispatch and no success", name, c.dispatches, c.state)
		}
	}
}

// The application, not a window, owns the workers: startup starts them on the process-owned File
// graph, shutdown stops them before the graph and its data-root lock are released.
func TestDesktopAppStartupAndShutdownDriveTheRunEngineWorkers(t *testing.T) {
	root := t.TempDir()
	sealer := rrSealer(t)
	catalog, err := actioncatalog.NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	pa := openProductionPlanApp(t, root, sealer, catalog, "", lifecyclePassword)
	a := pa.app
	if a.runRuntime != nil {
		t.Fatal("no runtime must exist before startup")
	}
	a.startRunRuntime()
	rt := a.runRuntime
	if rt == nil || rt.AllowedActions() != 0 {
		t.Fatalf("startup without trusted Plan-bound identity/client dependencies must keep Scale denied: %+v", rt)
	}
	a.startRunRuntime() // idempotent: no second worker set
	if a.runRuntime != rt {
		t.Fatal("startup started a second runtime")
	}
	if g, err := phase3file.OpenRepositories(root, sealer); err == nil {
		_ = g.Close()
		t.Fatal("a second process opened the data root while the application was running")
	}

	a.shutdown(context.Background())
	if a.runRuntime != nil {
		t.Fatal("shutdown must stop and drop the runtime")
	}
	reopened, err := phase3file.OpenRepositories(root, sealer)
	if err != nil {
		t.Fatalf("shutdown must release the data-root lock after the workers stopped: %v", err)
	}
	_ = reopened.Close()
}
