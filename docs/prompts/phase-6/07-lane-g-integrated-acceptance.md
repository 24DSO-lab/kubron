# Phase 6 — Prompt 8: Lane G — Integrated Acceptance & Security Review

## Цель и независимость

Провести интеграционную приёмку Phase 6 и доказать, что A–F работают как одна безопасная система поверх принятых ADR-0072/0073 и Implementation Contract.

Lane G — независимый acceptance/security gate, а не команда, которая исправляет реализацию вместо владельцев. Не принимать собственные неподтверждённые утверждения разработчиков за доказательства. Каждое обязательное требование связывать с конкретным кодом, тестом, CI job и SHA.

Основа: exit criteria ADR-0052, ADR-0072/0073 и `01-implementation-contract.md` §9–§15.

## 0. Входные условия

До acceptance:

1. A–F должны быть merged в `refactor` либо представлены единым интегрированным candidate SHA с доказанной совместимостью. Не принимать набор отдельных несинхронизированных веток как систему.
2. Проверить актуальность ADR, Implementation Contract, handoff и ownership matrix.
3. Подтвердить, что migration integrator E просмотрел полный набор A–D proposals и назначил непрерывные migration versions после текущей схемы. Не принимать миграции, добавленные в активную последовательность параллельными lane без координации.
4. Production Action allowlist остаётся пустым. Никакой тестовый или integration config не должен включать Action в production composition.
5. Проверить, что Phase 5/manual CreateRun и Run/Step contracts не ослаблены.
6. Зафиксировать точный integrated candidate SHA. Все выводы, тесты, CI и ссылки в отчёте должны относиться к нему; при изменении SHA соответствующие проверки повторяются.
7. Проверить фактическое состояние PR #415 и последующих интеграционных коммитов. Старые readiness snapshots, developer reports и предыдущие CI runs — только исторический контекст, не доказательство текущего состояния.

### 0.1. Обязательные известные ограничения и запреты

Эти пункты не разрешают считать незавершённые участки принятыми. Lane G обязан проверить их на candidate SHA и отразить в evidence matrix:

- Production Action allowlist остаётся пустым. kubernetes.deployment.scale@1 не включать. Ни успешные инфраструктурные тесты, ни завершение Lane G не разрешают Autonomous Kubernetes mutation.
- ADR-0077 остаётся Proposed, пока не принято отдельное решение. Action Grant не доказывает RequiredLocalPermissions: operate. Не создавать обход, новый параллельный permission model, admin/user/session fallback или permissive interpretation. Если доступный mutating Action требует operate, его отказ — ожидаемое fail-closed поведение.
- Source ServicePrincipal — execution identity только для единственного Action, закреплённого server-owned Source Mapping; Processor ServicePrincipal — отдельная identity только для receipt processing/Plan-Run handoff. Не подменять их инициатором, Organization Admin, Desktop session или credentials другого principal.
- Mapping v1 — static-only. Receipt/Envelope не содержат исходный payload для динамического mapping. Не добавлять dynamic mapping, scripts, expressions или payload-derived Action input в рамках acceptance.
- TargetReference — opaque key, разрешаемый только через Source-owned server-side Target Binding и trusted resolver. Не трактовать его как Kubernetes name/selector или TargetGroup ID. Проверить exact immutable TargetSnapshot и UID; никакого fallback по имени.
- ReceiptProcessor, production Autonomous facts/target/processing composition, AutonomousEvidence, Trigger ingress и Inbox worker оценивать по фактическому candidate SHA. Если хотя бы одна production dependency отсутствует или не wired, end-to-end Autonomous ingestion не принят; не включать ingress/worker и не подменять отсутствующие компоненты тестовыми или permissive adapters.
- Для processor principal требуется отдельное явное право phase6.autonomous/receipt.process в пределах Organization. Оно не является Action Catalog entry и не даёт Kubernetes Action authority. Critical Audit не заменяет authorization.
- Desktop использует ADR-0075: native HTTPS + OIDC Authorization Code/PKCE S256, public client, Bearer, строгая TLS/origin/redirect политика и OS vault. Не возвращать Wails remote origin, локальный Autonomous worker или daemon.
- OS vault: считать Windows/macOS/Linux поддерживаемыми платформами, но в отчёте отдельно указывать реальные доказательства по каждой платформе. Подтверждение Windows CI не является доказательством выполнения macOS/Linux integration tests; не маркировать непроверенные платформы как протестированные.
- Run/Step и configuration observation APIs проверять по фактическому authorization scope и DTO allowlist. Если Team-owned visibility/configuration не реализована, явно указать это как ограничение; не обобщать Organization-only тесты на Team scope.
- Не добавлять миграции, менять ADR, включать production Actions или расширять permission model ради прохождения acceptance. Любое такое изменение требует соответствующего владельца и отдельного архитектурного основания.

