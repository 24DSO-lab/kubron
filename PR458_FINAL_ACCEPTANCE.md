# PR #458 — итоговый отчёт приёмки Desktop Autonomous

Дата проверки: 2026-12-28  
Статус: **ГОТОВО К РУЧНОЙ ПРИЁМКЕ** (не означает production acceptance).

## 1. Идентификация

- PR: https://github.com/24DSO-lab/kubron/pull/458
- Ветка: `feat/desktop-autonomous-parity`
- Целевая ветка: `refactor`
- Проверенный implementation HEAD: `cf3a4a2e9df6b8da47df7f14166a9208b657c0ad`.
- Кодовый HEAD, на котором повторно завершился полный CI: `3536c6038304e47625f32c7b631e04537d6b5969`. После него в ветку добавлялись только report-only коммиты; последний опубликованный до текущей ревизии отчёта — `1e41d0fc8c7062fa8700bffe819edd968897e975`.
- PR: открыт, Draft; merge не выполнялся.
- GitHub показывает 551 commit в истории PR. PR содержит 99 файлов реализации/документации, перечисленных ниже, плюс этот итоговый отчёт — всего 100 изменённых файлов после его добавления. Ссылки на [commits](https://github.com/24DSO-lab/kubron/pull/458/commits) и [Files changed](https://github.com/24DSO-lab/kubron/pull/458/files).

## 2. Коммиты финальной стабилизации

Ниже перечислены коммиты, непосредственно относящиеся к заключительному readiness review и устранению найденных тестовых проблем (это не полный список 551 коммита PR):

| Commit | Назначение |
|---|---|
| [269a8f8](https://github.com/24DSO-lab/kubron/commit/269a8f87b675122d0e3798835d134c0383b9ec73) | Финализация readiness audit и документации |
| [5326479](https://github.com/24DSO-lab/kubron/commit/532647999a4e2353215dbffd892a5087e91394ff) | Уточнение обязательного независимого reviewer approval |
| [1ccfd45](https://github.com/24DSO-lab/kubron/commit/1ccfd4505cd750bf5e54ae789aab563a3ff370fd) | Проверка Unknown Scale outcome и запрета повторного запуска |
| [4f65b26](https://github.com/24DSO-lab/kubron/commit/4f65b267cbec75a8ba8882648332f091ad03beaf) | Проверка восстановления source facts после Unknown outcome/reopen |
| [5a94266](https://github.com/24DSO-lab/kubron/commit/5a9426606d930399b15a1c7a7258cb39f1e2fd5f) | Восстановление полного readiness change set |
| [0832e63](https://github.com/24DSO-lab/kubron/commit/0832e635f58796925470b480fc4907599d97833e) | Исправление test adapter declaration в crash recovery test |
| [fcd1965](https://github.com/24DSO-lab/kubron/commit/fcd196559ea9398012eb9c32c2b55dfe147a3fea) | Устранение фиксированного Sleep при проверке receipt lease fencing |
| [cf3a4a2](https://github.com/24DSO-lab/kubron/commit/cf3a4a2e9df6b8da47df7f14166a9208b657c0ad) | Устранение фиксированного Sleep при проверке stale-fact dispatch denial; финальный implementation HEAD |
| [3697d2d](https://github.com/24DSO-lab/kubron/commit/3697d2db8c97d5b00aa5baa053eda098bb0a0c64) | Первоначальная публикация этого итогового отчёта (report-only commit) |
| [d08000b](https://github.com/24DSO-lab/kubron/commit/d08000bc79338faba151993c169f4d1e39c49bba) | Уточнение инвентаря файлов отчёта (report-only commit) |
| [3536c60](https://github.com/24DSO-lab/kubron/commit/3536c6038304e47625f32c7b631e04537d6b5969) | Финальная корректировка инвентаря файлов отчёта (report-only commit) |
| [1e41d0f](https://github.com/24DSO-lab/kubron/commit/1e41d0fc8c7062fa8700bffe819edd968897e975) | Синхронизация описания PR и инструкции по Wails bindings (report-only; commit message без обязательного Signed-off-by) |
| [91f370f](https://github.com/24DSO-lab/kubron/commit/91f370f1f35eaea3cfe53ca0ed1f230aa7739519) | Обновление CI evidence и явное описание операционного ограничения (report-only; commit message без обязательного Signed-off-by) |

Все перечисленные implementation-коммиты финальной стабилизации содержат обязательный trailer:

`Signed-off-by: Vadim <vmilyash@mts.ru>`

**Исключение по оформлению двух report-only коммитов:** `1e41d0f` и `91f370f` были опубликованы через GitHub Contents API без требуемого `Signed-off-by`. Это нарушение commit convention, не изменение исходного кода. Я не переписывал историю и не делал force-push; оба SHA оставлены явно отмеченными, чтобы не создавать ложного утверждения о sign-off. Последующий коммит этого исправления оформляется с обязательным trailer.

## 3. Изменённые файлы PR

Всего 99 файлов:

<details>
<summary>Полный перечень (99)</summary>

- `docs-site/guide/desktop.md`
- `docs-site/ru/guide/desktop.md`
- `docs/adr/0040-targets-and-resource-scope.md`
- `docs/adr/0072-autonomous-execution-and-desktop-parity.md`
- `docs/trigger-production-readiness.md`
- `frontend/src/i18n/locales/cn/backend.json`
- `frontend/src/i18n/locales/en/backend.json`
- `frontend/src/i18n/locales/ru/backend.json`
- `internal/actioncatalog/builtin.go`
- `internal/actioncatalog/builtin_test.go`
- `internal/actioncatalog/catalog.go`
- `internal/actioncatalog/types.go`
- `internal/app/app.go`
- `internal/app/app_autonomy.go`
- `internal/app/app_autonomy_test.go`
- `internal/app/app_controls.go`
- `internal/app/app_desktop_controls.go`
- `internal/app/app_desktop_processor_authorization.go`
- `internal/app/app_desktop_trigger_runtime.go`
- `internal/app/app_desktop_trigger_runtime_test.go`
- `internal/app/app_desktop_triggers.go`
- `internal/app/app_plan.go`
- `internal/app/app_run_runtime.go`
- `internal/app/d3_recording_audit_reader_test.go`
- `internal/app/desktop_autonomous_composition.go`
- `internal/app/desktop_autonomous_e2e_integration_test.go`
- `internal/app/desktop_autonomous_evidence.go`
- `internal/app/desktop_autonomous_evidence_test.go`
- `internal/app/desktop_autonomous_target.go`
- `internal/app/desktop_budget.go`
- `internal/app/desktop_dispatch.go`
- `internal/app/desktop_dispatch_denial_test.go`
- `internal/app/desktop_dispatch_identity_test.go`
- `internal/app/desktop_fact_revalidator.go`
- `internal/app/desktop_fact_revalidator_autonomous_test.go`
- `internal/app/desktop_fact_revalidator_test.go`
- `internal/app/desktop_plan_identity.go`
- `internal/app/run_runtime.go`
- `internal/app/run_runtime_desktop_d3_integration_test.go`
- `internal/app/run_runtime_desktop_test.go`
- `internal/app/session_scope_test.go`
- `internal/app/web_run_scale_f1_integration_test.go`
- `internal/authorization/authorizationtest/contract.go`
- `internal/authorization/file.go`
- `internal/authorization/file_contract_test.go`
- `internal/authorization/file_fault_test.go`
- `internal/authorization/service.go`
- `internal/autonomy/controlfile/facade.go`
- `internal/autonomy/controlfile/rollout_stop_test.go`
- `internal/autonomy/controlfile/store.go`
- `internal/autonomy/controlfile/store_test.go`
- `internal/autonomy/controls_service.go`
- `internal/autonomy/controls_test.go`
- `internal/autonomy/dispatch_controls.go`
- `internal/autonomy/rollout.go`
- `internal/identity/file.go`
- `internal/pgstore/autonomous_plan_commit_test.go`
- `internal/pgstore/plan.go`
- `internal/pgstore/plan_eligibility_test.go`
- `internal/pgstore/plan_test.go`
- `internal/pgstore/store.go`
- `internal/phase6handoff/processor.go`
- `internal/phase6handoff/processor_test.go`
- `internal/plan/action_contract.go`
- `internal/plan/autonomous_service.go`
- `internal/plan/autonomous_web_facts.go`
- `internal/plan/autonomous_web_facts_test.go`
- `internal/plan/desktop_facts.go`
- `internal/plan/fence_validator.go`
- `internal/plan/fence_validator_test.go`
- `internal/plan/filestore/store.go`
- `internal/plan/filestore/store_test.go`
- `internal/run/autonomous_service.go`
- `internal/run/engine/domainrepo/atomic_dispatch_test.go`
- `internal/run/engine/domainrepo/repository.go`
- `internal/run/engine/engine.go`
- `internal/run/engine/production/allowlist_guard_test.go`
- `internal/run/engine/production/registry_test.go`
- `internal/run/engine/securitygate/gate.go`
- `internal/run/filestore/dispatch.go`
- `internal/run/filestore/dispatch_test.go`
- `internal/run/filestore/store.go`
- `internal/run/filestore/store_test.go`
- `internal/run/guardrails/filestore/store.go`
- `internal/run/guardrails/filestore/store_test.go`
- `internal/run/step_outcome_hook.go`
- `internal/server/methods.go`
- `internal/store/filejournal/syncdir_windows.go`
- `internal/store/phase3file/store.go`
- `internal/store/phase3file/store_test.go`
- `internal/target/resolve_test.go`
- `internal/trigger/README.md`
- `internal/trigger/filestore/store.go`
- `internal/trigger/filestore/store_test.go`
- `internal/trigger/types.go`
- `internal/trigger/worker.go`
- `internal/trigger/worker_test.go`
- `internal/webphase6/autonomous_permission_postgres_test.go`
- `scripts/i18n-check.mjs`
- `PR458_FINAL_ACCEPTANCE.md` (этот отчёт; report-only file)

</details>

## 4. Найденные проблемы, причины и исправления

1. **Неявная конфигурация processor identity могла бы привести к опасному fallback.** Исправление: processor задаётся только через `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID`; principal разрешается как активный audited ServicePrincipal локальной Organization `local`. Отсутствующая, некорректная, неизвестная, suspended/revoked identity блокирует composition worker. Interactive-user и permissive fallback отсутствуют.
2. **Processor processing Grant, Source Action Grant, local `operate` LocalPermissionGrant и Kubernetes RBAC — разные полномочия.** Исправление: разделены identities и scopes; права проверяются независимо. Local `operate` не трактуется как Kubernetes RBAC.
3. **Сбой между durable Plan/Run creation и receipt completion требует безопасного восстановления.** Исправление: повторный claim после lease expiry использует fencing epoch и стабильный idempotency handoff; проверяются исходные Plan/Run/Step identities и отсутствие повторного Runner invocation.
4. **Неоднозначный внешний результат Scale нельзя считать успехом или автоматически повторять.** Исправление: неизвестный outcome сохраняется как Unknown; durable Rollout stop latch запрещает следующий Trigger dispatch.
5. **Тесты зависели от фиксированных таймеров.** Исправление: в receipt lease fencing и stale-fact denial заменены фиксированные Sleep на bounded condition-based ожидания.
6. **Отрицательные пути должны доказывать отсутствие не только успешного Run, но и фактического внешнего dispatch.** Исправление: counting Runner/adapter и Kubernetes fake API проверяются отдельными счётчиками; Critical Audit confirmation проверяется отдельно.

## 5. Результат архитектурного review

- Второй Run Engine не создавался. Используется существующий process-scoped Run Engine и production Scale registry.
- Trigger Worker ограничен подписанным receipt → Plan → Run handoff; Runner и Kubernetes mutation capability ему не передаются.
- Сохранена существующая модель Plan/Run/Step/Attempt, Budget, approvals, Critical Audit, Kill Switch, Rollout controls и durable receipt.
- Dispatch выполняется только через существующую atomic dispatch boundary после повторной проверки фактов и security evidence.
- Production mutating allowlist остаётся ограниченным `kubernetes.deployment.scale@1`.
- Проверяются processor/source provenance, Action Grant, processing Grant, local `operate`, credential binding/version, Plan/Target UID, policy/rollout revisions, Budget, approvals, typed preflight и независимый Kubernetes Authorization API.
- Desktop runtime standalone: не требует Kubron Server, Web runtime или фонового daemon; используется File-backed Phase 3 graph.
- Owner — локальная Organization `local`, Team не требуется.
- Authority identity (processor) отделена от execution identity (Trigger Source).
- Fail-closed при отсутствии/неполноте/несоответствии evidence; неизвестный внешний результат не replay-ится автоматически.
- Shutdown ожидает in-flight receipt operation до teardown зависимостей.

## 6. CI и автоматизированная проверка

Полный набор implementation-проверок завершился успешно на `cf3a4a2e9df6b8da47df7f14166a9208b657c0ad` (ссылки ниже сохранены как историческое подтверждение). После report-only обновлений ветка достигла кодового HEAD `3536c6038304e47625f32c7b631e04537d6b5969`; актуальный набор workflow для него завершился следующим образом:

| Workflow | Проверенный HEAD | Результат на момент синхронизации | Ссылка |
|---|---|---:|---|
| CI | `3536c6038304e47625f32c7b631e04537d6b5969` | success (20 jobs success, DCO skipped by workflow condition) | https://github.com/24DSO-lab/kubron/actions/runs/52324514398 |
| E2E (Firefox, CSP) | `3536c6038304e47625f32c7b631e04537d6b5969` | success | https://github.com/24DSO-lab/kubron/actions/runs/52324514393 |
| CodeQL | `3536c6038304e47625f32c7b631e04537d6b5969` | success | https://github.com/24DSO-lab/kubron/actions/runs/52324514346 |
| Credential integration (Keycloak) | `3536c6038304e47625f32c7b631e04537d6b5969` | success | https://github.com/24DSO-lab/kubron/actions/runs/52324514545 |
| Deploy docs to Cloudflare Pages | `3536c6038304e47625f32c7b631e04537d6b5969` | success | https://github.com/24DSO-lab/kubron/actions/runs/52324514447 |
| Mirror to GitLab | `3536c6038304e47625f32c7b631e04537d6b5969` | success | https://github.com/24DSO-lab/kubron/actions/runs/52324505869 |

Все шесть актуальных workflow выше завершились success на кодовом HEAD `3536c6038304e47625f32c7b631e04537d6b5969` (DCO job в CI пропущен по условию workflow). Этот HEAD содержит тот же implementation code, что и `cf3a4a2`; изменения между ними — только отчёт. Исторический полный зелёный набор на implementation HEAD:

| Workflow | Результат | Ссылка |
|---|---:|---|
| CI | 21 jobs success, 1 skipped (DCO job по условию workflow) | https://github.com/24DSO-lab/kubron/actions/runs/52320757444 |
| E2E (Firefox, CSP) | 2 jobs success | https://github.com/24DSO-lab/kubron/actions/runs/52320757235 |
| CodeQL | 3 jobs success | https://github.com/24DSO-lab/kubron/actions/runs/52320757371 |
| Credential integration (Keycloak) | 2 jobs success | https://github.com/24DSO-lab/kubron/actions/runs/52320757360 |
| Deploy docs to Cloudflare Pages | success | https://github.com/24DSO-lab/kubron/actions/runs/52320757247 |
| Mirror to GitLab | success | https://github.com/24DSO-lab/kubron/actions/runs/52320752523 |

Состав CI, подтверждённый job results:
- `gofmt`, `go vet`, build и полный `go test ./...` — success.
- Go race detector — success.
- Go Windows build — success.
- golangci-lint — success.
- PostgreSQL 16 migrations/integration и restore — success.
- Frontend tests, type-check, build; web frontend/server build — success.
- Linux и Windows Desktop scheduler profiles — success.
- govulncheck, npm audit/OSV, dependency licenses, license headers — success.
- Playwright/kind, Argo CD/Flux, HA PostgreSQL, PostgreSQL teams, Firefox/CSP — success.
- Windows Credential Manager integration — success.

PostgreSQL integration tests, реально исполнявшиеся с PostgreSQL:
- `TestPostgresAutonomousLocalPermissionDispatchEndToEnd` — PASS.
- `TestPostgresAutonomousLocalPermissionExpiryWhileDispatchWaitsForRunLock` — PASS.

Локальный запуск полного набора в отдельной среде в этом отчёте не заявляется; результаты выше — результаты CI.

## 7. Положительные и отрицательные сценарии

Результат PASS означает, что соответствующий тест входит в успешно завершившийся Go CI job на указанном HEAD. Там, где перечислена таблица subtests, каждый subtest исполняется внутри указанного теста.

### Положительные сценарии

| Сценарий | Проверяемый тест | Результат |
|---|---|---:|
| Production Desktop Trigger → Plan → Run → typed Scale | `TestDesktopAutonomousTriggerPlanRunScaleProductionE2E` | PASS |
| Durable receipt recovery после reopen, исходные Plan/Run/Step identities сохранены | `TestDesktopAutonomousCrashAfterDurableRunCreationReopensReceiptStoreWithoutDuplicateRunner` | PASS |
| Receipt lease expiry и fencing против stale worker | `TestDesktopAutonomousExpiredReceiptLeaseCannotCommitWithStaleFencingEpoch` | PASS |
| Independent reviewer approval и запрет self-approval | `TestDesktopAutonomousTriggerPlanRunScaleProductionE2E` (approval path) | PASS |
| Unknown Scale outcome и запрет следующего запуска после reopen | `TestDesktopAutonomousStoppedRolloutDeniesNextRunBeforeRunnerInvocation` | PASS |
| Dispatch с актуальными фактами | `TestDesktopRealFactsAllowDispatchWhenEveryFactIsCurrent` | PASS |
| PostgreSQL local permission dispatch | `TestPostgresAutonomousLocalPermissionDispatchEndToEnd` | PASS |
| Expiry local permission во время ожидания Run lock | `TestPostgresAutonomousLocalPermissionExpiryWhileDispatchWaitsForRunLock` | PASS |
| Desktop shutdown ждёт завершения in-flight receipt operation | `TestDesktopTriggerShutdownWaitsForInFlightReceiptBeforeTeardown` | PASS |

### Отрицательные сценарии — fail-closed

| Сценарий | Проверяемый тест | Результат |
|---|---|---:|
| Processor configuration отсутствует | `TestDesktopAutonomousDenialMatrixNeverMutatesKubernetes` / subtest | PASS |
| Processor principal неизвестен | тот же / subtest | PASS |
| Source/Mapping отозван или изменён | тот же / subtests | PASS |
| Processor principal suspended/revoked | тот же / subtest | PASS |
| Processing Grant отсутствует или revoked | тот же / subtests | PASS |
| Source Action Grant revoked | тот же / subtest | PASS |
| Local `operate` grant revoked | тот же / subtest | PASS |
| Target UID изменён до Plan handoff | тот же / subtest | PASS |
| Credential version stale | тот же / subtest | PASS |
| Budget rules изменены после Plan commit | тот же / subtest | PASS |
| Typed Scale preflight устарел | тот же / subtest | PASS |
| Kubernetes Authorization API запрещает Scale | тот же / subtest | PASS |
| Kubernetes Authorization API unavailable | тот же / subtest | PASS |
| Kubernetes Authorization API вернул неполный результат | тот же / subtest | PASS |
| Source MappingDigest изменён после Plan commit | тот же / subtest | PASS |
| Target UID изменён после Plan commit | тот же / subtest | PASS |
| Source principal revision изменена после Plan commit | тот же / subtest | PASS |
| Rollout revision изменена после Plan commit | тот же / subtest | PASS |
| Receipt Plan ID конфликтует с handoff | тот же / subtest | PASS |
| Receipt Plan digest конфликтует с handoff | тот же / subtest | PASS |
| Receipt Run ID конфликтует с handoff | тот же / subtest | PASS |
| Credential revoked / rotated, Target group deactivated, user signed out | `TestDesktopStaleFactsNeverReachActionDispatch` / subtests | PASS |
| Receipt facts/identity/digest/state mismatch, expired processing lease | `TestReadConsistentDesktopReceiptEvidenceRejectsMismatchedProcessorFacts` и `TestDesktopReceiptHandoffMustMatchCommittedPlanAndRun` | PASS |
| Binding revoked, credential Audit unknown/unavailable, Grant revoked, RBAC incomplete | `TestDesktopRunRuntimeD3NegativeBoundariesNeverDispatch` / subtests | PASS |
| Missing/revoked/untrusted processor audit identity | `TestDesktopTriggerProcessorRequiresAuditedOrganizationServicePrincipal` / subtests | PASS |

**Граница доказательств expiry:** PostgreSQL test явно доказывает истечение local `operate` LocalPermissionGrant во время ожидания Run lock. Receipt processing lease expiry отдельно покрыт fencing tests. В `TestDesktopAutonomousDenialMatrixNeverMutatesKubernetes` отдельного subtest для истёкшего именно processor processing Grant нет; поэтому он здесь не помечается как independently proven matrix case. Production revalidation описана в коде/документации, но это не заменяет отдельный acceptance test на истёкший processing Grant.

## 8. Доказательство отсутствия Kubernetes-мутаций в отрицательных сценариях

В `TestDesktopAutonomousDenialMatrixNeverMutatesKubernetes` каждый отрицательный subtest завершает проверку через `d3AssertNoKubernetesMutation`. Проверяются три независимых счётчика:

1. `adapter.dispatches == 0` — Runner/Scale adapter не был вызван.
2. `state.updates == 0` — fake Kubernetes API не получил mutation/update.
3. `state.unconfirmedDispatch == 0` — не было dispatch без подтверждённого Critical Audit.

Для случаев Kubernetes Authorization API denies/unavailable/incomplete дополнительно проверяется, что независимый RBAC endpoint действительно был вызван (`state.rbacChecks > 0`). Следовательно, PASS теста означает не только ошибочный/заблокированный Run, но и нулевое число Runner dispatch и Kubernetes updates.

Исходный тест: [desktop_autonomous_e2e_integration_test.go](https://github.com/24DSO-lab/kubron/blob/3536c6038304e47625f32c7b631e04537d6b5969/internal/app/desktop_autonomous_e2e_integration_test.go).

## 9. Доказательство crash/reopen и отсутствия повторного Runner invocation

### Durable handoff recovery

`TestDesktopAutonomousCrashAfterDurableRunCreationReopensReceiptStoreWithoutDuplicateRunner`:
- создаёт durable Plan и Run;
- инжектирует ошибку receipt worker после durable handoff, но до завершения receipt;
- до точки сбоя проверяет, что Runner invocation и Kubernetes mutation ещё не происходили;
- закрывает и заново открывает File-backed graph;
- ожидает реальное истечение сохранённого receipt lease condition-based ожиданием;
- replacement worker reclaim-ит receipt с новым fencing epoch;
- проверяет, что receipt завершён с исходными Plan ID/digest и Run ID;
- проверяет сохранение Plan/Run/Step identity и ровно один Runner invocation после recovery.

### Неоднозначный внешний результат

`TestDesktopAutonomousStoppedRolloutDeniesNextRunBeforeRunnerInvocation`:
- fake Kubernetes API применяет Scale update, затем теряет HTTP response;
- последующий readback также недоступен;
- Run фиксируется как Unknown;
- durable Rollout stop latch переживает reopen Desktop graph;
- следующий Trigger не вызывает Runner повторно.

**Ограничение:** первый тест моделирует отказ worker после durable Run creation, но не убивает настоящий OS process. Второй тест — детерминированная fake API симуляция, а не outage настоящего Kubernetes cluster. Эти проверки не заявляются как доказательство поведения при физическом отключении питания или реальном сетевом partition.

## 10. Настройка Desktop Processor

Подробная пользовательская инструкция находится в [Desktop guide](https://github.com/24DSO-lab/kubron/blob/3536c6038304e47625f32c7b631e04537d6b5969/docs-site/guide/desktop.md#desktop-autonomous-trigger-processing).

1. Подписанный в Desktop локальный администратор с разрешением Cluster management создаёт реальный активный ServicePrincipal, принадлежащий Organization `local` (без Team owner), через audited Wails method `CreateDesktopTriggerProcessorPrincipal(mutationID)`.
2. Сохранить выданный principal ID. Создать cluster-scoped processing Grant для зарезервированной Trigger processing operation/action через `CreateDesktopTriggerProcessingGrant(principalID, clusterID, expiresAt, mutationID)`; использовать реальный cluster ID и future RFC3339 expiry.
3. Source execution principal — отдельная identity. Для него требуются отдельные Action-specific Grant, credential binding и краткоживущий local `operate` LocalPermissionGrant через `CreateDesktopLocalPermissionGrant(sourcePrincipalID, clusterID, expiresAt, mutationID)`.
4. Установить `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` в окружении, наследуемом процессом Kubron, равным фактически выданному principal ID.
   - PowerShell: `$env:KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID = "<returned-principal-id>"`
   - POSIX shell: `export KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID="<returned-principal-id>"`
5. Полностью завершить и перезапустить Desktop. Изменение env var не подхватывается уже работающим process.
6. Проверить startup logs. При отсутствии/некорректности/untrusted principal worker не запускается; ожидаемое диагностическое сообщение: `Desktop Trigger processing is disabled; trusted processor composition is unavailable`.
7. Отдельно настроить и проверить Kubernetes RBAC/Authorization API для identity, используемой Scale client. Kubron local `operate` grant не является Kubernetes RBAC.
8. Для отзыва использовать audited CAS methods `RevokeDesktopTriggerProcessorPrincipal`, `RevokeDesktopTriggerProcessingGrant`, `RevokeDesktopLocalPermissionGrant` с resource ID, актуальной expected revision и уникальным mutation ID. Source Action Grant и credential binding отзываются через соответствующие authorization/credential flows.

### Штатный вызов методов без Settings UI

Методы находятся на `app.App`, а корневая Wails-оболочка `main.App` в `main.go` встраивает этот тип и передаётся в `wails.Run(Bind: ...)`. Поэтому desktop runtime публикует их через **нативные Wails bindings** (генерируемый модуль `frontend/wailsjs/go/main/App`, runtime namespace `window.go.main.App`). Это не Web RPC: `internal/server/methods.go` намеренно относит все шесть методов создания/отзыва Processor и grants к `deniedMethods`.

Из доверенного frontend-контекста запущенного Kubron Desktop вызов выглядит так (пользователь должен быть авторизован локальным администратором с Cluster management):

```javascript
const mutationID = crypto.randomUUID();
const processor = await window.go.main.App.CreateDesktopTriggerProcessorPrincipal(mutationID);
// Сохранить processor.ID; создать processing grant для реального cluster ID:
const grant = await window.go.main.App.CreateDesktopTriggerProcessingGrant(
  processor.ID, clusterID, expiresAtRFC3339, crypto.randomUUID()
);
// После проверки результата задать KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID
// и полностью перезапустить Kubron.
```

Отзыв — по точному ID и текущей revision, с новым уникальным mutation ID:

```javascript
await window.go.main.App.RevokeDesktopTriggerProcessingGrant(
  grant.ID, grant.Revision, crypto.randomUUID()
);
await window.go.main.App.RevokeDesktopTriggerProcessorPrincipal(
  processor.ID, processor.Revision, crypto.randomUUID()
);
```

Аналогично вызываются `CreateDesktopLocalPermissionGrant(principalID, clusterID, expiresAtRFC3339, mutationID)` и `RevokeDesktopLocalPermissionGrant(id, expectedRevision, mutationID)`. Перед отзывом нужно получить актуальные ID/revision; не использовать revision из старого состояния. Ошибки/результаты вызова следует обработать и проверить в Critical Audit.

**Ограничение интерфейса:** сейчас в поставляемом приложении нет Settings UI, CLI-команды или отдельного admin provisioning экрана. Следовательно, Wails binding — штатный технический интерфейс для desktop frontend, но готового пользовательского admin workflow для вызова этих методов пока нет. Не вызывать их через Web RPC, HTTP/curl или редактирование файлов. До появления dedicated UI вызов возможен только из доверенного локального Wails frontend-контекста (например, временного локального admin-компонента/сборки); DevTools console не является документированным административным интерфейсом. Это ограничение нужно учитывать при ручной приёмке.

Не редактировать File-backed identity/authorization records вручную. В приложении пока нет отдельной Settings screen или processor health panel; provisioning требует доверенного Wails frontend-вызова и диагностируется по startup logs. Grant/identity state revalidates at operation boundaries; изменение env var требует полного restart.

## 11. Ограничения автоматизированных тестов

- Crash recovery — injected worker failure и close/reopen File-backed graph, не реальное завершение OS process.
- Unknown outcome — fake Kubernetes API, не реальный кластерный outage.
- Нет доказательства поведения при power loss, filesystem corruption или сетевом partition на реальном кластере.
- CI не может подтвердить реальные production identities, реальные grants, credential binding, Kubernetes RBAC или организационные настройки конкретного пользователя.
- Нет отдельного автоматизированного subtest на истёкший именно processor processing Grant в denial matrix; это явно отмечено выше.
- Нет dedicated Desktop Settings UI/health panel для provisioning/status processor.
- Полный Go и PostgreSQL прогон подтверждён CI; отдельный локальный прогон в этом отчёте не заявлен.

## 12. Точный чек-лист ручной приёмки

- [ ] В непроизводственной Organization `local` создать настоящий processor ServicePrincipal через audited Wails method; убедиться, что он active и не имеет Team owner.
- [ ] Создать processor processing Grant с минимально необходимым scope, реальным cluster ID и конечным expiry; сохранить ID/revision.
- [ ] Создать отдельный Source execution principal, его Action-specific Grant, credential binding и короткоживущий local `operate` LocalPermissionGrant.
- [ ] Настроить `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` в окружении Desktop и полностью перезапустить приложение.
- [ ] Проверить startup diagnostics для unset, malformed, unknown и revoked/suspended processor identity.
- [ ] Запустить один разрешённый Scale flow в тестовом кластере; подтвердить независимый Kubernetes Authorization API check, typed preflight, Critical Audit и reviewer approval.
- [ ] Убедиться, что processor principal не может одобрить собственный Plan; approval выполняет отдельный reviewer.
- [ ] Отозвать processing Grant и повторить Trigger; проверить fail-closed и отсутствие Kubernetes mutation.
- [ ] Дождаться expiry processing Grant и отдельно проверить отказ receipt processing; этот ручной пункт закрывает пробел отдельного expiry subtest.
- [ ] Отозвать Source Action Grant и local `operate` grant по отдельности; проверить отказ execution.
- [ ] Проверить Kubernetes RBAC deny, Authorization API unavailable и неполный ответ на реальном non-production cluster; подтвердить отсутствие изменения Deployment.
- [ ] Изменить Target UID/replicas или policy/rollout revision между Plan commit и dispatch; убедиться в отказе до mutation.
- [ ] Воспроизвести ambiguous Kubernetes response/readback failure; проверить Unknown и запрет повторного Trigger/Runner.
- [ ] Завершить процесс Desktop в момент receipt processing и проверить recovery после реального process restart на тестовом окружении.
- [ ] Проверить Windows packaged Desktop startup/shutdown и поведение OS session lock отдельно от Kubron sign-out.
- [ ] Проверить отзыв всех временных grants и credentials после завершения тестов.

## 13. Итог

**ГОТОВО К РУЧНОЙ ПРИЁМКЕ.**

Основание: implementation HEAD `cf3a4a2e9df6b8da47df7f14166a9208b657c0ad` и кодовый HEAD `3536c6038304e47625f32c7b631e04537d6b5969` прошли полный CI; между ними изменялся только отчёт. Актуальные ссылки и результаты CI приведены в разделе 6. Архитектурные ограничения и отрицательные сценарии покрыты проверяемыми тестами; ограничения тестовой симуляции явно раскрыты.

Это не означает production acceptance: ручные проверки реальных identities/grants, Kubernetes RBAC, packaged Desktop, session behavior и реального process termination остаются обязательными.

PR #458 оставлен **Draft**, открыт против `refactor`. Merge не выполнялся. Issues не изменялись.
