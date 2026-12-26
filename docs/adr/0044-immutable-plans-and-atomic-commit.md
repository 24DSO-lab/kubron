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

## Revision Fence coverage and locking

Revision vector records the exact revisions for Target Group, Action Catalog, Autonomy Policy/Profile/Binding, Identity, CredentialBinding, Credential, Grant and Delegation. Other facts that affect evaluation — Organization/Team/User/Membership/group mapping and Cluster ownership — are covered by the owner domain's common fence. A missing source or a writer that cannot prove fence participation blocks Plan Commit.

- Web/PostgreSQL: every relevant writer acquires the Organization fence for update and changes the domain record plus fence in the same transaction. Database row triggers provide a second line of defence for direct SQL and maintenance paths; statement-level TRUNCATE guards prevent bypassing row triggers. CommitPlan acquires the Organization fence FOR UPDATE, validates the complete vector and immutable target snapshot, then writes Plan and idempotency receipt in the same transaction. Final execution dispatch acquires the fence in share mode and retains it through the boundary commit.
- Desktop/File: all relevant domain writers and Plan Commit use the same per-store Revision Coordinator under the exclusive process lock. Durable journal/atomic replacement is the linearization boundary. A separately created coordinator or uncoordinated writer invalidates the guarantee and must fail closed.
- The fence is intentionally coarse-grained. It may reject unrelated concurrent commits within one Organization, but it prevents phantom changes and TOCTOU. It is not a substitute for individual domain revisions or per-side-effect revalidation.
- PostgreSQL and File guarantees are intentionally different: PostgreSQL supports HA transactions; File supports one process only. Neither backend creates a distributed transaction with Kubernetes.
