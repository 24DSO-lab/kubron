# Phase 6 — Lane F: Desktop Configuration & Observation

## Цель и текущий контекст

Реализовать Desktop-клиент для server-owned Phase 6 configuration и read-only observation Autonomous Runs. Desktop остаётся клиентом управления и наблюдения, но **не становится Autonomous execution runtime**.

Базовые архитектурные источники:
- ADR-0072 и ADR-0073;
- `docs/prompts/phase-6/01-implementation-contract.md`, прежде всего §4–§5;
- фактически реализованные и слитые контракты Lane A–D в актуальном `refactor`;
- существующие Desktop authorization, lifecycle и transport contracts.

Lane D PR #404 уже слит. Lane E находится в разработке/интеграции и её текущие API нельзя считать полностью доступными или замороженными. **Lane F разрешено вести параллельно с Lane E**, но только в границах, перечисленных ниже. Не ждать Lane E для независимой инвентаризации, UI, локализации, клиентских моделей и тестов, если они не требуют отсутствующего server contract.

## 0. Обязательный preflight

Начни с актуального HEAD `refactor` на момент начала работы. Не используй SHA из старых readiness-документов как текущую базу.

1. Прочитай этот prompt и Implementation Contract §4–§5.
2. Проверь фактический код и тесты после merge Lane D: точные DTO, методы, package paths, ошибки, auth semantics, ownership и lifecycle. Документы и старые prompts не являются доказательством существования API.
3. Проверь текущий статус Lane E в `refactor`: production composition, зарегистрированные routes, server authentication/session, ControlsAccess, deployment-owned identity/trust configuration и реальные read/mutation endpoints. Отличай реализованный код от незавершённых заглушек и proposal-документов.
4. Составь краткую матрицу возможностей:
   - уже доступный и безопасный server API;
   - API, ожидающий реализации/стабилизации Lane E;
   - API/domain projection, требующий решения или владельца Lane D/C;
   - Desktop-only работа, которую можно выполнить независимо.
5. Зафиксируй фактические зависимости и точные файлы-владельцы до редактирования.

Не останавливай работу из-за обычных инженерных вопросов. Самостоятельно выбирай обратимые детали UI, компонентов, тестовых фикстур и внутренней организации Desktop-кода. Не принимай за архитектора решения, меняющие security boundary, transport trust model, identity/session model или cross-lane ownership.

## 1. Q1 — Desktop → Server transport: решение НЕ принято

В `docs/reviews/phase-6/lane-f-readiness.md` описаны варианты native protected transport, Wails WebView workspace и external system browser. Этот readiness документ — исторический discovery/audit, выполненный на старом HEAD; его сведения о D0/D/E, миграциях, API availability и текущем состоянии ветки устарели. Используй его только как исторический материал о рисках и вопросах, но перепроверь все факты в актуальном коде.

**Не выбирай самостоятельно Option A/B/C и не реализуй новый удалённый transport до явного архитектурного решения Q1.** В частности:
- Wails in-process bindings не считать удалённым защищённым транспортом;
- browser cookie/CSRF RPC не считать автоматически пригодным native Desktop transport;
- не включать remote origins в Wails allowlist и не ослаблять CSP/origin validation;
- не переносить credentials/cookies/tokens между Desktop и browser profile;
- не использовать kubeconfig или локальную Kubernetes identity как замену server authentication;
- не строить временный transport, который позднее станет production security boundary.

В рамках параллельной работы можно завершить независимые части: UI skeleton/views, navigation, localization, presentation models, mock-free component tests, loading/empty/error states и адаптеры над уже существующими безопасными локальными контрактами. Для remote features, которым нужен ещё не утверждённый transport, подготовь интерфейс/ADR decision brief и оставь интеграцию явно gated; не маскируй отсутствие transport фальшивой реализацией.

Если для завершения конкретной задачи требуется Q1, продолжай остальные независимые задачи и в отчёте укажи точный блокирующий вопрос и последствия каждого варианта. Не задавай владельцу проекта серию вопросов по деталям реализации.

## 2. Server-backed configuration

