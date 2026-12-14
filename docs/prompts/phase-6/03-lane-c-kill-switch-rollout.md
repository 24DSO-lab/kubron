# Phase 6 — Prompt 4: Lane C — Kill Switch & Staged Rollout

## Цель

Реализовать централизованный deny-only Kill Switch и управляемое поэтапное включение Autonomous execution. Основа: ADR-0073.

## Часть 1. Kill Switch

Поддержать scopes:
- Global;
- Organization;
- Cluster;
- exact Action ID + Version.

Активность любого применимого scope запрещает dispatch.

Реализовать authoritative durable state, monotonic revision, versioned state transitions, actor/timestamp/reason code, audit trail, enable/disable и безопасную проверку актуального состояния.

Kill Switch не может выдавать разрешения, обходить Policy, Grants/Delegations, Approval, Kubernetes RBAC или расширять Action allowlist.

## Часть 2. Dispatch Race Semantics

Kill Switch проверяется непосредственно перед каждым side effect.

Совместно с Lane D определить и реализовать точную linearization boundary с учётом существующих lease/fencing и dispatch marker.

- stale revision, unavailable storage или ambiguous state → deny;
- включение Kill Switch до dispatch boundary → запрет dispatch;
- уже отправленный внешний запрос не объявлять отменённым;
- Unknown обрабатывать по ADR-0047.

Нельзя обещать остановку уже отправленного Kubernetes request.

## Часть 3. Staged Rollout

Реализовать состояния:

1. Observe-only — оценка и audit без Autonomous side effects.
2. Canary — только явно перечисленные exact Targets и разрешённые Action versions.
3. Controlled Expansion — только через явные revisions Policy/Profile и target allowlist.

Не использовать случайное процентное распределение.

Каждый этап имеет явные ограничения, revision, audit provenance, критерии остановки и возможность остановить дальнейший dispatch. Откат конфигурации не означает автоматическую компенсацию уже совершённых Kubernetes side effects.

## Тесты

Каждый Kill Switch scope, комбинации scopes, stale revision, unavailable storage, concurrent enable/dispatch, race на dispatch boundary, restart, audit failure, Observe-only, exact-target Canary, Controlled Expansion и запрет случайного процентного rollout.

## Ограничения и результат

Не менять Run Engine и Budget Ledger. Не вводить автоматический rollback. Не включать Actions автоматически.

Менять только файлы Lane C из Prompt 1. Shared SecurityGate integration выполняет Lane D.

Результат — durable Kill Switch и rollout controls с race/failure tests, PR в `refactor`.

Каждый commit message обязательно заканчивать:

`Signed-off-by: Vadim <vmilyash@mts.ru>`
