# Phase 6 — Lane F Discovery & Readiness

- Статус исходного discovery: исторический аудит; ниже добавлен актуальный re-audit для `refactor` HEAD `0ff2e755c620a2f88cda5a7c2c43f499cb83054a` (2026-12-22).
- ADR-0075 **Accepted**: Q1 закрыт в пользу Option A — native Desktop + dedicated protected remote transport.
- Guard boundary закрыт в коде: `TestNoLocalAuthorityOrBypassForAutonomyControls` явно разрешает `internal/webphase6/` вместе с `internal/autonomy/` и `internal/pgstore/`; это не разрешает App/Desktop-local authority.
- Исторические выводы и старые SHA ниже не являются описанием текущего HEAD.
- Рабочая ветка: `docs/phase6-lane-f-readiness`, создана от `refactor`.
- База аудита: `refactor` HEAD `12e5b097b0d99e0ce6d0f3d6889bfa18987bfd35` (`docs(phase6): strengthen Lane G D0 and dispatch acceptance`).
- D0: contract/documentation присутствует в `refactor`; Draft PR #393 (`phase6/lane-d0-cross-lane-corrections`, HEAD `41dd794dafa7ae4d4f8df6b37cdda9fc8777c771`) не merged. PR changed-files содержит активную миграцию `0032_revision_fence_truncate.up.sql`/`.down.sql`; владелец проекта явно разрешил эту миграцию. При этом PR body §Scope утверждает, что новой/активной миграции нет — это описание PR противоречит фактическому diff и требует исправления владельцем PR до merge. В исследованном `refactor` HEAD `12e5b097b0d99e0ce6d0f3d6889bfa18987bfd35` её ещё нет: активная последовательность остаётся 0001–0031. После D0 merge нужно повторно проверить фактический состав/номер миграций и миграционный loader; отсутствие 0032 в `refactor` не означает отзыв разрешения. D0 acceptance ещё не объявлен, Lane D не считается начатой/интегрированной.
- PR #389 (Lane A), #390 (Lane C), #391 (Lane B) закрыты с merge. Это подтверждает интеграцию A/B/C, но не прохождение D0 acceptance gate.
- Ограничения: изменяется только этот Markdown-файл; production-код, domain contracts, migrations и Lane-prompts не меняются. Тесты **не запускались**.

## Обозначения достоверности

Каждый вывод помечен одним из классов:

| Метка | Значение |
|---|---|
| **[ФАКТ]** | факт непосредственно из реализации/типа/маршрута в указанном HEAD; упоминание теста означает только, что тестовый исходник существует |
| **[ТЕСТ-КОД]** | утверждение, явно проверяемое исходником теста; не означает, что тест запускался или проходил |
| **[ЗАПУСК]** | результат фактического запуска команды с указанием команды и окружения; в этом исследовании таких результатов нет |
| **[ВЫВОД]** | следствие из прочитанного кода, не являющееся прямым контрактом |
| **[ПРЕДПОЛОЖЕНИЕ]** | не проверено; требует подтверждения |
| **[ОТСУТСТВУЕТ]** | функциональность не найдена после проверки registration, handlers, middleware, auth/session, dispatcher и domain ports; не выводится только из methods.go |

---


## 0. Краткие выводы (для архитектора)

1. **[ФАКТ] Wails binding не является удалённым транспортом.** main.go binds *app.App in-process. Это локальная binding surface процесса Desktop, без TLS, remote server identity, remote session, tenant negotiation или network reconnect semantics.
2. **[ФАКТ] У Web уже есть защищённый HTTP/RPC и WebSocket stack**, но он browser/session-oriented: POST /api/rpc/{method}, cookie session, CSRF, same-origin checks, GET /api/ws. Это не готовый native Desktop bearer/device transport.
3. **[ФАКТ] Серверный HTTP surface шире internal/server/methods.go**: NewHandler registers RPC, session, SSO callbacks, WebSocket, terminal and health routes; cmd/kubron-server/main.go wraps it with metrics, host and request-ID handlers. Trigger ingress handler существует отдельно, но в текущем server router и cmd composition не зарегистрирован.
4. **[ФАКТ] Existing Plan/Run APIs уже доступны через Web RPC:** CreatePlanDraft, GetPlanDraft, UpdatePlanDraft, CommitPlanDraft, GetPlan, approval methods и manual CreateRun. Они не образуют Run/Step observation API и не дают клиенту Autonomous provenance/configuration.
5. **[ФАКТ] Run/Step/Attempt read ports существуют внутри домена/PG repository** (RunReader, StepReader, GetAttempt), но не экспонированы через App или защищённый HTTP endpoint. «Нет API» не означает «нет domain read operation».
6. **[ФАКТ] Autonomy Policy/Profile/Binding service и C controls domain/repositories существуют.** При этом local App.initAutonomy собирает Policy/Profile/Binding autonomy.Service для текущего local store; это не server-side API composition. ControlsAccess — интерфейс, production implementation и production ControlsService composition в kubron-server не найдены.
7. **[ФАКТ] Phase 5 Desktop Run Engine — легитимный process-owned worker.** Он стартует в Desktop startup и останавливается в shutdown. Запрет Lane F относится к новому Autonomous worker/daemon, а не к существующему Phase 5 local Assisted runtime.
8. **[ТЕСТ-КОД] Guard tests задают конкретные reflect/AST границы.** Один запрещает определённые имена и поля App; другой сканирует production Go AST по всему репозиторию и запрещает controls identifiers вне internal/autonomy и internal/pgstore. Последний напрямую конфликтует с Lane E composition contract; переименование/перемещение не является допустимым обходом.
9. **[ФАКТ] WebSocket reconnect реализован**: exponential backoff, повторная подписка и RECONNECTED notification. Но нет подтверждённого Run/Autonomy event contract; после reconnect клиент должен refetch read models.
10. Исторический Q1 разрешён ADR-0075 (Accepted): Option A обязателен; B/C не выбраны.
11. **[ФАКТ из исходников Wails v2.17.1]** Bound IPC имеет origin validation на Windows/macOS/Linux; Kubron не добавляет remote origin в allowlist. Но проект не задаёт navigation policy/CSP, а изоляция при remote navigation/redirect и cookie/profile lifecycle не подтверждена интеграционным экспериментом. Option B остаётся unverified и не может быть безопасным default.
12. **[Исторический факт]** На базе исходного аудита `autonomy_unknown_outcome` отсутствовал. В текущей реализации добавлена регистрация стабильного кода; отдельный Run/Step pending-reconciliation DTO по-прежнему отсутствует.
13. **[ФАКТ]** Активная схема исследованного `refactor` заканчивается на 0031. D0 PR #393 содержит отдельно разрешённую владельцем активную 0032 revision-fence migration, но PR не merged; статус в `refactor` не меняется до merge. PR body ошибочно утверждает отсутствие новой/активной миграции, хотя changed-files содержит 0032.

## 1. Desktop architecture inventory

### 1.1 Точки входа

| Что | Где | Достоверность |
|---|---|---|
| Entry point Desktop | `main.go`: `wails.Run`, `Bind: []interface{}{a}`, `type App struct{ *app.App }` | [ФАКТ] |
| Ядро | `internal/app.NewApp(platform)`; `OnStartup`/`OnShutdown` — функции пакета (не методы, чтобы Wails их не биндил) `internal/app/lifecycle.go` | [ФАКТ] |
| Сборка при старте | `main.go` `OnStartup`: `setupDesktopBroker`, `app.InitDesktopSSO`, `setupDesktopUpdates`, `setupDesktopIncidents`, `app.OnStartup`, `jobs.Run(ctx, ReadinessRetentionJob)` | [ФАКТ] |
| Desktop-only файлы | `credbroker_desktop.go`, `incidents_desktop.go`, `updatecheck_desktop.go` | [ФАКТ] |
| Server entry point (для контраста) | `cmd/kubron-server/main.go`, `internal/server/*` | [ФАКТ] |
| Ядро не импортирует Wails | `internal/app/imports_test.go::TestCoreDoesNotImportWails` | [ФАКТ] |

### 1.2 UI-модули и navigation

- [ФАКТ] `frontend/src/App.vue`, `components/Sidebar.vue`, `components/ActiveView.vue`, `components/views/*` (Audit, Baseline, Readiness, Teams, Users, Incidents, Flux, Argo, Helm…). Тесты: `ActiveView.test.ts`, `ActiveView.lifecycle.test.ts`.
- [ФАКТ] `frontend/src/components/autonomy/` **не существует**. Поиск `autonom|Autonom` по `frontend/src` находит только ключи в `i18n/locales/*/backend.json`.
- [ФАКТ] Навигация и i18n-индексы — зона «Frontend shared navigation/i18n locale indexes → Lane F integration owner» (`01-implementation-contract.md` §5.2).
- **[ВЫВОД]** Implementation Contract §5.2 assigns shared navigation and i18n locale indexes to Lane F integration owner. The contract does not freeze whether a future view is registered directly in Sidebar or through `resources/`; this is a Lane F implementation detail, not an unresolved architect decision.


### 1.3 HTTP/API registration and transport (UI → backend → UI)

Трассировка browser path:

    Vue → callApp(fn,args)                         frontend/src/platform/api.ts
      ├─ VITE_TARGET=web → rpc.web.ts
      │    POST /api/rpc/{method}
      │      → server.NewHandler / RPCHandler
      │      → Guard: Origin + session cookie + CSRF + limits
      │      → Dispatcher allowlist (methods.go)
      │      → app.App.<Method>
      └─ Desktop → generated Wails binding → app.App.<Method> (same process)

- **[ФАКТ]** `main.go::App` embeds `*app.App`; `wails.Run` passes `a` in `Bind`. Wails generates `frontend/wailsjs/go/main/App` bindings from this exported surface; `frontend/src/platform/api.ts::invoke` imports those bindings for Desktop. Это local IPC to the same Go process, not remote transport.
- **[ФАКТ]** `go.mod` pins `github.com/wailsapp/wails/v2 v2.17.1`. `main.go` embeds `frontend/dist` through `AssetServer`; it does not set `BindingsAllowedOrigins`, a navigation allowlist/callback, or a Desktop CSP. `frontend/index.html` contains no CSP meta policy. The generated Wails bindings are part of the local app asset path, not a separately authenticated remote API.
- **[ФАКТ]** internal/server/server.go::NewHandler registers POST /api/rpc/{method} → RPCHandler; GET /api/session → SessionHandler; configured SSO/cluster callbacks; GET /api/ws → WSHandler; GET /api/terminal/{id} → TerminalHandler; GET /healthz; GET /readyz via registerReadyz; API not-found and SPA fallback.
- **[ФАКТ]** cmd/kubron-server/main.go composes NewHandler with RPC metrics observation, port-forward host routing, allowed-host protection, request ID and graceful shutdown. Port-forward hosts are intercepted by WithPortForwardHosts and sent to the separate port-forward handler; this is not a Lane F management API.
- **[ФАКТ]** cmd/kubron-server/metrics.go exposes GET /metrics only on a separate listener when KUBRON_METRICS_LISTEN is configured; it is not registered on the main application listener. These wrappers do not add Lane F configuration/observation endpoints.
- **[ФАКТ]** RPCHandler authenticates browser sessions before dispatch: same-origin check, JSON content type, session lookup, CSRF for non-public methods, setup-token handling, anonymous rate limiting, body size/read-time limits. It then uses Dispatcher.CallOn with the Web allowlist.
- **[ФАКТ]** methods.go is only the App RPC allowlist/denylist, not the complete HTTP route registry. TestEveryAppMethodIsClassified uses reflection over exported *app.App methods and checks each method is in one list; it does not inspect HTTP registrations.
- **[ФАКТ]** The current allowlist exposes Plan draft/commit/read/approval and manual CreateRun operations. It does not expose Run list/detail, Step list/detail or Attempt read methods.
- **[ФАКТ]** TriggerIngressHandler in internal/server/trigger_ingress.go accepts the signed trigger ingress envelope, but NewHandler does not register it and cmd/kubron-server/main.go does not inject it. It is not currently an externally reachable route. It is ingress, not a Lane F management API.
- **[ФАКТ]** internal/server/ws.go::WSHandler requires a valid browser session cookie and same-host Origin. Hub supports generic named events, but no current Run/Autonomy event contract is exposed to Lane F.
- **[ОТСУТСТВУЕТ]** Native Desktop → remote Kubron Server transport/client and server identity verification.
- **[ОТСУТСТВУЕТ]** Protected HTTP endpoints for Lane F Policy/Profile/Binding, Trigger Source management, Budget/Time Window settings, Kill Switch/Rollout management, and Run/Step/Attempt observation.
- **[ФАКТ]** Web api.ts selects Wails binding or Web RPC based on target. It does not make the Wails branch remote.


