// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/k8s/scale"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/run/worker"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

// RunRuntimeTuning holds operational timings. It is deliberately not part of any user-facing
// configuration: nothing here can widen what the runtime is allowed to execute.
type RunRuntimeTuning struct {
	PollInterval  time.Duration // zero selects the worker default
	LeaseDuration time.Duration // zero selects 30s
	RecoveryLease time.Duration // zero selects 30s
	Concurrency   int           // zero selects the worker default
}

// runRuntimeStore is everything the runtime needs from one persistence backend.
type runRuntimeStore interface {
	run.RunRepository
	run.StepRepository
	run.RecoveryRepository
	run.WorkSource
}

// runRuntimePlans reads committed Plans and their append-only approval events.
type runRuntimePlans interface {
	GetPlan(ctx context.Context, owner plan.OwnerScope, id string) (plan.Plan, error)
	ListApprovals(ctx context.Context, owner plan.OwnerScope, planID string) ([]plan.ApprovalEvent, error)
}

// committedPlans adapts a Plan repository to engine.PlanReader and re-validates every Plan read.
type committedPlans struct{ plans runRuntimePlans }

func (c committedPlans) GetCommittedPlan(ctx context.Context, owner plan.OwnerScope, id string) (plan.Plan, error) {
	p, err := c.plans.GetPlan(ctx, owner, id)
	if err != nil {
		return plan.Plan{}, err
	}
	if p.Validate() != nil || p.ID != id || !p.Owner.Equal(owner) {
		return plan.Plan{}, plan.ErrUnavailable
	}
	return p, nil
}

// runRuntimeParts are the already-built, backend-specific production components.
type runRuntimeParts struct {
	Mode    string // "web" or "desktop", used in the worker identity
	Runs    runRuntimeStore
	Plans   runRuntimePlans
	Facts   securitygate.Facts
	Audit   audit.CriticalRecorder
	Catalog *actioncatalog.Catalog
	// K8sClientGetter, when non-nil, enables the kubernetes.deployment.scale@1 adapter via
	// production.ScaleRegistry. When nil (Phase 4 default), the allowlist stays empty.
	K8sClientGetter scale.K8sClientGetter
	// SnapshotResolver resolves TargetSnapshot refs for the scale adapter. Required when
	// K8sManager is set.
	SnapshotResolver scale.SnapshotResolver
	// WrapRepository and WrapAudit are optional composition seams used by integration tests
	// to inject failures at semantic persistence boundaries. Production callers leave them nil.
	WrapRepository func(engine.Repository) engine.Repository
	WrapAudit      func(audit.CriticalRecorder) audit.CriticalRecorder
	WrapInspector  func(worker.Inspector) worker.Inspector
	// Release runs after the worker has stopped (for example, releasing a process lock).
	Release func() error
}

// RunRuntime is the Run Engine runtime of one process: one Engine, one worker supervisor and a
// fail-closed execution allowlist. It is independent of HTTP requests and browser sessions.
type RunRuntime struct {
	mode     string
	workerID string
	registry *production.Registry
	sup      *worker.Supervisor
	release  func() error
	released sync.Once
	relErr   error
}

// releaseOnce runs the release hook exactly once, however Start and Stop interleave, and
// returns its result to every caller.
func (r *RunRuntime) releaseOnce() error {
	r.released.Do(func() {
		if r.release != nil {
			r.relErr = r.release()
		}
	})
	return r.relErr
}

