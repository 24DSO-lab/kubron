// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/k8s"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/planidentity"
	"github.com/24DSO-lab/kubron/internal/signin"
	"github.com/24DSO-lab/kubron/internal/store"
	"github.com/24DSO-lab/kubron/internal/store/phase3file"
	"github.com/24DSO-lab/kubron/internal/target"
)

type App struct {
	// processDeps — зависимости уровня процесса: общие для корня и всех видов веб-сессий (см. app_deps.go).
	processDeps

	// ── Принадлежат только корневому экземпляру: вид их не получает ───────────────────────────────────────────
	fileProcessLock    interface{ Close() error }
	fileOwnershipErr   error
	runRuntime         *RunRuntime // Desktop Run Engine workers; owned by the process, not by a window
	triggerLifecycleMu *sync.Mutex
	triggerRuntime     *desktopTriggerRuntime // local Trigger receipt processor; owned by the process, not by a window
	triggerStopping    bool
	// Saved Processor selection and the immutable identity snapshot selected at process startup.
	triggerProcessorConfiguredID string
	triggerProcessorActiveID     string
	triggerProcessorConfigLoaded bool
	triggerProcessorReason       string
	scheduleCancel               context.CancelFunc
	scheduleDone                 chan struct{}

	// ── Принадлежат виду: корень и каждая веб-сессия имеют свои (NewSessionView создаёт их заново) ──────────────
	k8sMgr *k8s.Manager // активный кластер, терминалы, логи вида; пул подключений общий
	pfMgr  *k8s.PortForwardManager
	auth   *auth.Service // nil, если хранилище пользователей не открылось (см. authErr)
	conn   *signin.State // состояние входов этого вида
	// desktopSSO — локальные настройки и активный native OIDC flow (только Wails); изменяемое состояние с mutex.
	desktopSSO *desktopSSOState
	// sessionID — веб-сессия владельца вида (пусто у корневого экземпляра и в десктопе).
	sessionID string
	// base — контекст жизни вида: у корневого вида это контекст startup (до остановки ядра), у веб-сессии —
	// дочерний контекст, который отменяет ReleaseView. nil — без отмены (тесты). См. opCtx.
	base   context.Context
	cancel context.CancelFunc

	// target — Target Service вида (ADR-0053…0055, ADR-0058); targetErr — почему он не собран. Принадлежит виду:
	// читатель кластеров вызывает beginOp именно этого вида. См. initTarget.
	target    *target.Service
	targetErr error

	// autonomy — сервис мутаций Policy/Profile/Binding вида (ADR-0056, ADR-0057, ADR-0058); autonomyErr — почему он не
	// собран. Принадлежит виду по той же причине, что и target. См. initAutonomy.
	autonomy    *autonomy.Service
	autonomyErr error

	// planService is the Desktop/File immutable planning service. It remains unavailable unless
	// the shared Phase 3 graph, built-in catalog, local session and trusted facts resolver are ready.
	planService         *plan.Service
	planErr             error
	planTrustedIdentity *planidentity.TrustedResolver
	planGrantEvaluator  authorization.Evaluator
	webPlan             bool
	sessionView         bool
	planCtx             context.Context
	planCancel          context.CancelFunc
}

var triggerLifecycleInitMu sync.Mutex

func (a *App) triggerLifecycleLock() *sync.Mutex {
	if a == nil {
		return nil
	}
	triggerLifecycleInitMu.Lock()
	defer triggerLifecycleInitMu.Unlock()
	if a.triggerLifecycleMu == nil {
		a.triggerLifecycleMu = &sync.Mutex{}
	}
	return a.triggerLifecycleMu
}

// SetStore задаёт хранилище вместо файлового; вызывается до OnStartup. Это функция пакета, а не метод App:
// она не должна попадать в привязки Wails и RPC.
func SetStore(a *App, st store.Store) { a.store = st }

// SetFileProcessLock transfers Desktop data-root lock ownership to the root App lifecycle.
func SetFileProcessLock(a *App, lock interface{ Close() error }) { a.fileProcessLock = lock }

// SetFileOwnershipError prevents Desktop startup from opening File-backed repositories.
func SetFileOwnershipError(a *App, err error) { a.fileOwnershipErr = err }

// NewApp создаёт ядро приложения. p — возможности оболочки (Wails или HTTP-сервер);
// nil допустим (все операции платформы тогда не делают ничего).
func NewApp(p Platform) *App {
	if p == nil {
		p = nopPlatform{}
	}
	mgr := k8s.NewManager()
	a := &App{
		platform:           p,
		triggerLifecycleMu: &sync.Mutex{},
		k8sMgr:             mgr,
		pfMgr:              k8s.NewPortForwardManager(mgr),
		conn:               signin.NewState(),
		rev:                &revocations{},
		bugReport:          newBugReportService(),
		desktopSSO:         &desktopSSOState{settings: defaultDesktopSSOSettings()},
	}
	a.pfMgr.SetObserver(a.portForwardObserver())
	a.configureTerminals()
	return a
}

