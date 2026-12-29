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
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	"github.com/24DSO-lab/kubron/internal/run/worker"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	triggerfile "github.com/24DSO-lab/kubron/internal/trigger/filestore"
)

// RunRuntimeTuning holds operational timings. It is deliberately not part of any user-facing
// configuration: nothing here can widen what the runtime is allowed to execute.
// RunRuntimeComposition contains the Phase 6 server-owned dispatch ports. Policy and Controls
// construction and trust resolution stay in the dedicated Web Runtime package.
type RunRuntimeComposition struct {
	Boundary           run.AtomicDispatchBoundaryRepository
	Trust              engine.DispatchTrustResolver
	TrustFactory       func(*planidentity.Resolver) engine.DispatchTrustResolver
	Budget             engine.BudgetLifecycle
	AutonomousEvidence securitygate.AutonomousEvidenceSource
}

type RunRuntimeTuning struct {
	PollInterval  time.Duration // zero selects the worker default
	LeaseDuration time.Duration // zero selects 30s
	RecoveryLease time.Duration // zero selects 30s
	MaxBackoff    time.Duration // zero selects the worker default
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
	Mode               string // "web" or "desktop", used in the worker identity
	Runs               runRuntimeStore
	Plans              runRuntimePlans
	Facts              securitygate.Facts
	Audit              audit.CriticalRecorder
	Catalog            *actioncatalog.Catalog
	KubernetesRBAC     engine.PlanBoundKubernetesRBACReviewer
	Boundary           run.AtomicDispatchBoundaryRepository
	Trust              engine.DispatchTrustResolver
	Budget             engine.BudgetLifecycle
	AutonomousEvidence securitygate.AutonomousEvidenceSource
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

// buildRunRuntime composes the shared Engine for any backend. registry is the immutable,
// backend-specific execution allowlist, built only from trusted Plan-bound dependencies.
func buildRunRuntime(parts runRuntimeParts, registry *production.Registry, tuning RunRuntimeTuning) (*RunRuntime, error) {
	if parts.Runs == nil || parts.Plans == nil || parts.Facts == nil || parts.Audit == nil || parts.Catalog == nil || registry == nil {
		return nil, errors.New("run engine runtime: a required production dependency is missing")
	}
	if (parts.Boundary == nil) != (parts.Trust == nil) || (parts.Boundary == nil) != (parts.Budget == nil) {
		return nil, errors.New("run engine runtime: atomic boundary, dispatch trust and budget lifecycle must be configured together")
	}
	// The production allowlist is built by the backend-specific Plan-bound composition.
	// Desktop and Web expose only kubernetes.deployment.scale@1; every other Action remains
	// absent, and Autonomous execution additionally requires the complete trust/evidence gates.
	resolver, err := engine.NewCatalogResolver(parts.Catalog)
	if err != nil {
		return nil, fmt.Errorf("run engine runtime: %w", err)
	}
	// Catalog resolution is independent from execution permission. The immutable catalog
	// identifies known Actions; SecurityGate and the registry Runner enforce the allowlist.
	committed := committedPlans{plans: parts.Plans}
	bridge, err := domainrepo.New(domainrepo.Config{
		Runs: parts.Runs, Steps: parts.Runs, Recovery: parts.Runs, Plans: committed, Clock: time.Now, Boundary: parts.Boundary,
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
		Facts: parts.Facts, Approvals: parts.Plans, Allowlist: registry, KubernetesRBAC: parts.KubernetesRBAC, Clock: time.Now,
		Autonomous: parts.AutonomousEvidence,
	})
	if err != nil {
		return nil, err
	}
	lease := tuning.LeaseDuration
	if lease == 0 {
		lease = 30 * time.Second
	}
	deps := engine.Dependencies{
		Repository: engineRepository, Plans: committed, Security: gate, Catalog: resolver, Runner: registry.Runner(),
		Preflight: registry.Preflight(), Audit: criticalAudit, Clock: time.Now, HeartbeatInterval: lease / 3,
	}
	if parts.Boundary != nil {
		deps.Atomic, deps.Trust, deps.Budget = bridge, parts.Trust, parts.Budget
	}
	eng, err := engine.New(deps)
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
		RecoveryLease: tuning.RecoveryLease, MaxBackoff: tuning.MaxBackoff,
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
	// productionRegistry is composed by the application from the trusted Plan-bound identity,
	// client provider and immutable target snapshot resolver. Nil means the allowlist stays empty.
	productionRegistry *production.Registry
	Boundary           run.AtomicDispatchBoundaryRepository
	Trust              engine.DispatchTrustResolver
	Budget             engine.BudgetLifecycle
	AutonomousEvidence securitygate.AutonomousEvidenceSource
	// testRegistry is an unexported integration-test seam and overrides productionRegistry.
	testRegistry *production.Registry
	// Graph is the single-process File graph. Its process lock is held for the whole life of the
	// application process and is released by the application only after Stop has returned.
	Graph        *phase3file.Store
	TriggerStore *triggerfile.Store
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
	Bindings                AutonomyBindingLister
	Recorder                audit.CriticalRecorder
	ProcessingAuthorization authorization.Evaluator
	TargetOwners            target.OwnershipResolver
	// KubernetesRBAC is composed from trusted Desktop identity and credential services.
	// It is optional only for non-Scale configurations; Scale is denied without it.
	KubernetesRBAC engine.PlanBoundKubernetesRBACReviewer
	Catalog        *actioncatalog.Catalog
}

// NewDesktopRunRuntime builds the Desktop runtime on the process-owned File graph. The worker
// belongs to the application process: it is not a daemon, has no autostart and stops when the
// process ends; at the next launch the first sweep recovers whatever was interrupted. The
// execution allowlist is the production one, which is empty in Phase 4.
func NewDesktopRunRuntime(d DesktopRunRuntimeDeps, tuning RunRuntimeTuning) (*RunRuntime, error) {
	registry := d.productionRegistry
	if registry == nil {
		registry = production.Production()
	}
	if d.testRegistry != nil {
		registry = d.testRegistry
	}
	return newDesktopRunRuntime(d, registry, tuning)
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
	// The Desktop revision source is the shared File fence plus catalog and initiator
	// RBAC facts. Technical Plans additionally carry D1 identity, credential, grant and
	// delegation revisions, which are re-resolved by the Plan-bound reviewer.
	catalogVersion, err := d.Catalog.Version()
	if err != nil {
		return runRuntimeParts{}, err
	}
	fenceValidator := plan.SharedFenceRevisionValidator{
		Coordinator:      g.Coord,
		CurrentUser:      d.CurrentUser,
		RequireLocalUser: false,
		CatalogVersion:   func() (string, error) { return catalogVersion, nil },
		// Execution-time: each domain is proven individually by the revalidator below.
		SkipFenceRevision: true,
	}
	// Per-fact revalidator for full 7-domain + catalog + autonomy validation against phase3file graph.
	revalidator := NewDesktopFactRevalidator(DesktopFactRevalidatorDeps{
		Graph:                   g,
		UserStore:               d.UserStore,
		CatalogVersion:          catalogVersion,
		FenceValidator:          fenceValidator,
		Autonomy:                d.Autonomy,
		Profiles:                d.Profiles,
		Bindings:                d.Bindings,
		Outcomes:                d.Recorder,
		ProcessingAuthorization: d.ProcessingAuthorization,
		TargetOwners:            d.TargetOwners,
	})
	inner, err := securitygate.DesktopFactsWithRevalidator(fenceValidator, revalidator)
	if err != nil {
		return runRuntimeParts{}, err
	}
	// The shared fence validator and the repositories refuse to answer unless the store-wide revision
	// fence is held (it is what gives the check one consistent snapshot, like the Web read-only
	// RepeatableRead transaction). The gate is called by workers outside any fence, so the whole fact
	// check runs under the exclusive fence; without it every Desktop revalidation fails closed.
	facts := desktopExecutionFacts{graph: g, normal: inner, revalidator: revalidator,
		scheduledAuthorizer: desktopScheduleRunAuthorizer{repo: g.Schedules, plans: g.Plans}}
	return runRuntimeParts{
		Mode: "desktop", Runs: g.Runs, Plans: g.Plans, Facts: facts, KubernetesRBAC: d.KubernetesRBAC, Audit: d.Recorder, Catalog: d.Catalog,
		Boundary: d.Boundary, Trust: d.Trust, Budget: d.Budget, AutonomousEvidence: d.AutonomousEvidence,
	}, nil
}
