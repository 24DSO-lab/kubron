# ADR-0046: Durable Run Engine, scheduling, recovery и lifecycle

- Статус: Implemented для общего Engine и текущих backend contracts; Desktop Autonomous boundary — незавершён
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0046…0050

## Единый Engine

Один Run Engine и одна Run/Step state machine используются Web и Desktop. Backend-specific repositories реализуют одинаковые доменные transitions. Не создавать второй engine, второй budget ledger или отдельную action pipeline.

- Web worker принадлежит серверному процессу/HA runtime, использует durable PostgreSQL claims/leases/fencing и продолжает работу независимо от браузера/Desktop.
- Desktop worker принадлежит процессу приложения. Он работает, пока приложение запущено, включая свёрнутое окно и заблокированную ОС; закрытие процесса прекращает выполнение. При следующем старте выполняется recovery/reconciliation. Нет системного daemon/autostart.
- File backend гарантирует только один Desktop process под process lock. Web/PostgreSQL поддерживает конкурентные реплики.
- UI/WebSocket — уведомления и представление; durable backend остаётся источником истины после reconnect.

## Run/Step и side effects

Каждый Run ссылается на committed Plan и immutable target/action facts. Каждый Step имеет durable state, lease/fencing, attempts и audit/evidence references. Worker не доверяет только локальному состоянию процесса.

Перед side effect выполняются: актуальная identity/credential/grant/delegation/ownership/policy validation, Approval, Action allowlist, target UID/preconditions, budget/controls, lease/fencing/cancel checks и durable Critical Audit intent. После dispatch обязательны fresh observation и action-specific verification.

- Kubernetes API success не равен доказанному postcondition.
- Timeout, потеря соединения, crash или ошибка записи outcome после возможного side effect означает Unknown/Recovery.
- Unknown не retry-ится вслепую. Сначала свежая observation и action-specific reconciliation.
- Cancellation запрещает новые Steps, но не обещает отменить уже отправленный Kubernetes request.
- Compensation — отдельный typed Action со своими authorization, preconditions, audit и verification.
- Multi-cluster execution использует parent Run и независимые cluster-scoped child Runs/sub-runs, отдельную Execution Identity на каждый cluster и видимый partial outcome. Distributed transaction не имитируется.

## Schedules

Schedule принадлежит Organization или Team, не creator. Creator сохраняется только как provenance. Desktop schedule работает локально в процессе Desktop и прекращается с ним; Web schedule выполняется server-side и не зависит от browser. Desktop и Web schedules не синхронизируются автоматически. IANA timezone, UTC event timestamps, стабильный occurrence key, bounded catch-up и отсутствие blind replay обязательны. Schedule trigger не является grant и перед каждым side effect требует обычных security checks.

## Retention и evidence

Run/Step history, Evidence и Critical Audit — разные потоки с разными access/retention rules. Active/unknown Runs, незавершённые side effects, approvals и records нужные для recovery не удаляются обычной retention cleanup. Удаление Run/Evidence не удаляет обязательный Critical Audit. Payloads минимизируются; secrets и полные чувствительные Kubernetes objects не сохраняются без явной необходимости и redaction.