// shutdown вызывается Wails при закрытии приложения: гасим все port-forward туннели.
func (a *App) shutdown(_ context.Context) {
	a.CancelSSOLogin()
	a.pfMgr.StopAll()
	a.stopScheduleRuntime()
	a.stopDesktopTriggerRuntime() // wait for every receipt operation before tearing down its dependencies
	a.stopRunRuntime()            // before the repositories and the data-root lock go away
	if graphStore, ok := a.store.(interface{ Phase3Graph() *phase3file.Store }); ok {
		if graph := graphStore.Phase3Graph(); graph != nil {
			if err := graph.Close(); err != nil {
				slog.Error("phase 3: failed to release File process ownership", "error", err)
			}
		}
	}
	if err := store.CloseCriticalRecorder(a.store); err != nil {
		slog.Error("critical audit: failed to close File journal", "error", err)
	}
	if a.fileProcessLock != nil {
		if err := a.fileProcessLock.Close(); err != nil {
			slog.Error("desktop: failed to release File data-root ownership", "error", err)
		}
		a.fileProcessLock = nil
	}
	// Release what the sign-in providers hold (the loopback listener of a browser sign-in on the desktop).
	if c, ok := a.broker.(interface{ Close() error }); ok {
		_ = c.Close()
	}
}

func (a *App) startup(ctx context.Context) {
	a.base = ctx
	if a.fileOwnershipErr != nil {
		slog.Error("desktop: File data root is unavailable; persistence-backed features remain disabled", "error", a.fileOwnershipErr)
		return
	}
	// Бэкенд сообщает фронтенду об изменениях кластера (informers) вместо постоянного опроса
	a.k8sMgr.SetNotifier(a.platform.Emit)
	if err := k8s.InitKubronDir(); err != nil {
		slog.Error("app: не удалось подготовить каталог Kubron", "error", err)
	}
	if a.store != nil {
		a.initAuthWith(a.store)
	} else {
		a.initAuth(k8s.GetKubronDir())
	}
	if a.auth != nil {
		go a.auth.RunIdleWatcher(ctx, 10*time.Second)
	}
	if a.platform != nil && a.platform.Capabilities().FileDialog {
		if err := a.loadDesktopTriggerProcessorConfiguration(); err != nil {
			slog.Warn("Desktop Autonomous processor configuration is unavailable; receipt processing remains disabled", "error", err)
		}
	}
	a.initReadiness(a.store)
	a.initTarget()
	a.initAutonomy()
	if a.planCatalog != nil {
		a.initPlan()
		a.startRunRuntime()
		a.startScheduleRuntime(ctx)
	}
	go a.runBugReportRetry(ctx) // reports that could not be delivered wait in the outbox (desktop only)
}

// GetCapabilities — что доступно в текущей оболочке. Вызывается до входа в систему
// (экран входа зависит от флагов), поэтому authz не требует: см. publicMethods в policy_test.
func (a *App) GetCapabilities() Capabilities {
	c := a.platform.Capabilities()
	if c.PortForward {
		c.PortForwardMode = a.portForwardMode()
		if c.PortForwardMode == k8s.PortForwardModeOff {
			c.PortForward = false
		}
	}
	if a.interactive.DisableExec {
		// Отладочный контейнер без терминала бесполезен: подключение к нему идёт через attach.
		c.Exec, c.NodeShell, c.Debug = false, false, false
	}
	if a.interactive.DisableNodeShell {
		c.NodeShell = false
	}
	if a.interactive.DisableDebug {
		c.Debug = false
	}
	c.BugReport = a.bugReportCapability(c.BugReport)
	c.SSO = a.desktopSSOEnabled()
	c.Teams = a.dir != nil // команды есть там, где хранилище умеет их хранить, а не в оболочке
	c.InCluster = c.Teams && k8s.InClusterAvailable()
	return c
}

// activeClusterID — активный кластер вида (пусто, если его нет). Состояние Helm принадлежит команде этого кластера,
// поэтому право управлять репозиториями проверяется по ней, а не по «админу хотя бы одной команды»: иначе админ
// команды Blue мог бы менять репозитории Red, пока у него в Red только чтение.
func (a *App) activeClusterID() string {
	if a.k8sMgr == nil {
		return ""
	}
	return a.k8sMgr.GetActiveContext()
}
