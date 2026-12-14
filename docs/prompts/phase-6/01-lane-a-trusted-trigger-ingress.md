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

Каждый commit message обязательно заканчивать:

`Signed-off-by: Vadim <vmilyash@mts.ru>`

## Tenant isolation and migration hand-off

- `GetSourceByKeyID` is tenant-scoped in SQL: the lookup always filters by both `organization_id` from the current `Store` and the supplied `key_id`. A KeyID belonging to another organization is indistinguishable from an unknown KeyID (`ErrNotFound`); database failures remain unavailable errors.
- The PostgreSQL Trigger Ingress schema is retained as a **proposed migration**, not an executable migration. Its current filename `0032_trigger_ingress` is provisional and is not registered by `pgstore.Migrations()` / `migrate.Load`.
- The up/down SQL is kept under `internal/pgstore/migration-proposals/`. Lane E's migration integrator must review the complete migration set and D-14, then assign the final version and move the proposal into the executable migration directory as part of integration. Lane A does not assign a replacement version or apply this schema.
