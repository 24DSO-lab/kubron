# Phase 6 — отчёт интегрированной приёмки (Lane G)

## Вердикт: НЕ ПРИНЯТО

Основная CI-матрица и браузерные E2E для текущего кандидата прошли. Приёмка остаётся открытой из-за отсутствия полного production receipt → Plan → Run доказательства, неразрешённого вопроса с локальным `operate` для Autonomous Action, нового medium CodeQL alert и отсутствия независимого security review. Production Action allowlist остаётся пустым; этот отчёт не разрешает Kubernetes mutation и не является security sign-off.

## Кандидат и CI

- PR: [#416](https://github.com/24DSO-lab/kubron/pull/416), base `refactor`, head `phase-6/lane-g-acceptance`.
- Проверенная ревизия: `a3c008df77e9fa1618f2dc57ed671d1dcee27a30`.
- Git tree: `5ad4ce394d7c278e56473869651a282ab323da87`.
- Локальный кодовый HEAD совпадает с PR head. Изменение в этой ревизии — только обновление acceptance report; CI evidence ниже относится к `a3c008d` до этого документационного изменения.
- Actions runs на этой ревизии: [CI](https://github.com/24DSO-lab/kubron/actions/runs/51513157542), [Chromium/Firefox/CSP E2E](https://github.com/24DSO-lab/kubron/actions/runs/51513157511), [CodeQL](https://github.com/24DSO-lab/kubron/actions/runs/51513157513), [OIDC/Keycloak](https://github.com/24DSO-lab/kubron/actions/runs/51513157577), [container/Helm](https://github.com/24DSO-lab/kubron/actions/runs/51513157907).
- Успешные CI jobs включают Go build/vet/test, Go race, golangci-lint, Windows Go, PostgreSQL 16 migrations, restore, frontend test/type-check/build, server build, Chromium+Firefox Playwright E2E с CSP, web/teams/HA E2E, OIDC/Keycloak, CodeQL, dependency и license checks, Helm и container install.
- CodeQL job завершился `success`, но добавил один новый medium alert: **Log injection**, `frontend/src/platform/events.web.ts:109`, на запись в лог значения `event`. Успешный статус job не устраняет alert; его нужно разобрать и закрыть либо документированно принять.
- В PR #416 пока нет опубликованных review-записей. Независимый security review не подтверждён.

## Оставшиеся acceptance-блокеры

| Область | Актуальное состояние | Что требуется для закрытия |
|---|---|---|
| Production receipt → Plan → Run | Добавлен PostgreSQL handoff test с конкурентным replay и реальными durable Plan/Run/Trigger/Identity/Audit хранилищами. Отдельный PostgreSQL test подтвердил сборку production Plan/Run services, processing verifier, identity/credential services, plan-bound target reader, dispatch boundary и evidence composition. Однако handoff test использует adapters для target facts и authorization; composition test проверяет wiring, а не полный receipt flow через все production resolvers. | Один интеграционный сценарий с явно настроенными processor/source principals, source, receipt, target snapshot, credential binding и grants, который проводит receipt через production target/facts/authorization/Plan/Run boundaries и проверяет replay и отказные пути. Внешний Kubernetes GET можно оставить контролируемой test dependency. |
| Production Action и локальный `operate` | `production.Production()` остаётся пустым. Встроенный mutating `kubernetes.deployment.scale@1` требует локальное permission `operate`; facts/Plan validation fail closed для ServicePrincipal. Action Grant не заменяет локальное permission. ADR-0077 остаётся Proposed. | Отдельное архитектурное решение по ADR-0077 и допустимому permission contract. До этого Action allowlist остаётся пустым, Runner dispatch и Autonomous Kubernetes mutation запрещены. |
| CodeQL alert | На текущем SHA найден новый medium Log injection alert на `events.web.ts:109`. | Исправить недоверенное значение в логировании и получить чистый CodeQL результат либо представить обоснованное решение о принятии риска. |
| Независимый security review | В PR #416 отсутствуют review-записи. | Независимая проверка Phase 6 trust boundaries, revision fences, receipt handoff и fail-closed поведения с зафиксированным результатом на актуальном SHA. |

Firefox/CSP больше не является открытым блокером: workflow `E2E (Chromium + Firefox, kind)` завершился успешно на текущей ревизии.

## Локальные подтверждения пользователя

Эти прогоны выполнены пользователем на рабочем дереве с локальной PostgreSQL:

- `TestNewWebAutonomousServicesComposesPostgresProductionBoundaries` — `ok`, 9.330s.
- `TestBuiltinCatalogHasNoCurrentlyAdmissibleAutonomousAction` — `ok`, 3.026s. Тест фиксирует, что встроенный planning-only Action требует `read`, а встроенный mutating Action требует `operate`.
- `go test ./internal/pgstore/...` — `ok`, 3.757s после добавления проверки Organization fence в dispatch boundary. В CI последующая Go test/race матрица также прошла на ревизии кандидата.

## Dispatch boundary и revision fence

Dispatch boundary берёт Organization fence `FOR SHARE`, затем сверяет fence revision с committed Plan до проверки отдельных фактов. Изменение любого зарегистрированного security writer, завершившееся до boundary, делает Plan устаревшим и запрещает dispatch; изменение, пересекающее boundary, сериализуется тем же fence. Проверка writer inventory и race matrix присутствуют в `internal/pgstore`; пользователь подтвердил PostgreSQL package run, а CI на текущем SHA прошёл Go test и race jobs.

Production Action allowlist при этом остаётся пустым, поэтому CI и dispatch-boundary tests не являются разрешением на внешнюю Autonomous Kubernetes mutation.

## Прочие ограничения приёмки

- Полный позитивный Autonomous dispatch до Runner не демонстрируется, пока не разрешён локальный `operate` contract и не включён отдельно одобренный Action.
- Зелёная CI матрица подтверждает автоматические проверки на указанном SHA; она не заменяет независимый security review.
- Выводы этого отчёта относятся только к `a3c008df77e9fa1618f2dc57ed671d1dcee27a30`. После изменения head SHA соответствующие проверки и отчёт нужно обновить.