## 1. End-to-end flow

Доказать полный путь:

Trusted Source Event → Authentication → Durable Deduplication/Receipt → Trusted Target Resolution → Draft Plan → Policy Evaluation → Immutable Commit → Durable Autonomous Run → Existing Run/Step Engine → SecurityGate → Budget/Time/Rollout/Kill Switch → Critical Audit Intent → Atomic Dispatch Boundary → External Action → Independent Verification → Critical Audit Outcome → Settlement/Reconciliation.

Прямого Trigger → Runner/Kubernetes dispatch быть не должно. Нет обходного endpoint, worker, RPC, UI или test-only adapter, позволяющего миновать Plan/Run/SecurityGate.

## 2. Dispatch boundary — обязательный acceptance gate

Это отдельный обязательный security proof, а не вывод из unit tests.

Проверить код и PostgreSQL integration tests, что:

1. Реальная PostgreSQL реализация Step `MarkDispatchBoundary` вызывает Lane C `pgstore.GuardDispatchTx(ctx, tx, facts, expected, trust)` в той же транзакции, где фиксируется fenced Step marker.
2. Advisory locks всех применимых Kill Switch scopes берутся в правильном порядке, включая отсутствующие строки; Global, Organization, Cluster и exact Action ID/version проверяются совместно.
3. `DispatchFacts` построены только из committed Plan и server-side Run/Step records. Target содержит полный identity tuple: ClusterID, APIGroup, APIVersion, Kind, APIResource, Namespace, Name, UID.
4. `DispatchAuditTrust` и `DeploymentAuditOrganizationID` поступают только из доверенной server configuration. Global/server-owned Action disable не может быть подтверждён audit record из произвольной Organization.
5. Disable Kill Switch без подтверждённых Critical Intent + Critical Outcome `CriticalSucceeded`, с wrong EventID/action/digest/revision/Organization или unknown outcome блокирует dispatch.
6. Stale ControlsProof, incomplete snapshot, storage error, lock timeout, failed fence/CAS или ambiguous transaction не позволяют Runner.Invoke; транзакция rollback.
7. Только после успешного commit boundary внешний Runner вызывается вне DB-транзакции.
8. Lost response/ambiguous external result приводит к Unknown и reconciliation, не к blind retry.
9. Kill Switch activation vs dispatch races доказаны на независимых PostgreSQL connections, включая first-time scope row и deployment-wide scope across Store instances.
10. Preflight `DispatchGuard.Check` не используется как bearer authorization и не подменяет transaction guard.

Если хотя бы один пункт не доказан, Phase 6 не проходит acceptance.

## 3. Security acceptance

Отрицательные сценарии должны fail closed:

- spoofed/disabled/revoked Source, expired event, replay, same key/different digest;
- tenant, source, processor и Execution Identity substitution;
- arbitrary Action/input/credential/approval/target injection;
- stale source/mapping/policy/profile/binding/authorization/ownership/credential/rollout revisions;
- missing Policy, mandatory Approval, Grant/Delegation или Kubernetes RBAC;
- target UID change, API version/kind/resource mismatch и TargetGroupEvidence missing/stale/mismatched;
- Budget exhaustion, concurrent last-unit reservation, duplicate settlement, HeldUnknown release без proof;
- Time Window boundary, timezone/tzdata unavailable, DST gap/fold;
- active Global/Organization/Cluster/Action Kill Switch;
- Global audit Organization mismatch, missing/pending/unknown/failed Critical Audit outcome;
- Observe-only, invalid Canary target, rollout revision mismatch и StopCriteria threshold;
- production Action not in exact allowlist;
- stale lease/fencing, cancellation race, ambiguous DB commit и dispatch outcome.

## 4. StopCriteria and rollout acceptance

Проверить фактическое исполнение Lane C StopCriteria:

- durable source of Step/Attempt outcomes, no in-memory counters;
- exact deployment/Organization/Cluster/rollout revision scope;
- documented failed/unknown unit and deduplication semantics;
- deterministic `WindowSeconds` boundaries and concurrent outcome ordering;
- reaching `MaxFailedSteps`/ `MaxUnknownOutcomes` blocks the next dispatch boundary;
- missing/incomplete/unavailable outcome data fails closed;
- no automatic cancellation of an already dispatched external request and no implicit rollback.

Проверить restrict-only rollout: exact Action ID/version + full TargetIdentity, explicit Policy/Profile revision for Controlled Expansion, no random/percentage rollout, no widening of already committed Plan.

## 5. Concurrency, linearizability and recovery

Доказать на реальном PostgreSQL с независимыми connections/instances:

