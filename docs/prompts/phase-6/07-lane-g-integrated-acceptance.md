# Phase 6 — Prompt 8: Lane G — Integrated Acceptance & Security Review

## Цель

Провести полную интеграционную приёмку Phase 6. Доказать, что lanes A-F работают как единая безопасная система.

Основа: exit criteria ADR-0052, ADR-0072 и ADR-0073.

## 1. Полный flow

Проверить:

Trusted Source Event → Authentication → Deduplication → Target Resolution → Draft Plan → Policy Evaluation → Immutable Commit → Durable Autonomous Run → SecurityGate → Budget/Time/Kill Switch → Critical Audit → Dispatch → Independent Verification → Reconciliation/Settlement.

Проверить отсутствие обходных путей.

## 2. Security acceptance

Обязательно проверить spoofed/revoked Source, replay, digest conflict, tenant isolation, target substitution, arbitrary Action injection, credentials injection, Execution Identity substitution, Grant/Delegation bypass, missing Policy/Approval, stale revisions, RBAC denial, Budget exhaustion, Time Window violation, DST gap/fold, Kill Switch races, stale lease/fencing, Critical Audit failure и ambiguous storage/dispatch outcome.

Все отрицательные сценарии должны fail closed.

## 3. Concurrency и recovery

Проверить concurrent trigger delivery, concurrent budget reservation, multiple Web workers, restart during trigger processing, Plan Commit и Run execution, lease takeover, duplicate recovery, ambiguous database transaction, Unknown outcome и Kill Switch during multi-Step Run.

Не должно быть двойного dispatch вследствие replay или recovery.

## 4. Web/Desktop acceptance

Доказать:
- Web Runtime владеет Autonomous Runs;
- Desktop управляет разрешённой конфигурацией и наблюдает Runs;
- закрытие Desktop не останавливает server-owned Runs;
- Desktop не выполняет Autonomous Runs локально;
- daemon не появился;
- tenant authorization соблюдается.

## 5. Production Action allowlist

Наличие Action в Catalog не означает разрешение на Autonomous execution.

Ни одна Action не включается автоматически в рамках Phase 6 acceptance. Для каждой production Action нужен отдельный reviewed allowlist/risk/verification/recovery gate. `kubernetes.deployment.scale@1` не включать автоматически.

Если production allowlist остаётся пустым, Phase 6 infrastructure может быть принята в Observe-only режиме, но нельзя заявлять, что Autonomous Kubernetes side effects разрешены.

## 6. CI и качество

Полный CI, обязательные integration tests, PostgreSQL tests на поддерживаемой версии, File contract tests, race detector, relevant fuzz/property tests, CodeQL/security checks, Web/Desktop E2E. Не должно быть временных bypasses и test-only production adapters.

Нельзя объявлять проверку успешной, если обязательный job пропущен или не завершился.

## 7. Документация и закрытие

После успешной приёмки:
- обновить ADR-0052: Phase 6 Implemented;
- обновить статусы ADR-0072 и ADR-0073;
- добавить краткие implementation notes в ADR;
- удалить временные Phase 6 developer prompts после завершения;
- сохранить ADR как постоянный источник архитектурных решений;
- подготовить итоговый acceptance report с доказательствами по каждому exit criterion.

## 8. Итог

Предоставить merged PRs, merge commits, CI results, выполненные exit criteria, оставшиеся ограничения, security review и подтверждение отсутствия несанкционированного расширения production Action allowlist.

Phase 6 закрывать только при выполнении всех обязательных exit criteria ADR-0052.

Создать итоговый PR в `refactor`. Не закрывать Phase 6 при неполном CI или недоказанном security gate.

Каждый commit message обязательно заканчивать:

`Signed-off-by: Vadim <vmilyash@mts.ru>`