// buildRunRuntime composes the shared Engine for any backend. registry is the execution
// allowlist: production callers pass production.Production() (empty in Phase 4); only tests in
// this package pass another registry.
func buildRunRuntime(parts runRuntimeParts, registry *production.Registry, tuning RunRuntimeTuning) (*RunRuntime, error) {
	if parts.Runs == nil || parts.Plans == nil || parts.Facts == nil || parts.Audit == nil || parts.Catalog == nil || registry == nil {
		return nil, errors.New("run engine runtime: a required production dependency is missing")
	}
	// When K8sManager and SnapshotResolver are provided, rebuild the registry with the
	// scale adapter enabled. This is the Lane C integration point for
	// kubernetes.deployment.scale@1; until a reviewed change enables it, Production()
	// stays empty and the allowlist is fail-closed.
	if parts.K8sClientGetter != nil && parts.SnapshotResolver != nil {
		scaleReg, err := production.ScaleRegistry(parts.K8sClientGetter, parts.SnapshotResolver)
		if err != nil {
			return nil, fmt.Errorf("run engine runtime: build scale registry: %w", err)
		}
		registry = scaleReg
	}
	resolver, err := engine.NewCatalogResolver(parts.Catalog)
	if err != nil {
		return nil, fmt.Errorf("run engine runtime: %w", err)
	}
	// Catalog resolution is independent from execution permission. The immutable catalog
	// identifies known Actions; SecurityGate and the registry Runner enforce the allowlist.
	committed := committedPlans{plans: parts.Plans}
	bridge, err := domainrepo.New(domainrepo.Config{
		Runs: parts.Runs, Steps: parts.Runs, Recovery: parts.Runs, Plans: committed, Clock: time.Now,
	})
	if err != nil {
		return nil, err
	}
	engineRepository := engine.Repository(bridge)
	if parts.WrapRepository != nil {
		engineRepository = parts.WrapRepository(engineRepository)
	}
	criticalAudit := parts.Audit
	if parts.WrapAudit != nil {
		criticalAudit = parts.WrapAudit(criticalAudit)
	}
	gate, err := securitygate.New(securitygate.Config{
		Facts: parts.Facts, Approvals: parts.Plans, Allowlist: registry, Clock: time.Now,
	})
	if err != nil {
		return nil, err
	}
	lease := tuning.LeaseDuration
	if lease == 0 {
		lease = 30 * time.Second
	}
	eng, err := engine.New(engine.Dependencies{
		Repository: engineRepository, Plans: committed, Security: gate, Catalog: resolver, Runner: registry.Runner(),
		Audit: criticalAudit, Clock: time.Now, HeartbeatInterval: lease / 3,
	})
	if err != nil {
		return nil, err
	}
	inspector := worker.Inspector(bridge)
	if parts.WrapInspector != nil {
		inspector = parts.WrapInspector(inspector)
	}
	workerID, err := worker.NewWorkerID(parts.Mode)
	if err != nil {
		return nil, err
	}
	sup, err := worker.New(worker.Config{
		Executor: eng, Inspector: inspector, Source: parts.Runs,
		WorkerID: workerID, Concurrency: tuning.Concurrency, PollInterval: tuning.PollInterval, LeaseDuration: lease,
		RecoveryLease: tuning.RecoveryLease,
		OnError: func(ref run.WorkRef, err error) {
			slog.Warn("run engine worker", "mode", parts.Mode, "run", string(ref.RunID), "error", err)
		},
	})
	if err != nil {
		return nil, err
	}
	return &RunRuntime{mode: parts.Mode, workerID: workerID, registry: registry, sup: sup, release: parts.Release}, nil
}

// Start launches the worker. If it fails, nothing is left running and any held resource is
// released, so the process can exit cleanly instead of running half-started.
func (r *RunRuntime) Start(ctx context.Context) error {
	if r == nil || r.sup == nil {
		return errors.New("run engine runtime: not configured")
	}
	if err := r.sup.Start(ctx); err != nil {
		_ = r.releaseOnce()
		return err
	}
	return nil
}

// Stop drains the worker until ctx ends, then cancels in-flight work, and finally releases
// held resources. It is idempotent and returns the first error.
func (r *RunRuntime) Stop(ctx context.Context) error {
	if r == nil || r.sup == nil {
		return nil
	}
	err := r.sup.Stop(ctx)
	if rerr := r.releaseOnce(); rerr != nil && err == nil {
		err = rerr
	}
	return err
}

// WorkerID is the unique identity this process uses for leases.
func (r *RunRuntime) WorkerID() string { return r.workerID }

// AllowedActions reports the size of the execution allowlist (zero in Phase 4 production).
func (r *RunRuntime) AllowedActions() int { return r.registry.Len() }

// NewWebRunRuntime builds the Web runtime on the shared PostgreSQL store so that every replica
// competes for the same durable leases. It depends on no session, request or logged-in user.
// The execution allowlist is the production one: empty in Phase 4, so known Actions are durably
// blocked by the shared Engine and no adapter can be dispatched.
func NewWebRunRuntime(pg *pgstore.Store, catalog *actioncatalog.Catalog, tuning RunRuntimeTuning) (*RunRuntime, error) {
	return newWebRunRuntime(pg, catalog, production.Production(), tuning)
}

