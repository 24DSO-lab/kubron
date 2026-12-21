# Phase 6 — Prompt 6: Lane E — Web Runtime Composition & HA

## Цель и зависимости

Подключить уже реализованные Phase 6 lanes к server-side Web Runtime. Lane D (PR #404) слита в `refactor`; задача Lane E — интегрировать фактические merged contracts, а не повторно проектировать или реализовывать D. Обеспечить безопасную работу нескольких экземпляров сервера, workers и рестартов.

Основа: ADR-0072/0073, ADR-0046/0047 и принятый `01-implementation-contract.md` §4–§5, §9–§15.

Lane E owns Web composition, server startup, Web API/authorization composition, inbox processor scheduling/supervision and HA/recovery integration. Не реализовывать повторно Plan/Run Engine (D), source registry/inbox semantics (A), Budget/Kill Switch repositories (B/C) или Desktop UI (F).

## Preflight

До реализации:

1. Начать с актуального `refactor` после merge Lane D PR #404. SHA `00564f218e77cf7c7a0e714e3ae16fdddae00935` — исходная точка предыдущей проверки; если ветка продвинулась, использовать её новый HEAD и зафиксировать его в отчёте.
2. Проверить merged implementation A–D непосредственно в коде. Не считать readiness-документы, старые prompts или прежние audit SHAs источником актуальных API-контрактов.
3. Снять точные package paths, constructors, интерфейсы, request/result types, transaction ownership и error semantics для Trigger Inbox, Autonomous Plan/Run services, BudgetRepository, ControlsService/DispatchGuard, SecurityGate, atomic dispatch boundary и RunRuntime. Сверить их с тестами Lane D, включая provenance/replay, fencing epoch, Unknown, Budget settlement и recovery после рестарта.
4. Проверить существующую композицию `pgstore.Store`, `internal/jobs`, leader-lock pattern и RunRuntime. Все PostgreSQL repositories получают тот же Store/pool; не открывать второй pool.
5. Проверить существующий server-owned источник `DeploymentID` и `DeploymentAuditOrganizationID` и точный путь передачи `DispatchAuditTrust`. Не вводить новый config owner без необходимости. Эти значения — server-owned configuration, не API/request/trigger inputs.
6. Проверить, что Global и server-owned Action Kill Switch mutations используют доверенный `DeploymentAuditOrganizationID`, а dispatch boundary получает соответствующий `DispatchAuditTrust`. Отсутствующая/невалидная конфигурация должна блокировать соответствующие операции, а не выбирать Organization оператора.
7. Инвентаризировать фактические active migrations и все оставшиеся proposal SQL после merge D. Lane E integrator единолично назначает непрерывные migration versions после полного обзора; не использовать номера, выбранные lane параллельно.

## Реализовать

### 1. Server composition

- Подключить уже слитые A–D сервисы через существующий composition root, используя фактические merged constructors и интерфейсы. Не создавать временные адаптеры, дублирующие domain/application logic Lane D.
- Подключить source registry/inbox, Autonomous Plan/Run application service, Budget repository, ControlsService/DispatchGuard и существующий RunRuntime.
- Передавать единый server-owned deployment identity и доверенную audit Organization из конфигурации.
- Для PostgreSQL использовать один существующий `pgstore.Store`/pgxpool.Pool и транзакционные repositories.
- Не создавать второй worker supervisor для исполнения Run; использовать существующий RunRuntime и утверждённый `internal/jobs` leader-lock pattern для inbox processing.
- Не превращать HTTP request lifecycle в lifetime owner Run.

### 2. Trusted trigger inbox processing

- Организовать durable inbox claiming/processing с leases и fencing.
- Worker обрабатывает только проверенный receipt из Lane A; повторно проверяет source status/revision и актуальные факты согласно D.
- Durable idempotency: один receipt не создаёт более одного Plan/Run; повтор после lost response разрешается чтением того же receipt/key.
- Обрабатывать revoked/disabled Source, digest conflict, stale event, lease takeover и worker crash.
- Не читать/логировать raw payload или секреты; логировать только безопасные IDs/digests/reason codes и audit references.
- Не делать прямой dispatch из inbox worker: только вызов frozen Lane D application service.

### 3. Protected server APIs and control composition

- Подключить защищённые server APIs для разрешённых операций конфигурации/наблюдения, используя существующую tenant authorization model.
- Подключить ControlsAccess к ControlsService; deployment-wide Global scope и server-owned Action требуют отдельной доверенной authorization policy и server-side `DeploymentAuditOrganizationID`.
- Подключить Critical Audit recorder/reconciliation path для unknown Kill Switch disable. Пока outcome не подтверждён, dispatch должен оставаться запрещённым.
- Подключить `DispatchGuard` для SecurityGate preflight и передать транзакционный Lane C guard/DispatchAuditTrust в composition path, используемый Lane D dispatch boundary. Preflight не заменяет `GuardDispatchTx`.
- Не раскрывать repository/store напрямую через RPC и не давать клиенту задавать DeploymentID, audit Organization, scope владельца или trust context.
- Global Kill Switch visibility ограничена deployment operators; Organization users получают только безопасное effective-denied состояние, если нет отдельного разрешения.
- Все mutation operations имеют Critical Audit intent/outcome и tenant/deployment authorization; unknown audit result — fail closed.

### 4. Native Desktop authentication and protected API (ADR-0075)

Q1 принят: Option A — native Desktop HTTP(S) client with OIDC Authorization Code + PKCE and a Kubron Server API audience. Lane E owns the server half; do not reopen the transport choice or substitute browser cookies/Wails bindings.

- Audit ADR-0059 and the current OIDC/auth/session implementation first. Distinguish the existing local Desktop sign-in from authentication to a remote Kubron Server. Reuse existing OIDC/authentication primitives where valid; do not assume the local Desktop identity or local session is a remote server principal.
- Define and implement the actual protected API Bearer-token validation path for the configured Kubron API audience. Validate exact issuer and audience, signature via current JWKS (or configured introspection where required), expiry, scopes/claims and applicable revocation/session state. Fail closed on unavailable/unknown validation, wrong issuer/audience, expired/revoked token or unsupported token format.
- Resolve the authenticated principal through the existing identity model using stable issuer + subject semantics. Do not auto-link accounts by email/name. Derive roles, organization/team membership, deployment scope and operator status from server-owned records and the existing authorization evaluator.
- Preserve browser cookie/CSRF authentication for Web UI. Native Bearer authentication is an additional transport entry to the same server authorization model, not a second permission model, parallel user store or alternate tenant resolver.
- Establish explicit API audience/client registration/configuration requirements and document the provider claims/scopes needed by the native public client. Never ship a client secret in Desktop. Do not accept ID tokens as API access tokens.
- Define expiry, refresh/re-auth and revocation behavior compatible with the configured IdP. Do not invent a custom refresh protocol or claim immediate revocation if the provider/server cannot guarantee it. If revocation cannot be checked online, enforce short-lived access tokens and the existing server session/revocation policy; unavailable required checks deny.
- Expose only actual protected API routes/DTOs with stable error and idempotency semantics. Mutation readback must use the original command/idempotency key. Timeout after possible mutation send remains Unknown; do not return optimistic success.
- Keep server-owned authorization and Critical Audit on every mutation. No client-supplied tenant/deployment/operator/trust fields become authority.
- Add tests for wrong issuer/audience, signature/JWKS rotation or introspection failure, expiry/revocation, missing/invalid principal mapping, tenant isolation, unauthorized deployment-wide controls, bearer-vs-cookie route behavior and Unknown/idempotency readback.
- Do not implement Desktop client/vault/UI here; that is Lane F. Coordinate exact issuer/audience/claim/API contracts with F through ADR-0075 and the merged implementation, not ad-hoc assumptions.

### 4. Web HA, supervision и recovery

- Web Runtime владеет Autonomous Runs независимо от браузера/Desktop.
- Использовать существующие durable leases/fencing и job leader lock. Несколько replicas не должны одновременно владеть одной inbox claim/processing epoch.
- При рестарте, потере PostgreSQL, потерянном HTTP response или ambiguous commit делать durable readback по исходным стабильным ключам.
- Не трактовать Unknown как success или обычный failure.
- Stale worker не может обновить receipt/Run/Step после потери fencing.
- После recovery вызывать текущий Lane D SecurityGate; не доверять сохранённому положительному решению.
- Не создавать вторую очередь/framework, если текущие repositories/jobs удовлетворяют контракту.
- Не повторять внешний Action blind retry; это ответственность Run Engine/reconciliation.

### 5. Observability

- Structured logs без секретов, raw payload, tokens и чувствительных Action inputs.
- Correlation: Trigger receipt → Plan → Run → Step → Attempt → Audit reference.
- Метрики: accepted/rejected/duplicate/conflict receipts, processing age, lease takeover, worker failures, Run handoff, Unknown/reconciliation backlog, budget held_unknown, controls denied/unavailable.
- Безопасные reason codes; не раскрывать cross-tenant source/target details.
- Наблюдаемость не должна становиться источником авторизации или enforcement.

## Desktop boundary

- Web Runtime не зависит от открытого Desktop, локального kubeconfig или интерактивной Desktop identity.
- Server-owned Run продолжает работу при закрытом Desktop, потере UI и рестарте Web worker.
- Никаких Desktop-local triggers, worker или daemon.
- File store не является authority для Trigger Inbox, Autonomous Run, server Budget, Kill Switch или Rollout.

## Тесты

PostgreSQL integration tests с независимыми соединениями и несколькими app/worker instances:

- concurrent inbox claim/duplicate delivery — одна processing epoch и один receipt;
- same key/same digest replay и same key/different digest conflict;
- multiple Web replicas и leader-lock takeover;
- worker crash/restart в каждом durable processing stage;
- lost HTTP response/ambiguous commit/readback;
- revoked Source до Plan Commit и перед dispatch;
- stale fencing не позволяет старому worker обновить состояние;
- composition использует один pgstore Store/pool;
- Global/Organization/Cluster/Action Kill Switch и trusted DeploymentAuditOrganizationID;
- unknown Global disable outcome остаётся deny до reconciliation;
- DispatchAuditTrust приходит только из server configuration;
- Budget HeldUnknown и settlement после recovery;
- Kill Switch activation во время multi-Step Run блокирует следующие boundaries;
- Desktop закрыт/отключён, server-owned Run продолжает работу;
- отсутствует прямой Trigger → Runner/Action path.

## Запрещено

- Второй PostgreSQL pool, Run worker supervisor, очередь или execution framework.
- Desktop daemon/worker/local Autonomous execution.
- In-memory authoritative state или browser-session ownership.
- Bypass Lane D SecurityGate/GuardDispatchTx.
- Изменение Phase 5 manual CreateRun semantics.
- Production Action allowlist changes; allowlist остаётся пустой.
- Самостоятельное изменение A–D domain contracts без владельца и integration owner.

## Результат и sign-off

PR в `refactor` с Web composition, protected APIs, HA/recovery tests и описанием deployment configuration. До Ready for review — независимая проверка API/security boundaries.

Каждый автор подписывает собственные коммиты в соответствии с действующей DCO-политикой репозитория. Не подменять автора, не добавлять чужой sign-off и не переписывать историю ради подписи. DCO-проверки и существующие корректные подписи оставить без изменений.

Итоговый отчёт: HEAD SHA; frozen API D; используемые Store/Pool/Locker; trust config path; migration allocation и rationale; тесты/CI; recovery доказательства; sign-off; оставшиеся ограничения.


## D0 / atomic dispatch integration gate

Lane D0 и Lane D уже слиты в `refactor`. Этот gate теперь является обязательной проверкой фактического состояния merged implementation, а не ожиданием будущего merge/freeze. До production Web composition для Autonomous execution Lane E должна записать точные SHAs A–D и подтвердить по коду и тестам:
- A processing snapshot exposes durable SourceRevision + mapping digest/revision, receipt fencing and source principal;
- B exposes caller-transaction Budget operations with dimension-specific Consumed/HeldUnknown semantics;
- C exposes `GuardDispatchTx` and lock-only rollout outcome lock API;
- D uses one repository-owned PostgreSQL transaction for controls guard, revision validation, Budget transition, Run/Step/Attempt CAS and dispatch receipt;
- D's replay result cannot invoke Runner; ambiguous commit follows Unknown/reconciliation; settlement/recovery после definitive и Unknown outcomes сохраняет Budget capacity до достаточного evidence;
- StopCriteria outcome writers serialize with dispatch on the same rollout lock without calling full GuardDispatchTx.

E must inject the same `pgstore.Store`/pool into Trigger, Budget, Controls, Plan, Run, Critical Audit and revision-fence repositories. Do not construct a second pool, independent coordinator or alternate transaction boundary. Do not let HTTP handler or inbox worker own the dispatch transaction.

### Migration integration

Migration integration начинается с повторной инвентаризации `internal/pgstore/migrations` и всех proposal directories на актуальном HEAD. На проверенной исходной точке active chain заканчивается `0034` (D0 migrations `0032` G-1, `0033` G-2 и `0034` immutable Rollout Binding); Trigger Ingress `0035` и Budget ledger находились в proposal-only locations. Это baseline, а не гарантия текущего состояния: перепроверь после merge D и не предполагай, что proposals не менялись. E is the sole migration integrator:
1. inventory all proposal files from A/B/C/D and existing active migrations;
2. inspect dependencies, schema collisions, indexes, constraints and up/down behavior;
3. assign one contiguous final sequence after the actual current active migration; do not hardcode `0035` until the active chain is re-read. Preserve dependency-aware rollback order and keep `0032–0034` unchanged; assess whether each activated immutable/evidence table needs a G-2-style TRUNCATE guard;
4. move only reviewed proposals into active migrations;
5. add upgrade-from-current, fresh-install, rollback/forward and multi-replica tests;
6. publish the final migration map and exact source PR/SHAs.

Do not infer a final version from provisional filenames and do not activate a proposal merely because its lane is merged. No migration may be independently renumbered by A/B/C/D. Do not rewrite or renumber already-active migrations `0032–0034`; if current HEAD contains additional active migrations, continue strictly after the actual latest version.

### Runtime recovery and ownership

Inbox processing remains durable and lease/fencing-based across Web replicas. Run execution is server-owned and independent of request lifetime/Desktop lifecycle. A replayed dispatch receipt is observational only; it is not permission to call Runner. Unknown/ambiguous outcomes remain under existing reconciliation and must be visible to protected APIs as Unknown.

E may compose the trusted `DispatchAuditTrust` / `DeploymentAuditOrganizationID` from deployment configuration only. No request, tenant, Desktop UI or trigger field may set or override it.

E must not enable Production Actions. The production allowlist remains empty.
