# Phase 6 — Prompt 7: Lane F — Desktop Configuration & Observation

## Цель и зависимости

Обеспечить Desktop/Web parity только для управления разрешённой конфигурацией Phase 6 и наблюдения за server-owned Autonomous Runs.

Desktop не является Autonomous execution runtime первой версии.

Основа: ADR-0072/0073, принятый `01-implementation-contract.md` §4–§5 и существующие Desktop authorization/lifecycle contracts.

Lane F начинается после того, как Lane D заморозила Plan/Run read/config API, а Lane E подключила эти API в Web composition. Lane F не меняет domain, persistence, Run Engine или Web Runtime contracts.

## Реализовать

### 1. Server-backed configuration

Через защищённые серверные API и существующую authorization model обеспечить поддерживаемое управление:

- Autonomous Policy/Profile;
- Trigger Source configurations;
- Budget settings;
- Time Window settings;
- Kill Switch state;
- Rollout state.

Все mutations должны проходить обычную tenant/deployment authorization, валидацию и Critical Audit, где это предусмотрено контрактом. Desktop не вычисляет права самостоятельно и не обращается к repository напрямую.

Global Kill Switch и server-owned Action controls доступны только deployment-операторам с отдельным серверным разрешением. Не показывать Organization пользователю сведения о других tenants; допустимо только безопасное effective-denied состояние. Не собирать и не передавать DeploymentID, DeploymentAuditOrganizationID или DispatchAuditTrust из UI.

Не отображать кнопку/действие как успешно выполненное до подтверждённого ответа сервера. Unknown mutation outcome должен отображаться как Unknown/pending reconciliation, а не как успех.

### 2. Server-owned Run observation

Read-only наблюдение:

- список и детали Runs/Steps;
- Trigger provenance в пределах tenant authorization;
- Action ID/version и Target;
- Policy decision и revision references;
- Budget reservation/settlement state, включая HeldUnknown;
- Time Window result;
- effective Kill Switch/Rollout status без раскрытия чужих scope;
- безопасные reason codes;
- Unknown/reconciliation state;
- verification/audit status в пределах разрешённой видимости.

UI отражает Observe-only, Canary, Controlled Expansion, blocked/denied, unknown, completed/failed. Статусы не должны трактоваться как разрешение на новые действия.

### 3. Tenant isolation и UX

- Каждый list/detail/mutation endpoint повторно авторизуется сервером.
- Tenant ID и ownership берутся из server auth context, не из параметров клиента.
- Обеспечить pagination/filtering без утечки cross-tenant metadata.
- Unknown, unavailable, stale и pending states визуально различимы.
- Все видимые строки/ошибки проходят localization по CONTRIBUTING.md для всех поддерживаемых языков.
- Не хранить source secrets, tokens, credentials или raw event payload в UI state, logs или local storage.
- При reconnect заново читать server state; не считать локальный UI cache authoritative.

## Запрещено

- Desktop-local Autonomous triggers, inbox processor или worker.
- Desktop daemon или фоновый процесс, продолжающийся после закрытия приложения.
- Выполнение server-owned Autonomous Runs через локальный Kubernetes connection/kubeconfig.
- Использование активной интерактивной Desktop identity как Execution Identity Autonomous Run.
- Локальное хранение секретов Trigger Source/credentials.
- Локальная authoritative копия Budget, Kill Switch, Rollout или Autonomous Run state.
- Обход Web Runtime, tenant authorization, SecurityGate или dispatch boundary.
- Включение production Actions или изменение allowlist.

Desktop может закрываться без остановки server-owned Runs.

## Тесты

- Authorization на каждую конфигурационную mutation.
- Tenant isolation для list/detail/search и error paths.
- Deployment-only Global Kill Switch visibility.
- Невозможность задать/подменить DeploymentID, audit Organization или trust context через RPC/UI.
- Unknown Critical Audit mutation не отображается как success.
- HeldUnknown/reconciliation корректно отображается после reconnect/restart.
- Наблюдение после закрытия/повторного открытия UI.
- Server restart/reconnect.
- Отсутствие Desktop-local execution/worker/daemon и lifecycle regressions.
- Совместимость с существующим Desktop Plan/Run lifecycle.
- Localization completeness и frontend lint/unit/e2e.

## Владение и результат

Менять только Lane F-owned файлы из Implementation Contract §5. Не менять Web Runtime, Plan/Run Engine, PostgreSQL repositories, migration files или shared contracts. Если API не хватает, оформить запрос владельцу D/E; не создавать локальный bypass.

Результат — Desktop configuration/observation parity с Web без локального Autonomous execution, полные тесты и отдельный PR в `refactor`.

Для каждого нового коммита Vadim добавляет после пустой строки:

`Signed-off-by: Vadim <vmilyash@mts.ru>`

Для других авторов сохранять их собственные sign-off; не переписывать авторство.

Итоговый отчёт: HEAD SHA; используемые server APIs; tenant/deployment visibility matrix; localization/tests/CI; доказательства отсутствия local worker/daemon; sign-off; ограничения.
