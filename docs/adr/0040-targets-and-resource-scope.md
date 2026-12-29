# ADR-0040: Target catalog, ownership и immutable resource scope

- Статус: Implemented
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0040, 0041, 0053…0055, 0066, 0067

## Решение

Target — точная Kubernetes resource identity, а Target Group — пользовательская логическая группа таких targets. Target Group не выдаёт доступ.

### Identity и owner

- Resource identity включает ClusterID, exact API Group/Version/Kind/Resource, Namespace (если применимо), Name и UID. ResourceVersion — наблюдаемая версия/precondition, не постоянная identity.
- Ownership кластера разрешается только из trusted cluster catalog. Client-supplied OrganizationID/TeamID, selector, group sharing или initiator не являются доказательством ownership.
- Target Group принадлежит ровно одной Organization или Team; owner неизменяем. Creator — provenance. Sharing управляет видимостью, но не grants/delegation/Kubernetes access.
- Локальный Desktop single-user scope — явно определённый local Organization owner. Нельзя создавать фиктивную Team или трактовать пустой TeamID как wildcard.

### Resolution

- Разрешены explicit object references и ограниченные декларативные label/field selectors. Произвольные expressions, scripts, code, network lookups и unbounded queries запрещены.
- Resolution выполняется относительно trusted cluster catalog, bounded Reader и точной Group Revision. Revision проверяется до и после resolution; race, timeout, неполные данные или недоступный cluster приводят к отказу.
- Immutable Target Snapshot содержит exact Resource, UID, owner observation и доступный controller owner chain. Owner chain строится только по проверенным OwnerReferences и фактическому UID объектов.
- Workload policy привязывается к точному Workload UID, не к имени. Неизвестная/неоднозначная цепочка не подменяется эвристикой.
- Mutating Plan по умолчанию all-or-nothing. Partial execution допустим только если typed Operation явно определяет независимость целей и одобряет partial outcomes.
- После создания Plan изменение группы не меняет старый snapshot. Новый состав требует нового resolution, Plan и approvals.

### Stable resolution reason codes

Resolution reports expose only these stable machine-readable reason codes; they never include raw Kubernetes errors or foreign-tenant metadata:

- `cluster_unavailable`
- `cluster_not_visible`
- `selector_invalid`
- `selector_limit_exceeded`
- `target_not_found`
- `target_identity_incomplete`
- `ownership_unresolved`
- `group_revision_changed`
- `resolution_timeout`

These values are a public compatibility contract: existing values are not renamed or reused.

### Persistence

Target Group — versioned aggregate с immutable OwnerScope, monotonic Revision, CAS/ExpectedRevision и Critical Audit. File/Desktop использует общий Revision Coordinator и atomic durable replacement; Web/PostgreSQL — transaction/CAS. Отсутствие доказательства ownership или revision consistency означает deny.

### Стабильные коды причин resolution

Отчёт resolution использует следующие публичные машинные коды. Они не содержат текстов Kubernetes API, имён ресурсов или данных tenant'ов; значения стабильны и не переиспользуются:

- `cluster_unavailable`
- `cluster_not_visible`
- `selector_invalid`
- `selector_limit_exceeded`
- `target_not_found`
- `target_identity_incomplete`
- `ownership_unresolved`
- `group_revision_changed`
- `resolution_timeout`
