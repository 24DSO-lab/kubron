# Phase 6 — Prompt 2: Lane A — Trusted Trigger Ingress

## Цель

Реализовать безопасный серверный приём доверенных событий — единственного допустимого инициатора Autonomous Run первой версии Phase 6. Основа: ADR-0072.

## Реализовать

1. **Trusted Source Registry**
   - регистрация источников и привязка Source к Organization;
   - сопоставление с существующим ServicePrincipal;
   - enable/disable/revoke и проверка актуального состояния источника.

2. **Authentication boundary**
   - проверяемая идентичность источника и целостность сообщения;
   - защита от подмены;
   - отказ для неизвестных и отключённых источников.
   - Механизм аутентификации выбрать после аудита существующей инфраструктуры.

3. **Типизированный Trigger contract**
   - SourceID, OrganizationID, TriggerID;
   - EventType/EventVersion, ObservedAt;
   - TargetReference, CorrelationID, PayloadDigest.
   - Payload не может задавать произвольные Action inputs, credentials, Execution Identity, Grant, Delegation, Approval или scope override.

4. **Durable Trigger Inbox**
   - tenant-scoped key: OrganizationID + SourceID + TriggerID;
   - canonical payload digest и durable processing receipt;
   - atomic reservation, replay protection, stale/out-of-order handling;
   - одинаковый ключ и digest возвращает существующий receipt;
   - одинаковый ключ с другим digest — security conflict;
   - ambiguous storage outcome разрешается чтением по тому же ключу.

5. **Target Resolution**
   - использовать trusted owner/catalog resolvers;
   - проверять Organization и Cluster ownership;
   - выполнять свежий Kubernetes read;
   - точная identity: ClusterID + API Group + Version + Kind + Resource + Namespace + Name + UID;
   - никакого fallback по имени;
   - первая версия — один exact target на один Plan.

6. **Server-side Action mapping**
   - Source + EventType + EventVersion определяет Action candidates;
   - только заранее настроенные кандидаты;
   - Action Catalog и Policy остаются независимыми gates.

## Тесты

Неизвестный/revoked Source, spoofing, повреждённое сообщение, duplicate с тем же и другим digest, конкурентная доставка, replay, stale/out-of-order event, ambiguous storage result, tenant isolation, подмена target UID и попытка расширения scope через payload.

## Запрещено

- Прямой Kubernetes dispatch или создание Run напрямую из event payload.
- In-memory deduplication и обещания exactly-once.
- Использование Source Principal как Execution Identity.
- Desktop-local trigger ingestion.

## Владение и результат

Менять только файлы Lane A, определённые Prompt 1. Не менять Run Engine, Budget Ledger и Kill Switch contracts.

Создать production-quality Trigger Ingress с durable semantics, тестами и PR в `refactor`. Не включать production Actions автоматически.

Для каждого нового коммита, созданного Vadim, после пустой строки добавлять отдельный trailer:

`Signed-off-by: Vadim <vmilyash@mts.ru>`

Для коммитов других разработчиков сохранять их собственные sign-off; не переписывать авторство.

## Tenant isolation and migration hand-off

- `GetSourceByKeyID` is tenant-scoped in SQL: the lookup always filters by both `organization_id` from the current `Store` and the supplied `key_id`. A KeyID belonging to another organization is indistinguishable from an unknown KeyID (`ErrNotFound`); database failures remain unavailable errors.
- The PostgreSQL Trigger Ingress schema is retained as a **proposed migration**, not an executable migration. Its current filename `0035_trigger_ingress` is provisional (it was `0033` until the D0 migration `0033_immutable_evidence_truncate` took that number) and it is not registered by `pgstore.Migrations()` / `migrate.Load`. The proposal owns its own TRUNCATE triggers (`trigger_sources_revision_fence_truncate`, `trigger_inbox_no_truncate`); its down removes them first, so rollback order is proposal 0035 → active 0034 → 0033 → 0032.
- The up/down SQL is kept under `internal/pgstore/migration-proposals/`. Lane E's migration integrator must review the complete migration set and D-14, then assign the final version and move the proposal into the executable migration directory as part of integration. Lane A does not assign a replacement version or apply this schema.


## D0 correction — immutable source/mapping processing snapshot

Перед передачей trigger в Plan processor обеспечить следующие дополнительные гарантии:

1. `Source.Mappings` остаётся частью versioned `Source`; текущий `MutationDigest` покрывает полный Source, включая mappings. Каждая mutation Source или mapping обязана увеличивать Source.Revision. Не вводить отдельный MappingRevision, пока mapping не станет независимо хранимой сущностью.
2. Durable receipt/processing context обязан сохранять SourceRevision, на которой событие прошло authentication, canonical mapping digest, source principal reference и receipt fencing epoch. Нельзя восстанавливать эти значения из нового event payload.
3. Перед Plan creation перечитать authoritative Source и проверить Enabled state, Organization/Source/principal binding, точный SourceRevision и mapping digest, а также подтверждённый Critical Audit outcome source mutation.
4. Если Source или mapping изменились, источник disabled/revoked либо audit outcome неизвестен после Accept, старый receipt не может применить новое mapping. Завершить processing как rejected/denied с безопасным reason code; не создавать Plan/Run.
5. Если mapping в будущем станет самостоятельной сущностью с независимым lifecycle/CAS, только тогда ввести отдельный monotonic MappingRevision и включить её в receipt/provenance.
6. Processor-facing API должен возвращать immutable typed snapshot (Trigger + Receipt + source/mapping revision evidence + principal + fencing epoch), а не mutable Source/map.

Обязательные regression tests: source mutation после Accept; mapping change после Accept; disable/revoke после Accept; restart/reclaim с тем же receipt; concurrent Claim/fencing takeover; same key/different digest; tenant isolation; ambiguous receipt write/readback.

D0 владеет необходимыми corrective changes в `internal/trigger/**` и `internal/pgstore/trigger.go`. Не менять Run Engine, Budget или Kill Switch реализации в Lane A.

## D0 implementation handoff (2026-12-16)

The cross-lane correction is implemented on `phase6/lane-d0-cross-lane-corrections`:

- `trigger.Receipt` now persists the immutable accepted-source snapshot: SourceRevision, canonical MappingDigest, principal reference, source MutationID, successful source and principal Critical Audit event IDs, KeyID and safe event metadata. Mappings remain in the Source revision domain; do not introduce a separate MappingRevision.
- `TriggerBackend.Accept` captures the snapshot under source/principal locks. `Claim` pre-reads the inbox receipt, locks source and principal, validates exact provenance, then locks the inbox row. This preserves source/principal → inbox lock order and fails closed on mutation, disable or revoke.
- `trigger.Ingress.ProcessingContext` reloads the durable receipt and authoritative source, checks the current lease/fencing epoch and exact snapshot, and returns a typed immutable context with copied mapping candidates. `ValidateProcessingContext` is a preflight; `TriggerBackend.ValidateProcessingContextTx` is the final same-transaction check, taking Organization fence `FOR SHARE`, Source/principal and inbox row locks through Plan commit, and checking the lease against DB `clock_timestamp()`. This prevents source/principal mutation and claim takeover between validation and Plan commit.
- Do not expose a mutable `Source` or its map from ProcessingContext. Never rebind an accepted event to a newer Source revision.
- Tests cover mapping mutation between acceptance and processing, disable/revoke after acceptance, durable recovery, source revision/digest persistence, and claim takeover through an independent PostgreSQL pool.

The current repository has no Trigger-to-Plan orchestration writer. Lane D must call `ValidateProcessingContext` immediately before committing a Plan; this is a required integration point, not permission to skip revalidation.
