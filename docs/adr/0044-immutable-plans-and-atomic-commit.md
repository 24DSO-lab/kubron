# ADR-0044: Immutable Plans, Approval binding и atomic Plan Commit

- Статус: Implemented
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0044, 0045, 0062, 0068

## Plan

Plan — immutable snapshot конкретного исполнения. Он фиксирует Operation/Action IDs+versions, canonical inputs digest, immutable Target Snapshot, per-cluster Execution Identity bindings, initiator/trigger provenance, authorization facts, Action Catalog version, полный per-Action Autonomy decision, approval requirements, revisions и expected postconditions/recovery metadata.

Plan не содержит credentials, kubeconfig, tokens или secrets. Credential binding хранится как opaque reference и exact version. Plan digest покрывает все security-relevant поля; canonicalization детерминирована и versioned.

Изменение любого существенного факта — target, Action version, identity/binding, ownership, grant/delegation, policy/profile/binding, catalog или precondition — требует нового Plan и повторного approval. Старый Plan не редактируется.

## Approval

Approval привязывается к точному Plan digest, Target Snapshot, Execution Identity binding, policy revision, risk context и expiry. Он не является переносимым capability token. Обязательные separation-of-duties/quorum правила нельзя ослабить UI или Autonomous mode. Plan commit не означает автоматического разрешения side effect.

## Atomic Plan Commit

- Evaluate и Commit разделены во времени; поэтому Plan Commit обязан проверить полный revision vector и записать immutable Plan/idempotency receipt на одной consistency boundary.
- Web/PostgreSQL использует Organization Revision Fence и одну DB transaction; все охватываемые writers обновляют fence в той же транзакции.
- Desktop/File использует один shared per-store Revision Coordinator, process lock, durable journal и atomic replacement. Гарантия single-process; multi-process/HA не заявляется.
- Все участвующие mutable domains обязаны участвовать в fence/coordinator. Неизвестная revision, неподключённый writer, incomplete list или недоступность источника — отказ.
- Commit idempotency key связан с canonical request digest. Тот же key+digest возвращает тот же committed Plan; тот же key с другим digest — conflict.
- Critical Audit intent предшествует commit, outcome подтверждается durable. Неизвестный audit/commit outcome разрешается readback по тому же ключу; новый commit вслепую запрещён.
- Plan Commit не является транзакцией с Kubernetes API. Перед каждым side effect выполняется свежая SecurityGate revalidation.

## Совместимость

Старые immutable Plans могут читаться по своей schema/digest version. Они не получают новые permissions или новые способы исполнения только за счёт обновления приложения.
