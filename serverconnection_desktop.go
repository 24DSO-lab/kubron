// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"github.com/24DSO-lab/kubron/internal/app"
	"github.com/24DSO-lab/kubron/internal/desktopremote"
	"github.com/24DSO-lab/kubron/internal/k8s"
	wailsplatform "github.com/24DSO-lab/kubron/internal/platform/wails"
)

// newDesktopRemote — мост к Kubron Server (ADR-0075). Привязывается только в Desktop: в web-сборке его нет.
func newDesktopRemote(a *app.App, platform *wailsplatform.Platform) *desktopremote.Bridge {
	return desktopremote.New(desktopremote.Options{
		Dir: k8s.GetKubronDir, // читается при обращении: каталог готовится в OnStartup
		CurrentUser: func() (string, bool) {
			user, err := a.CurrentUser()
			if err != nil || user == nil || user.MustChangePassword {
				return "", false
			}
			return user.ID, true
		},
		OpenURL:         platform.OpenURL,
		CallbackHandler: app.DesktopLoopbackCallbackHandler,
	})
}