### 1.4 Authentication, authorization and trust boundaries

- **[ФАКТ] Wails Desktop:** App.authz(perm) protects local App methods; desktopRunAuthorizer authorizes the local organization/user. Desktop SSO (desktop_sso.go) is OIDC sign-in for the local Desktop identity, not a remote Kubron Server connection.
- **[ФАКТ] Web session:** internal/server/session.go issues 256-bit opaque session tokens, stores token hashes in the session backend, binds sessions to user ID and a per-session CSRF token, and sets cookie with HttpOnly, SameSite=Lax and Secure according to request scheme. HTTPS uses __Host-kubron_session; token selection is guarded against cookie tossing.
- **[ФАКТ] Web RPC:** RPCHandler validates same Origin and JSON content type; every non-public method requires a live session and matching X-CSRF-Token. MapError maps unauthenticated/forbidden/unavailable errors to machine codes.
- **[ФАКТ] Session lifetime:** Sessions.Open sets absolute expiry from configured SessionTTL. Lookup checks expiry and revalidates persisted sessions; cached validation is bounded by sessionCacheTTL = 2s. Guard.afterCall rotates tokens on relevant identity changes and updates activity. Idle logout is also enforced by the App auth idle watcher.
- **[ФАКТ] Authorization:** App methods perform authz checks; Web Run creation derives owner from server-side Plan and PostgreSQL organization, not client owner input. Autonomy domain services additionally require actor/owner authorization ports.
- **[ФАКТ] Tenant context:** Web organization context is derived from the server-side PostgreSQL/app view (pg.OrgID() / owner-scoped Plan lookup); Desktop Phase 5 uses target.LocalOrgID. No current Desktop remote-server organization selection/session binding exists.
- **[ВЫВОД]** A remote Desktop design must not accept OrganizationID/OwnerScope/DeploymentID/actor/audit trust as authoritative client fields. The server must derive tenant and actor from its authenticated session/token and authorize every request.
- **[ВЫВОД]** Server identity must be verified independently of user authentication. A valid user token/cookie sent to an impostor endpoint is not sufficient. Any remote client must validate TLS certificate chain and hostname, reject downgrade/invalid redirects, and present the verified server identity to the user before storing trust.

### 1.5 Tenant/organization context

- [ФАКТ] Desktop: константа `target.LocalOrgID`; `desktopRunAuthorizer` сравнивает owner с ней.
- [ФАКТ] Web: `postgresStore().OrgID()`; team-scope через `auth.TeamsWith(perm)`.
- **[ФАКТ]** `internal/tenant` exists (ADR-0012), but the current Web RPC organization context is taken from the server-side PostgreSQL/App view (`pg.OrgID()`); team permissions are resolved server-side with `auth.TeamsWith(perm)`. **[ВЫВОД]** For a remote connection, server-derived organization identity is authoritative; any team/owner selection is only a request selector and must be reauthorized against that authenticated server view. A client-supplied OrganizationID/OwnerScope never grants access.
- [ВЫВОД] Desktop не имеет «tenant, который может измениться» в рамках одной сессии: смена tenant context = другой вход/другой Web-сервер, а не переключение (см. 5.6).

### 1.6 Существующие Plan/Run workflows

- [ФАКТ] Серверная часть: `internal/app/app_plan.go` (draft/commit/approval), `app_run.go::CreateRun`, общий `run.CreateRunService` для Desktop (File graph `phase3file`) и Web (PostgreSQL). Тесты: `app_plan_test.go`, `app_plan_integration_test.go`, `app_run_create_test.go`, `web_run_scale_f1_integration_test.go`.
- [ФАКТ] Desktop Run runtime: `run_runtime.go`, `app_run_runtime.go` (`startRunRuntime`, `stopRunRuntime`), `desktop_fact_revalidator.go`, `desktop_plan_identity.go`; тесты `run_runtime_desktop_test.go` (процесс-владение, lock data-root, outlive start ctx, restart recovery без повтора Action), `run_runtime_outage_*`, `desktop_dispatch_denial_test.go`.
- [ФАКТ] Production allowlist пуст: `TestDesktopWorkerBlocksKnownActionWithEmptyProductionAllowlist`.
- [ОТСУТСТВУЕТ] UI для всего перечисленного (раздел 1.2).


### 1.7 Reconnect, refresh and recovery

- **[ФАКТ] Web RPC:** rpc.web.ts::rpc waits for event subscriptions, fetches CSRF when needed, retries exactly once after a 403 csrf by reloading CSRF, maps fetch failure to RpcError('network') and invokes controlled reload on contract_mismatch. It does not automatically retry arbitrary failed RPC mutations.
- **[ФАКТ] WebSocket:** events.web.ts reconnects with exponential backoff capped at 30 seconds; close code 1012 uses short randomized reconnect delay. On reconnect it resends active subscriptions and dispatches RECONNECTED. flushSubscriptions waits up to 2 seconds. A reconnect notification explicitly means events may have been lost and state should be reread.
- **[ФАКТ] Server WS:** Hub closes slow consumers when its 256-frame queue fills; WSHandler validates session and same-host Origin; session end closes associated sockets.
- **[ФАКТ]** No Run/Autonomy-specific event publication/contract was found. Generic WebSocket capability is not evidence that Run updates are pushed. UI observation must refetch after RECONNECTED or use a server-approved polling strategy.
- **[ФАКТ]** Web callApp handles unauthenticated by clearing web session and closing WS; useAuth.ts handles session loss. forbidden remains an authorization failure, not a logout.
- **[ФАКТ] Desktop:** Wails events are process-local. EventsOn does not provide a remote-server reconnect mechanism.
- **[ВЫВОД]** For a future remote Desktop transport, reads may be retried after reconnect; mutations require stable idempotency keys and readback using the same key. A timeout after sending a mutation is Unknown, not permission to issue a fresh mutation.

### 1.8 Локальное хранение конфигурации и чувствительных данных

- [ФАКТ] Frontend: `localStorage`/`sessionStorage` используются в `useAppSettings`, `useTheme`, `useSidebarWidth`, `useDetailPanelSize`, `namespaceSelection`, `useUpdates`, `useBugReport`, `useAuth`, `ResourceTable`, `i18n/index`, `build.ts`. Все — UI-настройки/флаги; данных Run/Budget/Switch нет.
- [ФАКТ] Desktop backend: File store в `k8s.GetKubronDir()` (users, clusters, Phase 3 graph `phase3file`, Run `filestore`). Контракт §4.2: File **не** authority для Trigger Inbox, Autonomous Run, Budget, Kill Switch, Rollout.
- [ФАКТ] `trigger.Source` содержит `PublicKey` (не секрет), `Mappings`, `AllowedEvents`, `MaxEventAge`, `RateLimitPerMinute`, `State`, `Revision` (`internal/trigger/types.go`). Секретов (приватный ключ) в структуре нет.
- [ВЫВОД] Правило Lane F «не хранить source secrets/raw payload в UI state» выполняется структурно только если UI-DTO не содержит `PublicKey`-материал сверх необходимого и не содержит payload; это требует явного DTO (Q8).


### 1.9 Desktop lifecycle and Phase 5 workers

| Process | Code owner | Lifecycle |
|---|---|---|
| Idle watcher | internal/app/app.go::startup | started with App context; auth watcher stops with context |
| Phase 5 Desktop Run Engine workers | internal/app/app_run_runtime.go::startRunRuntime; internal/app/run_runtime.go::NewDesktopRunRuntime | starts when plan catalog is available; process-owned; shutdown calls stopRunRuntime before closing graph/File lock |
| Bug report retry | internal/app/app.go::startup | goroutine tied to App context |
| Readiness retention | Desktop main.go | tied to Wails startup context |
| Port forwards | app.go::shutdown | pfMgr.StopAll on shutdown |
| File process ownership | app.go::shutdown | lock released after Run runtime stop and graph close |

- **[ТЕСТ-КОД]** run_runtime_desktop_test.go::TestDesktopRunRuntimeIsProcessOwnedAndHoldsTheDataRootLockWhileRunning and TestDesktopAppStartupAndShutdownDriveTheRunEngineWorkers specify process ownership and startup/shutdown behavior. These tests were read, not executed.
- **[ФАКТ]** RunRuntime has separate Desktop and Web constructors (NewDesktopRunRuntime and NewWebRunRuntime); existence of the Web constructor alone does not prove Lane E Autonomous composition is integrated.
- **[ВЫВОД]** Lane F must not stop, replace or reinterpret the Phase 5 Desktop runtime. Its prohibition on worker/daemon concerns Autonomous trigger processing and server-owned Run execution; the latter belongs to Web Runtime (Lane E).
- **[ФАКТ]** Closing the Desktop process stops its Phase 5 local worker; it must not stop a separately server-owned Run. The latter is a Lane E/G acceptance condition, not proven by a Lane F code path in this HEAD.

### 1.10 Localization

- [ФАКТ] Языки: `en` (источник), `ru`, `cn` (`frontend/src/i18n/locales/registry.ts`, `languages.ts`). Ресурсы: `frontend/src/i18n/locales/<code>/<section>.json` (≈45 секций, `en` — источник).
- [ФАКТ] Проверка полноты: `npm run i18n:check` → `scripts/i18n-check.mjs` (полнота ключей по языкам, совпадение плейсхолдеров, ссылки на несуществующие ключи, `t('текст')`, кириллица вне комментариев, необъявленные `errors.New/fmt.Errorf` в `internal/`/`pkg/` без записи в `backend.json`). Правила: `CONTRIBUTING.md` (10 пунктов), `docs/i18n.md`, ADR-0014. В CI — отдельный шаг.
- [ФАКТ] Ошибки бэкенда: только английский текст, шаблоны в `backend.json` каждого языка, отображение через `errorText(e)`, решения — по `ERROR_CODES`, не по тексту (ADR-0059).
- [ВЫВОД] Каждая новая `errors.New` в Lane F Go-коде потребует три записи в `backend.json` (`en`, `ru`, `cn`). Reason codes (валидируются `autonomy.ValidReasonCode`) следует мапить на ключи i18n, а не показывать как есть.

---


## 2. Complete HTTP/API inventory and operation status

### 2.1 Registration and handler inventory

The absence of a method from internal/server/methods.go is not treated as proof that an HTTP endpoint does not exist. The inventory was cross-checked against NewHandler, separately defined handlers, middleware/Guard, session implementation, RPC dispatcher, WebSocket hub, trigger ingress, App methods and domain ports.

| Surface | Registration / implementation | Lane F relevance |
|---|---|---|
| Browser RPC | internal/server/server.go::NewHandler → POST /api/rpc/{method} → RPCHandler → Dispatcher.CallOn; methods.go allowlist | Existing App methods only; no Lane F management/read endpoints |
| Session/CSRF | GET /api/session → SessionHandler; RPCHandler session/CSRF guard | Existing browser session support |
| Web SSO | /auth/sso/login, /auth/sso/callback, /auth/cluster/callback | Existing browser login callbacks; not native remote API auth |
| WebSocket/events | GET /api/ws → WSHandler, Hub | Existing session-bound generic events; no Run/Autonomy event contract |
| Terminal | GET /api/terminal/{id} → TerminalHandler | Existing unrelated stream API |
| Health/readiness | GET /healthz and GET /readyz (registerReadyz in internal/server/readyz.go) | Operational endpoints; readiness is unauthenticated and deliberately does not expose raw DB errors |
| Metrics | GET /metrics on a separate listener in cmd/kubron-server/metrics.go when KUBRON_METRICS_LISTEN is configured | Operational metrics, not on the main listener and not user config/observation |
| Port-forward host routing | server.WithPortForwardHosts(handler, pf.Handler(), pf.IsPortForwardHost) in cmd/kubron-server/main.go | Host-based stream routing to the port-forward handler; unrelated to Lane F application APIs |
| Trigger ingress | TriggerIngressHandler.ServeHTTP in internal/server/trigger_ingress.go | Handler exists, but not registered in NewHandler or cmd/kubron-server/main.go; event ingest only, not Lane F API |
| SPA/static | spaHandler | Serves Web UI; no extra management API |
| Desktop binding | main.go Bind: []interface{}{a} | In-process Wails RPC only; not a remote transport |

### 2.2 Existing Plan/Run routes and domain-only reads

