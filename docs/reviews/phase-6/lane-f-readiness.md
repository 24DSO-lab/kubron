# Phase 6 — Lane F Discovery & Readiness

- Статус: Draft для архитектурного ревью. Не является реализацией Lane F и не меняет контракты.
- Рабочая ветка: `docs/phase6-lane-f-readiness`, создана от `refactor`.
- База аудита: `refactor` HEAD `12e5b097b0d99e0ce6d0f3d6889bfa18987bfd35` (`docs(phase6): strengthen Lane G D0 and dispatch acceptance`).
- D0: contract/documentation уже присутствует в `refactor`; PR #393 (`phase6/lane-d0-cross-lane-corrections`, HEAD `41dd794dafa7ae4d4f8df6b37cdda9fc8777c771`) открыт как Draft и не merged. Следовательно D0 implementation ещё не интегрирована в `refactor`; Lane D также не считается начатой/интегрированной.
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
10. Рекомендация по Q1 дана в разделе 5 как кандидат на утверждение, а не принятое архитектурное решение.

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
- [ПРЕДПОЛОЖЕНИЕ] Точная схема регистрации нового раздела (Sidebar vs `resources/`) не прослежена; её нужно изучить при старте реализации.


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

- **[ФАКТ]** main.go binds *app.App into Wails. The generated wailsjs/go/main/App functions invoke methods in the local Go process. This binding has no remote endpoint, TLS, token exchange, remote session or server identity verification.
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
- [ФАКТ] `internal/tenant` существует (ADR-0012); детально не изучался. [ПРЕДПОЛОЖЕНИЕ] Для Lane F достаточно owner-контекста сессии.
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
| API-10 | Safe reason-code and unknown-outcome API mapping | Domain reason codes/errors exist; HTTP MapError and apierr.CodeOf exist generically, but no complete Lane F reason-code/read DTO mapping; **требует подтверждения** | A/B/C/D for domain semantics | E for API mapping | F for localization/display | Yes | Yes | Yes | Inventory can be prepared; do not invent new codes |
| API-11 | Desktop → remote server transport | No native remote client/auth/session/server identity path; **отсутствует** | Architect decision; E owns server side | E | F | Indirect: depends on frozen server APIs | Yes for required observation APIs | Yes | Options comparison and threat model can be prepared |
| API-12 | Active migrations for trigger/budget/controls | Active migrations currently end at 0031; trigger migration-proposals/0032_trigger_ingress.*, budget migrations/proposals/budget_ledger.*, controls proposals/lane_c_autonomy_controls.proposal.*; Migrations() loads only migrations/. **отсутствует** as active schema integration | A/B/C own proposal content | N/A: one migration integrator must be designated before implementation; E may coordinate | F consumes APIs after integration; no migration ownership | D0 gate precedes D/E | Yes | Yes (coordination) | Inventory only; integrator assigns contiguous versions |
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
- [ФАКТ] Контракт §3.11 перечисляет типизированные коды: invalid, forbidden, not found, conflict/stale, unavailable, integrity/recovery required, **unknown outcome**.
- [ВЫВОД] Отображение «success только после подтверждения сервера» и отдельное Unknown/pending reconciliation ложатся на **клиентский слой**: UI должен ветвиться по `ERROR_CODES` (`apiError.ts`). Сегодня `ERROR_CODES` не содержит кода «unknown outcome» [ПРЕДПОЛОЖЕНИЕ — не сверено полностью; проверить `apiError.ts` и `internal/apierr`]. Если нет — нужен запрос владельцу `apierr` (Q6).
- [ВЫВОД] Повторное открытие Desktop = перечитывание с сервера: Desktop не хранит состояние мутации, так что «восстанавливает состояние с сервера» выполняется по построению, при условии что UI не кэширует его в storage.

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
| unavailable | `ErrUnavailable`, network error (`RpcError('network')`) | [ФАКТ] (транспорт); для Desktop — **неприменимо без серверного канала** (Q1) |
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

### 5.2 Option B — Desktop as a host for the server-hosted Web UI

Here Desktop exposes the server-hosted SPA as an integrated first-class remote mode in the Desktop product: a dedicated remote workspace/surface, with Desktop-owned connection selection, navigation entry points and window lifecycle. The page itself is still served and executed by Kubron Server and uses the existing browser RPC/session stack; Desktop is a host, not a second API client. This option is defined by product integration/ownership of the remote UI surface, not merely by choosing an embedded browser engine.

