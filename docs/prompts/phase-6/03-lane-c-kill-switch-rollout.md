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

## D0 implementation handoff (2026-12-16)

The cross-lane correction is implemented on `phase6/lane-d0-cross-lane-corrections`:

- `pgstore.LockRolloutOutcomeTx(ctx, tx, scope)` acquires the same rollout advisory lock used by dispatch (rank 4). It is lock-only, caller-owned, does not inspect Kill Switch and must be called before any Run/Step/Attempt row lock.
- `pgstore.RecordRolloutStepOutcomeTx` requires that lock already be held in the same transaction. It appends a versioned outcome per Step: `failed`, `unknown` or `resolved`. It never opens a nested transaction.
- StopCriteria counts the latest version per Step, not Attempts. A later resolved/reconciled version supersedes an earlier Unknown/Failed for the rolling count. A stop latch already tripped remains monotonic for that rollout revision.
- The window is evaluated using PostgreSQL `clock_timestamp()` and the half-open interval `(now-window, now]`. The stop-state row is revision-bound and `GuardDispatchTx` denies the next dispatch when it is latched.
- `RunRepository.TransitionStepWithRollout` and `ReconcileInterruptedWithRollout` acquire the rollout lock before command/Run/Step locks, verify the server-owned `autonomy.RolloutBinding` against Plan digest and Step/action/target/identity bindings, then persist the outcome version with the Step CAS in one transaction. Outcome writers must not call `GuardDispatchTx`.
- New outcome/stop-state SQL remains in `lane_c_autonomy_controls.proposal.up.sql`; no active migration number is assigned in D0. These tables (`autonomy_kill_switches`, `autonomy_rollouts`, `autonomy_rollout_step_outcomes`, `autonomy_rollout_stop_state` and the history tables) are not part of the active schema and are therefore outside the G-2 protections of migration 0033 (TRUNCATE/append-only guards); the integrator must decide their TRUNCATE protection when the proposal is activated.

Lane D must construct `RolloutBinding` from the server-validated committed Plan and use these rollout-aware methods for every Step transition/reconciliation belonging to a rollout. Generic non-rollout Run APIs remain for manual Runs only.