| Operation | Exact code evidence | Status | Lane F conclusion |
|---|---|---|---|
| Plan draft create/read/update/commit | internal/app/app_plan.go::CreatePlanDraft/GetPlanDraft/UpdatePlanDraft/CommitPlanDraft; allowlisted in internal/server/methods.go | **существует и доступна** | Existing Web RPC, but not a substitute for Autonomous configuration/observation |
| Plan read | internal/app/app_plan.go::GetPlan; allowlisted | **существует и доступна** | Existing plan view only |
| Plan approval append/state | AppendPlanApproval, GetPlanApprovalState in app_plan.go; allowlisted | **существует и доступна** | Existing Phase 5 workflow; Lane F prompt does not assign new approval UI |
| Manual Run creation | internal/app/app_run.go::CreateRun; allowlisted | **существует, но не предназначена для Lane F** | Domain explicitly accepts only user/manual/api trigger kinds; Autonomous trigger is refused by internal/run/service.go::CreateRun |
| Run list/detail | internal/run/ports.go::RunReader; internal/pgstore/run.go::RunRepository.ListRuns/GetRun | **существует только как внутренний доменный порт** | No App method/RPC/HTTP DTO |
| Step list/detail | internal/run/ports.go::StepReader; internal/pgstore/run.go::RunRepository.ListSteps/GetStep | **существует только как внутренний доменный порт** | No App method/RPC/HTTP DTO |
| Attempt read | internal/run/ports.go::StepRepository.GetAttempt; internal/pgstore/run.go::RunRepository.GetAttempt | **существует только как внутренний доменный порт** | No App method/RPC/HTTP DTO |
| Autonomous Plan provenance | internal/plan legacy Provenance fields do not provide the full A/D receipt/source/mapping/policy provenance specified by Phase 6; Lane D contract owns versioned provenance | **отсутствует** | No Lane F provenance read model |
| Trigger ingress | internal/server/trigger_ingress.go::TriggerIngressHandler exists; no route registration | **существует, но не предназначена для Lane F** | Even after router registration it is inbound event acceptance, not UI configuration |
| Run/Step WebSocket events | internal/server/hub.go generic event hub; no Run/Autonomy publisher/contract found | **отсутствует** | Reconnect event is only a signal to refetch |

### 2.3 Configuration and observation operations API-1…API-13

Statuses below describe current refactor code, not a proposed design. “Internal domain port” means callable by Go composition/services but not registered as a protected HTTP operation.

| ID | Operation | Exact evidence and current status | Domain owner | Server composition owner | Desktop integration owner | D0 dependency | Lane D dependency | Lane E dependency | Independent preparation |
|---|---|---|---|---|---|---|---|---|---|
| API-1 | Run list/detail/Step/Attempt read | RunReader, StepReader, GetAttempt in internal/run/ports.go and PG implementation in internal/pgstore/run.go; **существует только как внутренний доменный порт** | D | E | F | Yes: D0 acceptance gate before D starts | Yes | Yes | DTO security design can be prepared, not endpoint |
| API-2 | Autonomous Plan provenance and Policy decision/revisions | Legacy plan.Provenance exists; full Autonomous provenance/read projection not implemented; **отсутствует** | D | E | F | Yes | Yes | Yes | Contract review only |
| API-3 | Budget reservation/settlement/usage read | pgstore.BudgetRepositories.Get/Reserve/Settle and ReserveInTransaction/SettleInTransaction exist; no protected API; **существует только как внутренний доменный порт** | B → D read projection | E | F | Yes | Yes | Yes | Read DTO requirements can be prepared |
| API-4 | Time Window evaluation result per Run/Step | autonomy.TimeWindowRule/TimeWindowResult/EvaluateTimeWindow exist; no persisted Run/Step observation endpoint; **существует только как внутренний доменный порт** | B → D projection | E | F | Yes | Yes | Yes | State mapping can be prepared |
| API-5 | Policy/Profile/Binding list/create/update/deactivate | autonomy.Service exposes methods in internal/autonomy/service.go; internal/app/app_autonomy.go::initAutonomy wires it to local store/session. No App RPC or server composition; **существует только как внутренний доменный порт** | B (shared autonomy types/service per ownership contract) | E | F | Yes | Yes | Yes | Domain contract exists; protected API does not |
| API-6 | Trigger Source list/read/create/update/disable | trigger.RegistryManager.Put and pgstore.TriggerBackend.GetSourceByID/GetSourceByKeyID/PutSource exist; no list API or protected management route; **существует только как внутренний доменный порт** | A | E | F | Yes | Yes | Yes | Read projection/field allowlist can be prepared |
| API-7 | Budget and Time Window settings | autonomy.Constraints contains BudgetRules and TimeWindowRules; rules are versioned and reference Policy/Profile; not a separate settings endpoint; **существует только как внутренний доменный порт** | B | E | F | Yes | Yes | Yes | No unresolved question about basic ownership in current model |
| API-8 | Kill Switch/Rollout read + mutation | ControlsService.SetKillSwitch/SetRollout, C stores/repositories and ControlsObserver exist; ControlsAccess is only an interface and no production implementation/composition was found; no protected API; **существует только как внутренний доменный порт** | C | E (ControlsAccess + API composition); D for dispatch boundary | F | Yes | Yes | Yes | Visibility/authz decision required; no Lane F bypass |
| API-9 | Unified pending-reconciliation, verification/audit status in Run DTO | Domain has RunUnknown, StepUnknown and reconciliation methods, but no unified read field/projection; **отсутствует** | D (Run projection) + D/C for underlying semantics | E | F | Yes | Yes | Yes | DTO proposal can be prepared |
| API-10 | Safe reason-code and unknown-outcome API mapping | Generic `apierr.CodeOf`/`MapError` exist, but `autonomy_unknown_outcome` is absent from `apierr.Codes`, frontend `ERROR_CODES` and MapError classification; untagged `audit.ErrOutcomeUnknown`/`run.ErrOutcomeUnknown` become generic 500 `error`. The Lane F-specific stable mapping is **отсутствует**; contract §12 already proposes `autonomy_unknown_outcome`. | C/D own domain semantics; A/B as applicable to their reason codes | E owns registration and HTTP/RPC mapping | F owns localized display | Yes | Yes | Yes | Inventory complete; E implements the accepted code mapping with D/C inputs; F consumes it |
| API-11 | Desktop → remote server transport | No native remote client/auth/session/server identity path; **отсутствует** | Architect decision; E owns server side | E | F | Indirect: depends on frozen server APIs | Yes for required observation APIs | Yes | Options comparison and threat model can be prepared |
| API-12 | Active migrations for trigger/budget/controls | In audited refactor active migrations end at 0031; D0 PR #393 contains owner-approved active 0032_revision_fence_truncate but is Draft/unmerged and not integrated. Refactor Trigger Ingress proposal is 0032; D0 PR renumbers it to 0033. Migrations() loads only migrations/. **отсутствует** in audited refactor as active schema integration | A/B/C own proposal content | N/A: one migration integrator must be designated before implementation; E may coordinate | F consumes APIs after integration; no migration ownership | D0 gate precedes D/E | Yes | Yes (coordination) | Inventory only; integrator assigns contiguous versions |
| API-13 | Guard-test boundary for server composition vs App/Desktop | Existing tests impose reflect/AST constraints (section 3.3); Lane E composition contract requires ControlsService integration. **требует подтверждения** by architect due direct conflict | Architect (test contract) | E affected | F affected only if App binding chosen | Not a substitute for D0 | Yes | Yes | Conflict can be documented; no code workaround |

### 2.4 Route and middleware conclusions

1. **[ФАКТ]** The current public browser application API is the RPC allowlist plus the separately registered session/SSO/WS/terminal/health handlers above. There is no general REST router hidden behind methods.go.
2. **[ФАКТ]** RPC authorization is two-layered: session/CSRF/origin guard in internal/server/http.go and method-level authorization in internal/app. The dispatcher does not replace method authorization.
3. **[ФАКТ]** Trigger ingress handler has signed-envelope authentication at handler/domain boundary, but is not mounted. Do not claim a reachable trigger HTTP route.
4. **[ВЫВОД]** New Lane F endpoints must be owned/composed by E and use tenant/deployment authorization; F consumes frozen API contracts. Absence of an App method alone is insufficient to classify a feature as absent.

## 3. Security boundary analysis

### 3.1 Tenant isolation

| Требование | Существующий механизм | Класс | Чего не хватает |
|---|---|---|---|
| Tenant ID — только из server auth context | Web: `pg.OrgID()` + owner из Plan-строки (`createRun`); Desktop: `LocalOrgID`; `autonomyActor()` из сессии | [ФАКТ] для Plan/Run create и Autonomy Service | Для Run read / Controls / Trigger Source — API нет |
| Клиент не выбирает чужую Organization | `CreateRun` не принимает owner; `TestAClientCannotSubstitute…` | [ФАКТ] | Повторить для каждого нового метода (контракт §3.11) |
| List/detail/search/error не раскрывают cross-tenant metadata | `ErrPlanMismatch` для чужого/отсутствующего Plan (`createRun`); `ControlsAccess` требует неразличимый `ErrForbidden` | [ФАКТ] для CreateRun; [ВЫВОД] для остального | Нужны тесты на `ListRuns` cursor, фильтры, ошибки |
| Локальный cache не источник истины | UI-хранилище только настройки (1.8) | [ВЫВОД] | Правило нужно закрепить тестом на отсутствие persisted Run/Switch state во `frontend` storage |


### 3.2 Deployment authorization and ControlsAccess status

- **[ФАКТ]** internal/autonomy/controls_service.go defines the ControlsAccess interface (AuthorizeKillSwitch, AuthorizeRollout) and NewControlsService requires an implementation in ControlsDeps.Access.
- **[ФАКТ]** internal/pgstore/autonomy_controls.go implements KillSwitchRepository, RolloutRepository, ControlsObserver, GuardDispatchTx and DispatchAuditTrust. DispatchAuditTrust is present; an earlier claim that it was absent was incorrect.
- **[ФАКТ]** Repository/observer implementations are not an authorization implementation. A repository does not establish who a deployment operator is.
- **[ФАКТ]** Production Go source in the audited refactor tree contains the ControlsAccess interface and calls through it, but no concrete production type implementing AuthorizeKillSwitch / AuthorizeRollout and no production NewControlsService composition in cmd/kubron-server or a server composition package.
- **[ФАКТ]** internal/app/app_autonomy.go wires autonomy.Service (Policy/Profile/Binding) using the local store and autonomy.Access; it does not wire ControlsService and does not implement ControlsAccess.
- **[ВЫВОД]** Production ControlsAccess is absent, while the domain contract and PostgreSQL control repositories exist. E owns server-side composition under the accepted ownership contract; the architect must resolve the conflicting guard test before that composition can be introduced.
- **[ФАКТ]** KillSwitchScope.DeploymentID is a domain scope field. Server composition must overwrite/derive it from trusted deployment configuration; it must not accept it from RPC/UI.
- **[ФАКТ]** Lane F contract already states that Global Kill Switch and server-owned Action controls are deployment-operator-only and Organization users may receive only safe effective-denied projection. The unresolved issue is the identity/permission model that implements “deployment operator”, not the visibility principle itself.
- **[ФАКТ]** DispatchAuditTrust is server-owned transaction evidence in internal/pgstore/autonomy_controls.go; it is not a Desktop DTO or user input.


### 3.3 Exact boundaries of guard and contract tests

