# Phase 6 — Lane F Discovery & Readiness

- Статус: Draft для архитектурного ревью. Не является реализацией Lane F и не меняет контракты.
- База: `refactor`, HEAD `12e5b097b0d99e0ce6d0f3d6889bfa18987bfd35` (`docs(phase6): strengthen Lane G D0 and dispatch acceptance`).
- Клон был shallow (`--depth 1`): история и состояние PR #393 / Lane D0 не изучались.
- Ограничения исследования: production-код, тесты, миграции и Lane-промпты не менялись; тесты **не запускались** (Go-тулчейн и frontend-зависимости не разворачивались) — всё описанное про тесты основано на чтении их исходного кода.

## Обозначения достоверности

Каждый вывод помечен одним из классов:

| Метка | Значение |
|---|---|
| **[ФАКТ]** | подтверждённое существующее поведение: есть файл/символ/тест, прочитан в этом HEAD |
| **[ВЫВОД]** | следствие из прочитанного кода, прямого теста/строки нет |
| **[ПРЕДПОЛОЖЕНИЕ]** | не проверено; требует подтверждения |
| **[ОТСУТСТВУЕТ]** | функциональности нет в HEAD |

---

## 0. Краткие выводы (для архитектора)

1. **[ФАКТ] У Desktop нет серверного транспорта.** Wails-Desktop биндит `*app.App` in-process (`main.go`) и работает с локальным File-хранилищем. В `internal/app` нет HTTP-клиента к `kubron-server`. Единственный «транспорт» — выбор в `frontend/src/platform/api.ts`: Wails-биндинги (Desktop) **или** `POST /api/rpc/{method}` на том же origin (Web, `rpc.web.ts`). Требование ADR-0072 §8.2 / ADR-0073 §7 «Desktop управляет и наблюдает **только через защищённые серверные API**» сегодня **не имеет канала доставки**. Это блокирующий вопрос Q1 (раздел 9).
2. **[ФАКТ] Два существующих теста прямо блокируют типичную реализацию Lane F** в `internal/app` (раздел 3.3): `TestDesktopAndSessionViewsAreNotAuthorityForAutonomyControls` запрещает методы/поля `App` с именами, содержащими `killswitch`/`rollout`/`dispatchguard`/`autonomycontrols`; `TestNoLocalAuthorityOrBypassForAutonomyControls` запрещает любые ссылки на `ControlsService`, `KillSwitchStore` и т.п. вне `internal/autonomy` и `internal/pgstore`. Комментарии в тестах предписывают обновлять список «сознательно» отдельным рецензируемым изменением — это пересечение Lane E/F (Q3).
3. **[ФАКТ] Read/config API для Lane F на уровне `App`/RPC отсутствует целиком**: ни Run/Step read, ни Policy/Profile/Binding, ни Trigger Source, Budget, Kill Switch, Rollout. Доменные порты существуют (раздел 2), но не привязаны к `App`, не входят в `allowedMethods` веб-RPC.
4. **[ФАКТ] У Desktop уже есть собственный Phase 5 Run Engine runtime** (`App.runRuntime`, `internal/app/run_runtime.go`), исполняющий локальные Assisted Runs. Негативные тесты «нет worker/daemon» для Lane F должны быть сформулированы как «нет **Autonomous** worker/daemon», иначе они противоречат существующей, легитимной Phase 5 функциональности (R6).
5. **[ФАКТ] Фронтенд не содержит ни одного экрана Plan/Run/Autonomy.** Плана UI для переиспользования «существующих Plan/Run screens» нет: они не существуют. Переиспользуются только общие компоненты и паттерны (раздел 4).
6. Модель отображения Observe-only / Canary / Controlled Expansion в домене уже есть (`autonomy.RolloutStage`), как и стабильные состояния Run/Step (`run.RunState`, `run.StepState`), включая `unknown` и `blocked`. Отдельные состояния «pending reconciliation» и «stale/unavailable» — это **клиентские** состояния, у которых источник на сервере не определён (раздел 4.2).

---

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

### 1.3 RPC/API transport (UI → backend → UI)

Трассировка (прочитана целиком):

```
Vue компонент → callApp(fn, ...args)               frontend/src/platform/api.ts
   ├─ VITE_TARGET=web  → rpc(fn,args) → POST /api/rpc/{method}  (rpc.web.ts; CSRF-заголовок, cookie-сессия, BUILD_HEADER)
   │     → internal/server/http.go → Dispatcher (allowlist methods.go) → app.App.<Method>
   └─ Desktop          → wailsjs/go/main/App.<fn>   → app.App.<Method>  (in-process)
Ошибки: apierr.Envelope (Wails ErrorFormatter, main.go) / RpcError(code) (rpc.web.ts) → normalizeError → ERROR_CODES
```