| Concern | Architecture |
|---|---|
| Authentication | Existing browser-oriented OIDC/login flow inside the embedded WebView; server issues its normal HttpOnly cookie and CSRF token. Must verify Wails WebView cookie persistence and SSO callback compatibility on each OS. |
| Authorization | Existing server-side Web session and per-method/domain authorization; no new local authorization authority. |
| Tenant/organization | Server-side session and PostgreSQL organization context, exactly as Web. Desktop must not pass owner context or use local LocalOrgID for remote data. |
| Session/expiry | Existing cookie TTL, idle logout, CSRF rotation and session invalidation. WebView storage/cookies survive or expire according to explicitly chosen persistence policy. |
| Server identity | WebView loads only HTTPS origin with normal OS trust validation and exact hostname allowlist. No arbitrary navigation/redirect to another origin. |
| Reconnect/state | Reuses rpc.web.ts CSRF retry, events.web.ts backoff/resubscription and RECONNECTED refetch signal. Run views still require explicit read API and refetch because no Run event contract exists. |
| Config/observation API | Same server SPA and protected Web RPC/API used by browser. Lane E adds APIs; Desktop does not implement a second client protocol. |
| Phase 5 Desktop | Existing native/local screens and workers remain a separate mode/window. Avoid sharing local App authority or mixing local and remote stores in one view. |
| Desktop lifecycle | Embedded WebView lifecycle is tied to Desktop window, but server sessions and Runs outlive it. Window close must not signal cancellation of server Run. |
| Architecture changes | Remote WebView mode, URL/origin policy, cookie/SSO verification, navigation/download/clipboard policy, session isolation, explicit remote/local mode UX and supported server build compatibility. |
| Testing/support | WebView platform matrix (Windows/macOS/Linux), cookie/CSRF/SSO, external links, certificate failures, embedded browser engine version, keyboard/accessibility, reconnect, server SPA version compatibility. Lower API-client complexity, higher embedded browser integration/support burden. |

### 5.3 Option C — Desktop opens the server Web UI in a browser

Here Desktop performs a browser handoff: it opens the verified server URL in either the system browser or a generic embedded browser surface. It does not expose a first-class remote workspace, coordinate the page's navigation/session, or integrate browser state with the Wails UI; the browser owns the page and its lifecycle. This differs from B by being a launch/open action rather than a Desktop-integrated remote UI mode, regardless of whether the browser is external or embedded.

| Concern | Architecture |
|---|---|
| Authentication | Existing system-browser OIDC/login and cookie session. No remote credential is stored in the Wails process. |
| Authorization | Existing server-side browser session and authorization. Desktop launcher has no authority over actions. |
| Tenant/organization | Browser session and server database determine tenant; Desktop does not forward tenant identity. |
| Session/expiry | Normal browser cookie TTL/idle timeout/revocation. Desktop does not control browser session state or reliably detect logout. |
| Server identity | Open HTTPS URL only; system browser validates certificate/hostname. Desktop should display and confirm the exact origin before launch and must not silently accept redirects to another host. |
| Reconnect/state | Fully reuses browser RPC/WebSocket behavior and server UI recovery. Desktop itself does not own reconnect. |
| Config/observation API | Existing server SPA/API in the browser. No new native API transport required; E still owns protected APIs. |
| Phase 5 Desktop | Native Phase 5 remains in Wails; Lane F remote configuration/observation opens as a separate browser surface. User may experience two applications and separate sessions. |
| Desktop lifecycle | Browser window and server Run survive Desktop process exit. Desktop cannot manage browser tabs/session lifecycle beyond opening URL. |
| Architecture changes | Secure server URL registry/deep-link launch, allowlisted scheme/host, user-visible origin, optional return/deep-link navigation. If an embedded browser is used, it remains a generic browser surface with isolated browser-owned cookies; no Wails remote-workspace/session integration or native API client. |
| Testing/support | Browser matrix, deep links, URL injection/open-redirect, session handoff, external browser availability and user support across two windows. Lowest Wails integration complexity; weakest unified Desktop UX. |

### 5.4 Comparative conclusion and recommendation (not an architecture decision)

**Recommended candidate: Option A — native Desktop with a dedicated protected remote transport**, subject to architect approval.

