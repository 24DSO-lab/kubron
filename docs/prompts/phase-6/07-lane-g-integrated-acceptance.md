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

- обновить ADR-0052 статус Phase 6 Implemented с краткой ссылкой на acceptance evidence;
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

Сохранять авторство. Для каждого нового коммита Vadim добавляет после пустой строки:

`Signed-off-by: Vadim <vmilyash@mts.ru>`

Для коммитов других реальных авторов сохранять их собственные sign-off; не переписывать чужую историю.

Lane G не может сама объявить Phase 6 принятой без независимого security review и выполнения всех обязательных exit criteria ADR-0052.