- [ФАКТ] Типы методов проверяются по `wailsjs/go/main/App.d.ts` (`AppMethod` в `api.ts`).
- [ФАКТ] Веб-allowlist: `internal/server/methods.go` (`allowedMethods`, `deniedMethods`); `TestEveryAppMethodIsClassified` (`internal/server/contract_test.go`) требует классифицировать каждый экспортируемый метод `App`.
- [ФАКТ] В `allowedMethods` из Phase 3–5 есть только `CreatePlanDraft`, `GetPlanDraft`, `UpdatePlanDraft`, `CommitPlanDraft`, `GetPlan`, `AppendPlanApproval`, `GetPlanApprovalState`, `CreateRun`. Методов чтения Run/Step нет.
- [ФАКТ] Отдельный HTTP-вход Lane A: `internal/server/trigger_ingress.go` (`TriggerIngressHandler`) — только приём внешних событий (POST, подписанный envelope), **не** management API. Регистрация роутера — Lane E.
- [ОТСУТСТВУЕТ] Desktop → remote `kubron-server` клиент (поиск `http.Client|http.NewRequest` в `internal/app` без `_test`: не найдено).

### 1.4 Модель авторизации

- [ФАКТ] `App.authz(perm)` — единственная точка проверки в Wails/RPC-методах; каждый экспортируемый метод обязан начинаться с неё (`internal/auth/policy_test.go::TestEveryAppMethodIsGuarded`, `TestMethodPermissionsMatchPolicy`). Исключение — `publicMethods` (`AuthStatus`, `Login`, `SetupAdmin`, `GetCapabilities`).
- [ФАКТ] Desktop: один фиксированный локальный owner `target.LocalOrgID`, пользователь — `a.auth.Current()` (`internal/app/app_run.go::desktopRunAuthorizer`). Desktop SSO (`desktop_sso.go`) — native OIDC-вход **локального** пользователя к IdP, а не подключение к Kubron-серверу.
- [ФАКТ] Web: owner берётся из PostgreSQL-организации `pg.OrgID()` и Plan-строки, не из аргументов RPC (`webRunAuthorizer`, `webRunOwnerScopeMatches`, `createRun`: «Web resolves the owner from the Plan row constrained to the current organization»). Чужой Plan неотличим от отсутствующего (`ErrPlanMismatch`).
- [ФАКТ] Autonomy-мутации: `internal/app/app_autonomy.go::autonomyActor()` строит actor только из серверной сессии (`localUserID`), `Access` сверяет его с той же сессией (`TestAClientCannotSubstituteTheActorOrTheOwnerOfAnAutonomyMutation`).
- [ФАКТ] Autonomy Service собирается при старте (`initAutonomy`), но **ни один экспортируемый метод `App` его не использует**: `autonomyService()` нигде не вызывается вне определения. [ОТСУТСТВУЕТ] RPC для Policy/Profile/Binding.
- [ФАКТ] `ControlsAccess` (`internal/autonomy/controls_service.go`): `AuthorizeKillSwitch(ctx, actor, scope, active)`, `AuthorizeRollout(ctx, actor, scope)`; требования — `ErrForbidden` неотличимо для чужой/неизвестной зоны, `ErrUnavailable` fail-closed; deployment-wide — «отдельное явное решение (контракт D-04)». Реализации для production (кто такой deployment operator) в HEAD **нет** [ОТСУТСТВУЕТ] — её композирует Lane E.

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

### 1.7 Reconnect, refresh, восстановление UI state

- [ФАКТ] Web: `rpc.web.ts` при `403 csrf` заново грузит CSRF и повторяет; ошибка сети → `RpcError('network')`; `events.web.ts` — WebSocket `/api/ws`, `closeEvents`/`connectEvents`/`flushSubscriptions`; `build.ts` — `contract_mismatch` → контролируемая перезагрузка (`RELOAD_GUARD_MS`, `sessionStorage`).
- [ФАКТ] `callApp` при коде `unauthenticated` (кроме `PRE_LOGIN_METHODS`) вызывает `sessionLostHandler`; `useAuth.ts` → `onSessionLost`, причина выхода в `sessionStorage`.
- [ФАКТ] Desktop: `a.auth.RunIdleWatcher(ctx, 10*time.Second)` (автовыход по бездействию, `app.go::startup`); события — Wails `EventsOn` (`platform/events.ts`).
- [ПРЕДПОЛОЖЕНИЕ] `events.web.ts` не читался построчно: поведение при обрыве WebSocket (backoff, повторная подписка) **не подтверждено**.
- [ВЫВОД] Модели «list + refetch при reconnect» для Autonomous Runs нет; её нужно строить поверх `callApp`, т.к. серверных push-событий Run нет (в `platform/events` нет каналов Run/Autonomy — [ОТСУТСТВУЕТ]).

### 1.8 Локальное хранение конфигурации и чувствительных данных