func newWebRunRuntime(pg *pgstore.Store, catalog *actioncatalog.Catalog, registry *production.Registry, tuning RunRuntimeTuning) (*RunRuntime, error) {
	if pg == nil || catalog == nil {
		return nil, errors.New("run engine runtime: PostgreSQL store and Action Catalog are required")
	}
	if err := bindPostgresPlanCatalog(pg, catalog); err != nil {
		return nil, err
	}
	runs, err := pg.RunRepository()
	if err != nil {
		return nil, err
	}
	plans, err := pg.PlanRepository()
	if err != nil {
		return nil, err
	}
	facts, err := securitygate.WebFacts(plans)
	if err != nil {
		return nil, err
	}
	return buildRunRuntime(runRuntimeParts{
		Mode: "web", Runs: runs, Plans: plans, Facts: facts, Audit: pg.CriticalRecorder(), Catalog: catalog,
	}, registry, tuning)
}

// DesktopRunRuntimeDeps are the already-open Desktop components the runtime is built on.
type DesktopRunRuntimeDeps struct {
	// Graph is the single-process File graph. Its process lock is held for the whole life of the
	// application process and is released by the application only after Stop has returned.
	Graph *phase3file.Store
	// CurrentUser is the local sign-in state used only to recheck the Plan's local-user binding.
	CurrentUser func() (*auth.UserInfo, error)
	// UserStore provides session-independent access to local-user info for background fact revalidation.
	UserStore interface {
		GetLocalUserForBackgroundCheck(userID string) (*auth.LocalUserInfo, error)
	}
	// Autonomy is the PolicyLister+PolicyRepository for autonomy policy revalidation.
	Autonomy AutonomyPolicyLister
	// Profiles is the ProfileLister+ProfileRepository for autonomy profile revalidation.
	Profiles AutonomyProfileLister
	// Bindings is the BindingLister+BindingRepository for autonomy binding revalidation.
	Bindings AutonomyBindingLister
	Recorder audit.CriticalRecorder
	Catalog  *actioncatalog.Catalog
}

// NewDesktopRunRuntime builds the Desktop runtime on the process-owned File graph. The worker
// belongs to the application process: it is not a daemon, has no autostart and stops when the
// process ends; at the next launch the first sweep recovers whatever was interrupted. The
// execution allowlist is the production one, which is empty in Phase 4.
func NewDesktopRunRuntime(d DesktopRunRuntimeDeps, tuning RunRuntimeTuning) (*RunRuntime, error) {
	return newDesktopRunRuntime(d, production.Production(), tuning)
}

func newDesktopRunRuntime(d DesktopRunRuntimeDeps, registry *production.Registry, tuning RunRuntimeTuning) (*RunRuntime, error) {
	parts, err := desktopRunParts(d)
	if err != nil {
		return nil, err
	}
	return buildRunRuntime(parts, registry, tuning)
}

// desktopRunParts assembles the Desktop components. Tests may replace individual parts before
// calling buildRunRuntime; production code never does.
func desktopRunParts(d DesktopRunRuntimeDeps) (runRuntimeParts, error) {
	g := d.Graph
	if g == nil || g.Runs == nil || g.Plans == nil || g.Coord == nil || d.CurrentUser == nil || d.UserStore == nil ||
		d.Autonomy == nil || d.Profiles == nil || d.Bindings == nil || d.Recorder == nil || d.Catalog == nil {
		return runRuntimeParts{}, errors.New("run engine runtime: the Desktop File graph, local sign-in, UserStore, Autonomy, Profiles, Bindings and Action Catalog are required")
	}
	// The Desktop revision source is the shared File fence plus the local user and catalog
	// digest. It does not widen anything: any stale or unavailable fact denies execution.
	catalogVersion, err := d.Catalog.Version()
	if err != nil {
		return runRuntimeParts{}, err
	}
	fenceValidator := plan.SharedFenceRevisionValidator{
		Coordinator:      g.Coord,
		CurrentUser:      d.CurrentUser,
		RequireLocalUser: true,
		CatalogVersion:   func() (string, error) { return catalogVersion, nil },
		// Execution-time: each domain is proven individually by the revalidator below.
		SkipFenceRevision: true,
	}
	// Per-fact revalidator for full 7-domain + catalog + autonomy validation against phase3file graph.
	revalidator := NewDesktopFactRevalidator(DesktopFactRevalidatorDeps{
		Graph:          g,
		UserStore:      d.UserStore,
		CatalogVersion: catalogVersion,
		FenceValidator: fenceValidator,
		Autonomy:       d.Autonomy,
		Profiles:       d.Profiles,
		Bindings:       d.Bindings,
	})
	inner, err := securitygate.DesktopFactsWithRevalidator(fenceValidator, revalidator)
	if err != nil {
		return runRuntimeParts{}, err
	}
	// The shared fence validator and the repositories refuse to answer unless the store-wide revision
	// fence is held (it is what gives the check one consistent snapshot, like the Web read-only
	// RepeatableRead transaction). The gate is called by workers outside any fence, so the whole fact
	// check runs under the exclusive fence; without it every Desktop revalidation fails closed.
	facts := securitygate.FactsFunc(func(ctx context.Context, owner plan.OwnerScope, p plan.Plan) error {
		return g.Coord.WithExclusive(ctx, func(locked context.Context) error {
			return inner.ValidateExecutionFacts(locked, owner, p)
		})
	})
	return runRuntimeParts{
		Mode: "desktop", Runs: g.Runs, Plans: g.Plans, Facts: facts, Audit: d.Recorder, Catalog: d.Catalog,
	}, nil
}