- concurrent same Trigger receipt/digest → one receipt/Plan/Run;
- same key/different digest → conflict, no second Plan/Run;
- concurrent inbox claims → one active fencing epoch;
- concurrent budget reservation → limits cannot be exceeded;
- Kill Switch enable/disable vs dispatch ordering for every scope;
- security revision mutation vs Plan commit/dispatch;
- Time Window closes while dispatch waits for locks → DB clock is sampled after locks and dispatch denied;
- cancellation vs dispatch retains existing ordering;
- lease takeover prevents stale worker dispatch;
- ambiguous Plan/Run commit resolved by stable-key readback;
- ambiguous external outcome remains Unknown;
- recovery never causes duplicate dispatch;
- Kill Switch during multi-Step Run blocks subsequent boundaries;
- Critical Audit disable reconciliation does not repeat the state mutation.

Race detector alone is not proof of database linearizability.

## 6. Web/Desktop acceptance

Доказать:

- Web Runtime владеет Autonomous Runs независимо от HTTP request/Desktop.
- Multiple Web workers/restarts use durable leases/fencing and one pgstore Store/pool.
- Desktop uses protected server APIs and existing tenant authorization.
- Closing Desktop does not stop server-owned Runs.
- No Desktop-local Autonomous worker, trigger processor or daemon.
- No local kubeconfig/interactive identity as Autonomous Execution Identity.
- Global control visibility is limited to deployment operators.
- UI renders Unknown/HeldUnknown/reconciliation accurately and does not claim success prematurely.
- File guarantees are not represented as Web HA guarantees.

## 7. Production Action allowlist

Наличие Action в Catalog не означает разрешение на Autonomous execution.

- Production allowlist remains empty throughout Phase 6.
- No Action is automatically admitted by lane completion or acceptance.
- `kubernetes.deployment.scale@1` remains disabled.
- No test-only adapter/config may leak into production composition.
- Infrastructure acceptance in Observe-only mode must not be described as permission for Autonomous Kubernetes side effects.

## 8. CI and quality evidence

Проверить и указать exact candidate SHA и результаты:

- `go test ./...`;
- `go vet ./...`;
- PostgreSQL integration/migration upgrade and rollback tests;
- File contract tests with documented single-process scope;
- race detector and relevant fuzz/property tests;
- CodeQL/security checks;
- CI;
- E2E Firefox/CSP;
- Credential integration;
- all required jobs completed (not skipped/pending).

Не объявлять успех по предыдущему SHA, по одному зелёному job или по developer report. Если инфраструктура недоступна, указать gap и не выдавать его за pass.

## 9. Документация и закрытие

Только после прохождения всех exit criteria:

- обновить ADR-0052 до Implemented только если каждый обязательный runtime/security/operational exit criterion действительно выполнен на integrated candidate SHA. Наличие инфраструктурных компонентов при отключённых Trigger ingress/Inbox worker или отсутствующем production ReceiptProcessor не позволяет объявить Phase 6 полностью Implemented; в таком случае оставить статус незавершённым и перечислить блокирующие зависимости;
- ADR-0072/0073 оставить Accepted и добавить только необходимые implementation notes;
- подготовить итоговый acceptance report с traceability: invariant → implementation path → test → CI job/SHA;
- удалить временные Phase 6 developer prompts после завершения и зафиксировать закрытие в ADR/report;
- сохранить ADR как долговременный архитектурный источник.

Не менять ADR, чтобы оправдать отклонение реализации от контракта.

## 10. Итог

Предоставить:

- merged PRs и merge commit SHAs A–F;
- integrated candidate SHA;
- evidence matrix по каждому exit criterion;
- dispatch transaction/linearization proof;
- security/concurrency/recovery results;
- migration history and schema status;
- CI jobs and exact SHAs;
- production allowlist proof;
- remaining limitations and explicit non-goals;
- sign-off verification.

Создать итоговый PR в `refactor`. Не закрывать Phase 6 при неполном CI, недоказанной atomic dispatch boundary, неработающих StopCriteria или любом fail-open пути.

## 11. Commit sign-off

Сохранять авторство и существующую DCO-практику проекта. Каждый автор отвечает за собственный sign-off; для чужих коммитов сохранять подпись их реального автора. Не требовать подпись Vadim для коммитов других разработчиков, не переписывать чужую историю и не менять DCO ради acceptance.

Lane G не может сама объявить Phase 6 принятой без независимого security review и выполнения всех обязательных exit criteria ADR-0052.


## D0 and atomic-boundary acceptance addendum

Lane G не начинает integrated acceptance, пока D0 не merged в `refactor` и не представлен dependency handoff с точными A/B/C API signatures и SHA.

