# PR #458 — итоговый отчёт приёмки Desktop Autonomous

Дата проверки: 2026-12-29  
Статус: **ГОТОВО К РУЧНОЙ ПРИЁМКЕ** (не означает production acceptance).

## 1. Идентификация

- PR: https://github.com/24DSO-lab/kubron/pull/458
- Ветка: `feat/desktop-autonomous-parity`
- Целевая ветка: `refactor`
- Проверенный кодовый HEAD: `0a3c46973863038e14cfd59a75b2b85c6d7f5f8a`.
- Этот HEAD включает P2 UX follow-up для единой панели Processor и классификации Processor/Source; все application changes на нём прошли CI. Публикация этого отчёта — отдельный documentation-only commit без изменения кода.
- PR открыт в состоянии Draft; merge не выполнялся.
- PR содержит 120 изменённых файлов. Полный список приведён в разделе 3. Ссылки: [commits](https://github.com/24DSO-lab/kubron/pull/458/commits) и [Files changed](https://github.com/24DSO-lab/kubron/pull/458/files).
- Issues не изменялись.

## 2. Коммиты финальной реализации

Коммиты после предыдущей синхронизации readiness report (не полный список истории PR):

| Commit | Назначение | Signed-off-by |
|---|---|---:|
| [0a3c469](https://github.com/24DSO-lab/kubron/commit/0a3c46973863038e14cfd59a75b2b85c6d7f5f8a) | fix: preserve identity listing when Processor status is unavailable | Да |
| [cf5c864](https://github.com/24DSO-lab/kubron/commit/cf5c864a989d02c13d7eff7bb7163287476a1871) | fix: fail closed when Processor role is unknown | Да |
| [20725f4](https://github.com/24DSO-lab/kubron/commit/20725f404d88752aa3afa2cb8e03cdc08b0bf284) | fix: clarify Desktop Processor identity administration | Да |
| [244f87d](https://github.com/24DSO-lab/kubron/commit/244f87dc893f6cc0f6d0a12b50f046e8dd7fed6c) | test: cover invalid cluster and expiry for Processor grants | Да |
| [07545cd](https://github.com/24DSO-lab/kubron/commit/07545cd28b699c641c3873286c0ab3c132bf715d) | fix: keep Source and Processor identities separate in tests | Да |
| [da2f919](https://github.com/24DSO-lab/kubron/commit/da2f919609f1952b907b0fcbfd7c3119807b4e01) | style: align Processor provisioning test table | Да |
| [e979d25](https://github.com/24DSO-lab/kubron/commit/e979d259850b39aadac224b891ea577a1b1b699a) | fix: use Source identity for local permission flow | Да |
| [9c00305](https://github.com/24DSO-lab/kubron/commit/9c0030514d17b73dc77980dd55ea504d84b34efc) | docs: update Autonomous readiness for native Processor UI | Да |
| [5e703bc](https://github.com/24DSO-lab/kubron/commit/5e703bcef05f73975886565ec430fedbc6475d8d) | test: block Processor authority on Source grants and delegations | Да |
| [371e767](https://github.com/24DSO-lab/kubron/commit/371e767100e502bad20f69710fbfd6ce03219a2c) | fix: reserve Trigger processing authority for Processor provisioning | Да |
| [851bb57](https://github.com/24DSO-lab/kubron/commit/851bb575b78c013b3d3ec6e0b0f972e0290b1576) | test: block generic Source permissions on Processor identity | Да |
| [2c4dae2](https://github.com/24DSO-lab/kubron/commit/2c4dae291ddbc3e27c5f40356d448e6cedec2cde) | fix: prevent generic grants and delegations on Processor identity | Да |
| [758c4a6](https://github.com/24DSO-lab/kubron/commit/758c4a6d414b4849ec95d3bef043a05a7bdd028f) | fix: reserve Processor identity from generic identity mutations | Да |
| [c851847](https://github.com/24DSO-lab/kubron/commit/c851847e5b2c3660b0acc55f95297cb8dc8db7f6) | style: format Processor provisioning integration assertions | Да |
| [c968d23](https://github.com/24DSO-lab/kubron/commit/c968d2334f263556be2d3151559d3f2395413945) | test: enforce Source-only local permission provisioning | Да |
| [558ad4e](https://github.com/24DSO-lab/kubron/commit/558ad4e442f69e5148c142d16f76bad0e31e53e1) | fix: isolate Source local permissions from Processor identity | Да |
| [e644fc2](https://github.com/24DSO-lab/kubron/commit/e644fc29b4c32e17a529c5c1008431fb420fa2d0) | fix: keep Desktop-only credential and grant controls out of Web UI | Да |
| [85be5e8](https://github.com/24DSO-lab/kubron/commit/85be5e8a5be0c48cebfe3cf97a58b18e855cb94e) | style: gofmt Processor provisioning test cases | Да |
| [d5db531](https://github.com/24DSO-lab/kubron/commit/d5db5317c7a4ff122150fdfdbba8e14ad02288b5) | fix: require minimal exact scope for Processor grants | Да |
| [d59b134](https://github.com/24DSO-lab/kubron/commit/d59b134bb14b5544aa5cfce088def23fcf1b6f7f) | fix: format Processor provisioning tests | Да |
| [8df175a](https://github.com/24DSO-lab/kubron/commit/8df175a4446bbb3a8d5d770f6e3503664f39dfe2) | test: verify Processor grant recovery requires restart | Да |
| [b319e15](https://github.com/24DSO-lab/kubron/commit/b319e15755d230976d7fd64b8ccc7566bbbdc2fe) | fix: report restart after restoring Processor grant | Да |
| [5d9b8d7](https://github.com/24DSO-lab/kubron/commit/5d9b8d78d52f47ceedde255ed1bdd02501362afa) | test: cover expired and invalid Processor processing grants | Да |
| [ad1306a](https://github.com/24DSO-lab/kubron/commit/ad1306a67968efc7fa638cc22122e6a454a4cc39) | fix: use explicit localized Processor status keys | Да |
| [a23e94f](https://github.com/24DSO-lab/kubron/commit/a23e94fd09941cfc8e741946812cf3fe0dc95f6a) | test: cover Desktop Processor provisioning and Web RPC denial | Да |
| [cc241b0](https://github.com/24DSO-lab/kubron/commit/cc241b00b896c35e860c35c92d8e802a35efabaa) | docs: document native Desktop Processor provisioning workflow | Да |
| [1b8bb5a](https://github.com/24DSO-lab/kubron/commit/1b8bb5a68a9e21c7b6f0ea56e634f7d0bd16c335) | fix: stop active Processor worker when its grant is revoked | Да |
| [fb38220](https://github.com/24DSO-lab/kubron/commit/fb38220baa71c000e753bb2b22ef187d408b4af3) | fix: scope Processor grant administration to reserved identity | Да |
| [66c62aa](https://github.com/24DSO-lab/kubron/commit/66c62aa08c40b148355f16b8ff406d553a16d28d) | feat: integrate Processor provisioning into Desktop identity settings | Да |
| [436d9cf](https://github.com/24DSO-lab/kubron/commit/436d9cfd8d7999d65857e211d1c799af4eff2b00) | feat: add native Desktop Processor provisioning panel | Да |
| [48d31bd](https://github.com/24DSO-lab/kubron/commit/48d31bd3c260be7a5255a5035f3654d6bc61e84a) | fix: enforce Desktop credential authorization and processor startup denial | Да |
| [ae5f697](https://github.com/24DSO-lab/kubron/commit/ae5f6970617465a4bef3dac127265b4bf061e7a8) | style: format Desktop Source grant wrapper | Да |
| [0ea3aec](https://github.com/24DSO-lab/kubron/commit/0ea3aec79b0bdb17d24640f69b9d97d394772f68) | style: format Web RPC denial map | Да |
| [fe74c4e](https://github.com/24DSO-lab/kubron/commit/fe74c4ec7f16db28e1343dd37e2f8215485c72a5) | fix: use primitive Wails DTO arguments for provisioning flows | Да |
| [1bdf742](https://github.com/24DSO-lab/kubron/commit/1bdf7423612dc29a64c78706b09f496bacd0db34) | fix: localize credential binding states and format provisioning API | Да |
| [7e126c7](https://github.com/24DSO-lab/kubron/commit/7e126c7921197ec72b437cd58673dc361b2238e6) | style: format Desktop credential provisioning Go code | Да |
| [c000f52](https://github.com/24DSO-lab/kubron/commit/c000f52f6089607c1ceff9987cbfa03c6ebb6ff0) | fix: authorize credential setup and tighten Desktop grant UX | Да |
| [30da7a9](https://github.com/24DSO-lab/kubron/commit/30da7a94d3c35d8921185a5a2117c4327eb2d030) | i18n: localize Source credential setup dialog | Да |
| [66c2dc4](https://github.com/24DSO-lab/kubron/commit/66c2dc4d26ab04d1db629bf49a3d40111908ae33) | feat: add Source credential setup dialog in Desktop | Да |
| [7234428](https://github.com/24DSO-lab/kubron/commit/723442875711f59c3f28bf0591b4c6d17cb3bb36) | feat: expose audited Desktop credential provisioning workflow | Да |
| [e6b2808](https://github.com/24DSO-lab/kubron/commit/e6b2808391a2bdac7c4ad2320000934f960a1d17) | fix: require an active audited Processor processing grant | Да |
| [c5d1012](https://github.com/24DSO-lab/kubron/commit/c5d1012b94fc5e83a93d5e94d31e630e1943e08d) | fix: use localized labels in Desktop provisioning screens | Да |
| [ef47587](https://github.com/24DSO-lab/kubron/commit/ef475874dabbcd4bdef456977c6ce26356c0edbd) | i18n: add Desktop provisioning success and Action labels | Да |
| [91704f5](https://github.com/24DSO-lab/kubron/commit/91704f50bd686affd4f80387acd51b0dcfedc38a) | fix: align Desktop settings with navigation and formatting contracts | Да |
| [5bd7829](https://github.com/24DSO-lab/kubron/commit/5bd782976095d2f0672315c81b16f972289836ee) | feat: keep Processor identity separate from Source principals | Да |
| [31c91a6](https://github.com/24DSO-lab/kubron/commit/31c91a625009fadcb70e3fb82aad01adc0ee4f2f) | i18n: localize Desktop Autonomous and Source permissions | Да |
| [6101414](https://github.com/24DSO-lab/kubron/commit/61014140db8ff0f6cede2d189161e22382745765) | feat: add native Desktop Processor settings panel | Да |
| [dd103e2](https://github.com/24DSO-lab/kubron/commit/dd103e2c908129ead92da83a4da5c75d7dd71dd7) | feat: enable Desktop Source identity and grant administration | Да |
| [f39a04b](https://github.com/24DSO-lab/kubron/commit/f39a04bf284684e46dac0d4dd436c6f21e2b5a6a) | feat: use Desktop File graph for technical identity administration | Да |
| [bcf9e68](https://github.com/24DSO-lab/kubron/commit/bcf9e68e2e3f44dd0f1dad2ed12a35ec7006258a) | feat: persist and inspect Desktop Autonomous Processor selection | Да |
| [02c3cf1](https://github.com/24DSO-lab/kubron/commit/02c3cf1069312d4f5d09b1a76a8696079ae29825) | docs: clarify report-only head and CI validation scope | Да |
| [f3aa5e3](https://github.com/24DSO-lab/kubron/commit/f3aa5e3b3d541329cd8e9d3d5c4bbfba136e1ec9) | docs: disclose report commit sign-off exceptions | Да |
| [91f370f](https://github.com/24DSO-lab/kubron/commit/91f370f1f35eaea3cfe53ca0ed1f230aa7739519) | docs: record completed CI and Wails processor invocation | Нет |
| [1e41d0f](https://github.com/24DSO-lab/kubron/commit/1e41d0fc8c7062fa8700bffe819edd968897e975) | docs: synchronize PR458 acceptance report and processor operations | Нет |

Все новые implementation-коммиты этого этапа оформлены с trailer `Signed-off-by: Vadim <vmilyash@mts.ru>`. Ранее отмеченные report-only commits `1e41d0f` и `91f370f` в истории не переписывались; это исторические исключения commit convention из предыдущего этапа, не изменения кода. DCO job остаётся skipped по условию workflow; политика DCO не менялась.

## 3. Изменённые файлы PR

Всего: **120 файлов**.

<details>
<summary>Полный перечень файлов</summary>

- `PR458_FINAL_ACCEPTANCE.md`
- `docs-site/guide/desktop.md`
- `docs-site/ru/guide/desktop.md`
- `docs/adr/0040-targets-and-resource-scope.md`
- `docs/adr/0072-autonomous-execution-and-desktop-parity.md`
- `docs/trigger-production-readiness.md`
- `frontend/src/components/Sidebar.vue`
- `frontend/src/components/credential/CredentialProvisioningPanel.vue`
- `frontend/src/components/credential/DesktopProcessorProvisioningPanel.vue`
- `frontend/src/components/views/TechnicalIdentitiesView.vue`
- `frontend/src/components/views/technicalIdentityRole.test.ts`
- `frontend/src/components/views/technicalIdentityRole.ts`
- `frontend/src/i18n/locales/cn/backend.json`
- `frontend/src/i18n/locales/cn/settings.json`
- `frontend/src/i18n/locales/cn/technicalIdentities.json`
- `frontend/src/i18n/locales/en/backend.json`
- `frontend/src/i18n/locales/en/settings.json`
- `frontend/src/i18n/locales/en/technicalIdentities.json`
- `frontend/src/i18n/locales/ru/backend.json`
- `frontend/src/i18n/locales/ru/settings.json`
- `frontend/src/i18n/locales/ru/technicalIdentities.json`
- `internal/actioncatalog/builtin.go`
- `internal/actioncatalog/builtin_test.go`
- `internal/actioncatalog/catalog.go`
- `internal/actioncatalog/types.go`
- `internal/app/app.go`
- `internal/app/app_authorization_admin.go`
- `internal/app/app_autonomy.go`
- `internal/app/app_autonomy_test.go`
- `internal/app/app_controls.go`
- `internal/app/app_desktop_controls.go`
- `internal/app/app_desktop_credential_provisioning.go`
- `internal/app/app_desktop_processor_authorization.go`
- `internal/app/app_desktop_processor_authorization_test.go`
- `internal/app/app_desktop_trigger_runtime.go`
- `internal/app/app_desktop_trigger_runtime_test.go`
- `internal/app/app_desktop_triggers.go`
- `internal/app/app_identity_admin.go`
- `internal/app/app_plan.go`
- `internal/app/app_run_runtime.go`
- `internal/app/d3_recording_audit_reader_test.go`
- `internal/app/desktop_autonomous_composition.go`
- `internal/app/desktop_autonomous_config.go`
- `internal/app/desktop_autonomous_config_test.go`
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
- `internal/credential/service.go`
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
- `internal/server/contract_test.go`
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

</details>

## 4. Найденные проблемы, причины и исправления

1. **Неявная конфигурация processor identity могла бы привести к опасному fallback.** Исправление: processor задаётся только через `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID`; principal разрешается как активный audited ServicePrincipal локальной Organization `local`. Отсутствующая, некорректная, неизвестная, suspended/revoked identity блокирует composition worker. Interactive-user и permissive fallback отсутствуют.
2. **Processor processing Grant, Source Action Grant, local `operate` LocalPermissionGrant и Kubernetes RBAC — разные полномочия.** Исправление: разделены identities и scopes; права проверяются независимо. Local `operate` не трактуется как Kubernetes RBAC.
3. **Сбой между durable Plan/Run creation и receipt completion требует безопасного восстановления.** Исправление: повторный claim после lease expiry использует fencing epoch и стабильный idempotency handoff; проверяются исходные Plan/Run/Step identities и отсутствие повторного Runner invocation.
4. **Неоднозначный внешний результат Scale нельзя считать успехом или автоматически повторять.** Исправление: неизвестный outcome сохраняется как Unknown; durable Rollout stop latch запрещает следующий Trigger dispatch.
5. **Тесты зависели от фиксированных таймеров.** Исправление: в receipt lease fencing и stale-fact denial заменены фиксированные Sleep на bounded condition-based ожидания.
6. **Отрицательные пути должны доказывать отсутствие не только успешного Run, но и фактического внешнего dispatch.** Исправление: counting Runner/adapter и Kubernetes fake API проверяются отдельными счётчиками; Critical Audit confirmation проверяется отдельно.

7. **P2 UX: дублировалось управление Processor в Cluster Settings, а общий список identity не различал зарезервированный Processor и Source.** Исправление: оставлена одна полноценная Processor panel в Technical identities; повторная панель Cluster Settings удалена из PR diff. Reserved Processor распознаётся по ID из native provisioning snapshot, а не по display name. Для Processor скрыты generic edit/suspend/revoke, binding и все Source-specific controls. Source controls доступны только отдельной local Organization ServicePrincipal без Team owner. Если Processor snapshot недоступен, список остаётся доступен для чтения, но generic mutation и Source controls скрываются (fail-closed). Backend authorization и Web RPC restrictions не менялись.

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

- P2 UI review: единственная точка Processor administration — **Technical identities**; duplicate Cluster Settings provisioning panel удалён. Общий список показывает role badge (Processor / Source / обычный service/team principal). Processor actions принадлежат только dedicated panel; Source credential, Action Grant и local `operate` controls не отображаются для Processor.
- Processor classification основана на IDs из `GetDesktopAutonomousProvisioning`; если snapshot недоступен, generic mutation и Source-specific controls закрыты, но identity list остаётся read-only. Source classification требует local Organization ServicePrincipal без Team owner и исключает все Processor IDs.
- Добавлены frontend unit tests для Processor/Source role classification; backend authorization и Web RPC deny rules не менялись.

## 6. CI и автоматизированная проверка

Все перечисленные workflow проверяли кодовый HEAD `0a3c46973863038e14cfd59a75b2b85c6d7f5f8a`. Все workflow завершились успешно.

| Workflow | Результат | Ссылка |
|---|---:|---|
| CI | success; Go build/vet/test, race, Windows, PostgreSQL, frontend, lint, scheduler, dependency checks | https://github.com/24DSO-lab/kubron/actions/runs/52443637930 |
| E2E (Firefox, CSP) | success | https://github.com/24DSO-lab/kubron/actions/runs/52443637943 |
| CodeQL | success | https://github.com/24DSO-lab/kubron/actions/runs/52443637960 |
| Credential integration (Keycloak) | success | https://github.com/24DSO-lab/kubron/actions/runs/52443637978 |
| Deploy docs to Cloudflare Pages | success | https://github.com/24DSO-lab/kubron/actions/runs/52443637996 |
| Mirror to GitLab | success | https://github.com/24DSO-lab/kubron/actions/runs/52443632096 |

DCO job был пропущен по условию workflow; это не failure и DCO policy не изменялась.

Подтверждённые проверки:
- `gofmt`, `go vet ./...`, build и полный `go test ./...` — success.
- Go race detector, Go Windows build и golangci-lint — success.
- PostgreSQL 16 migrations/integration, restore и backup/restore check — success.
- Frontend: 109 test files / 1139 tests — success, включая 3 новых Processor/Source role tests; type-check и build — success.
- `npm run i18n:check` для `cn`, `en`, `ru` и frontend lint — success; web frontend/server build — success.
- Linux и Windows Desktop scheduler profiles — success.
- govulncheck, npm audit/OSV, dependency licenses и license headers — success.
- Playwright/kind, Argo CD/Flux, HA PostgreSQL, PostgreSQL teams и Firefox/CSP — success.
- Windows Credential Manager integration — success.
- Keycloak OIDC/RBAC, password, refresh, PKCE и device flows — success.

Локальный запуск полного набора в отдельной среде здесь не заявляется; результаты выше — результаты CI.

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

**Expiry coverage:** отдельный тест `TestDesktopTriggerProcessingGrantRequiresActiveUnexpiredAuditedReservedScope` проверяет expired processing Grant, revoked Grant, неверные/дополнительные actions, team scope, отсутствие Critical Audit outcome и недоступность authorization store. PostgreSQL integration отдельно проверяет expiry local `operate` LocalPermissionGrant во время ожидания Run lock.

### Desktop Processor provisioning и разделение полномочий

| Сценарий | Проверяемый тест | Результат |
|---|---|---:|
| Wails методы экспортированы и прямой вызов без авторизованного администратора блокируется | `TestDesktopProcessorProvisioningWailsMethodsAreExportedAndRequirePermission` | PASS |
| Создание Processor, exact local Organization identity, cluster-scoped processing Grant, сохранение выбора, restart status, ревизионный отзыв Grant и identity | `TestDesktopProcessorProvisioningUsesAuditedServicesAndStrictResourceScope` | PASS |
| Некорректный cluster ID и некорректный/отсутствующий expiry отклоняются | `TestDesktopProcessorProvisioningUsesAuditedServicesAndStrictResourceScope` | PASS |
| Истёкший/revoked Grant, неверное/дополнительное действие, team scope, отсутствующий Critical Audit outcome и недоступный store отклоняются | `TestDesktopTriggerProcessingGrantRequiresActiveUnexpiredAuditedReservedScope` | PASS |
| Processor identity suspended/revoked не проходит worker validation | `TestDesktopTriggerProcessorRequiresAuditedOrganizationServicePrincipal` и identity-state subtests | PASS |
| Все Processor provisioning методы запрещены Web RPC | `TestDesktopAutonomousProvisioningMethodsAreDeniedByWebRPC` | PASS |
| Processor не получает Source Action/credential binding/LocalPermissionGrant; Source не получает Processor processing action/delegation | `TestDesktopProcessorProvisioningUsesAuditedServicesAndStrictResourceScope` | PASS |
| Generic identity/grant/delegation APIs не могут создать/переименовать/изменить reserved Processor или выдать processing authority Source principal | `TestDesktopProcessorProvisioningUsesAuditedServicesAndStrictResourceScope` | PASS |
| Source local `operate` создаётся и отзывается только в scope указанного Source principal | `TestDesktopProcessorProvisioningUsesAuditedServicesAndStrictResourceScope`, `TestDesktopAutonomousLocalPermissionIsRevalidated` | PASS |

Frontend CI подтверждает тесты, type-check и сборку. Отдельный click-through UI E2E с упакованным Wails Desktop не выполнялся; реальный пользовательский workflow остаётся частью ручной приёмки ниже.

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

## 10. Штатная настройка Desktop Processor и Source identity

Подробные инструкции доступны в [английском Desktop guide](https://github.com/24DSO-lab/kubron/blob/feat/desktop-autonomous-parity/docs-site/guide/desktop.md#desktop-autonomous-trigger-processing) и [русском Desktop guide](https://github.com/24DSO-lab/kubron/blob/feat/desktop-autonomous-parity/docs-site/ru/guide/desktop.md#автономная-обработка-trigger-в-desktop-расширенная-настройка).

### Processor — штатный UI workflow

1. Запустить поставляемый **Kubron Desktop**, войти локальным администратором с правом **Cluster management** и открыть **Technical identities** в нижней части бокового меню.
2. В панели **Desktop Autonomous Processor** нажать **Create Processor identity**. Приложение создаёт реальный активный ServicePrincipal в Organization `local` без Team owner через audited Identity service.
3. Выбрать созданную identity, локальный Organization cluster и будущий expiry; нажать **Create processing grant**. Grant содержит только зарезервированные Trigger processing operation/action и ровно один кластер.
4. Нажать **Use selected Processor**. Выбор сохраняется в управляемой приложением Desktop-конфигурации. Не нужно редактировать файлы, environment, DevTools, curl или временные frontend-сборки.
5. Полностью закрыть и перезапустить Desktop. Панель различает сохранённую и фактически активную identity и сообщает, требуется ли перезапуск.
6. После перезапуска обновить панель: проверить активный Processor, состояние Trigger worker, причину остановки и processing Grants (state, expiry, revision).
7. Для отзыва нажать **Revoke grant** или **Revoke identity** и подтвердить действие. Операции используют актуальную revision, уникальный mutation ID и audited application services.

`KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` остаётся необязательным deployment override. При его наличии он имеет приоритет над сохранённым UI-выбором и отображается как configured/active mismatch. Для обычной настройки оставлять его unset.

### Source execution identity — отдельный workflow

Source principal не является Processor. В том же экране **Technical identities** выбрать отдельную Source ServicePrincipal и настроить:
- cluster binding;
- credential через существующий **Credential setup** flow;
- Source Action Grant (текущий Desktop allowlist UI предоставляет только проверенный Deployment Scale Action);
- краткоживущий локальный `operate` LocalPermissionGrant.

Source identity не получает Trigger processing authority. Processor не получает Source Action, credential binding или local `operate`. Серверные application checks повторяют эти ограничения; generic identity/grant/delegation APIs блокируют попытки пересечения полномочий.

### Lifecycle и security boundaries

- Панель и credential/Source grant/local permission controls доступны только в native Desktop. Web UI скрывает эти элементы, а административные Wails methods явно запрещены Web RPC в `internal/server/methods.go`.
- Processor worker не запускается с отсутствующей, неизвестной, suspended, revoked или не прошедшей Critical Audit identity, либо без активного неистёкшего processing Grant.
- Изменение сохранённого Processor требует полного перезапуска Desktop. Если Grant был выдан после того, как текущий процесс уже не смог собрать worker, панель сообщает о требуемом restart.
- Отзыв последнего действующего processing Grant останавливает worker. Отзыв identity останавливает worker.
- Processor Grant не заменяет Source Action Grant, локальный `operate` не заменяет Kubernetes RBAC.
- Перед Scale остаются обязательными независимая Kubernetes Authorization API проверка, typed ActionPreflight, Critical Audit и reviewer approval. Processor не может одобрить собственный Plan; fallback на интерактивного пользователя отсутствует.
- Desktop остаётся автономным: worker и Run Engine работают в процессе Desktop; Kubron Web Server/daemon не требуется.

## 11. Ограничения автоматизированных тестов

- Crash recovery — injected worker failure и close/reopen File-backed graph, не реальное завершение OS process.
- Unknown outcome — fake Kubernetes API, не реальный кластерный outage.
- Нет доказательства поведения при power loss, filesystem corruption или сетевом partition на реальном кластере.
- CI не может подтвердить реальные production identities, реальные grants, credential binding, Kubernetes RBAC или организационные настройки конкретного пользователя.
- Frontend CI проверяет tests/type-check/build, но не заменяет click-through приёмку упакованного Wails Desktop и системных диалогов.
- Полный Go и PostgreSQL прогон подтверждён CI; отдельный локальный прогон в этом отчёте не заявлен.

## 12. Точный чек-лист ручной приёмки

- [ ] В непроизводственном Kubron Desktop войти локальным администратором с Cluster management и открыть **Technical identities**.
- [ ] Создать Processor identity; проверить Organization `local`, отсутствие Team owner, active state и отображение revision.
- [ ] Создать processing Grant для реального local cluster с future expiry; проверить точное действие, scope, revision и expiry в панели.
- [ ] Сохранить Processor selection, полностью закрыть Desktop, запустить снова; проверить configured ID = active ID и worker status/reason.
- [ ] Убедиться, что worker не запускается при unset/invalid/unknown/suspended/revoked Processor или отсутствующем/expired/revoked processing Grant.
- [ ] Создать отдельный Source execution principal; настроить binding, credential, Scale Action Grant и краткоживущий local `operate`.
- [ ] Убедиться, что UI не предлагает Source credentials/Action/operate для Processor и не позволяет выдать Processor processing Grant Source identity.
- [ ] Убедиться, что Processor provisioning, credential и local-grant controls отсутствуют в Web UI; прямые Web RPC вызовы административных методов отклоняются.
- [ ] Запустить один разрешённый Scale flow в тестовом кластере; подтвердить независимый Kubernetes Authorization API check, typed preflight, Critical Audit и reviewer approval.
- [ ] Убедиться, что Processor не может одобрить собственный Plan.
- [ ] Отозвать processing Grant из панели; проверить остановку worker/deny следующего Trigger и отсутствие Kubernetes mutation.
- [ ] Отозвать Processor identity; проверить диагностику и отсутствие fallback на интерактивного пользователя.
- [ ] Отозвать Source Action Grant и local `operate` по отдельности; проверить отказ execution.
- [ ] Проверить реальный Kubernetes RBAC deny, Authorization API unavailable и неполный ответ на non-production cluster; подтвердить отсутствие изменения Deployment.
- [ ] Изменить Target UID/replicas или policy/rollout revision между Plan commit и dispatch; убедиться в отказе до mutation.
- [ ] Воспроизвести ambiguous Kubernetes response/readback failure; проверить Unknown и запрет повторного Trigger/Runner.
- [ ] Завершить процесс Desktop во время receipt processing и проверить recovery после реального process restart на тестовом окружении.
- [ ] Проверить Windows packaged Desktop startup/shutdown и поведение OS session lock отдельно от Kubron sign-out.
- [ ] После приёмки отозвать временные grants и credentials.

## 13. Итог

**ГОТОВО К РУЧНОЙ ПРИЁМКЕ.**

Основание: кодовый HEAD `0a3c46973863038e14cfd59a75b2b85c6d7f5f8a` прошёл полный CI, E2E Firefox/CSP, CodeQL, Keycloak integration, docs deployment и GitLab mirror. Frontend suite: 109 test files / 1139 tests, i18n check, lint, type-check и build — success. Полные ссылки и job results приведены в разделе 6. Последующий commit, публикующий эту редакцию отчёта, меняет только Markdown.

Это не означает production acceptance: ручные проверки реального администраторского workflow, packaged Desktop, реальных identities/grants, Kubernetes RBAC, session behavior и реального process termination остаются обязательными.

PR #458 оставлен **Draft**, открыт против `refactor`. Merge не выполнялся. Issues не изменялись.

