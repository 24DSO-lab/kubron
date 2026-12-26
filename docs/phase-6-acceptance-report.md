# Phase 6 — отчёт интегрированной приёмки (Lane G)

## Вердикт: НЕ ПРИНЯТО для live Autonomous Kubernetes execution

Проверка актуального `refactor` после merge PR #437 (merge commit `d67baa4f5ad4a795d362b91b2b0722061267389b`) устранила ряд прежних оснований для отказа. Положительный PostgreSQL путь Receipt → Plan → Run с LocalPermissionGrant теперь реализован и проверен. Однако это ещё не доказывает фактический production Runner invocation или Kubernetes mutation: production Action allowlist остаётся намеренно пустым.

## Что теперь подтверждено кодом и тестами

| Область | Текущее состояние | Доказательство |
|---|---|---|
| Receipt canonical digest | Implemented; canonical digest повторно вычисляется из authoritative receipt при Run creation | `trigger.ReceiptDigest`, `validateAutonomousRunReceiptTx` |
| Trigger → Plan | Production facts/target resolver, processor verifier и receipt processor существуют; Plan commit повторно валидирует Source/receipt/processor в одной tx | `cmd/kubron-server/main.go`, `internal/webphase6/dispatch.go`, `internal/pgstore/trigger.go` |
| LocalPermissionGrant | Implemented; revision входит в Plan vector и проверяется повторно | ADR-0077, PR #437 |
| Plan → Run | Положительный PostgreSQL путь, approval и Run-level Budget reservation в транзакции Run/Steps | `TestPostgresAutonomousLocalPermissionDispatchEndToEnd`, `internal/pgstore/run.go` |
| Dispatch boundary | Fresh boundary атомарно потребляет Action-attempt Budget, меняет Step/Attempt, сохраняет evidence/receipt и возвращает `AuthorizesRunner` | `CommitDispatchBoundary`, `TestPostgresAutonomousLocalPermissionDispatchEndToEnd` |
| Revocation/expiry race | Истечение LocalPermissionGrant во время ожидания блокировки приводит к отказу без изменения Step/Attempt/Budget | `TestPostgresAutonomousLocalPermissionExpiryWhileDispatchWaitsForRunLock` |
| Migrations | 0032–0042 активны и непрерывны | `internal/pgstore/migrations/`, PostgreSQL 16 CI |
| Lane F observation API | Run/Step/configuration read APIs с allowlisted DTO и tenant checks присутствуют | `internal/webphase6/observation_http_integration_test.go` |

## Что не доказано и почему verdict остаётся НЕ ПРИНЯТО

1. **Production Action allowlist пуст.** `internal/run/engine/production/registry.go: Production()` возвращает пустой registry. `ScaleRegistry` существует, но не используется production composition. Поэтому production Engine не может вызвать adapter для `kubernetes.deployment.scale@1`.
2. **Нет положительного Autonomous Engine → Runner → Kubernetes API E2E.** Текущий positive test вручную готовит Step/Attempt/Budget reservation и вызывает `CommitDispatchBoundary`; он проверяет `AuthorizesRunner`, но не вызывает `Runner.Invoke` и не выполняет mutation.
3. **Trigger ingress условен.** `cmd/kubron-server/main.go` регистрирует ingress и Inbox worker только при заданных `Phase6ProcessorPrincipals` и успешно собранной `AutonomousEvidence`. Это fail-closed behavior, а не безусловное включение.

Пустой allowlist — намеренная безопасность Phase 4, а не дефект, который следует обходить в Lane G. Для live execution требуется отдельное решение и review по activation конкретного Action adapter, с подтверждением Plan-bound identity, independent Kubernetes Authorization API evidence, typed ActionPreflight, SecurityGate, budget, audit и recovery. Не включать allowlist в рамках этого документационного обновления.

## CI — PR #437

PR #437 merged в `refactor`; head `fb755d55de34281508b315149066132d8d7cb999`, merge commit `d67baa4f5ad4a795d362b91b2b0722061267389b`.

- Полный PR CI: [run 51916646784](https://github.com/24DSO-lab/kubron/actions/runs/51916646784) — Go build/vet/test, Windows Go, PostgreSQL 16 migrations, Go race, frontend, lint, HA, web/PostgreSQL Teams, Playwright/kind, Argo CD/Flux и остальные обязательные jobs завершились успешно.
- CodeQL: [run 51916646797](https://github.com/24DSO-lab/kubron/actions/runs/51916646797) — success.
- Firefox CSP E2E: [run 51916646796](https://github.com/24DSO-lab/kubron/actions/runs/51916646796) — success.
- Keycloak integration: [run 51916646799](https://github.com/24DSO-lab/kubron/actions/runs/51916646799) — success.
- DCO job skipped; DCO policy и подписи не менялись.

## ADR status recommendation

- ADR-0074 — Implemented: cross-lane transaction contracts, Run-level Budget lifecycle, atomic dispatch boundary и targeted concurrency tests реализованы.
- ADR-0076 — Implemented: canonical digest, Plan provenance binding и transaction-bound recomputation реализованы.
- ADR-0077 — Implemented / Accepted: LocalPermissionGrant implemented и покрыт PR #437.
- Phase 6 overall — Not Accepted для live Autonomous Kubernetes execution до отдельного production Action activation и сквозного Runner/Kubernetes mutation acceptance.
