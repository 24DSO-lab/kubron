// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"embed"
	"log/slog"
	"os"

	"github.com/24DSO-lab/kubron/internal/apierr"
	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/desktopremote"
	"github.com/24DSO-lab/kubron/internal/jobs"
	"github.com/24DSO-lab/kubron/internal/k8s"
	wailsplatform "github.com/24DSO-lab/kubron/internal/platform/wails"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/windows"
)

//go:embed all:frontend/dist
var assets embed.FS

// App — оболочка над ядром internal/app. Нужна, чтобы Wails по-прежнему видел привязываемый
// тип в пакете main и генерировал биндинги в frontend/wailsjs/go/main/App (методы ядра
// продвигаются через встраивание). Когда фронт перейдёт на platform/api.ts (ADR-0010),
// оболочку можно убрать.
type App struct {
	*app.App
}

func main() {
	wailsplatform.HideChildConsole() // без мигающих окон cmd от kubectl oidc-login на Windows
	platform := &wailsplatform.Platform{}
	a := &App{app.NewApp(platform)}
	remote := newDesktopRemote(a.App, platform)

	err := wails.Run(&options.App{
		Title:     "Kubron",
		Width:     1400,
		Height:    900,
		MinWidth:  1000,
		MinHeight: 600,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 30, G: 30, B: 46, A: 1},
		OnStartup: func(ctx context.Context) {
			platform.SetContext(ctx)
			if err := k8s.InitKubronDir(); err != nil {
				slog.Error("app: не удалось подготовить каталог Kubron", "error", err)
			}
			setupDesktopBroker(ctx, a.App, platform)
			if err := app.InitDesktopSSO(a.App); err != nil {
				slog.Warn("desktop OIDC sign-in is unavailable", "error", err.Error())
			}
			setupDesktopUpdates(ctx, a.App, os.Getenv)
			setupDesktopIncidents(ctx, a.App, os.Getenv)
			app.OnStartup(a.App)(ctx)
			// Retention истории Readiness: десктоп — один процесс, исполнитель не выбирается.
			if job, err := app.ReadinessRetentionJob(a.App, nil); err != nil {
				slog.Error("readiness retention is off", "error", err)
			} else {
				go jobs.Run(ctx, job)
			}
		},
		OnShutdown: func(ctx context.Context) {
			desktopremote.Shutdown(remote)
			app.OnShutdown(a.App)(ctx)
		},
		// Код ошибки для решений клиента (ADR-0059). Wails отдаёт ошибку метода строкой, а JS-рантайм превращает
		// не-строку в Error("[object Object]"), поэтому код едет внутри строки-конверта (apierr.Envelope);
		// platform/apiError.ts разбирает её обратно в {code, message}.
		ErrorFormatter: func(err error) any { return apierr.Envelope(err) },
		Bind: []interface{}{
			a,
			remote,
		},
		Windows: &windows.Options{
			WebviewIsTransparent: false,
			WindowIsTranslucent:  false,
			Theme:                windows.Dark,
		},
	})

	if err != nil {
		slog.Error("wails: приложение завершилось с ошибкой", "error", err)
		os.Exit(1)
	}
}