- [ФАКТ] Frontend: `localStorage`/`sessionStorage` используются в `useAppSettings`, `useTheme`, `useSidebarWidth`, `useDetailPanelSize`, `namespaceSelection`, `useUpdates`, `useBugReport`, `useAuth`, `ResourceTable`, `i18n/index`, `build.ts`. Все — UI-настройки/флаги; данных Run/Budget/Switch нет.
- [ФАКТ] Desktop backend: File store в `k8s.GetKubronDir()` (users, clusters, Phase 3 graph `phase3file`, Run `filestore`). Контракт §4.2: File **не** authority для Trigger Inbox, Autonomous Run, Budget, Kill Switch, Rollout.
- [ФАКТ] `trigger.Source` содержит `PublicKey` (не секрет), `Mappings`, `AllowedEvents`, `MaxEventAge`, `RateLimitPerMinute`, `State`, `Revision` (`internal/trigger/types.go`). Секретов (приватный ключ) в структуре нет.
- [ВЫВОД] Правило Lane F «не хранить source secrets/raw payload в UI state» выполняется структурно только если UI-DTO не содержит `PublicKey`-материал сверх необходимого и не содержит payload; это требует явного DTO (Q8).

### 1.9 Фоновые процессы и lifecycle

Все — привязаны к процессу/контексту Desktop, останавливаются при закрытии:

| Процесс | Где | Остановка |
|---|---|---|
| Idle watcher | `app.go::startup` | ctx |
| Run Engine workers (Phase 5, локальные Assisted) | `run_runtime.go`, `startRunRuntime` | `stopRunRuntime` в `shutdown` |
| Bug report retry | `go a.runBugReportRetry(ctx)` | ctx |
| Readiness retention | `main.go` `jobs.Run` | ctx |
| Update check, incidents | `updatecheck_desktop.go`, `incidents_desktop.go` | не изучены [ПРЕДПОЛОЖЕНИЕ] |
| Shutdown | `app.go::shutdown`: `CancelSSOLogin`, `pfMgr.StopAll`, `stopRunRuntime`, release File lock | — |

- [ФАКТ] `TestDesktopRunRuntimeIsProcessOwnedAndHoldsTheDataRootLockWhileRunning`, `TestDesktopAppStartupAndShutdownDriveTheRunEngineWorkers`.
- [ВЫВОД] Daemon, переживающего закрытие окна, в Desktop нет; Lane F не должен его добавлять, и новый процесс Lane F, если бы он появился (polling Run-статусов), должен быть UI-bound (жить только пока открыт view), а не `App`-bound.

### 1.10 Localization

- [ФАКТ] Языки: `en` (источник), `ru`, `cn` (`frontend/src/i18n/locales/registry.ts`, `languages.ts`). Ресурсы: `frontend/src/i18n/locales/<code>/<section>.json` (≈45 секций, `en` — источник).
- [ФАКТ] Проверка полноты: `npm run i18n:check` → `scripts/i18n-check.mjs` (полнота ключей по языкам, совпадение плейсхолдеров, ссылки на несуществующие ключи, `t('текст')`, кириллица вне комментариев, необъявленные `errors.New/fmt.Errorf` в `internal/`/`pkg/` без записи в `backend.json`). Правила: `CONTRIBUTING.md` (10 пунктов), `docs/i18n.md`, ADR-0014. В CI — отдельный шаг.
- [ФАКТ] Ошибки бэкенда: только английский текст, шаблоны в `backend.json` каждого языка, отображение через `errorText(e)`, решения — по `ERROR_CODES`, не по тексту (ADR-0059).
- [ВЫВОД] Каждая новая `errors.New` в Lane F Go-коде потребует три записи в `backend.json` (`en`, `ru`, `cn`). Reason codes (валидируются `autonomy.ValidReasonCode`) следует мапить на ключи i18n, а не показывать как есть.

---

## 2. Desktop/Web API mapping

Легенда владельца: **D** — Lane D (Plan/Run read/config API), **E** — Lane E (Web composition/protected APIs), **A/B/C** — доменные lanes, чьи сервисы существуют. **Lane F не проектирует API**; колонка «Потребность» — запрос владельцу.

Общие факты по колонкам:
- «Существующий Desktop entry point»: для **всех** строк — **отсутствует** (в `App` нет методов).
- «Web/API endpoint»: для **всех** строк — **отсутствует** (в `allowedMethods` нет соответствующих методов; `trigger_ingress.go` — только ingest).
- «Authorization»: существующий механизм указан в строке; production-`ControlsAccess` отсутствует.

### 2.1 Configuration

