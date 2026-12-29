// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/run/engine/securitygate"
	runfile "github.com/24DSO-lab/kubron/internal/run/filestore"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// desktopRunStopTimeout bounds how long process shutdown waits for in-flight Run Engine items;
// anything unfinished is recovered at the next launch.
const desktopRunStopTimeout = 5 * time.Second

// startRunRuntime starts the Desktop Run Engine workers when the process owns the File graph.
// The workers' lifetime is the application process: window events never touch them, and the
// runtime is stopped only by shutdown. A failure leaves nothing running and is logged; the
// rest of the application is unaffected because nothing else depends on the runtime.
type desktopRunRuntimeTestOptions struct {
	registry              *production.Registry
	manager               planidentity.PlanConnectionManager
	tuning                RunRuntimeTuning
	wrapReviewer          func(engineReviewer) engineReviewer
	disableTriggerRuntime bool
	wrapTriggerProcessor  func(trigger.ReceiptProcessor) trigger.ReceiptProcessor
}

func (a *App) startRunRuntime(testOptions ...desktopRunRuntimeTestOptions) {
	if a == nil {
		return
	}
	// Serialize process runtime startup with Desktop shutdown. The lifecycle lock stays
	// held through trigger composition so shutdown cannot release its dependencies while
	// a late startup is still building the receipt worker.
	lifecycleMu := a.triggerLifecycleLock()
	lifecycleMu.Lock()
	defer lifecycleMu.Unlock()
	if a.triggerStopping || a.webPlan || a.auth == nil || a.planCatalog == nil || a.store == nil {
		return
	}
	graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store })
	if !ok {
		return // PostgreSQL-backed Web processes start their runtime in the server, not here
	}
	graph := graphStore.Phase3Graph()
	recorder := a.criticalAudit
	if recorder == nil {
		var err error
		recorder, err = store.OpenCriticalRecorder(a.store)
		if err != nil {
			slog.Error("run engine: Desktop workers are not started", "error", err)
			return
		}
		a.criticalAudit = recorder
	}
	if graph.Triggers == nil {
		if triggerErr := graph.OpenTriggers(recorder); triggerErr != nil {
			slog.Warn("run engine: Desktop Trigger inbox is unavailable; Autonomous processing remains disabled", "error", triggerErr)
		}
	}
	var triggerManagers []planidentity.PlanConnectionManager
	if len(testOptions) == 1 && testOptions[0].manager != nil {
		triggerManagers = append(triggerManagers, testOptions[0].manager)
	}
	// Trigger processing may become ready after the Run Engine. Recompose only the receipt
	// worker on a later pass; never replace or restart an already-running Engine.
	if a.runRuntime != nil {
		if len(testOptions) != 1 || !testOptions[0].disableTriggerRuntime {
			if len(testOptions) == 1 && testOptions[0].wrapTriggerProcessor != nil {
				a.startDesktopTriggerRuntimeLockedWithProcessorWrapper(graph, recorder, testOptions[0].wrapTriggerProcessor, triggerManagers...)
			} else {
				a.startDesktopTriggerRuntimeLocked(graph, recorder, triggerManagers...)
			}
		}
		return
	}
	if graph.Controls != nil {
		if auditErr := graph.Controls.SetAuditReader(recorder, target.LocalOrgID); auditErr != nil {
			slog.Warn("run engine: Desktop control audit reader is unavailable; dispatch remains fail-closed", "error", auditErr)
		}
		controls, controlsErr := graph.Controls.Service(
			desktopControlsAccess{app: a}, recorder, desktopDeploymentID, target.LocalOrgID)
		if controlsErr != nil {
			slog.Warn("run engine: Desktop control administration is unavailable; controls remain deny-only", "error", controlsErr)
		} else {
			if _, reconcileErr := controls.ReconcilePendingKillSwitchDisables(context.Background(), 100); reconcileErr != nil {
				slog.Warn("run engine: pending Desktop Kill Switch audit outcomes require recovery", "error", reconcileErr)
			}
			if _, reconcileErr := controls.ReconcilePendingRollouts(context.Background(), 100); reconcileErr != nil {
				slog.Warn("run engine: pending Desktop rollout audit outcomes require recovery", "error", reconcileErr)
			}
		}
	}
	var reviewer engineReviewer
	var reviewerErr error
	if len(testOptions) == 1 && testOptions[0].manager != nil {
		reviewer, reviewerErr = a.newDesktopPlanBoundReviewerWithManager(graph, testOptions[0].manager)
	} else {
		reviewer, reviewerErr = a.newDesktopPlanBoundReviewer(graph)
	}
	if reviewerErr == nil && len(testOptions) == 1 && testOptions[0].wrapReviewer != nil {
		reviewer = testOptions[0].wrapReviewer(reviewer)
	}
	if reviewerErr != nil {
		// Missing identity/grant/credential dependencies never fall back to the local-user
		// execution identity. Keep the registry empty until the trusted Plan-bound path exists.
		slog.Warn("run engine: D1 Plan-bound reviewer is unavailable; Scale remains denied", "error", reviewerErr)
		reviewer = nil
	}

	// Desktop registers the same exact Scale Action as Web, but only after its own trusted
	// Plan-bound client provider and immutable File-backed snapshot resolver are available.
	// Manual dispatch uses the File-backed controls guard and atomic Run/Budget/receipt boundary.
	// Autonomous dispatch additionally requires the complete File-backed evidence source below.
	var desktopRegistry *production.Registry
	if reviewer != nil {
		clients, err := a.newDesktopPlanBoundClientProvider(graph, a.k8sMgr)
		if err == nil {
			desktopRegistry, err = production.ScaleRegistry(clients, desktopPlanSnapshotResolver{graph: graph})
		}
		if err != nil {
			slog.Warn("run engine: Desktop Scale allowlist unavailable; execution remains fail-closed", "error", err)
		}
	}
	// Tests may supply a fully instrumented Registry/Preflight. Use that same
	// trusted Registry when composing Autonomous Evidence, not only at Engine startup.
	if len(testOptions) == 1 && testOptions[0].registry != nil {
		desktopRegistry = testOptions[0].registry
	}
	deps := DesktopRunRuntimeDeps{
		productionRegistry: desktopRegistry,
		Graph:              graph, TriggerStore: graph.Triggers, CurrentUser: a.auth.Current, UserStore: a.auth,
		Autonomy: graph.Autonomy, Profiles: graph.Autonomy, Bindings: graph.Autonomy,
		Recorder: recorder, Catalog: a.planCatalog, KubernetesRBAC: reviewer,
		ProcessingAuthorization: a.planGrantEvaluator,
		TargetOwners:            store.NewTargetOwnership(a.store),
	}
	// The Desktop control store and Run/Budget repositories share one durable revision
	// coordinator. Dispatch re-resolves the committed Plan and D1 identity while that
	// fence is held, then commits the Run/Budget/receipt journal as one operation.
	if reviewer != nil && graph.Controls != nil && a.planTrustedIdentity != nil && a.planGrantEvaluator != nil && a.store != nil {
		catalogVersion, catalogErr := a.planCatalog.Version()
		if catalogErr == nil {
			fenceValidator := plan.SharedFenceRevisionValidator{
				Coordinator: graph.Coord, CurrentUser: a.auth.Current, RequireLocalUser: false,
				CatalogVersion: func() (string, error) { return catalogVersion, nil }, SkipFenceRevision: true,
			}
			revalidator := NewDesktopFactRevalidator(DesktopFactRevalidatorDeps{
				Graph: graph, UserStore: a.auth, CatalogVersion: catalogVersion, FenceValidator: fenceValidator,
				Autonomy: graph.Autonomy, Profiles: graph.Autonomy, Bindings: graph.Autonomy, Outcomes: recorder,
				ProcessingAuthorization: a.planGrantEvaluator,
				TargetOwners:            store.NewTargetOwnership(a.store),
			})
			identities := planidentity.NewResolver(desktopPlanSnapshotResolver{graph: graph}, a.planTrustedIdentity,
				store.NewTargetOwnership(a.store), a.planGrantEvaluator)
			var autonomousEvidence securitygate.AutonomousEvidenceSource
			if desktopRegistry != nil && graph.Triggers != nil && graph.Controls != nil {
				evidence, evidenceErr := a.newDesktopAutonomousEvidence(graph, recorder, desktopRegistry.Runner())
				if evidenceErr != nil {
					slog.Warn("run engine: Desktop Autonomous evidence source unavailable; Autonomous dispatch remains fail-closed", "error", evidenceErr)
				} else {
					autonomousEvidence = evidence
				}
			}
			boundaryTrust := desktopDispatchBoundaryTrust{
				graph: graph, revalidator: revalidator, identities: identities,
				deploymentID: desktopDeploymentID, autonomousEvidence: autonomousEvidence,
			}
			budget, budgetErr := newDesktopAutonomousBudget(graph.Budgets, graph.Plans, time.Now)
			if budgetErr != nil {
				slog.Warn("run engine: Desktop Autonomous Budget lifecycle unavailable; Autonomous dispatch remains fail-closed", "error", budgetErr)
			}
			boundary, boundaryErr := runfile.NewDispatchBoundaryRepository(graph.Runs, graph.Budgets, boundaryTrust)
			if boundaryErr == nil && budgetErr == nil {
				deps.Boundary = boundary
				deps.Trust = desktopDispatchTrustResolver{deploymentID: desktopDeploymentID, identities: identities, coord: graph.Coord, controls: graph.Controls, autonomousEvidence: autonomousEvidence}
				deps.Budget = budget
				deps.AutonomousEvidence = autonomousEvidence
			} else {
				slog.Warn("run engine: Desktop atomic dispatch boundary unavailable; dispatch remains fail-closed", "error", errors.Join(boundaryErr, budgetErr))
			}
		} else {
			slog.Warn("run engine: Desktop catalog version unavailable for dispatch trust; dispatch remains fail-closed", "error", catalogErr)
		}
	}
	tuning := RunRuntimeTuning{}
	disableTriggerRuntime := false
	if len(testOptions) == 1 {
		tuning = testOptions[0].tuning
		deps.testRegistry = testOptions[0].registry
		disableTriggerRuntime = testOptions[0].disableTriggerRuntime
	}
	rt, err := NewDesktopRunRuntime(deps, tuning)
	if err != nil {
		slog.Error("run engine: Desktop workers are not started", "error", err)
		return
	}
	if err := rt.Start(context.Background()); err != nil {
		slog.Error("run engine: Desktop workers failed to start", "error", err)
		return
	}
	a.runRuntime = rt
	slog.Info("run engine workers started", "worker", rt.WorkerID(), "allowed_actions", rt.AllowedActions())
	if !disableTriggerRuntime {
		if len(testOptions) == 1 && testOptions[0].wrapTriggerProcessor != nil {
			a.startDesktopTriggerRuntimeLockedWithProcessorWrapper(graph, recorder, testOptions[0].wrapTriggerProcessor, triggerManagers...)
		} else {
			a.startDesktopTriggerRuntimeLocked(graph, recorder, triggerManagers...)
		}
	}
}

// stopRunRuntime stops the workers. It is idempotent and safe when they never started.
func (a *App) stopRunRuntime() {
	if a == nil || a.runRuntime == nil {
		return
	}
	rt := a.runRuntime
	a.runRuntime = nil
	ctx, cancel := context.WithTimeout(context.Background(), desktopRunStopTimeout)
	defer cancel()
	if err := rt.Stop(ctx); err != nil {
		slog.Warn("run engine workers stopped with in-flight work cancelled", "error", err)
	}
}