### 1. Source/mapping/target provenance
- SourceRevision и mapping digest/revision, на которых событие было принято, durable-bound к receipt.
- Проверить Source-owned Target Binding: opaque Reference однозначно разрешается в server-owned SnapshotRef; изменение/удаление binding проходит CAS, Organization revision fence и Critical Audit, а не меняет задним числом уже принятый Receipt.
- Проверить, что fresh Kubernetes read выполняется под exact Plan-bound technical identity/credential binding, а не через user-session reader, ambient kubeconfig или интерактивного администратора. Сверить полный GVR/namespace/name/UID; ResourceVersion трактуется отдельно как action-specific precondition.
- Старый Receipt не может быть перенаправлен на новый Target Binding или mapping. При revoke/disable, stale revision, UID mismatch или ownership failure — fail closed; Kubernetes/API unavailability остаётся retryable и не переводит Receipt в Completed.
- Изменение/revoke/disable Source или mapping после Accept запрещает processing старого receipt; новый mapping не применяется к старому событию.
- MappingRevision отдельно существует только если mapping является independently mutable entity; иначе SourceRevision покрывает mapping, так как mapping входит в Source mutation digest.
- Reclaim/restart не теряет source/mapping provenance или receipt fencing.

### 2. Budget dimension semantics
- Action attempt counter становится Consumed в той же transaction, что и committed dispatch boundary.
- Consumed Attempt не переводится в HeldUnknown после boundary.
- HeldUnknown сохраняется только для dimensions, чья capacity должна оставаться зарезервированной до reconciliation (например, concurrent Run capacity).
- Повторная команда/Attempt не удваивает consume, release или settlement; другой Attempt учитывается отдельно.

### 3. StopCriteria linearizability
- Единица подсчёта — terminal Step, каждый Step максимум один раз, независимо от количества Attempts.
- Outcome writers и dispatch admission используют один canonical rollout advisory lock.
- Outcome writers захватывают lock до Run/Step/Attempt locks и используют lock-only API; полный GuardDispatchTx при записи outcome не вызывается.
- Активный Kill Switch не блокирует сохранение Failed/Unknown/reconciliation outcome.
- PostgreSQL tests на независимых connections доказывают, что threshold, достигнутый outcome writer, блокирует следующую dispatch boundary; concurrent ordering deterministic.
- Window `(now - WindowSeconds, now]` использует DB UTC timestamp после lock acquisition.

### 4. Atomic dispatch transaction proof
На реальном PostgreSQL доказать, что в одном tx находятся:
1. Lane C GuardDispatchTx и все advisory scope locks;
2. Organization revision fence FOR SHARE;
3. tx-bound committed Plan/revision validation;
4. Budget reservation consume/hold;
5. authoritative locked Run/Step/Attempt reads;
6. lease/fencing/cancellation checks;
7. DB clock + final Time Window/StopCriteria evaluation;
8. fenced Step CAS + durable dispatch receipt/evidence.

Все writers, защищающие security revision vector, должны использовать тот же Organization fence FOR UPDATE либо иметь отдельную доказанную tx-local lock/version check. Coverage matrix обязательна; aggregate revision counter сам по себе доказательством не является.

### 5. Replay and crash safety
- Только fresh successful commit может разрешить Runner.Invoke в текущем Engine call.
- Replay существующего dispatch receipt никогда не вызывает Runner.
- Ambiguous DB commit/readback не превращается в разрешение на повторный Runner.
- Crash после commit boundary, но до вызова Runner, не вызывает blind retry; при невозможности доказать отсутствие side effect используется Unknown/reconciliation.
- Ambiguous external outcome не запускается повторно без action-specific proof по ADR-0047.

### 6. Lock order and failure tests
Проверить единый порядок: control advisory scopes → Organization fence → Budget rows → Run → Step → Attempt/receipt → DB clock/final evaluation. Добавить независимые connection tests для Kill Switch vs dispatch, rollout outcome vs dispatch, policy/security mutation vs dispatch, last-unit Budget race, cancellation and lease takeover. Любая ошибка/timeout/unknown revision должна приводить к rollback и запрету Runner.

### 7. Local permission / identity negative proof
- Доказать, что Source ServicePrincipal и его Action Grant не обходят RequiredLocalPermissions: operate.
- Доказать, что processor principal с phase6.autonomous/receipt.process не может исполнять Action, а Source principal не может подменить processor при receipt processing.
- При отсутствии доказательства operate Action остаётся недоступным; не создавать synthetic grant, fake local user, ambient admin, credential fallback или test-only production wiring.
- Проверить, что AutonomousEvidence не строится из Trigger payload, HTTP request, UI state или утверждений processor. Все поля должны происходить из committed Plan и авторитетных server-side records.

D0 acceptance и D/G transaction proofs являются отдельными обязательными gates. Наличие unit tests для отдельных репозиториев не заменяет доказательство атомарности общей транзакции.