| Операция | Существующий доменный порт (не API) | Authorization (существует) | Владелец API | Недостающие данные/решения | UI states | Тесты |
|---|---|---|---|---|---|---|
| **Autonomous Policy/Profile/Binding** list/create/update/deactivate | `autonomy.Service` (`ListPolicies/Profiles/Bindings`, `Create/Update/Deactivate*` с `expected` revision CAS), собирается `initAutonomy`; `store.NewAutonomyService` | `autonomyActor()` из сессии + `autonomy.Access` (owner-scope); Critical Audit в сервисе (ADR-0056/0057/0058) | **E** (подключение защищённого API; сервис готов) | Формат RPC/DTO; owner-scope (Org vs Team) для Web; нужен ли отдельный permission | loading, empty, loaded, saving, saved, conflict (revision), forbidden, unavailable, unknown | authz на каждую mutation; tenant isolation; client не задаёт actor/owner (`TestAClientCannotSubstitute…` — образец) |
| **Trigger Source configuration** | `trigger.RegistryManager.Put` (authorizer → Critical Audit intent → CAS repo → outcome); `pgstore.TriggerBackend`; `Source.State` | `SourceMutationAuthorizer.AuthorizeTriggerSourceMutation(actor, org, sourceID)`; actor только `identity.ActorUser` | **E** (composition) + **A** (shape) | Read/list API источников отсутствует как порт [ОТСУТСТВУЕТ]; как UI получает `PublicKey`/mappings без raw payload; кто создаёт `mutationID/auditEventID` (сейчас параметры `Put`) — **не клиент** | + «source disabled/revoked», «audit outcome unknown → source unusable» (комментарий `Put`) | authz; Unknown outcome ≠ success; нет секретов в DTO |
| **Budget settings** | `autonomy.BudgetRule` (`budget.go`), `pgstore.BudgetRepositories`, `guardrails.BudgetRepository` (reservation/settlement) | Rules живут в Profile (`autonomy.Profile`) [ПРЕДПОЛОЖЕНИЕ — проверить, что `BudgetRule` — часть `Profile`] | **B** (shape) → **E** (API); в D0/D — заморозка | Где authoritative конфигурация Budget (в Profile revision или отдельная сущность) — не подтверждено; read-модель usage/limits | как Policy; плюс per-dimension | authz; validation `BudgetRule.Validate` |
| **Time Window settings** | `autonomy.TimeWindow` + IANA tz (`timewindow.go`, `tzdata`) | как Policy/Profile | **B**/**E** | Контракт §2.2 п.9 фиксировал отсутствие tz в старом типе; актуальный тип в HEAD не сверен с UI-потребностью | как Policy | DST/tz — домен B, у F только отображение |
| **Kill Switch state** (read + set) | `autonomy.ControlsService.SetKillSwitch`, `KillSwitchStore.Read/History`; `pgstore.AutonomyControls()` (+ `proposals/lane_c_autonomy_controls.proposal.*.sql`, миграция **не активна**) | `ControlsAccess.AuthorizeKillSwitch`; actor `ActorUser` из сессии; DeploymentID из конфигурации композиции | **E** (+ D для dispatch) | `ControlsAccess` для deployment operators — [ОТСУТСТВУЕТ]; что видит Org-пользователь (только «effective denied»?) — не определено; активная миграция — [ОТСУТСТВУЕТ] | active, inactive, effective-denied, unknown (`ErrOutcomeUnknown`), pending reconciliation, forbidden, unavailable | deployment-only visibility; Unknown disable ≠ success |
| **Rollout state** (read + set) | `ControlsService.SetRollout`, `RolloutStore.Read/History`, `RolloutConfig` (`observe_only`/`canary`/`controlled_expansion`, `Actions`, `Targets`, `Basis`, `Stop`) | `ControlsAccess.AuthorizeRollout` | **E** | как Kill Switch; Canary exact Targets (TargetRef 8 полей) — как UI получает/выбирает targets без cross-tenant leak | три стадии + stop criteria + stale | authz; Canary targets только своего tenant |

### 2.2 Observation

| Операция | Существующий порт | Authorization | Владелец | Недостающее | UI states | Тесты |
|---|---|---|---|---|---|---|
| **Autonomous Run list** | `run.RunRepository.ListRuns(owner, RunFilter{States, PlanID, CreatedAfter/Before}, PageCursor, limit)`; pgstore `run.go:195` | owner из контекста; Web — `webRunOwnerScopeMatches` | **D** (API) → **E** | Фильтр по Autonomous provenance (`RunFilter` его не имеет) [ОТСУТСТВУЕТ]; Run read RPC [ОТСУТСТВУЕТ] | loading, empty, loaded, paged, stale, unavailable | tenant isolation list/search/error; cursor не раскрывает чужое |
| **Run detail / Step details** | `GetRun`, `GetStep`, `GetAttempt`, `ListSteps` | owner-scope | **D** | Read DTO, исключающий Action inputs/credentials | + Step states (`pending…unknown`, `blocked`) | как выше; ErrNotFound == forbidden для чужого |
| **Trigger provenance** | `plan.Provenance` сейчас: `Initiator, TriggerKind, TriggerRef, CreatedAt` (контракт §2.2 п.10); версионированная Autonomous provenance — Lane D, **не в HEAD** [ОТСУТСТВУЕТ] | tenant | **D** | Полная provenance (Source ID/type, SourceRevision, mapping digest, receipt, PayloadDigest) | показывать только digests/ID, не payload | не отдаёт raw payload |
| **Policy decision / revision** | Plan Autonomous provenance (D) | tenant | **D** | Per-Action decision и revisions в read-DTO | blocked/denied с reason code | — |
| **Budget reservation/settlement (+HeldUnknown)** | `guardrails.Reservation`, `ReservationState`, `SettlementKind`; `pgstore/budget.go` (HeldUnknown упоминается) | tenant | **D** (handoff) / **B** | Read-порт «reservation для Run/Step» для UI [ОТСУТСТВУЕТ]; точные имена состояний не сверены | held_unknown отдельно от failed | HeldUnknown/reconciliation после reconnect |
| **Time Window result** | `guardrails.WindowEvaluation` (`types.go:411`) | tenant | **D** | Привязка результата к Run/Step в read-DTO | allowed/denied/unknown | — |
| **Effective Kill Switch/Rollout status** | `ControlsReader.Observe` → `ControlsSnapshot`/`ControlsProof` (dispatch-time) | tenant + deployment | **E** | Безопасная «effective-denied» проекция для Org-пользователя без раскрытия scope — не определена [ОТСУТСТВУЕТ] | effective-denied, unknown, unavailable | cross-tenant leak, Global scope visibility |
| **Reason codes** | `autonomy.ValidReasonCode`; domain sentinel-ошибки (`ErrKillSwitchActive`, `ErrRolloutDenied`, `ErrControlsUnproven`) | — | **D/E** | Закрытый реестр reason codes → i18n ключи | — | i18n completeness |
| **Unknown/reconciliation state** | `run.RunUnknown`/`run.StepUnknown`, `audit.ErrOutcomeUnknown`, `ReconcileKillSwitchDisable` | tenant | **D/E** | Явный read-признак «pending reconciliation» (отличие от `unknown`) [ОТСУТСТВУЕТ] | unknown, pending reconciliation | restart/reconnect |
| **Verification/audit status** | `audit.CriticalRecorder`, `CriticalIntentReader`; Step `verification_pending` | tenant (audit по org) | **D/E** | Read-порт audit-статуса для UI [ОТСУТСТВУЕТ] (существует только `ExportAuditLog`/`GetAuditLog` для обычного аудита) | pending, verified, failed, unknown | видимость в пределах разрешённой |

---

## 3. Security boundary analysis

### 3.1 Tenant isolation

| Требование | Существующий механизм | Класс | Чего не хватает |
|---|---|---|---|
| Tenant ID — только из server auth context | Web: `pg.OrgID()` + owner из Plan-строки (`createRun`); Desktop: `LocalOrgID`; `autonomyActor()` из сессии | [ФАКТ] для Plan/Run create и Autonomy Service | Для Run read / Controls / Trigger Source — API нет |
| Клиент не выбирает чужую Organization | `CreateRun` не принимает owner; `TestAClientCannotSubstitute…` | [ФАКТ] | Повторить для каждого нового метода (контракт §3.11) |
| List/detail/search/error не раскрывают cross-tenant metadata | `ErrPlanMismatch` для чужого/отсутствующего Plan (`createRun`); `ControlsAccess` требует неразличимый `ErrForbidden` | [ФАКТ] для CreateRun; [ВЫВОД] для остального | Нужны тесты на `ListRuns` cursor, фильтры, ошибки |
| Локальный cache не источник истины | UI-хранилище только настройки (1.8) | [ВЫВОД] | Правило нужно закрепить тестом на отсутствие persisted Run/Switch state во `frontend` storage |

### 3.2 Deployment authorization

- [ФАКТ] `ControlsService` проверяет `scope.DeploymentID == s.d.DeploymentID` (иначе `ErrForbidden`), берёт `DeploymentAuditOrganizationID` из `ControlsDeps` (конфигурация композиции), при пустом значении Global/server-Action мутации запрещены.
- [ФАКТ] Клиентских полей DeploymentID/AuditOrg в `ControlsService` API нет, но **`KillSwitchScope.DeploymentID` — поле входного аргумента** `SetKillSwitch(…, scope, …)`. Значит API-слой, который будет собирать `scope` из RPC, обязан подставлять `DeploymentID` с сервера, а не принимать от клиента (иначе клиент всегда получит `ErrForbidden`, но сигнатура допускает передачу). [ВЫВОД]
- [ОТСУТСТВУЕТ] Реализация `ControlsAccess` (кто «deployment operator», какое отдельное серверное permission). Новое permission в `auth` — решение архитектора (Q5); `auth.KnownPermission` и `permIdent`-таблицы проверяются тестами (`TestPermIdentTableCoversAllPermissions`).
- [ОТСУТСТВУЕТ] `DispatchAuditTrust` как тип в HEAD не найден поиском среди прочитанных файлов; упоминается в Lane D/E prompts. [ПРЕДПОЛОЖЕНИЕ] появится в D0/D. Lane F его не касается — требование: ни один F-DTO не содержит такого поля.

### 3.3 Существующие guard-тесты, которые Lane F затрагивает

| Тест | Что запрещает | Следствие |
|---|---|---|
| `internal/app/app_autonomy_test.go::TestDesktopAndSessionViewsAreNotAuthorityForAutonomyControls` | любой метод/поле `*App` с подстрокой `killswitch`, `rollout`, `dispatchguard`, `autonomycontrols` (регистр не учитывается) | Метод `App.GetKillSwitchState`/`App.SetRolloutStage` и т.п. не соберётся. Нужны либо нейтральные имена, либо осознанное изменение теста архитектором (Q3) |
| `…::TestNoLocalAuthorityOrBypassForAutonomyControls` | AST-ссылки на `KillSwitchStore`, `RolloutStore`, `ControlsService`, `NewControlsService`, `ControlsReader`, `AutonomyControls`, `KillSwitchRepository`, `RolloutRepository`, `GuardDispatchTx`, `NewDispatchGuard`, `DispatchGuard`, `KillSwitchCommand`, `RolloutCommand` вне `internal/autonomy/` и `internal/pgstore/` | Подключение `ControlsService` в `internal/app`/`cmd/kubron-server` (Lane E) тоже её ломает; список обновляет «отдельное рецензируемое изменение» |
| `internal/auth/policy_test.go::TestEveryAppMethodIsGuarded`, `TestMethodPermissionsMatchPolicy`, `TestExactPermissionTableHasNoStaleEntries` | каждый экспортируемый метод `App` начинается с `authz`; таблица прав точна | Новые методы обязаны попасть в таблицы |
| `internal/server/contract_test.go::TestEveryAppMethodIsClassified` | каждый метод — в `allowedMethods` или `deniedMethods` | Определяет, какие методы доступны Web |
| `…::TestBoundAppMethodsDoNotExposeTimeTime` (`app_autonomy_test.go:190`; тело не читалось, назначение выведено из имени [ПРЕДПОЛОЖЕНИЕ]) | `time.Time` в сигнатурах привязанных методов | DTO должны использовать строки/числа (RFC3339) |
| `TestAutonomyWiringHasNoKubernetesWriteOrExecutionPath` | отсутствие write/exec пути в autonomy wiring | сохраняется |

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

## 5. Lifecycle и reconnect

Оценка применима только если Lane F UI получает данные по серверному каналу (Q1). Для текущего in-process Desktop сценарии «Web Runtime продолжает» неприменимы по построению (серверной части нет).

| # | Сценарий | Существующий механизм | Класс | Что понадобится |
|---|---|---|---|---|
| 1 | Desktop закрыт, Web Runtime продолжает Run | Run принадлежит серверу и leases/fencing (Lane E prompt «Desktop boundary»); у Desktop нет Autonomous worker | [ФАКТ] в промптах; [ОТСУТСТВУЕТ] в коде (Lane E не готов) | Интеграционный тест Lane E/G; у F — тест отсутствия `Stop` Autonomous Run при `shutdown` |
| 2 | Desktop перезапущен | `startup` заново собирает сервисы; UI storage без Run-данных | [ВЫВОД] | Загрузка всех экранов с сервера при монтировании |
| 3 | Потеряна связь с сервером | Web: `RpcError('network')`, WebSocket `events.web.ts` | [ФАКТ] транспорт; [ПРЕДПОЛОЖЕНИЕ] поведение сокета | Состояние «unavailable/stale», кнопки мутаций disabled, ручной/автоматический refetch |
| 4 | Сервер перезапущен | Web: `contract_mismatch` перезагрузка, `403 csrf` ретрай, сессии в БД (`docs/ha-sessions.md`) | [ФАКТ] | Refetch; Unknown не превращать в success |
| 5 | Пользователь потерял роль/доступ | Каждый вызов повторно авторизуется (`authz`); `unauthenticated` → `sessionLostHandler` | [ФАКТ] | UI обрабатывает `forbidden` как «нет доступа» без раскрытия, очищает in-memory данные |
| 6 | Tenant context изменился | Desktop — один `LocalOrgID`; Web — org сессии | [ВЫВОД] | При смене сессии сбрасывать in-memory state (образец: `onSessionLost`) |
| 7 | Mutation → неизвестный результат | Сервер: readback по EventID; `ErrOutcomeUnknown` | [ФАКТ] сервер; [ОТСУТСТВУЕТ] клиентская обработка | Состояние «pending reconciliation», запрет повторной отправки с новым ключом (контракт §3.11), refetch по тому же ключу |
| 8 | Локальный cache устарел | UI cache отсутствует (нет Run-данных) | [ВЫВОД] | Любой in-memory cache — только как view-cache с TTL, не authority |

Daemon/worker/Desktop-local execution **не добавляются** — ни в одном сценарии они не нужны.

---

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

## 7. Недостающие API и владельцы

Все — [ОТСУТСТВУЕТ]. Lane F их не создаёт.

| # | Потребность | Владелец |
|---|---|---|
| API-1 | Read API Run list/detail/Step/Attempt (с проекцией без секретов, tenant-scoped, pagination, filter «Autonomous») | D (shape) → E (composition) |
| API-2 | Read API Autonomous Plan provenance + Policy decision/revisions | D |
| API-3 | Read API Budget reservation/settlement (+HeldUnknown) и usage/limits | D/B → E |
| API-4 | Read результата Time Window по Run/Step | D/B |
| API-5 | Config API Policy/Profile/Binding (Autonomy Service готов) | E |
| API-6 | Config+read API Trigger Source (list/read отсутствует как порт) | A → E |
| API-7 | Config+read API Budget и Time Window settings | B → E |
| API-8 | Config+read Kill Switch/Rollout через `ControlsService` + production `ControlsAccess` + безопасная effective-denied проекция | C → E |
| API-9 | Единый признак «pending reconciliation» и verification/audit status в read-DTO | D/E |
| API-10 | Закрытый реестр reason codes и код ошибки «unknown outcome» в `apierr`/`ERROR_CODES` | D/E + владелец `apierr` |
| API-11 | **Серверный канал для Desktop** (Q1) | Архитектор → E |
| API-12 | Активная миграция для autonomy controls/trigger (сейчас только `proposals/` и `migration-proposals/`) | E (единственный migration integrator) |
| API-13 | Обновление guard-тестов `app_autonomy_test.go` (раздел 3.3) | Архитектор/E (отдельное ревью) |

---

## 8. Архитектурные риски

| ID | Риск | Класс |
|---|---|---|
| R1 | Отсутствие серверного канала Desktop → Lane F невыполним в формулировке промпта; любое «временное» решение (локальный File-адаптер Policy/Kill Switch) нарушает ADR-0073 §7 | [ФАКТ]/[ВЫВОД] |
| R2 | Guard-тесты блокируют/зависят от Lane F/E (раздел 3.3); обход переименованием методов выхолащивает смысл теста | [ФАКТ] |
| R3 | `KillSwitchScope.DeploymentID` — входное поле сервиса; API-слой может случайно принять его от клиента | [ВЫВОД] |
| R4 | `ControlsAccess` для deployment operators не определён; неверная реализация раскроет Global state Org-пользователю | [ФАКТ] (отсутствует) |
| R5 | Cross-tenant утечка через `RunFilter`/cursor/ошибки/`ErrNotFound` vs `ErrForbidden` | [ВЫВОД] |
| R6 | Путаница Phase 5 Desktop-worker и «нет worker» тестов Lane F | [ФАКТ] |
| R7 | UI может показать success до подтверждения (optimistic update) — нужен явный запрет и тест | [ВЫВОД] |
| R8 | Unknown ≠ pending reconciliation: нет единого серверного признака, два разных UI-толкования | [ОТСУТСТВУЕТ] |
| R9 | `time.Time` в привязанных методах запрещён тестом → DTO-конвертации; риск ошибок часовых поясов | [ФАКТ] |
| R10 | Миграции autonomy controls/trigger не активны: Lane F нельзя проверять end-to-end до интеграции Lane E | [ФАКТ] |
| R11 | D0/D не в `refactor`: контракты read/config API могут измениться (граф зависимостей, контракт §5.1) | [ФАКТ] из промптов |
| R12 | Локализация: reason codes без ключей, `backend.json` для новых `errors.New` в трёх языках | [ВЫВОД] |
| R13 | `events.web.ts` не проверен; рефреш «по событиям» может не работать после реконнекта | [ПРЕДПОЛОЖЕНИЕ] |

---

## 9. Вопросы к архитектору

| ID | Вопрос | Блокирует |
|---|---|---|
| Q1 | **Как Desktop получает серверные API?** Варианты (не выбираются здесь): (a) режим «подключиться к серверу» в Desktop с собственным transport/auth; (b) Lane F-UI поставляется только в Web SPA, Desktop parity откладывается; (c) Desktop встраивает/открывает Web UI сервера. До ответа ADR-0072/0073 «через защищённые серверные API» не реализуемо. | Всё Lane F |
| Q2 | Что значит «Desktop/Web parity» при Q1(b)/(c): тест-приёмка Lane G проверяет Desktop-UI или только отсутствие локальной authority? | G, F |
| Q3 | Кто и как обновляет guard-тесты `app_autonomy_test.go` (имена методов, список разрешённых пакетов)? Допускаются ли нейтральные имена (`ControlsView`)? | E, F |
| Q4 | Где живёт DTO/RPC-слой Lane F: `internal/app` (методы `App`, ломающие guard-тесты) или отдельный пакет/handler (как `trigger_ingress.go`)? Это влияет на `TestEveryAppMethodIsGuarded`. | E, F |
| Q5 | Какое серверное permission даёт «deployment operator» и есть ли отдельная роль в `internal/auth`? | C, E |
| Q6 | Нужен ли в `apierr`/`ERROR_CODES` код `unknown_outcome` и как отличать «unknown» от «pending reconciliation»? | D, E, F |
| Q7 | Что видит Org-пользователь: только «effective denied», или дополнительно scope собственного org? Какой reason-code набор безопасен? | C, E |
| Q8 | Нужен ли в Trigger Source UI вывод `PublicKey`/Mappings, или только метаданные? Кто генерирует `mutationID/auditEventID`? | A, E |
| Q9 | Где authoritative Budget-конфигурация (в Profile revision или отдельная сущность)? | B, D |
| Q10 | Политика обновления данных: polling vs WebSocket (серверных событий Run нет) — допускается ли UI-bound polling? | E, F |
| Q11 | Входит ли в Lane F UI для Approvals Autonomous Runs (Phase 5 `AppendPlanApproval`)? Сейчас в промпте нет. | F |

---

## 10. Рекомендуемая последовательность после D/E

0. **Решение по Q1–Q4** (до любого кода).
1. Зафиксировать SHA D0/D/E и сверить сигнатуры (по образцу preflight в Lane E prompt), перечитать этот документ на предмет устаревания (R11).
2. Прочитать read/config API D/E; закрыть API-1…API-10 запросами владельцам, не обходя.
3. Каркас: DTO + типы frontend + i18n-ключи `en/ru/cn` + `ERROR_CODES` (без UI).
4. **Read-only наблюдение** (Run list/detail/Step, состояния 4.2) — безопаснее конфигурации, проверяет tenant isolation и reconnect.
5. Observation: provenance, Budget/HeldUnknown, Time Window, effective Kill Switch/Rollout, reason codes.
6. Configuration mutations по возрастанию риска: Policy/Profile → Trigger Source → Budget/Time Window → Rollout → Kill Switch (deployment-only последним).
7. Негативные/архитектурные тесты (AST-ловушки Desktop-local execution, DTO без секретов) — вместе с каждым шагом, не в конце.
8. `npm run lint`, `npm test`, `npm run i18n:check`, `go vet`, `go test -race ./internal/...`, e2e; затем Lane G.

## 11. Файлы, которые потребуется менять при реализации Lane F

**[ПРЕДПОЛОЖЕНИЕ]** — окончательный список зависит от ответов Q1–Q4.

Новые (Lane F ownership, контракт §5):
- `internal/app/app_autonomy_*.go` (или отдельный пакет/handler — Q4), тесты рядом;
- `frontend/src/components/autonomy/**`, `frontend/src/components/views/Autonomy*View.vue`;
- `frontend/src/types/autonomy.ts` (или аналог), composables в `frontend/src/composables/`;
- `frontend/src/i18n/locales/{en,ru,cn}/autonomy.json`, дополнения `backend.json`;
- `frontend/e2e/autonomy.spec.ts`.

Существующие (shared-integration, через владельца):
- `frontend/src/components/Sidebar.vue`, `ActiveView.vue`, i18n-индексы (Lane F integration owner);
- `internal/server/methods.go` (allowlist; согласовать с E);
- `internal/auth/*` (таблицы permissions, если появятся новые — C/E);
- `internal/app/app_autonomy_test.go` (guard-тесты — Q3, архитектор);
- `frontend/src/platform/apiError.ts` и `internal/apierr` (Q6);
- `wailsjs` биндинги (генерируются).

**Не менять:** `internal/plan`, `internal/run/**`, `internal/pgstore/**` (кроме E-миграций), Web Runtime, `cmd/kubron-server/main.go`, Run Engine, production allowlist.

---

## Приложение: что осталось непроверенным

- Состояние PR #393 / Lane D0 и ветки A/B/C за пределами HEAD.
- Построчное содержимое `events.web.ts`, `Sidebar.vue`, `useResourceList`, `internal/tenant`, `internal/apierr` (`ERROR_CODES`).
- Точная форма `autonomy.Profile` / `BudgetRule` в роли конфигурации Budget.
- Прогон каких-либо тестов (Go/Node не запускались).