После подтверждения реальных защищённых endpoints реализовать Desktop UI для поддерживаемых server-owned настроек:
- Autonomous Policy/Profile и разрешённые bindings;
- Trigger Source configuration;
- Budget settings;
- Time Window settings;
- Kill Switch state;
- Rollout state.

Точные возможности определяются фактическими API и принятыми контрактами, а не желаемым списком UI. Не создавать форму, которая выглядит рабочей, если backend operation отсутствует.

Все mutations:
- выполняются только через защищённый server API и его authorization;
- повторно валидируются сервером для каждого запроса;
- проходят Critical Audit там, где это предусмотрено контрактом;
- не используют локальные repositories или Desktop-side policy evaluation как authority;
- показывают успех только после подтверждённого ответа сервера;
- при timeout/Unknown отображаются как Unknown/pending reconciliation, а не как success и не повторяются вслепую.

Global Kill Switch и deployment-wide controls доступны только deployment operators с подтверждённым server-side разрешением. Не раскрывать пользователю метаданные других tenants; допустимо только безопасное effective-denied состояние. Не собирать и не передавать из UI `DeploymentID`, `DeploymentAuditOrganizationID`, `DispatchAuditTrust` или иные server-owned trust facts.

## 3. Server-owned Run observation

Реализовать read-only observation только при наличии соответствующего защищённого API и DTO:
- список и детали Runs/Steps;
- Trigger provenance в пределах tenant authorization;
- Action ID/version и Target;
- Policy decision и revision references;
- Budget reservation/settlement state, включая `HeldUnknown`;
- Time Window result;
- effective Kill Switch/Rollout status без раскрытия чужих scope;
- безопасные reason codes;
- Unknown/reconciliation state;
- verification/audit status в пределах разрешённой видимости.

UI может отображать Observe-only, Canary, Controlled Expansion, blocked/denied, unknown, completed/failed. Эти статусы — информация, не разрешение на новые действия.

Не выводить отсутствующие сведения из локального состояния и не конструировать provenance. Не добавлять endpoint/DTO на стороне D/E самостоятельно. Если DTO отсутствует или небезопасен, зафиксировать контрактный gap для владельца и продолжить независимую часть F.

## 4. Tenant isolation, identity и UX

- Tenant ID, organization ownership, deployment scope и operator status берутся из server-authenticated context, не из клиентских параметров.
- Каждая list/detail/search/mutation операция должна быть серверно авторизована; скрытие кнопки в UI не является authorization.
- Pagination, filtering, sorting и ошибки не должны раскрывать cross-tenant metadata.
- Unknown, unavailable, stale, denied и pending states визуально различимы.
- При reconnect/refocus заново читать server state; UI cache никогда не authoritative.
- Не хранить source secrets, tokens, credentials или raw event payload в UI state, logs или local storage.
- Не считать локальную интерактивную Desktop identity Execution Identity Autonomous Run.
- Не передавать trust context из frontend/Wails arguments.

## 5. Lifecycle и границы Desktop

Сохранить существующий Phase 5 Desktop Run Engine и его lifecycle. Запрет на новый Autonomous worker не означает удаление или поломку существующего Phase 5 local Assisted runtime.

Запрещено:
- Desktop-local Autonomous triggers, inbox processor или worker;
- Desktop daemon или процесс, продолжающийся после закрытия приложения;
- запуск server-owned Autonomous Runs через локальное Kubernetes connection/kubeconfig;
- использование интерактивной Desktop identity как Execution Identity Autonomous Run;
- локальное хранение Trigger Source secrets/credentials;
- локальная authoritative копия Budget, Kill Switch, Rollout, Policy или Autonomous Run state;
- обход Web Runtime, tenant authorization, SecurityGate, Budget guards или dispatch boundary;
- включение production Actions, изменение Action allowlist или включение `kubernetes.deployment.scale@1`;
- создание второго Plan/Run lifecycle, Budget ledger, Audit journal или Kill Switch repository.

Desktop может закрываться без остановки server-owned Runs. Никакая новая Desktop background activity не должна продолжаться после закрытия приложения.

## 6. Владение и параллельная работа

