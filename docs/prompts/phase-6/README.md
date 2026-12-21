# Phase 6 — Developer Prompts

Эти prompts описывают реализацию Phase 6 по ADR-0072, ADR-0073 и ADR-0052.

## Состав

| Prompt | Назначение | Зависимости |
|---|---|---|
| [00 — Architecture & Contract Freeze](00-architecture-contract-freeze.md) | Аудит и фиксация shared contracts, file ownership и consistency boundaries | Первый |
| [01 — Lane A: Trusted Trigger Ingress](01-lane-a-trusted-trigger-ingress.md) | Trusted Source, authentication, durable inbox, deduplication, target resolution | После утверждения Prompt 00 |
| [02 — Lane B: Budget & Time Enforcement](02-lane-b-budget-time-enforcement.md) | Durable budgets, atomic reservation, timezone и DST | После утверждения Prompt 00 |
| [03 — Lane C: Kill Switch & Rollout](03-lane-c-kill-switch-rollout.md) | Deny-only Kill Switch, dispatch race semantics, staged rollout | После утверждения Prompt 00 |
| [04 — Lane D: Plan/Run/SecurityGate](04-lane-d-plan-run-securitygate-integration.md) | Интеграция trigger, Plan, Run и всех security gates | После A/B/C |
| [05 — Lane E: Web Runtime](05-lane-e-web-runtime.md) | Server-side processing, Web HA и recovery | После D |
| [06 — Lane F: Desktop](06-lane-f-desktop-configuration-observation.md) | Управление конфигурацией и наблюдение, без локального Autonomous execution | После D; параллельно E |
| [07 — Lane G: Integrated Acceptance](07-lane-g-integrated-acceptance.md) | Сквозная приёмка, security review и закрытие Phase 6 | После A-F |

## Рекомендуемая организация

1. Сначала выполнить Prompt 00 и утвердить контракты.
2. Затем выполнять Lanes A, B и C параллельно, строго соблюдая file ownership.
3. После merge A/B/C выполнить Lane D.
4. После merge D выполнять E и F параллельно.
5. После интеграции всех lanes выполнить G.

## Общие обязательные правила

- ADR-0072 и ADR-0073 являются нормативной архитектурой; смысл ограничений нельзя менять ради удобства реализации.
- Не создавать второй Run Engine. Переиспользовать существующие Plan/Run/Step, leases, fencing, Critical Audit, verification и reconciliation.
- Не менять Phase 5 Assisted semantics.
- Trigger — provenance/reason to evaluate, а не permission или capability.
- Не включать production Actions автоматически. Для каждой Action требуется отдельный reviewed production allowlist/risk/verification/recovery gate.
- Неизвестное, stale, unavailable или ambiguous security state означает fail-closed.
- Первая версия не включает schedules, periodic tasks, Desktop-local triggers, cross-cluster orchestration, Goal decomposition, arbitrary shell/kubectl/scripts, dynamic plugins, automatic rollback или unrestricted Autonomous mode.
- Desktop не выполняет server-owned Autonomous Runs и не получает daemon.
- Каждый commit message обязан содержать trailer:

  `Signed-off-by: Vadim <vmilyash@mts.ru>`

## Статус

Prompts — рабочие задания для разработки, а не свидетельство реализации или принятия Phase 6. ADR-0052 можно переводить в Implemented только после выполнения exit criteria и интеграционной приёмки.
