// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"log/slog"
	"time"

	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
)

// desktopRunStopTimeout bounds how long process shutdown waits for in-flight Run Engine items;
// anything unfinished is recovered at the next launch.
const desktopRunStopTimeout = 5 * time.Second

// startRunRuntime starts the Desktop Run Engine workers when the process owns the File graph.
// The workers' lifetime is the application process: window events never touch them, and the
// runtime is stopped only by shutdown. A failure leaves nothing running and is logged; the
// rest of the application is unaffected because nothing else depends on the runtime.
type desktopRunRuntimeTestOptions struct {
	registry     *production.Registry
	manager      planidentity.PlanConnectionManager
	tuning       RunRuntimeTuning
	wrapReviewer func(engineReviewer) engineReviewer
}

func (a *App) startRunRuntime(testOptions ...desktopRunRuntimeTestOptions) {
	if a == nil || a.runRuntime != nil || a.webPlan || a.auth == nil || a.planCatalog == nil || a.store == nil {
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
		// Non-Scale workers may start without the D1 path. The Security Gate rejects
		// Scale whenever the reviewer is nil, so missing identity/grant/credential
		// dependencies can never fall back to the local-user execution identity.
		slog.Warn("run engine: D1 Plan-bound reviewer is unavailable; Scale remains denied", "error", reviewerErr)
		reviewer = nil
	}
	deps := DesktopRunRuntimeDeps{
		Graph: graph, CurrentUser: a.auth.Current, UserStore: a.auth,
		Autonomy: graph.Autonomy, Profiles: graph.Autonomy, Bindings: graph.Autonomy,
		Recorder: recorder, Catalog: a.planCatalog, KubernetesRBAC: reviewer,
	}
	tuning := RunRuntimeTuning{}
	if len(testOptions) == 1 {
		tuning = testOptions[0].tuning
		deps.testRegistry = testOptions[0].registry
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