Меняй только Lane F-owned файлы, перечисленные Implementation Contract §5.2, и подтверждённые Desktop-owned UI/navigation/i18n/client files.

Не меняй без согласования с владельцем:
- `cmd/kubron-server/**`, `internal/server/**`, Web Runtime composition, protected API и ControlsAccess — Lane E;
- `internal/run/**`, `internal/plan/**`, Autonomous provenance и Run/Step read DTOs — Lane D;
- `internal/autonomy/**`, `internal/pgstore/**`, repositories, persistence и migrations — владельцы A/B/C и Lane E integrator согласно contract;
- `internal/auth/**` и общую permission model;
- shared API contracts, SecurityGate, dispatch boundary и production Action allowlist.

Не редактируй чужие незавершённые изменения, не коммить в рабочую ветку другого lane и не делай cherry-pick/merge чужих веток без явной необходимости. Если Desktop-owned файл одновременно меняется Lane E или другим lane, останови только конфликтующую часть, зафиксируй пересечение и продолжай независимую работу.

Если API не хватает:
1. Укажи точный отсутствующий operation/DTO/error semantics и требуемую authorization.
2. Назначь владельца по Implementation Contract.
3. Не добавляй временный endpoint, fake response, local fallback или bypass.
4. Продолжай всё, что не зависит от этого API.

## 7. Localization и качество

- Все новые пользовательские строки и ошибки локализовать для всех поддерживаемых языков по `CONTRIBUTING.md`.
- Обновить locale indexes/navigation в пределах Lane F ownership.
- Сохранить accessibility, keyboard navigation и существующие UI conventions.
- Добавить unit/component tests для состояний и переходов; integration/e2e tests для доступных реальных API.
- Проверить tenant isolation, deployment-only visibility, Unknown mutation outcome, HeldUnknown/reconciliation после reconnect, stale cache/refetch и server restart/reconnect.
- Проверить отсутствие Desktop-local Autonomous worker/daemon и отсутствие lifecycle regressions существующего Phase 5 runtime.
- Выполнить доступные Go/frontend lint, typecheck, unit/e2e, i18n и relevant integration tests. Если окружение или зависимости недоступны, указать точные команды и ошибки; не заявлять непроведённые проверки успешными.

## 8. Критерии готовности

Lane F можно считать завершённой только если:
1. Desktop UI использует исключительно подтверждённые server-owned contracts для доступных remote operations.
2. Transport Q1 не подменён самовольным решением или небезопасным временным каналом.
3. Нет локального Autonomous execution, worker, daemon или authoritative state.
4. Tenant/deployment visibility и authorization доказаны тестами.
5. Unknown/pending/stale/unavailable states не маскируются под success или definitive state.
6. Phase 5 Desktop lifecycle не регрессировал.
7. Localization и frontend quality checks пройдены; непроведённые проверки явно перечислены.
8. Изменения ограничены Lane F ownership, нет посторонних изменений и не изменены migration files/production allowlist.
9. Подготовлен отдельный PR в `refactor` с точным summary, test evidence, API dependency matrix и оставшимися Q1/API blockers.

DCO оставляем без изменений: каждый автор подписывает собственные коммиты в соответствии с действующей политикой. Не подменять автора, не добавлять чужой sign-off и не переписывать историю ради подписи.

## 9. Итоговый отчёт разработчика

Указать:
- base и final HEAD SHA;
- список изменённых файлов и подтверждение Lane F ownership;
- таблицу используемых API с route/method, auth context, DTO и error/Unknown semantics;
- что сделано независимо от Lane E и что ожидает её API;
- Q1 transport decision status и заблокированные transport-dependent части;
- tenant/deployment visibility matrix;
- localization, lint/typecheck/unit/e2e/integration команды и результаты;
- доказательства отсутствия local Autonomous worker/daemon и сохранения Phase 5 lifecycle;
- ограничения, известные gaps и рекомендации владельцам D/E;
- PR URL.

Не объявлять Lane F полностью завершённой, если transport Q1 или обязательные server contracts остаются нерешёнными. При этом не блокировать merge безопасной независимой части F только из-за явно отделённых будущих зависимостей.