Reasons:
1. It preserves the Wails Desktop as a native product surface while providing a clearly separate server-backed context.
2. It creates an explicit security boundary between local Phase 5 File/Run behavior and remote server-owned Phase 6 state; no ambiguity about which authority is active.
3. It avoids embedding a remote origin and browser session inside the native process and avoids the two-window UX of Option C.
4. It makes server identity, tenant context, token expiry, revocation and idempotent mutation recovery explicit and testable.

Costs and constraints: this is the most substantial option because the current server supports browser cookie+CSRF sessions, not a native bearer/device transport. It requires server auth work and credential-vault/platform support before Lane F can call APIs. If the architect prioritizes reuse/shortest path over native UI, B or C may be preferable.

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
| Architect | Q1 transport selection; deployment-operator authorization model; explicit resolution of test/contract conflict | Routine implementation details already assigned to lanes |

### Dependency interpretation

- **D0:** required gate for D and downstream E/F API delivery. Contract documentation is in refactor; implementation PR #393 remains Draft/unmerged. Do not treat D0 as integrated.
- **Lane D:** required for Run/Step/Attempt read, Autonomous provenance and Run-bound Policy/Budget/TimeWindow/reconciliation projections. It has not been declared complete/integrated in the audited refactor HEAD.
- **Lane E:** required for all protected server API composition, ControlsAccess implementation, API authorization, deployment trust composition, and migration integration. It is not complete in this HEAD.
- **Lane F:** depends on the selected Q1 architecture plus frozen D and E APIs. F can independently prepare UX flows, DTO consumption expectations, threat model and test matrix; it cannot implement missing server endpoints or migrations.
- **A/B/C:** their merged domain code may be read and used through frozen ports; F must not take over their domain ownership.
- **Migration integration:** A/B/C own their proposal semantics. The implementation contract requires one migration integrator to be designated before implementation; that integrator assigns final contiguous versions and reviews the ordered up/down set. E may coordinate the sequence but does not own every SQL migration. F does not edit proposals, active migrations or the loader.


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
| R12 | Migration proposal files are not active migrations; Migrations() loads only migrations/. Active schema ends at 0031. | internal/pgstore/migrations.go and tree inventory |
| R13 | No named tests were executed in this research. A test source assertion is not a passing test result. | This report's execution constraint |


## 9. Architect decisions required before Lane F implementation

Only unresolved architecture decisions are listed. Questions already answered by current code or accepted ownership/contract are intentionally excluded.

1. **Select the Desktop → Server architecture (Q1):** Option A (native protected remote transport), B (server SPA hosted in embedded Desktop WebView), or C (launch server SPA in system browser). The choice must include the auth/session model, server identity verification, tenant context, token/cookie persistence and mutation/reconnect semantics. §5 recommends A but does not select it.
2. **Define deployment-operator authorization:** identify the authoritative principal/role/permission source for Global Kill Switch and server-owned Action controls, and how that identity is provisioned/revoked. The accepted Lane F contract already defines the visibility principle; only the authorization implementation is undecided.
3. **Resolve the Lane E composition guard conflict:** explicitly approve the narrow architectural boundary change to TestNoLocalAuthorityOrBypassForAutonomyControls required for E-owned server composition of ControlsService / DispatchGuard. The resolution must preserve the prohibition on Desktop/App-local control authority. No renaming or code relocation workaround is acceptable.
4. **Decide whether Run/Autonomy observation needs dedicated push events in v1 or whether E-owned bounded polling + refetch on RECONNECTED is sufficient.** There is no current Run/Autonomy event contract; this affects API/runtime load and reconnect semantics.

Not architect decisions: time.Time binding handling is answered by the existing project test; Budget/TimeWindow rules are represented in autonomy.Constraints; the implementation contract requires a single migration integrator to be designated before implementation (E may coordinate but does not own every SQL change); A/B/C domain ownership and D/E/F dependency order are already specified; Lane F does not own Plan approvals.


## 10. Recommended sequence after D0/D/E gates