| Test | Exact implementation and scope | What it proves from source (not execution) |
|---|---|---|
| TestDesktopAndSessionViewsAreNotAuthorityForAutonomyControls (internal/app/app_autonomy_test.go) | Uses reflect.TypeOf(&App{}); scans exported methods returned by NumMethod and direct fields of App. Name/type-string substring matcher checks killswitch, rollout, dispatchguard, autonomycontrols case-insensitively. It does not inspect all package dependencies or recursively inspect method argument/result DTO graphs. | App must not expose control-named methods or direct control-named/state fields. Does not by itself prohibit a separate server composition package. |
| TestNoLocalAuthorityOrBypassForAutonomyControls (internal/app/app_autonomy_test.go) | Walks repository root production .go files; skips vendor, node_modules, .git, frontend, wailsjs, docs, docs-site; skips _test.go; allows any file under internal/autonomy/ and internal/pgstore/; parses other files with go/parser and rejects AST identifiers from a fixed forbidden set. Parse errors are ignored for that file. | The exact forbidden identifier set is: KillSwitchStore, RolloutStore, ControlsService, NewControlsService, ControlsReader, AutonomyControls, KillSwitchRepository, RolloutRepository, GuardDispatchTx, NewDispatchGuard, DispatchGuard, KillSwitchCommand and RolloutCommand. Any occurrence as an AST identifier in a parsed production Go file outside the two allowed directory prefixes is rejected, including cmd/kubron-server and internal/server. |
| TestEveryAppMethodIsGuarded (internal/auth/policy_test.go) | parseAppMethods globs only internal/app/*.go directly (not nested packages), skips test files, parses AST and selects exported receiver methods whose receiver type is exactly App (pointer or value). firstStmtPermission requires first statement to be an if; then scans that first if init/condition/body for calls named authz, authzCluster, authzTeam or authzAny. | Each non-public exported App method must contain a recognized authz call within that first if statement. This is a syntactic guard, not a full control-flow/security proof. |
| TestEveryAppMethodIsClassified (internal/server/contract_test.go) | Uses reflection on exported *app.App methods; validates allowlist uniqueness, no allow/deny overlap, every method classified and no stale entries. It does not inspect HTTP handler registrations or separate domain ports. | Every exported App method must be explicitly allowed or denied for Web RPC. |
| TestBoundAppMethodsDoNotExposeTimeTime (internal/app/app_autonomy_test.go) | Uses reflection on exported *App methods. Checks parameters (excluding receiver) and results. Recursive helper traverses pointer/slice/array/channel/map key+value to depth 4, but does not traverse struct fields or interface internals. | Direct/container time.Time in bound method signatures is rejected by project test. It is not a general prohibition on time.Time anywhere in the domain or nested DTO structs. |

#### Wails binding and time.Time

- **[ФАКТ]** Wails bindings are generated from the methods bound in main.go; TestBoundAppMethodsDoNotExposeTimeTime comment explains the concrete toolchain issue: a time.Time type in a bound signature affects generated TS type handling and causes existing vue-tsc casts to fail.
- **[ТЕСТ-КОД]** The reflect test has the exact recursive boundary in the table above. It is inaccurate to state that Wails universally forbids time.Time in all structs or that this test recursively inspects arbitrary DTO fields.
- **[ВЫВОД]** Keep time.Time out of exported bound method parameters/results as required by the project test; convert to RFC3339/epoch at the binding boundary. Internal domain structs may continue to use time.Time.

#### Lane E/F composition conflict — architect decision, not a workaround

- **[ФАКТ]** Accepted 01-implementation-contract.md §5.2 assigns cmd/kubron-server/main.go and dedicated server composition to E. Lane E prompt requires E to compose ControlsService, DispatchGuard and protected APIs.
- **[ФАКТ]** TestNoLocalAuthorityOrBypassForAutonomyControls currently rejects those control identifiers in every production Go package outside internal/autonomy/ and internal/pgstore/, which includes the exact server composition locations owned by E.
- **[ВЫВОД]** This is a direct conflict between the accepted Lane E composition contract and the current AST guard. It cannot be solved by renaming methods/types, hiding references behind wrappers, or moving code to a different package: the AST test scans repository production Go packages. Architect must explicitly approve a narrowly scoped revision of the test's architectural allow-boundary (and corresponding test rationale) before E composition. Until then E cannot safely implement its accepted ownership.
- **[ФАКТ]** TestDesktopAndSessionViewsAreNotAuthorityForAutonomyControls and TestEveryAppMethodIsClassified remain compatible with server composition outside App. If controls methods are added to App, they would also conflict with the reflect name guard and require explicit architect review. Do not use App method renaming as a bypass.
- **[ТЕСТ-КОД]** None of the five named tests was run in this research; these are source-level boundaries only.

### 3.4 Mutation outcomes

- [ФАКТ] `ControlsService` / `trigger.RegistryManager` / `autonomy.Service`: intent → CAS → outcome; неоднозначный commit разрешается readback по EventID; не доказано → `audit.ErrOutcomeUnknown`, outcome `unknown`; Source с неизвестным outcome остаётся непригодным (`Put` doc).
- **[ФАКТ: DOMAIN]** `internal/audit/critical.go` defines `CriticalResult` values `succeeded`, `failed`, `unknown` and `audit.ErrOutcomeUnknown`. `internal/autonomy/controls_service.go` documents readback by EventID; if outcome cannot be proven it returns `audit.ErrOutcomeUnknown` and records `CriticalUnknown`. `internal/run/types.go` defines `RunUnknown`, `StepUnknown`, `OutcomeSummary.HasUnknownOutcome()`; `internal/run/errors.go` defines `run.ErrOutcomeUnknown`.
- **[ФАКТ: API]** Current `internal/apierr/apierr.go::Codes` contains exactly seven client-decision codes (unauthenticated, credential/auth challenges and Argo token); it has no `autonomy_unknown_outcome`. `internal/server/http.go::MapError` maps only the existing auth/stream/method/bad-args/rate-limit cases and `apierr.CodeOf`; an untagged `audit.ErrOutcomeUnknown` or `run.ErrOutcomeUnknown` falls through to HTTP 500, code `error`. The Phase 6 Implementation Contract §12 already proposes the stable semantic code `autonomy_unknown_outcome`; it is not implemented in the current API error registry.
- **[ФАКТ: DESKTOP TRANSPORT]** `main.go::ErrorFormatter` uses `apierr.Envelope`; `internal/apierr.Envelope` assigns generic `error` when `CodeOf` is empty. `frontend/src/platform/apiError.ts::normalizeError` restores that code to `ApiError`. **[ФАКТ: WEB TRANSPORT]** `frontend/src/platform/rpc.web.ts::rpc` throws `RpcError` for non-2xx/error envelopes; generic server 500 arrives as code `error`. `frontend/src/composables/errorText.ts::errorText` renders/translates message text, not a dedicated Unknown state.
- **[ВЫВОД]** A rejected RPC promise is not returned as success: `callApp` awaits the invocation and rethrows failures; Web RPC returns a result only for 2xx without an error. However, the current client cannot distinguish Unknown Critical Audit from generic internal error, unavailable/network or conflict using a dedicated stable code. No Lane F UI or unified Run/Step observation DTO exists to render `CriticalUnknown`/`RunUnknown` or pending reconciliation distinctly. `CriticalRecorder.ListPending` is a domain recovery read, not a Lane F API/DTO.
- **Ownership/dependency:** C owns Controls/Critical Audit domain semantics; D owns Run/Step Unknown and the unified observation projection; E owns API error-code registration/MapError and protected server composition; F owns localized presentation. D0 gates D/E delivery. No new code is proposed here.

### 3.5 Execution isolation

- [ФАКТ] ADR-0072 §8, ADR-0073 §7, контракт §4.2/§5 (Lane F «Must not»).
- [ФАКТ] `TestAutonomyWiringHasNoKubernetesWriteOrExecutionPath`, `TestDesktopAndSessionViewsAreNotAuthorityForAutonomyControls`.
- [ФАКТ] Desktop **имеет** локальный kubeconfig/кластерный доступ и Phase 5 Run runtime (1.6, 1.9). Граница «не использовать локальный kubeconfig для server-owned Autonomous execution» сейчас гарантируется **отсутствием** какого-либо кода Autonomous-запуска в Desktop, а не позитивным тестом.
- [ВЫВОД] Нужен позитивный тест-«ловушка»: никакой путь из Lane F-кода (`internal/app/*autonomy*`, `frontend/src/components/autonomy`) не достигает `k8s.Manager`/`run.CreateRunService`/`worker`/`engine` (AST-проверка импортов, по образцу `TestNoLocalAuthorityOrBypass…`).

---

## 4. UI/UX readiness

### 4.1 Переиспользуемые компоненты (на уровне паттернов)

[ВЫВОД] — файлы существуют, пригодность не проверялась в деталях:

| Нужда | Кандидат |
|---|---|
| Раздел со списком/деталью/историей | `views/ReadinessView.vue` + `components/readiness/*` (History, Findings, Diff, Coverage), `views/BaselineView.vue` + `components/baseline/*` |
| Таблицы с пагинацией | `components/resource/ResourceTable.vue`, `ResourceList.vue` (через `resources/store`) |
| Ошибки | `composables/errorText.ts`, `platform/apiError.ts` |
| Подтверждение опасных действий | `confirm.json` (локаль), `utils/` (диалоги) — не прослежено |
| Роли/пользователи (формы управления) | `views/UsersView.vue`, `TeamsView.vue` |
| Idle/сессия | `components/auth/IdleGuard.vue`, `useAuth.ts` |

### 4.2 Карта состояний

Источник состояния — сервер; клиентские состояния помечены «клиент».

| Состояние UI | Источник | Достоверность |
|---|---|---|
| Observe-only | `RolloutObserveOnly` (по умолчанию) | [ФАКТ] домен |
| Canary | `RolloutCanary` (exact Targets/Action versions) | [ФАКТ] |
| Controlled Expansion | `RolloutControlledExpansion` (+ `Basis` ProfileRevision) | [ФАКТ] |
| blocked/denied | `run.RunBlocked`/`StepBlocked`; `ErrKillSwitchActive`, `ErrRolloutDenied`, `ErrForbidden` | [ФАКТ] домен; в read-DTO [ОТСУТСТВУЕТ] |
| unknown | `run.RunUnknown`/`StepUnknown`, `audit.ErrOutcomeUnknown`, `ErrControlsUnproven` | [ФАКТ] домен |
| pending reconciliation | HeldUnknown, незавершённый `ReconcileKillSwitchDisable`, recovery | [ФАКТ] домен; единый признак для UI [ОТСУТСТВУЕТ] |
| completed | `RunSucceeded`, `RunPartiallySucceeded` | [ФАКТ] |
| failed | `RunFailed`, `RunExpired`, `RunCancelled`, `RunInterrupted` (нужна группировка — решение UX) | [ФАКТ]/[ВЫВОД] |
| unavailable | `ErrUnavailable`, network error (`RpcError('network')`) | [ФАКТ] (транспорт); для Desktop — native transport по ADR-0075 Option A; protected observation API всё ещё отсутствует |
| stale | клиентское: ответ старше порога / WebSocket потерян | [ПРЕДПОЛОЖЕНИЕ] серверной метки свежести нет |

Статус Run не должен трактоваться как разрешение на новые действия: все новые кнопки Lane F — только конфигурационные мутации с серверной авторизацией; действий «выполнить/повторить Run» в Lane F нет.

### 4.3 Localization (итог)

Языки `en`/`ru`/`cn`; ресурсы `frontend/src/i18n/locales/<lang>/*.json`; проверка `npm run i18n:check` (CI); новые секции — отдельный JSON (напр. `autonomy.json`) в **каждом** языке, плюрализация (`ru` — три формы), форматы дат/чисел через `i18n/format.ts`, без `v-html`, без `t()` на top-level. Тесты не должны зависеть от русского текста (`data-testid`).

---


## 5. Lifecycle, reconnect and the three Desktop transport options

This section compares architectures, not implementation commitments. Existing Web cookie/session and Wails local binding are facts; remote Desktop behavior below is a design consequence, not implemented behavior.

### 5.1 Option A — Native Desktop with its own protected remote transport

| Concern | Architecture |
|---|---|
| Authentication | Native OIDC Authorization Code + PKCE (or approved device authorization flow); exchange for Kubron API audience token. Short-lived access token; refresh credential in OS credential vault. Do not reuse local Desktop SSO as remote server authentication. Server must explicitly support this token/session mode; current Web cookie Guard does not provide it. |
| Authorization | Server checks user, roles/permissions and resource scope on every request. Desktop hides unavailable actions for UX only; never authorizes locally. Separate deployment-operator capability for Global controls. |
| Tenant/organization | Server resolves organization from authenticated principal/session and database membership. User chooses a server/organization connection only as a selector; the server validates membership and binds the resulting context. Client-supplied owner/OrganizationID/DeploymentID is never authoritative. |
| Session/expiry | Remote connection has its own server session/token lifecycle independent of local Phase 5 session. On expiry: refresh once if allowed; otherwise clear remote credentials/state and require reauthentication. Revocation/role change is checked server-side; stale UI is cleared on session context change. |
| Server identity | HTTPS only; verify certificate chain and hostname; reject invalid cert, downgrade and untrusted redirects. Persist endpoint + verified identity, optionally support enterprise pinning/managed trust. Never accept “trust any certificate”. |
| Reconnect/state | Bounded exponential backoff with jitter. Reconnect restores auth and subscriptions; all observation views refetch. Read retries are safe; mutation retries require stable idempotency key and same-key readback. Timeout after mutation send is Unknown, not automatic new mutation. |
| Config/observation API | Native typed client calls protected E-owned API (RPC or versioned REST). Requires server-side token auth and API contracts/DTOs from D/E. Current Web RPC cookie+CSRF path is not a drop-in native bearer API. |
| Phase 5 Desktop | Keep existing local App, File graph and Phase 5 Assisted Run Engine separate. Local and remote contexts must be explicit and visually distinguishable; no remote call may silently fall back to local File/Run authority. |
| Desktop lifecycle | Remote client is owned by a remote connection/session service. Closing the window/process closes sockets and in-memory view state, not server-owned Runs. No Autonomous worker in Desktop. |
| Architecture changes | New remote API auth/session capability; typed remote client; endpoint/server identity management; credential vault integration; token refresh/revocation; DTO versioning; tenant selection and context reset; API contract/build compatibility. |
| Testing/support | TLS identity/certificate rotation, invalid server, token expiry/revocation, tenant switching, permission change, replay/idempotency, reconnect/lost response, server version mismatch, proxy/network failure, OS credential vault and diagnostics. More native support burden, but strongest native UX and clean transport boundary. |

### 5.1.1 Option A — endpoint and credential threat model

This is a requirements analysis for a future transport contract, not an implementation design.

| Threat | Desktop client must block | Server must block | Joint contract / evidence |
|---|---|---|---|
| SSRF, loopback/private/link-local/metadata addresses | Treat server URL as untrusted input; reject loopback, link-local, multicast, unspecified and cloud metadata destinations by default. Private RFC1918/ULA endpoints may be legitimate in enterprise deployments, so require explicit user trust/allowlisting rather than blanket prohibition. Do not expose arbitrary URL fetch/proxy features. | Do not provide URL-fetch/proxy endpoints that let a client pivot to internal services; protect admin/metadata listeners and bind management surfaces deliberately. | Document allowed address classes, private-network exception UX and whether the client is permitted to reach a private Kubron deployment. |
| DNS rebinding / resolution changes | Resolve and validate all A/AAAA answers at connect time; revalidate on reconnect; prevent a later DNS answer from silently redirecting an established trusted connection to loopback/link-local/metadata. Preserve TLS hostname validation when pinning/controlling the connected address. | Publish stable endpoint identity and rotate certificates through a defined trust process; do not rely on reverse DNS as identity. | Specify resolver/proxy behavior, address pinning/re-resolution policy and server identity independent of IP address. |
| HTTPS downgrade | Require HTTPS for remote endpoints; never fall back to HTTP after TLS failure or redirect. Permit cleartext only for an explicitly scoped local development mode, never silently. | Serve the API only over TLS in production; do not redirect authenticated API traffic to HTTP. Configure trusted proxy scheme handling correctly. | Freeze minimum TLS policy and development exceptions; test downgrade attempts. |
| Invalid certificate / hostname mismatch | Fail closed on untrusted chain, expiry, revoked cert where supported, or hostname mismatch. No “continue anyway” default and no silent certificate bypass. | Use certificates with correct SAN/hostname and managed rotation; publish the server identity/fingerprint through a trusted channel. | Define initial trust ceremony, certificate rotation, pin replacement and recovery when the identity changes. |
| Redirect to another origin | Disable automatic redirects for authenticated requests, or allow only a narrowly specified same-origin redirect set. Revalidate scheme, host, port and server identity at every hop. | Avoid cross-origin redirects on API/auth endpoints; use canonical public origin and trusted proxy configuration. | Specify redirect policy and test 30x chains, alternate ports, scheme changes and host changes. |
| Authorization credentials leaked on redirect | Never forward Authorization, refresh tokens, cookies or client certificates to a different origin; preferably do not follow cross-origin redirects at all. | Reject credentials whose audience/issuer/tenant do not match this server; do not accept credentials intended for another Kubron instance. | Token audience must bind to the trusted server identity; redirect handling and credential stripping are tested together. |
| Endpoint changes after trust | Treat URL change, DNS identity change or server-ID/fingerprint change as a new trust decision. Do not silently reuse credentials after changing host/port/scheme. | Expose a stable server identity/version and enforce issuer/audience checks for credentials. | Bind connection record, credentials and tokens to one immutable server-connection identity; require explicit re-trust on identity change. |
| Cross-server credential reuse | Keep credentials/tokens in separate vault entries per trusted server connection; do not key solely by username or display name. | Enforce issuer, audience, tenant and revocation per server; never accept a token minted by another instance merely because the subject matches. | Define canonical server identity key and credential-vault namespace. |
| Connection removal / credential cleanup | Removing a saved server connection must remove its vault entries, refresh tokens, cached cookies, local session state and tenant selection; report cleanup failure rather than pretending it succeeded. | Revoke/expire server-side refresh/device grants where supported; invalidate active session/token families. | Specify removal semantics, offline cleanup queue and revocation retry without resurrecting a deleted connection. |
| Logout, revocation and user switch | Logout clears local access/refresh tokens and cached remote state. User switch invalidates all prior in-memory tenant/view state before new requests. | Revoke or invalidate the server session/token family and re-check account disabled/role changes on protected requests. | Define revocation propagation, access-token lifetime, refresh rotation, logout acknowledgement and offline logout behavior. |
| Tenant context on connection switch | Bind every remote view/cache/request to the selected server-connection ID; discard stale tenant-bound data when switching connection/user. Never copy LocalOrgID into a remote context. | Derive OrganizationID and principal from authenticated server state; authorize team/owner selectors on every operation. | Define whether a connection is pinned to one organization or may select among organizations; tenant switching must invalidate cached grants, DTOs and mutation receipts. |

The client/server boundary above is intentional: URL/TLS/redirect/credential routing is primarily a client responsibility; authentication, tenant derivation, authorization and revocation are server responsibilities; stable server identity, token audience, redirect policy and lifecycle semantics require a shared contract. No implementation is authorized by this table.

### 5.2 Option B — Desktop as a host for the server-hosted Web UI

Option B is a first-class remote workspace rendered inside the existing Wails WebView owned by the Desktop process. The SPA is downloaded from and executes with the Kubron Server origin, but the WebView/native host remains owned by Desktop; this is not the locally bundled SPA and not an external browser handoff. The embedded WebView owns the remote origin's cookie jar and page lifecycle. This is specifically the integrated, in-process WebView case; Option C is exclusively the system browser.

| Concern | Architecture |
|---|---|
| Authentication | Existing browser OIDC/login flow executes in the Wails WebView; the WebView cookie store owns the server's HttpOnly session cookie and page-held CSRF token. The project does not configure a dedicated remote WebView profile or cookie store; persistence/SSO behavior must be measured per OS. |
| Authorization | Existing server-side Web session and per-method/domain authorization; no new local authorization authority. |
| Tenant/organization | Server-side session and PostgreSQL organization context, exactly as Web. Desktop must not pass owner context or use local LocalOrgID for remote data. |
| Session/expiry | Server TTL/idle logout/CSRF semantics remain authoritative. The Wails WebView profile owns cookies/storage; closing the Desktop window destroys the view but does not itself revoke the server session. Exact persistence after restart is platform/profile-dependent and unverified. |
| Server identity | TLS chain/hostname validation is provided by the platform WebView, but project code has no explicit navigation/redirect allowlist or server-identity pin. Wails binding-origin validation is not a navigation policy and does not prove that redirects remain on the approved server origin. |
| Reconnect/state | Reuses rpc.web.ts CSRF retry, events.web.ts backoff/resubscription and RECONNECTED refetch signal. Run views still require explicit read API and refetch because no Run event contract exists. |
| Config/observation API | Same server SPA and protected Web RPC/API used by browser. Lane E adds APIs; Desktop does not implement a second client protocol. |
| Phase 5 Desktop | The remote workspace and bundled local SPA would share one Wails WebView/native host if implemented as a view switch; the document does not establish a separate WebView process/profile. Local App bindings exist for the local origin. Normal bound-method IPC is origin-checked, but remote-page isolation from all Wails runtime channels is not proven. Do not expose local Phase 5 methods to remote origin or share local stores. |
| Desktop lifecycle | Closing the Desktop destroys its integrated WebView; it does not automatically logout/revoke the server cookie or cancel server Runs. Server session expiry/revocation remains server-owned; cookie cleanup on close/restart is not configured in this project. |
| Architecture changes | Remote WebView mode, strict top-level navigation and redirect policy, dedicated cookie/profile policy, server identity confirmation, external-link/download/clipboard policy, explicit local/remote mode UX and supported server build compatibility. A separate local/remote WebView profile or process boundary would need explicit design; current configuration does not provide one. |
| Testing/support | **Security gate:** prove that a remote top-level page and its cross-origin/same-origin frames cannot invoke any bound App method or privileged Wails runtime channel. Test redirects, navigation away/back, popup/window.open, custom schemes, downloads and external links on Windows/WebView2, macOS/WKWebView and Linux/WebKitGTK. Also test cookie/CSRF/SSO, certificate errors, process/profile isolation, reconnect, accessibility and version compatibility. Until this experiment passes, Option B is unverified and must not be accepted as safe. |

### 5.2.1 Wails v2.17.1 — фактическая bridge/origin boundary

Проверена именно версия из go.mod (github.com/wailsapp/wails/v2 v2.17.1), а не только общая документация Wails.

- **Binding generation/registration:** main.go::App embeds *app.App; wails.Run passes a in Bind. Wails builds the method map from the exported bound type and emits generated frontend/wailsjs/go/main/App wrappers. frontend/src/platform/api.ts::invoke imports those wrappers. In Wails runtime source, runtime/desktop/bindings.js::SetBindings creates window.go[package][struct][method]; calls.js::Call sends the invocation through window.WailsInvoke; runtime/desktop/ipc.js selects WebView2 chrome.webview.postMessage or WebKit window.webkit.messageHandlers.external.postMessage. This is a privileged IPC bridge, not merely a normal HTTP fetch.
- **Origin validator:** Wails v2/internal/frontend/originvalidator/originValidator.go::NewOriginValidator always adds the local startURL origin and adds BindingsAllowedOrigins only when explicitly configured. Kubron main.go does not configure that option, so the configured allowlist is the local Wails asset origin only. It is not the remote Kubron Server origin.
- **Windows:** Wails v2/internal/frontend/desktop/windows/frontend.go::processMessage and processMessageWithAdditionalObjects validate both the WebView top-level source and message sender source with validBindingOrigin before dispatch. A remote top-level origin not in the allowlist is rejected for binding/runtime IPC.
- **macOS:** Wails v2/internal/frontend/desktop/darwin/WailsContext.m registers the external WKScriptMessageHandler and passes message URL plus frameInfo.isMainFrame to processBindingMessage. darwin/frontend.go::startBindingsMessageProcessor rejects every non-main-frame message and checks the source origin through the same validator before dispatch. This deliberately avoids trusting a child frame when WKWebKit does not expose the top-level origin for that frame.
- **Linux:** Wails v2/internal/frontend/desktop/linux/window.c::sendMessageToBackend forwards the current WebView URI to processBindingMessage; linux/frontend.go::startBindingsMessageProcessor checks that origin against the validator. WebKitGTK does not expose the sender frame to the native callback, so Wails v2.17.1 injects child_frame_guard.js at document start in all frames (linux/window.go): cross-origin and opaque sandbox child frames lose access to webkit.messageHandlers.external; same-origin child frames remain inside the trusted parent-origin boundary.
- **Remote origin and redirects:** these checks authorize IPC messages; they are not a navigation allowlist. Kubron does not set a project-specific navigation policy, BindingsAllowedOrigins, or local Desktop CSP. frontend/index.html has no CSP meta tag. A remote server page can therefore be navigated to/loaded by the WebView, but its origin is not authorized to call the bound App through the normal Wails binding channel in the inspected configuration. Redirects/navigation away and back are not blocked by a project-level origin policy. If a future change adds the remote server origin to BindingsAllowedOrigins, that is a broad origin trust grant to the entire bound App surface, not a per-method permission.
- **CSP:** the server's HTTP CSP (if present on its response) applies to the server document. It does not configure the local Wails asset document and is not a substitute for native bridge origin checks. Kubron currently has no CSP meta policy in frontend/index.html or Wails CSP option set in main.go.
- **Cookie/storage and isolation:** the remote page's cookies/local storage are owned by the embedded WebView profile. Kubron does not configure a separate remote profile, private data store or isolated WebView instance. Browser origin scoping still applies to cookies/storage, but local and remote workspaces would share the same WebView host/profile and process boundary; persistence after Desktop restart is platform-dependent. Closing the window does not itself revoke the server cookie/session.
- **Security conclusion:** source code provides a meaningful origin check for the bound-method IPC path on Windows, macOS and Linux, and the configured allowed origin remains the local Wails origin. This is evidence against an immediate blanket claim that any remote origin can call App methods. It is not a completed security proof for Option B: no integration experiment has tested actual remote top-level navigation, redirects, popup/custom-scheme behavior, all runtime channels and cookie/profile behavior on the shipped OS/browser versions. Therefore Option B remains **unverified and not acceptable as a default architecture** until that experiment passes. Do not add the remote server origin to BindingsAllowedOrigins as a workaround.

### 5.3 Option C — Desktop opens the server Web UI in a browser

Option C is strictly an external system-browser handoff. Desktop opens the verified HTTPS URL through the operating system's default browser and does not create or own a WebView for the remote page. The SPA executes in the system browser; that browser owns cookies, session storage, tabs, navigation, redirects and page lifecycle. No Wails JavaScript bridge or local App binding is exposed to that external browser page.

| Concern | Architecture |
|---|---|
| Authentication | Existing system-browser OIDC/login and cookie session. The system browser owns all cookies and credentials; the Wails process does not receive or store the browser session. |
| Authorization | Existing server-side browser session and authorization. Desktop launcher has no authority over actions. |
| Tenant/organization | Browser session and server database determine tenant; Desktop does not forward tenant identity. |
| Session/expiry | Normal system-browser cookie TTL/idle timeout/revocation. Closing or restarting Desktop does not close the browser or revoke its session; Desktop cannot reliably observe logout. |
| Server identity | System browser validates TLS certificate/hostname. Desktop must display the exact origin before handoff; after handoff the browser owns redirects/navigation and must reject TLS errors normally. Desktop cannot enforce later navigation from inside the browser. |
| Reconnect/state | Fully reuses browser RPC/WebSocket behavior and server UI recovery. Desktop itself does not own reconnect. |
| Config/observation API | Existing server SPA/API in the browser. No new native API transport required; E still owns protected APIs. |
| Phase 5 Desktop | Native Phase 5 remains in its local Wails WebView and keeps its local bindings/stores. Remote UI runs in a separate OS browser process/profile with no Wails bridge; the two contexts are structurally separated but present two applications/sessions. |
| Desktop lifecycle | Browser tabs and server Runs survive Desktop process exit. Desktop can only launch the browser; it cannot manage the browser tab/session lifecycle. |
| Architecture changes | Secure server URL registry/deep-link launch, HTTPS-only scheme/host validation, user-visible origin confirmation and optional return/deep-link navigation. No embedded browser, no Wails remote-workspace/session integration and no native API client. |
| Testing/support | System-browser matrix, deep links, URL injection/open-redirect, external browser availability, browser session/logout expectations and user support across two windows. Lowest Wails bridge risk and integration complexity; weakest unified Desktop UX. |

### 5.4 Comparative conclusion and recommendation (not an architecture decision)

**Recommended candidate: Option A — native Desktop with a dedicated protected remote transport**, subject to architect approval.

Reasons:
1. It preserves the Wails Desktop as a native product surface while providing a clearly separate server-backed context.
2. It creates an explicit security boundary between local Phase 5 File/Run behavior and remote server-owned Phase 6 state; no ambiguity about which authority is active.
3. It avoids embedding a remote origin and browser session inside the native process. Option B has an unresolved platform-dependent Wails bridge boundary and is not acceptable without a successful isolation experiment; Option C is safer structurally but retains the two-window UX.
4. It makes server identity, tenant context, token expiry, revocation and idempotent mutation recovery explicit and testable.

Costs and constraints: this is the most substantial option because the current server supports browser cookie+CSRF sessions, not a native bearer/device transport. It requires server auth work and credential-vault/platform support before Lane F can call APIs. Option B must remain unselected until the per-platform Wails bridge experiment proves isolation; Option C remains a valid lower-integration alternative if the architect accepts the separate system-browser UX.

This is a recommendation for review only. **No option is selected or accepted by this document.** The architect must choose the option and approve its auth/session/server-identity contract before implementation.

## 6. Test readiness matrix

Ссылки «образец» — существующие тесты/хелперы, на которые можно опереться. Расположения — предложения [ПРЕДПОЛОЖЕНИЕ]; точные имена зависят от форм API D/E.

| Тест | Предполагаемое расположение | Образец / существующие helpers |
|---|---|---|
| Tenant isolation list/detail/search/error | `internal/app/*_test.go` (+ PostgreSQL, `KUBRON_TEST_DATABASE_URL`) | `app_plan_integration_test.go`, `web_run_scale_f1_integration_test.go`, `pgstore/run_test.go`, `pgstore/target_owner_test.go` |
| Authorization каждой configuration mutation | `internal/app` | `app_autonomy_test.go::TestAClientCannotSubstitute…`; таблицы `internal/auth/policy_test.go` |
| Deployment-only controls | Lane E composition tests + F view tests | `autonomy/controls_test.go`, `pgstore/autonomy_controls_test.go`, `autonomy_controls_audit_binding_test.go` |
| Невозможность подмены DeploymentID/audit/trust | `internal/app` + reflect по сигнатурам | `TestBoundAppMethodsDoNotExposeTimeTime` (reflect-подход); AST-проверка полей DTO |
| Unknown Critical Audit ≠ success | `internal/app` (сервер) + `frontend` unit (UI) | `autonomy/controls_test.go` (unknown outcome); `critical_test.go` |
| HeldUnknown и reconciliation | PostgreSQL + UI unit | `pgstore/budget_test.go`, `budget_atomicity_test.go` |
| Reconnect/restart | `frontend/e2e` (`playwright.pg/ha.config.ts`), Go HA tests | `e2e/two-users.spec.ts`, `internal/server/session_ha_test.go`, `ha.md` |
| Observation после повторного открытия | e2e + unit `ActiveView.lifecycle.test.ts` | `ActiveView.lifecycle.test.ts` |
| Отсутствие Desktop-local Autonomous execution | AST-тест импортов F-файлов | `TestNoLocalAuthorityOrBypassForAutonomyControls`, `TestAutonomyWiringHasNoKubernetesWriteOrExecutionPath` |
| Отсутствие Autonomous daemon/worker | reflect по `App` + тест `startup` на множество goroutine-владельцев | `session_scope_test.go::TestAppFieldOwnershipIsExplicit`, `run_runtime_desktop_test.go::TestDesktopAppStartupAndShutdownDriveTheRunEngineWorkers` |
| Lifecycle regression (Phase 5 Desktop) | без изменений | `run_runtime_desktop_test.go`, `run_runtime_outage_*_test.go`, `desktop_dispatch_denial_test.go` |
| Localization completeness | CI | `npm run i18n:check` (+ `--strict` по решению) |
| Frontend lint/unit/e2e | `frontend/` | `npm run lint` (`eslint.config.js`), `npm test` (vitest, happy-dom), `npm run test:e2e` (Playwright, `data-testid`) |
| Классификация методов Web | `internal/server` | `TestEveryAppMethodIsClassified` |

Незамеченные пробелы: для read-DTO нет тестов на «DTO не содержит Action inputs/credentials/raw payload» — нужен новый (golden/reflect).

---


## 7. Ownership and dependency confirmation (API-1…API-13)

The table in §2.3 is the operation-by-operation inventory and dependency matrix. The following ownership rules are preserved from docs/prompts/phase-6/01-implementation-contract.md §§5 and 5.2; this research does **not** change approved ownership.

| Lane | Existing accepted ownership relevant to Lane F | Not Lane F responsibility |
|---|---|---|
| A | Trigger Source/receipt domain and dedicated ingress handler; router registration is E | Server router/API composition and Desktop UI |
| B | Budget domain, BudgetRules and TimeWindow domain semantics; shared autonomy Policy/constraint types per §5.2 | Protected API and Desktop UI |
| C | Kill Switch/Rollout domain types/services/repositories and state/audit contracts | Server composition, ControlsAccess implementation and Desktop UI |
| D | Plan/Run read models, Autonomous provenance, Policy decision and Run/Step/Attempt projections; shared Run Engine integration | A/B/C persistence and E server composition |
| E | Server composition, protected APIs/authorization integration and runtime lifecycle/HA; may coordinate migration sequencing, but is not the exclusive owner of every SQL migration | Domain contracts owned by A–D and Desktop UI |
| F | Desktop transport/client/UI integration against frozen D/E APIs; shared navigation/i18n integration | Server API creation, domain persistence, migrations, dispatch, controls authority |
| Architect | Contract-changing decisions only; deployment-operator authorization model where not already frozen by accepted ADRs | Routine implementation details already assigned to lanes |

### Dependency interpretation

- **D0:** required gate for D and downstream E/F API delivery. Contract documentation is in refactor; PR #393 is Draft/unmerged and acceptance remains gated on current-head CI and PostgreSQL/race validation. PR #393 changed-files contains active migration `0032_revision_fence_truncate`; it is not present in the audited `refactor` HEAD. The project owner explicitly authorized it. The PR body still says no active/new migration was required, which conflicts with the changed-files list and must be corrected by the PR owner before merge. Recheck the actual migration tree after merge; do not move it to proposals or interpret its absence from `refactor` as revocation.
- **Lane D:** required for Run/Step/Attempt read, Autonomous provenance and Run-bound Policy/Budget/TimeWindow/reconciliation projections. It has not been declared complete/integrated in the audited refactor HEAD.
- **Lane E:** required for protected server API composition, ControlsAccess implementation, API authorization, deployment trust composition and API error mapping. E chooses the bounded polling vs event-publisher implementation within its runtime-composition ownership, with F UX input; this is not an architect approval gate. The single migration integrator assigns contiguous versions under Implementation Contract §10.13; E may coordinate, but migration ownership is not reassigned wholesale to E. E is not complete in this HEAD.
- **Lane F:** depends on accepted ADR-0075 Option A plus frozen D and E APIs. F can independently prepare UX flows, DTO consumption expectations, threat model and test matrix; it cannot implement missing server endpoints or migrations.
- **A/B/C:** their merged domain code may be read and used through frozen ports; F must not take over their domain ownership.
- **Migration integration:** A/B/C own their proposal semantics. The implementation contract §10.13 assigns one migration integrator to maintain contiguous numbering; Lane E may coordinate the sequence but is not the exclusive owner of every SQL migration. Project owner has explicitly permitted D0 PR #393 to add active migration `0032_revision_fence_truncate`; that migration exists only on the unmerged D0 branch, not in audited `refactor`. After D0 merge, re-inventory the active sequence and proposals (the D0 PR renumbers Trigger Ingress proposal to 0033). F does not edit proposals, active migrations or the loader.


## 8. Architectural risks and corrected facts

| ID | Risk / correction | Evidence / status |
|---|---|---|
| R1 | No native Desktop remote transport exists; local Wails binding is not remote secure transport. | main.go, frontend/src/platform/api.ts |
| R2 | Server endpoint inventory cannot be inferred from methods.go alone; separate routes/handlers exist. Trigger ingress handler is currently unregistered. | internal/server/server.go, trigger_ingress.go, cmd/kubron-server/main.go |
| R3 | Run/Step/Attempt reads exist as domain/PG ports but not protected API. | internal/run/ports.go, internal/pgstore/run.go |
| R4 | ControlsAccess interface exists; production implementation and ControlsService composition do not. Control repositories/observer/DispatchAuditTrust do exist. | controls_service.go, pgstore/autonomy_controls.go |
| R5 | AST guard test blocks the server composition identifiers Lane E is required to use. This is a real contract conflict, not a naming issue. | app_autonomy_test.go::TestNoLocalAuthorityOrBypassForAutonomyControls vs Lane E prompt §3 |
| R6 | Phase 5 Desktop Run workers are process-owned and must remain intact; only Autonomous local workers are prohibited. | app.go, app_run_runtime.go, run_runtime.go |
| R7 | WebSocket reconnect/resubscription exists, but Run/Autonomy event publication contract does not. Reconnect must trigger refetch, not optimistic state restoration. | events.web.ts, hub.go |
| R8 | Wails time.Time claim was overstated: project reflect test checks only direct/container paths up to depth 4, not arbitrary nested struct fields. | TestBoundAppMethodsDoNotExposeTimeTime |
| R9 | Policy/Profile/Binding service is locally wired to the App store; it is not a server API. | app_autonomy.go, autonomy/service.go |
| R10 | Budget/TimeWindow are not unmodelled: Constraints contains versioned BudgetRules and TimeWindowRules; BudgetRule references Policy/Profile. No separate Lane F settings API exists. | autonomy/types.go, budget.go, timewindow.go |
| R11 | D0 docs are in refactor, but D0 implementation PR #393 is Draft and not merged; Lane D/E integration is not complete. | PR #393 state, base refactor SHA |
| R12 | In audited refactor, active schema ends at 0031 and proposal files are not loaded. D0 PR #393 carries the owner-approved active 0032 revision-fence migration, but it is not merged into refactor; recheck after D0 merge. | internal/pgstore/migrations.go, refactor tree, PR #393 changed files |
| R13 | No named tests were executed in this research. A test source assertion is not a passing test result. | This report's execution constraint |
| R14 | Option B: Wails v2.17.1 checks origin on the bound IPC path, but project navigation policy, redirect behavior, WebView profile isolation and runtime-channel behavior have not been integration-tested. | main.go, wails.json, frontend/index.html; Wails v2.17.1 originvalidator and per-platform frontend sources |
| R15 | Unknown domain/audit outcomes are typed internally but collapse to generic API error/500; no unified pending-reconciliation read DTO is exposed. | internal/audit/critical.go, internal/run/types.go, internal/apierr/apierr.go, internal/server/http.go, frontend/src/platform/apiError.ts |
| R16 | D0 PR #393 contains the owner-approved active migration 0032_revision_fence_truncate; it is absent from audited refactor and must be rechecked after merge, not moved to proposals. PR body incorrectly says no active/new migration was required while changed-files contains the migration. | PR #393 body + changed files; refactor migrations tree |


## 9. Architect decisions — current status

No open Q1 architecture decision remains. ADR-0075 is Accepted and selects Option A: native Desktop HTTP(S) transport with OIDC Authorization Code + PKCE S256, public client, Bearer API access token, explicit server-origin confirmation, TLS validation, redirects disabled, OS credential vault and memory-only fallback.

The earlier AST guard conflict is also resolved in the current tree: `internal/webphase6/` is an explicit allowed server-composition boundary in `TestNoLocalAuthorityOrBypassForAutonomyControls`. The test continues to prohibit App/Desktop-local control authority. No renaming or bypass is needed.

Remaining Lane E API/production-composition gaps are implementation work under the accepted contract, not reasons to reopen Q1. Any future change to ADR-0075's transport or trust boundary requires a new ADR.

## Current re-audit — 2026-12-22

| Area | Status at audited HEAD / current implementation work |
|---|---|
| Native OIDC + PKCE | Implemented; discovery is being tightened to require explicit `S256` advertisement |
| Bearer native HTTP, TLS chain/hostname verification, no proxy, redirects disabled | Implemented in `internal/desktopremote` |
| OS vault and memory-only fallback | Implemented; requires platform integration tests with real OS vaults |
| Mutation idempotency lifecycle | Fixed in current implementation work: per-session pending key, command fingerprint, same-key GET readback, readback-only resolver, no mutation retry |
| PKCE discovery permissive empty-list handling | Fixed in current implementation work: missing/empty/no-S256 discovery is rejected |
| Trigger Sources / Kill Switch / Rollout UI | Existing read and limited mutation surfaces; same-key command lifecycle and explicit Unknown resolution are enforced in Go client and UI |
| Run/Step observation DTO and UI | Missing; repositories exist, protected server routes and Desktop view do not |
| Policy/Profile/Binding/Budget/Time Window server views | Missing; no corresponding safe Lane E API routes are currently registered |
| Pending command state across process restart | Not implemented; current key storage is intentionally memory-only and does not survive restart |
| Production autonomous trigger processing | Blocked by Lane E trusted resolver/verifier/processor composition; ingress remains disabled |

### Validation snapshot — 2026-12-22

- `go test ./internal/...`: passed.
- `go vet ./internal/...`: passed.
- Focused Desktop/API tests and race tests: passed.
- `npm run i18n:check`: passed with 21 existing warnings.
- Full `go test ./...` is blocked by missing embedded `frontend/dist`; frontend dependencies/build and PostgreSQL integration/HA are blocked by environment prerequisites.

## 10. Recommended sequence under accepted ADR-0075

Q1 and the guard-boundary question are resolved. ADR-0075 Option A is the required transport architecture; do not reopen it for implementation convenience.

1. Complete Lane E production resolver/processor composition and protected Run/Step observation API.
2. Complete Desktop read-only Run/Step observation against real tenant-authorized DTOs.
3. Add configuration views only when corresponding real server APIs and authorization contracts exist.
4. Keep unsupported configuration read-only; do not synthesize endpoints or local authority.
5. Define restart-safe pending-command recovery only through an ADR-compatible encrypted OS-vault design; never persist raw idempotency keys in plaintext.
6. Preserve Phase 5 Desktop Run Engine behavior and run lifecycle regression tests separately from the prohibition on Autonomous workers.
7. Run Go/frontend/PostgreSQL/Wails validation against the final implementation HEAD.

## 11. Files likely to change in Lane F (under accepted ADR-0075 and frozen APIs)

**[ПРЕДПОЛОЖЕНИЕ]** Exact file list follows accepted ownership; this is not authorization to edit unrelated files.

- Desktop-owned native transport/client and remote connection lifecycle files (implemented in `internal/desktopremote`).
- Dedicated Desktop UI/views/types/composables for configuration and observation.
- Desktop localization sections and shared navigation/i18n integration files, with Lane F integration owner as specified in 01-implementation-contract.md §5.2.
- Desktop tests for remote session, server identity, tenant context, reconnect, unknown mutation outcome and Phase 5 lifecycle regression.

Shared files requiring owner coordination, not independent F edits:
- cmd/kubron-server/main.go, internal/server/**, protected API and ControlsAccess composition — E.
- internal/run/**, internal/plan/**, read DTOs/provenance — D.
- internal/autonomy/**, internal/pgstore/** domain/storage/migration proposals — A/B/C and E integrator per contract.
- internal/auth/** permission model — architect + E/C as approved.

## 12. Change report

### Updated sections
- §0: corrected executive findings and separated source-code facts from test-source assertions.
- §1.3–1.4: expanded actual HTTP registration, handlers, session/authentication and remote-transport boundary.
- §1.7 and §1.9: verified WebSocket reconnect behavior and exact Phase 5 Desktop worker lifecycle.
- §2: replaced allowlist-only absence claims with full route/handler/middleware/session/RPC/WebSocket/trigger/domain-port inventory; classified API-1…API-13 and assigned ownership/dependencies.
- §3.2–3.4: corrected ControlsAccess/DispatchAuditTrust facts, documented exact AST/reflect test scopes and Lane E conflict, and traced domain Unknown → API mapping → frontend RpcError/UI rendering.
- §5 and §5.2.1: compared A/B/C; audited Wails v2.17.1 generated binding/IPC path and per-OS origin checks, made Option C external-system-browser only, gated Option B pending an integration security experiment; added Option A endpoint threat model.
- §7–§11: preserved ownership, corrected D0 migration status, removed already-approved/non-architect questions from the decision list, and updated dependencies, risks, sequence and Lane F file boundaries. Push vs bounded polling is explicitly left to Lane E runtime composition with F UX input.
- D0 migration consistency: recorded the owner-approved 0032 migration and the mismatch between PR #393 body scope text and its actual changed-files list; the PR description needs correction before merge.
- Appendix: refreshed unverified items and recorded the test execution constraint.

### Corrected inaccuracies
- Wails in-process binding is not a protected remote transport.
- methods.go is not the complete HTTP route inventory; trigger handler exists but is not registered.
- Run/Step/Attempt domain read ports exist although no protected App/HTTP API exists.
- Policy/Profile/Binding service exists and is locally wired, but is not a server API.
- ControlsAccess is an interface without a concrete production implementation; control repositories, observer, GuardDispatchTx and DispatchAuditTrust do exist.
- Wails time.Time restriction is a project-specific reflect test with bounded recursion, not a universal ban on nested domain DTO fields.
- events.web.ts already implements exponential reconnect, resubscription and RECONNECTED; Run/Autonomy push events remain absent.
- Budget/TimeWindow rule models exist inside autonomy.Constraints; their protected APIs/read projections do not.
- D0 documentation is present, but D0 implementation PR #393 remains Draft/unmerged; Lane D/E are not integrated.
- Active migrations in the audited `refactor` HEAD end at 0031; D0 PR #393 contains the owner-approved active 0032 revision-fence migration but is unmerged. Trigger Ingress proposal is 0032 on refactor and renumbered 0033 in D0 PR; recheck after merge.

### Tests and verification
- Additional source reviews: Wails v2.17.1 bindings.js, calls.js, ipc.js, origin validator and Windows/macOS/Linux native binding handlers/child-frame guard; apiError.ts, internal/apierr, server MapError, domain Unknown/Critical Audit states, frontend error rendering; D0 PR #393 file list and migration/contract diff.
- Tests were **not run**, by explicit scope: documentation-only change.
- Test source files were read to establish their exact AST/reflect scope. No test is reported as passing.
- No production code, contracts, migrations or Lane prompts were changed.
- No PR was created and no merge was performed.


## Re-audit addendum — 2026-12-23 (phase-6-lane-e-security-closure)

No Lane F Desktop transport, mutation lifecycle, Run/Step observation API/UI, or protected configuration panels were implemented in this change set. The earlier discovery findings remain open blockers, not completed features. In particular, same-key readback, session-scoped pending-key invalidation, tenant-scoped Run/Step observation, and API-backed configuration still require implementation and executable tests. Lane F is NOT READY / NOT COMPLETE.

The only related server-side change is the Lane E Processor preflight requirement for a successful, revision-matching Critical Audit outcome. It does not create or expose a Desktop API. No migration was added or changed. ADR-0077 remains Proposed.


## Implementation update — restart-safe pending mutation recovery (2026-12-23)

The Desktop remote transport now persists unresolved mutation idempotency metadata in the existing OS credential vault (`internal/desktopremote/vault.go`, `api.go`). The persisted record contains only the opaque idempotency key and command fingerprint; it does not contain request bodies, access tokens, or refresh tokens. Its vault account key is scoped to the local user, exact connection binding (origin/issuer/client/audience), and resource command scope.

- A new mutation is not allowed unless the pending record can be read and written successfully in the OS vault before the command proceeds. Vault timeout, malformed records, and backend errors fail closed; there is no plaintext/file fallback.
- On process/Bridge recreation, the same command recovers its original key and performs the existing readback-only flow. A different command for the same scope remains blocked while the prior outcome is unresolved.
- A resolved record is deleted only after the vault confirms deletion; if cleanup is unavailable, the stale record remains and the next operation must reconcile it rather than silently rotate the key.
- Unit coverage verifies recovery through a newly constructed Bridge, same-key reuse, conflicting-command blocking, and fail-closed behavior during vault outage.

Local validation on the supplied Go 1.27.5 toolchain: `go test -mod=vendor -count=1 ./internal/desktopremote` passed. This is a focused package test, not platform integration evidence: real macOS Keychain, Windows Credential Manager, and Linux Secret Service behavior still requires OS-level CI/manual validation. Lane F remains NOT READY / NOT COMPLETE because secured Run/Step observation API/UI and API-backed configuration surfaces are still absent. Lane E remains NOT READY / NOT COMPLETE; Trigger ingress and Inbox worker remain disabled and the production Action allowlist remains empty.


## Implementation update — protected Run/Step observation API (2026-12-23)

A first read-only server observation slice is implemented in `internal/webphase6/http.go`.

- `GET /api/runs` lists Organization-owned Runs with bounded pagination (1–100, default 50), opaque URL-safe cursors, and optional validated state filters.
- `GET /api/runs/{runId}` returns one validated Run.
- `GET /api/runs/{runId}/steps` returns the validated Step manifest with bounded pagination (1–200, default 100).
- Every route passes through the existing authenticated API session/HTTPS/CSRF boundary. Read access is currently restricted to an active Organization administrator with `users.manage`; service principals and ordinary users are denied. Repository calls always use the server-configured Organization OwnerScope, never a tenant/scope supplied by the request.
- Responses use explicit allowlisted DTOs. They omit raw snapshots, input/target/identity references and digests, cluster IDs, lease/fencing data, audit event IDs, idempotency metadata, trigger payload/provenance and credentials. Step output contains only operational summary fields.
- Repository `GetRun` / `ListRuns` / `ListSteps` remain the integrity boundary; the HTTP layer does not query tables directly or reconstruct domain state.
- Team-owned Run visibility is intentionally not exposed yet. It requires an approved team membership/owner-resolution contract; Organization administrators do not implicitly gain Team scope through this API.

Focused tests cover DTO non-disclosure, cursor shape separation and validation, and rejection of ordinary users, cross-Organization access and non-interactive principals. The complete `internal/webphase6` package test and `go vet` pass locally with Go 1.27.5 and the supplied vendor tree. Race tests and PostgreSQL HTTP integration tests have not yet been completed. No migration was added.

This is API groundwork; the Desktop view and localization have since been added as described below. Policy/Profile/Binding/Budget/Time Window server read APIs and OS-vault platform integration remain absent. Lane F remains **NOT READY / NOT COMPLETE**. Lane E remains **NOT READY / NOT COMPLETE**; Trigger ingress and Inbox worker remain disabled.


## Implementation update — Desktop Run/Step observation (2026-12-23)

The Desktop Bridge now reads the protected Run observation endpoints over the existing native HTTPS + OIDC Bearer transport:

- `ListRuns`, `GetRun`, and `ListRunSteps` are read-only GET operations. They do not create local execution state or expose a mutation surface.
- Response DTOs are independently declared on the Desktop side and validated before being returned to Wails. The Desktop package deliberately does not import the Run Engine, PostgreSQL, Kubernetes, or scheduler packages.
- The Server view now includes a Runs panel with paginated Run and Step lists, status/outcome summaries, and English/Russian/Chinese localization.
- The panel is mounted only after a verified signed-in server session; all requests still use the Bridge's authenticated transport.

Focused local verification with Go 1.27.5 and the supplied vendor tree:
- `go test -mod=vendor -count=1 ./internal/desktopremote ./internal/webphase6` passed.
- `go vet -mod=vendor ./internal/desktopremote ./internal/webphase6` passed.
- `go test -race -mod=vendor -count=1 ./internal/desktopremote` passed.
- `npm run i18n:check` passed. Existing 21 literal-string warnings remain unchanged.
- Frontend type-check/build and Vitest were not run because frontend dependencies are not installed in the supplied workspace (`vue-tsc` is unavailable). OS-vault platform integration and PostgreSQL HTTP integration are also outstanding.

The observation view is read-only. It does not expose Team-owned Runs, and access remains limited to active Organization administrators with `users.manage`. Lane F is still **NOT READY / NOT COMPLETE** until the remaining server configuration APIs, Team authorization contract, frontend build/test CI, and OS-vault platform validation are complete. Lane E remains **NOT READY / NOT COMPLETE**; no production ReceiptProcessor is enabled.

## Implementation update — tenant-scoped Autonomy configuration read API (2026-12-23)

- Added `GET /api/autonomy/configuration` to the protected native Desktop/Web bearer transport.
- The server derives Organization ownership from its configured PostgreSQL tenant; callers cannot select an Organization or Team. Access is restricted to an active Organization administrator with `users.manage`. Team-owned configuration is intentionally not returned until a Team membership/owner-resolution contract is implemented.
- The response uses explicit lower-camel-case DTOs for Policy, Profile and Binding. Mutation actor IDs and repository/domain structs are not exposed.
- Budget rules and Time Window rules are returned as part of the owning Policy/Profile constraints, preserving their revision/provenance relationship; legacy budget/window constraints remain represented for compatibility.
- The endpoint is read-only. No create/update/deactivate route is added: those operations must use the existing Autonomy Service, CAS revision checks, Critical Audit intent/outcome and retry-safe idempotency before becoming remotely callable.
- DTO tests cover stable field names, inclusion of versioned Budget/Time Window rules and omission of mutation actor identity.
- This is an API read slice, not completion of Lane F. The desktop configuration UI, write contract, Team-scoped access and broader integration validation remain outstanding.


## Implementation update — read-only Autonomy configuration panel (2026-12-23)

The Desktop Server view now consumes the existing protected `GET /api/autonomy/configuration` contract through `internal/desktopremote.Bridge.GetAutonomyConfiguration`. The bridge uses the native authenticated HTTPS transport and validates the server projection before returning it to Wails. The UI displays Organization-owned Policies, Profiles and Bindings, including mode ceilings, risk limits, allowed/denied Actions, versioned Budget rules, Time Window rules and legacy constraints. All new labels are localized in English, Russian and Chinese.

The panel is explicitly read-only: it does not evaluate policy, mutate configuration, infer Team ownership, or create a local authoritative copy. It refetches on window focus/visibility restoration. Missing capability messaging now identifies the actual gaps: configuration write operations and Team-owned configuration/Run visibility.

Verification on Go 1.27.5 with the supplied vendor tree: `go test -mod=vendor -count=1 ./internal/desktopremote` passed; `go vet -mod=vendor ./internal/desktopremote` passed; `go test -race -mod=vendor -count=1 ./internal/desktopremote` passed. `npm run i18n:check` passed with the same 21 pre-existing literal-string warnings. Frontend type-check/build and component tests remain unverified because `npm ci --offline` cannot retrieve uncached `yocto-queue@0.1.0`, and the online install did not complete in the available environment.

Lane F remains **NOT READY / NOT COMPLETE**: there are no protected configuration mutation endpoints in this contract, Team owner-resolution/authorization is not implemented, OS-vault platform integration still needs OS-level validation, and frontend build/unit/e2e checks remain outstanding. No migrations, shared authorization model, production Action allowlist or server-owned trust configuration were changed.

### Integrated Go verification — 2026-12-23

With Go 1.27.5 and the supplied vendor tree, `go test -mod=vendor ./...` passed across the repository and `go vet -mod=vendor ./...` passed. PostgreSQL-backed integration cases that require a live PostgreSQL 16 instance were skipped by the repository's documented test harness because no compatible server was available; this is not database integration evidence. The focused `internal/desktopremote` race test also passed. Frontend build/typecheck and Vitest remain unverified due unavailable npm dependencies.

## Security closure follow-up — PR #415 review findings

The recorded CI run for PR #415 at base HEAD `7de5bd94919cee044f14d455d11e81a458fc70f5` is [run 51310816771](https://github.com/24DSO-lab/kubron/actions/runs/51310816771). Its Go build/vet/test, Go race, golangci-lint and frontend test/type-check/build jobs all concluded successfully. Earlier notes below about frontend checks not being run describe local workstation limitations at that time, not the PR's CI result. This baseline does not verify the follow-up changes in this worktree.

The later PR check at HEAD `7dc5ab10883ec22d7a2a13efedb2e985821d08a8` ([run 51319907455](https://github.com/24DSO-lab/kubron/actions/runs/51319907455)) failed Go build/vet/test and Go race because the route test expected 404 from an empty fake repository and accepted `unknown` as a valid Run state, and because `webphase6` accessed `AutonomyRepositories` directly instead of through `store.NewAutonomyService`. Frontend checks failed `i18n:check` on an internal response-limit sentinel string. The current worktree corrects these findings; this CI result predates those corrections and must not be reported as a passing verification.

At HEAD `c6d71c9862b2a53d2a4e6b8be1408961c738531d`, [run 51324291399](https://github.com/24DSO-lab/kubron/actions/runs/51324291399) passed frontend checks but Go build/vet/test, race, Windows and golangci-lint failed to compile because two response-bound tests still referenced the removed error sentinel and one Run fixture assigned a string without converting it to `run.RunID`. The current worktree fixes those compile errors. CI has not yet verified the fix. Some Ubuntu package install attempts also timed out on apt mirrors; those are environment failures in the job logs.

The current branch adds route-level tests around `HTTPHandler.ServeHTTP`, the production `server.Guard` Bearer/cookie boundary and `webControlsAccess`. Coverage exercises all four read routes (`GET /api/runs`, `GET /api/runs/{id}`, `GET /api/runs/{id}/steps`, and `GET /api/autonomy/configuration`) for missing/revoked Bearer credentials, inactive users, ordinary users, a ServicePrincipal identity, an active Organization Admin, and auth-store/verifier outages. It also checks fixed server tenant scope despite hostile query/header tenant values, indistinguishable 404s for unavailable Runs, cursor/filter/limit validation, allowlisted DTOs, configuration read failures, and that POST configuration has no route.

The configuration read is bounded at both persistence and HTTP boundaries. PostgreSQL reads at most 501 rows per collection for the 500-object ceiling and returns no collection when the extra row proves overflow. The complete response is rejected with HTTP 503 if Policy/Profile/Binding count exceeds 500 combined or serialized JSON exceeds 1 MiB. No partial configuration is returned. `internal/pgstore` has boundary tests for exactly-at-limit and over-limit reads; `internal/webphase6` covers object-count and encoded-byte limits.

Native OS vault integration coverage is opt-in and uses the real `go-keyring` backend, with no fallback. Run on a logged-in host with its native vault available:

```powershell
$env:KUBRON_TEST_OS_VAULT = '1'
go test -count=1 -run '^TestOSCredentialVaultIntegration' ./internal/desktopremote
```

Run the same command on Windows with an interactive user profile and Credential Manager available, on macOS with the login Keychain unlocked, and on Linux with an unlocked Secret Service session and working D-Bus. A platform result is reportable only after the opt-in command actually passes. Existing deterministic package tests still cover vault failure, no plaintext refresh persistence, pending-key recovery, conflicting-mutation blocking, and omission of request/access/refresh secrets from pending metadata.

OS vault integration status: Windows Credential Manager — the real integration check passed in CI for commit `23f50a7` ([job log](https://github.com/24DSO-lab/kubron/actions/runs/51336600738/job/158596989938)); macOS Keychain — integration check not yet run; Linux Secret Service — integration check not yet run. This workstation's Windows check returned `Access is denied` from Credential Manager in its current execution context. macOS requires an unlocked login Keychain and Linux requires a Secret Service session with working D-Bus; no integration jobs are configured for those platforms.

The original CodeQL `Useless conditional` alert text was `This use of variable 'reset' always evaluates to true.` It covered conditions on `reset` in `loadRuns`, while the function had first-page callers and a cursor-backed continuation caller. The thread had been marked resolved by the bot, but `reset` remained in `loadRuns`, so the warning was not substantiated as fixed. `loadRuns` now always requests and replaces the first page; `loadMoreRuns` always requests the saved cursor and appends only after a successful response. Both reject overlapping requests while busy. `RunsPanel.test.ts` covers initial load, refresh replacement, page append, failed-page cursor/data retention, repeated clicks while pending, and resetting Steps and their cursor when the selected Run changes. The separate `loadSteps` pagination has no reset flag; an empty cursor replaces Steps and a non-empty cursor appends.

Regular verification on this workstation: `go test -count=1 ./internal/desktopremote` and `go vet ./internal/desktopremote` passed. `go test -race` could not run because cgo is disabled and no C compiler is available. After installing the lockfile dependencies, the full frontend suite passed (105 files, 1,122 tests), `npm run build` passed, and `npm run i18n:check` passed. The full Go, race, lint and CodeQL jobs are verified by CI on the PR head.

Organization-owned Runs, Steps and Policy/Profile/Binding visibility remain the only exposed scopes. Team-owned visibility is not implemented. Configuration mutation routes do not exist. Production ReceiptProcessor, Trigger ingress and Inbox worker remain disabled because no accepted background-ServicePrincipal contract satisfies `RequiredLocalPermissions: operate`; ADR-0077 remains Proposed and the production Action allowlist remains empty. No migrations were added.

## Current re-audit — 2026-12-26

This addendum supersedes the earlier readiness snapshots in this historical discovery document. The previous NOT READY verdict described an earlier `refactor` tree and must not be used as the current implementation status.

**Current result: Lane F implementation is complete for the accepted Phase 6 boundary.**

- ADR-0075 native Desktop-to-Server transport is Accepted and implemented. Desktop uses the protected remote transport; local Desktop identity, kubeconfig and local Kubernetes permissions are not server authorization evidence.
- Protected Run/Step observation routes and allowlisted DTOs are implemented. The server derives owner scope from persisted Run/Plan records and the authenticated actor; Desktop-supplied tenant/Team/Cluster values cannot expand scope.
- Team-owned Run/Step and Parent/child visibility use current Team membership and exact Team role. Organization Admin does not inherit Team visibility. Membership revocation is observed on the next authorization check; directory outage fails closed.
- Team-owned Autonomy configuration reads use the same live owner authorization. Team-owned configuration writes are intentionally not added. Existing Organization-owned configuration writes remain governed by ADR-0079 and Organization Admin/Critical Audit.
- Desktop Run/Step observation consumes the server-returned owner metadata. Parent/child observation suppresses inaccessible child IDs, cluster identifiers, states, aggregate outcomes and evidence.
- Cluster Kill Switch and Rollout read/write authorization resolves the persisted Cluster owner; Team read requires `read`, mutation requires `cluster.manage`. Organization-owned behavior remains Organization-admin-only.
- No Desktop-local Autonomous worker or daemon is introduced. Phase 6 server-owned Autonomous execution remains a Web Runtime responsibility.
- OS credential-vault platform acceptance: the product decision accepts Windows Credential Manager, macOS Keychain and Linux Secret Service. The recorded automated live-vault CI evidence is Windows; this statement is product acceptance, not a claim that macOS/Linux live-vault jobs ran.

PR #422 full CI passed on its head (`97d3c8071c81d1cabed28e946b2ef084f72b67f7`), including PostgreSQL 16, Go race, frontend, Teams E2E, HA and Playwright/kind. CodeQL, Firefox CSP and Keycloak workflows also passed. The current Team ownership security review is recorded in ADR-0080 and its status update was merged in PR #446.

**Conclusion:** the earlier gaps for Team owner resolution, protected Run/Step APIs, and configuration/observation parity are closed. Lane F is complete within the accepted boundary. Team-owned configuration mutation and Desktop-local Autonomous execution remain explicit non-goals, not unfinished Lane F work. Live production mutating Action activation is tracked separately in the integrated Phase 6 acceptance report.