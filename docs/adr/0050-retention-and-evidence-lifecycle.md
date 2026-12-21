# ADR-0050: Retention Run/Step, Evidence и Critical Audit

- Статус: принято (ретроспективная фиксация ранее согласованной модели); Phase 4: ограничения соблюдены, cleanup вне объёма (см. ADR-0052)
- Дата: 2026-11-28
- Связано: ADR-0007, ADR-0008, ADR-0012, ADR-0022, ADR-0038, ADR-0044…0049; Execution Identity & Durable Operations Design

## Контекст

Operation history, evidence и audit имеют разные цели, чувствительность, доступ и сроки хранения. Удаление истории выполнения не должно стирать обязательный security audit или evidence, необходимое для расследования и reconciliation. Retention также не может удалять активные операции и approvals.

## Решение

1. Organization задаёт настраиваемую retention policy для Run/Step history и связанных execution records. В этой модели retention ownership находится на уровне Organization; отдельная Team-level настройка не вводится без нового архитектурного решения.
2. Retention учитывает классы данных, срок, объём, завершённость Run, активные approvals и необходимость reconciliation. Незавершённые Run, unknown outcomes, активные approvals и записи, нужные для recovery, не удаляются обычной retention cleanup.
3. Evidence — отдельный доменный поток/объект со своим owner, access checks и retention policy. Run хранит references и provenance, а не произвольные копии больших payloads.
4. Critical Audit — отдельный обязательный поток с собственными правилами retention. Удаление/архивация Run, Step или Evidence никогда не удаляет обязательные audit records.
5. Retention Run/Step, Evidence и Audit не объединяется в одну настройку или одну операцию очистки. У каждого домена свои authorization, audit и cleanup semantics.
6. Audit retention не может быть ослаблен через обычную пользовательскую очистку истории. Legal hold, export, точные сроки и требования конкретной юрисдикции требуют отдельной реализации/политики и не должны трактоваться как разрешение удалять audit по умолчанию.
7. Evidence и Run payloads минимизируются. Секреты, plaintext credentials, токены и неограниченные Kubernetes object payloads не сохраняются в Plan/Run/Step/Audit.
8. Очистка выполняется tenant-scoped, идемпотентно и не должна нарушать ссылки, необходимые для active reconciliation. Все административные изменения retention и фактические удаления подлежат аудиту.

## Альтернативы

- Один общий TTL для Run, Evidence и Audit.
- Удаление audit вместе с Run history.
- Удаление unknown/active Run по возрасту.
- Хранение полного Kubernetes object payload для удобства UI.

Отклонены из-за потери расследуемости, нарушения recovery и избыточного хранения чувствительных данных.

## Последствия

- Нужны отдельные retention contracts и cleanup jobs для Run/Step, Evidence и Audit.
- Организационная retention policy должна быть частью администрирования и аудита.
- Точные сроки, legal hold, export и deletion approvals должны быть уточнены до production retention rollout.

## Phase 4 retention clarification (2026-12-06)

1. Retention applies only after a Run is terminal and all Step outcomes are settled. queued, running, verifying, blocked, cancel_requested, interrupted and unknown Runs are protected from ordinary cleanup. Any Run/Step/Attempt/audit reference required to reconcile an external outcome is protected regardless of age.
2. An idempotency tombstone (owner scope, key, request digest, Run ID) outlives the full Run payload for at least the configured idempotency horizon. Cleanup cannot permit an old retry to create a duplicate Run. The exact horizon is a product/organization retention setting to be specified before production cleanup is enabled; absent a configured safe horizon, retain the tombstone.
3. Critical Audit is never deleted as a side effect of Run/Step retention. Run/Step keep opaque EventID references; deleting history does not delete or rewrite Critical Audit.
4. Evidence required for verification/reconciliation is retained until the owning Run/Step is terminal and its reconciliation retention requirement has elapsed. Evidence remains independently authorized and tenant-scoped; Run records store references and digests only.
5. Phase 4 defines no retention cleanup worker or destructive deletion API. Retention execution is a later separately gated implementation; this clarification constrains its future behavior.

## Phase 4 conformance (2026-12-08)

- Phase 4 adds no cleanup, purge or retention worker, and nothing in the Run Engine deletes Run, Step, Attempt, Evidence or Critical Audit records, so no non-terminal Run or unknown outcome can be removed as a side effect.
- The Run Engine stores only opaque identifiers, digests and safe codes. The encoded provisional result holds the result, resource revision, verification time and a safe reason code; it holds no input values, credentials or provider response bodies.
- Critical Audit is used append-only through the existing recorders: intent before any dispatch, outcome after verification, idempotent re-append during recovery.