0. Obtain architect decisions listed in §9. Do not start implementation before Q1 and guard-conflict resolution.
1. Verify D0 PR #393 status and merge/acceptance; record exact A/B/C/D0 SHAs. Do not treat draft PR content as integrated refactor code.
2. Wait for Lane D to freeze Run/Step/Attempt read DTOs, Autonomous provenance, Policy decision, Budget/TimeWindow result and reconciliation projection.
3. Wait for Lane E to implement protected API composition, ControlsAccess and server identity/trust configuration; separately confirm the migration integrator and coordinated migration set. Verify routes/authorization/schema integration in code, not only in prompts.
4. Re-run the API-1…API-13 inventory against the exact D/E integration SHA and update this document before F starts.
5. Implement the selected transport adapter/client and server endpoint trust/session flow (only if Option A; B/C reuse Web session transport).
6. Implement read-only Run/Step observation first; prove tenant isolation, no sensitive DTO fields, stale/unavailable/unknown distinctions and reconnect refetch.
7. Add configuration views/mutations only after each D/E endpoint and authorization matrix is frozen; no local File fallback or authority.
8. Preserve Phase 5 Desktop Run Engine behavior and test its lifecycle regression separately from the prohibition on Autonomous workers.
9. Run the required Go/frontend/integration/e2e checks only in the implementation lane; this readiness update intentionally ran none.


## 11. Files likely to change in Lane F (subject to Q1 and frozen APIs)

**[ПРЕДПОЛОЖЕНИЕ]** Exact file list follows the selected transport and accepted ownership; this is not authorization to edit these files now.

- Desktop-owned transport/client and remote connection lifecycle files (new; exact package depends on Q1).
- Dedicated Desktop UI/views/types/composables for configuration and observation.
- Desktop localization sections and shared navigation/i18n integration files, with Lane F integration owner as specified in 01-implementation-contract.md §5.2.
- Desktop tests for remote session, server identity, tenant context, reconnect, unknown mutation outcome and Phase 5 lifecycle regression.

Shared files requiring owner coordination, not independent F edits:
- cmd/kubron-server/main.go, internal/server/**, protected API and ControlsAccess composition — E.
- internal/run/**, internal/plan/**, read DTOs/provenance — D.
- internal/autonomy/**, internal/pgstore/** domain/storage/migration proposals — A/B/C and E integrator per contract.
- internal/auth/** permission model — architect + E/C as approved.
- internal/app/app_autonomy_test.go guard-boundary update — architect-approved test-contract change only.

**Do not change in Lane F:** domain contracts, Plan/Run Engine, PostgreSQL schema/migrations, trigger ingress/domain, Budget/Controls repositories, Web Runtime composition, existing Lane prompts or production Action allowlist.


## Приложение: что осталось непроверенным

- Exact D0 acceptance outcome: PR #393 is Draft/unmerged at the time of this audit; its CI and acceptance gates have not been independently run or declared passed here.
- Exact final D and E implementation SHAs/API signatures: Lane D/E are not integrated in the audited refactor HEAD.
- Concrete production ControlsAccess implementation and deployment-operator identity/permission source.
- Whether a future server composition can satisfy the accepted Lane E contract after architect resolves the AST guard conflict.
- Whether Run/Autonomy event publishers will be added or bounded polling will be chosen for v1.
- Platform-specific WebView cookie persistence/SSO behavior for Option B; no WebView experiment was performed.
- Native credential-vault integration, OIDC token audience/refresh/revocation contract for Option A; no remote auth implementation exists.
- Full field-by-field security review of every proposed future read DTO; no DTO API is implemented.
- No tests were run: Go tests, frontend unit/e2e, PostgreSQL integration, race, vet, lint and i18n checks were not executed. This is intentional because the change is documentation-only.

## 12. Change report

### Updated sections
- §0: corrected executive findings and separated source-code facts from test-source assertions.
- §1.3–1.4: expanded actual HTTP registration, handlers, session/authentication and remote-transport boundary.
- §1.7 and §1.9: verified WebSocket reconnect behavior and exact Phase 5 Desktop worker lifecycle.
- §2: replaced allowlist-only absence claims with full route/handler/middleware/session/RPC/WebSocket/trigger/domain-port inventory; classified API-1…API-13 and assigned ownership/dependencies.
- §3.2–3.3: corrected ControlsAccess/DispatchAuditTrust facts and documented exact AST/reflect test scopes plus Lane E conflict.
- §5: compared transport options A/B/C across all requested architecture concerns and added a provisional recommendation without selecting an architecture.
- §7–§11: preserved ownership, updated D0 status, risks, architect decisions, sequence and Lane F file boundaries.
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
- Active migrations end at 0031; proposals are not loaded by Migrations().

### Tests and verification
- Tests were **not run**, by explicit scope: documentation-only change.
- Test source files were read to establish their exact AST/reflect scope. No test is reported as passing.
- No production code, contracts, migrations or Lane prompts were changed.
- No PR was created and no merge was performed.