// targetSnapshotResolver adapts a target.Backend to scale.SnapshotResolver using a fixed viewer.
type targetSnapshotResolver struct {
	backend target.Backend
	viewer  target.Viewer
}

func (r *targetSnapshotResolver) ResolveSnapshot(ctx context.Context, ref string) (target.TargetSnapshot, error) {
	return r.backend.GetSnapshot(ctx, r.viewer, ref)
}

// managerAdapter adapts *k8s.Manager to scale.K8sClientGetter so the scale adapter can
// obtain a cluster-scoped client without changing the ambient active connection.
type managerAdapter struct {
	mgr *k8s.Manager
}

func (a *managerAdapter) ClientForCluster(clusterID string) (scale.K8sClientInterface, error) {
	return a.mgr.ConnectionForCluster(clusterID)
}

// Compile-time check: *k8s.ClusterConnection satisfies scale.K8sClientInterface via
// AppsV1() and AutoscalingV1() wrapper methods in connection_for.go.
var _ scale.K8sClientInterface = (*k8s.ClusterConnection)(nil)

// NewWebRunRuntimeWithScale is like NewWebRunRuntime but enables the
// kubernetes.deployment.scale@1 adapter using the provided k8s Manager and
// PostgreSQL target backend.
func NewWebRunRuntimeWithScale(pg *pgstore.Store, catalog *actioncatalog.Catalog, mgr *k8s.Manager, tuning RunRuntimeTuning) (*RunRuntime, error) {
	if pg == nil || catalog == nil || mgr == nil {
		return nil, errors.New("run engine runtime: PostgreSQL store, Action Catalog and k8s Manager are required")
	}
	runs, err := pg.RunRepository()
	if err != nil {
		return nil, err
	}
	plans, err := pg.PlanRepository()
	if err != nil {
		return nil, err
	}
	facts, err := securitygate.WebFacts(plans)
	if err != nil {
		return nil, err
	}
	viewer := target.Viewer{Scopes: []target.OwnerScope{target.OrganizationOwner(target.LocalOrgID)}}
	return buildRunRuntime(runRuntimeParts{
		Mode:               "web",
		Runs:               runs,
		Plans:              plans,
		Facts:              facts,
		Audit:              pg.CriticalRecorder(),
		Catalog:            catalog,
		K8sClientGetter:    &managerAdapter{mgr: mgr},
		SnapshotResolver:   &targetSnapshotResolver{backend: pg.TargetBackend(), viewer: viewer},
	}, production.Production(), tuning)
}

// NewDesktopRunRuntimeWithScale is like NewDesktopRunRuntime but enables the
// kubernetes.deployment.scale@1 adapter using the provided k8s Manager and
// file target backend.
func NewDesktopRunRuntimeWithScale(d DesktopRunRuntimeDeps, mgr *k8s.Manager, tuning RunRuntimeTuning) (*RunRuntime, error) {
	if d.Graph == nil || mgr == nil {
		return nil, errors.New("run engine runtime: Desktop File graph and k8s Manager are required")
	}
	parts, err := desktopRunParts(d)
	if err != nil {
		return nil, err
	}
	viewer := target.Viewer{Scopes: []target.OwnerScope{target.OrganizationOwner(target.LocalOrgID)}}
	parts.K8sClientGetter = &managerAdapter{mgr: mgr}
	parts.SnapshotResolver = &targetSnapshotResolver{backend: d.Graph.Target, viewer: viewer}
	return buildRunRuntime(parts, production.Production(), tuning)
}
