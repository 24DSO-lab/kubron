# ADR-0071: Organization-owned Execution Authorization

- Status: Implemented
- Date: 2026-12-12
- Связано: ADR-0035, ADR-0036, ADR-0037, ADR-0041, ADR-0043, ADR-0045, ADR-0052, ADR-0053, ADR-0055, ADR-0063, ADR-0064

## Контекст

Phase 5 требует единого authorization contract для Organization-owned и Team-owned Kubernetes clusters. Существующий контракт grants/delegation корректно ограничивает Team-owned targets, но evaluator и identity binding path трактуют пустой TeamID как неполный scope. Это блокирует legitimate ServicePrincipal execution на Organization-owned Cluster, в том числе Desktop с Local Organization. При этом Plan Owner, Principal Owner, CredentialBinding Owner и Cluster Owner — независимые security facts.

## Решение

1. Выбран вариант A: Desktop ownership остаётся Organization-owned; фиктивная Team не создаётся. Web и Desktop используют общие identity, authorization, Plan-bound resolver и revision contracts.
2. Ownership domains независимы. Plan Owner задаёт только tenant context и доступность Plan. Он не доказывает Principal Owner, CredentialBinding Owner или Cluster Owner. Каждый owner разрешается из соответствующего trusted repository/catalog.
3. `TargetSnapshot.Owner` остаётся владельцем Target Group по ADR-0041/0055. Каждый `OwnerObservation` независимо фиксирует фактического владельца кластера; Target Group может включать Organization-owned и Team-owned кластеры, включая разные Teams, внутри того же Organization. Cross-tenant targets запрещены. Это не даёт доступа: пользовательский cluster access проверяется отдельно, а Plan-bound resolver повторно разрешает текущего Cluster Owner и общий Evaluator требует точный Grant и, для Team-owned target у ServicePrincipal, Team delegation.
4. Существующая `authorization.Grant` является единственной моделью явного Kubron Grant. Для ServicePrincipal на Organization-owned Cluster она выражает Organization Grant: точный OrganizationID, PrincipalRef, пары OperationID/ActionID, конкретные ClusterID/target scope, expiry/status, revision, actor и Critical Audit provenance. Никакой неявной выдачи по членству или Organization Admin роли.
5. Organization-owned Cluster определяется trusted Cluster Owner record с тем же OrgID и пустым TeamID. ServicePrincipal получает доступ только при наличии подходящего active Organization Grant в точном target scope. Wildcard Organization access не добавляется.
6. Для Team-owned Cluster ServicePrincipal по-прежнему требует одновременно свой Grant и действующую Team delegation от owner Team. Organization Grant не заменяет delegation. Delegation проверяет точные PrincipalRef, TeamID, ClusterID, action, scope, state и revision.
7. TeamPrincipal остаётся ограничен своей Team и её Cluster scope. Organization Plan может использовать его только для target этой Team; Team-owned Plan не может заимствовать TeamPrincipal другой Team. Organization Grant не расширяет TeamPrincipal за пределы Team. Organization Admin не может создавать или менять Team delegation от имени Team.
8. Binding ownership проверяется отдельно: trusted identity record должен подтвердить Principal Owner; точный CredentialBinding должен быть получен по этому PrincipalRef и ClusterID, принадлежать тому же principal, быть active и иметь ожидаемую revision. Grant/delegation не дают права использовать чужой binding. CredentialVersion проверяется отдельно и без fallback.
9. Общий Evaluator принимает только доверенные target facts. Пустой TeamID — конкретный Organization-owned owner, а не wildcard; malformed/unknown owner, mismatch, missing grant/delegation, stale revision, lookup/audit failure дают Deny. `tenant.Scope.Valid()` и storage scope semantics не ослабляются.
10. Grant create/update/revoke используют существующий Service, CAS backend, Critical Audit intent/outcome и Organization Revision Fence. Grant/delegation revisions входят в Plan RevisionVector; CommitPlan проверяет fence и exact revisions атомарно, execution SecurityGate повторно читает актуальные grants/delegations и отказывает после revoke/update.
11. D1 Plan-bound resolution использует независимые trusted readers: TrustedResolver не фильтрует Principal Owner через Plan.Owner, а отдельно разрешает principal, exact CredentialBinding и CredentialVersion; Resolver отдельно разрешает текущего Cluster Owner, а общий Evaluator проверяет Grant/Delegation. Plan Owner остаётся только проверкой tenant compatibility.
12. Existing Team delegation semantics, historical Plan wire representation и canonical digests сохраняются. Новые security facts добавляются только в revision fence/vector и новые Plan facts; старые Plans не переинтерпретируются как имеющие новые grants.
13. Production Scale allowlist остаётся пустым: `production.Production().Len() == 0`.

## Последствия

- Organization-owned ServicePrincipal authorization использует существующий Grant lifecycle и аудит, без параллельной сущности.
- Organization-owned targets не требуют Team delegation; Team-owned targets требуют её без исключений.
- Target ownership adapters и identity binding validation должны явно различать Organization owner и Team owner.
- Web и Desktop должны формировать и revalidate одинаковые security facts. До завершения D0 D1/D3 не могут включать Scale.
- Необходимы matrix, owner-separation, revoke/stale revision, audit failure и compatibility tests. Статус станет Implemented только после зелёного CI и независимой security review.

## Статус реализации (2026-12-14)

Условие перехода в Implemented выполнено: CI зелёный на проверенном HEAD `b7b70d8b257e719cd94d380825c65561593f889f` (CI 49233769487, Firefox/CSP 49233769525, Credential integration 49233769460, CodeQL 49233769726), независимая проверка принята владельцем репозитория. Подтверждающие тесты: `TestEvaluator_ServicePrincipalOrganizationGrantIsExplicitAndClusterBound`, `TestPostgresPlanCommitAllowsOrganizationGrantForOrganizationOwnedCluster`, `TestPostgresPlanCommitRejectsOrganizationGrantChangedAfterDraft`, `TestPostgresPlanExecutionRejectsRevokedOrganizationGrant`, `TestPostgresTeamPlanCanUseOrganizationOwnedClusterWithOrganizationGrant`, `TestWebTechnicalIdentityUsesIndependentTeamOwnerForOrganizationPlan`, а также Team Delegation в F1 (`ServicePrincipal Team Delegation revoked`). Ограничение: исполнение на Organization-owned кластере через Worker не входит в сквозной F1-сценарий; оно покрыто на уровне evaluator и PostgreSQL. См. `docs/reviews/phase-5-lane-f-integrated-acceptance.md`.
