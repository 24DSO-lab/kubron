# Phase 6 — Prompt 5: Lane D — Autonomous Plan/Run/SecurityGate Integration

## Цель

Интегрировать Trusted Trigger, Budget, Time Window и Kill Switch в существующие Plan/Run/SecurityGate contracts.

Это центральная интеграционная задача Phase 6.

Основа: ADR-0042, 0044, 0045, 0046, 0047, 0056, 0057, 0062, 0068, 0071, 0072, 0073.

## Основной flow

Trusted Trigger → Authentication → Durable Deduplication → Target Resolution → Fresh Draft Plan → Policy Evaluation → Plan Commit → Durable Autonomous Run → Existing Run/Step Engine → SecurityGate → Critical Audit Intent → Final Security Revalidation → Dispatch → Independent Verification → Audit Outcome → Settlement/Reconciliation.

Прямого Trigger → Kubernetes dispatch быть не должно.

## Autonomous Run Creation

Создать отдельную типизированную server-side команду для Autonomous Run creation. Она:
- принимает только проверенный trigger receipt;
- ссылается на свежий committed immutable Plan;
- сохраняет exact Plan ID+digest, trigger provenance и tenant ownership;
- idempotent;
- не доступна как клиентский bypass;
- не impersonate interactive user.

Существующий Phase 4/5 manual CreateRun authorization не менять.

## Identity Separation

Разделить authenticated Source Principal, trigger processing service identity и per-cluster Execution Identity. Никакого наследования прав между ними.

Execution Identity должна иметь собственные действующие Grant/Delegation, credential binding и Kubernetes RBAC.

## SecurityGate

Перед каждым side effect проверять:
- tenant ownership;
- immutable Plan ID+digest;
- exact Action ID/version;
- explicit Autonomous decision;
- Policy/Profile/Binding revisions;
- Grant/Delegation;
- Execution Identity и credential binding;
- Approval requirements;
- exact target identity и UID;
- свежие preconditions;
- Budget reservation;
- Time Window;
- Kill Switch;
- production Action allowlist;
- lease/fencing;
- cancellation state;
- Critical Audit intent.

Все неизвестные, stale, unavailable и ambiguous facts означают deny.

## Важные условия

1. Отсутствие Policy означает Observe/deny.
2. Autonomous не отменяет обязательный Approval.
3. Trigger не может выбирать Action, credentials, tenant, Execution Identity или расширенный target scope.
4. Budget reservation подтверждается до dispatch.
5. Unknown outcome не освобождает budget автоматически.
6. Повторный запуск не создаёт второй Run для того же accepted trigger receipt и Plan digest.
7. Никакого blind retry.
8. Никакого fallback на Assisted.
9. Никакого параллельного Execution Engine.

## Тесты

End-to-end и contract tests: trigger→Plan→Commit→Run, повторная обработка, digest conflict, tenant/identity substitution, отсутствие Policy/Approval, revoked Grant/Delegation, credential revocation, target UID change, исчерпанный Budget, закрытое Time Window, активный Kill Switch, stale lease/fencing, Critical Audit failure, ambiguous dispatch outcome и recovery после restart.

## Ограничения и результат

Не менять существующие Run/Step state machines без отдельного обоснования. Не менять Phase 5. Не включать production Actions.

Результат — единый безопасный Autonomous Plan/Run integration поверх существующего Engine, тесты и PR в `refactor`.

Каждый commit message обязательно заканчивать:

`Signed-off-by: Vadim <vmilyash@mts.ru>`
