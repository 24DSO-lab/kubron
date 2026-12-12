// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"log/slog"
	"path/filepath"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/plan"
	wailsplatform "github.com/24DSO-lab/kubron/internal/platform/wails"
	"github.com/24DSO-lab/kubron/internal/secrets"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
)

// setupDesktopBroker builds the Desktop sign-in broker and the shared Phase 3 File graph.
// Credentials are owned by that graph; if keyring or graph initialization fails, Phase 3
// services remain unavailable rather than falling back to independent repositories.
func setupDesktopBroker(ctx context.Context, a *app.App, platform *wailsplatform.Platform) {
	dir := k8s.GetKubronDir()
	processLock, lockErr := fileprocesslock.Open(dir)
	if lockErr != nil {
		app.SetFileOwnershipError(a, lockErr)
		app.SetStore(a, nil)
		slog.Error("desktop: File data root cannot be opened exclusively", "error", lockErr)
		return
	}
	app.SetFileProcessLock(a, processLock)
	baseStore := store.NewFile(dir)
	app.SetStore(a, store.WithUnavailablePhase3Graph(baseStore))
	// «Report a problem»: the report goes to the receiver of the project, and one that cannot be delivered waits in this
	// folder for a connection. It needs neither the master key nor the network, so it is set first.
	app.SetBugReportOutbox(a, filepath.Join(dir, "bugreports"))
	sel, err := secrets.Resolve(ctx, secrets.Options{Mode: secrets.ModeDesktop, DataDir: dir})
	if err != nil {
		slog.Error("sign-in: the master key is unavailable; clusters that need a sign-in will not connect", "error", err.Error())
		return
	}
	for _, w := range sel.Warnings {
		slog.Warn("secrets: master key warning", "code", w)
	}
	env, err := secrets.NewEnvelope(sel.Keyring)
	if err != nil {
		slog.Error("sign-in: the encryption is not available", "error", err.Error())
		return
	}
	// Mail settings for «Report a problem»: the password is sealed with the same envelope. Without the master key the
	// button still works from the environment (KUBRON_BUGREPORT_SMTP_*), but nothing can be saved.
	app.SetBugReport(a, app.NewBugReportStore(filepath.Join(dir, "bugreport.json"), env))
	graph, err := phase3file.OpenRepositoriesWithLock(dir, credential.NewSealer(env), processLock)
	if err != nil {
		slog.Error("phase 3: the shared file repository graph cannot be opened", "error", err.Error())
		return
	}
	// The catalog is shipped code, not client input. Local-user Plans carry their RBAC
	// fingerprint; technical Plans carry principal, binding, credential, grant and delegation
	// revisions, all protected by the shared Phase 3 fence and revalidated at execution.
	builtinCatalog, catalogErr := actioncatalog.NewBuiltinCatalog()
	if catalogErr != nil {
		slog.Error("phase 3: the built-in Action Catalog cannot be initialized", "error", catalogErr.Error())
	} else {
		app.SetPlanCatalog(a, builtinCatalog)
		validator := plan.SharedFenceRevisionValidator{
			Coordinator: graph.Coord, CurrentUser: a.CurrentUser, RequireLocalUser: false,
			CatalogVersion: builtinCatalog.Version,
		}
		if err := graph.OpenPlans(validator, time.Now); err != nil {
			slog.Error("phase 3: the Plan repository cannot be opened", "error", err.Error())
		}
	}
	composed := store.WithPhase3Graph(baseStore, graph)
	if composed == nil {
		slog.Error("phase 3: the shared file repository graph is incomplete")
		return
	}
	app.SetStore(a, composed)
	// The Google OAuth client of the desktop (settings screen): without it GKE signs in with a key only. A client
	// that cannot be read is logged and left out; it never stops the broker.
	gkeStore := app.NewGKEOAuthStore(filepath.Join(dir, "gke-oauth.json"), env)
	gkeClient, err := gkeStore.Load()
	if err != nil {
		slog.Warn("sign-in: the saved Google OAuth client is not used", "error", err.Error())
		gkeClient = nil
	}
	opts := app.BrokerOptions{
		Desktop: true, Keyring: sel.Keyring, Store: graph.Credentials, Challenges: credential.NewMemoryChallengeStore(), DataDir: dir,
		OpenURL:  func(u string) error { platform.OpenURL(u); return nil },
		GKEOAuth: gkeClient,
	}
	svc, err := app.BuildBroker(opts)
	if err != nil && gkeClient != nil {
		slog.Warn("sign-in: the saved Google OAuth client is not valid and is not used")
		gkeClient, opts.GKEOAuth = nil, nil
		svc, err = app.BuildBroker(opts)
	}
	if err != nil {
		slog.Error("sign-in: the broker was not built", "error", err.Error())
		return
	}
	app.SetBroker(a, svc)
	app.SetGKEOAuth(a, gkeStore, gkeClient)
}
