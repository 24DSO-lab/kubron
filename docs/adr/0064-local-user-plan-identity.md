# ADR-0064: Явная модель локальной user identity в Plan

- Статус: In Progress (2026-12-04)
- Дата: 2026-12-04
- Область: Phase 3 — Trusted Plan Facts
- Связано: ADR-0035, ADR-0036, ADR-0037, ADR-0043, ADR-0062, ADR-0063

## Контекст

Desktop/File работает в локальной single-user области. Локальный пользователь Kubron не является техническим TeamPrincipal или ServicePrincipal, а его cluster credentials хранятся в legacy user-scoped credential records. Текущий `plan.IdentityBinding` требовал одновременно технический principal и технический CredentialBinding, поэтому корректно представить локальную сессию без фиктивных ссылок было невозможно.

Подмена локального пользователя техническим principal запрещена: это выдумало бы техническую identity, revision binding и authority, которых в локальной области нет.

## Решение

1. `IdentityBinding` становится явным tagged union с вариантами `technical` и `local-user`.
2. Существующий wire format технического binding сохраняется: пустой `kind` интерпретируется как прежний технический вариант. Поля `kind` и `local_user_id` опускаются в старых JSON, чтобы сохранить исторические digest.
3. Вариант `local-user` содержит только `LocalUserID`, точный `ClusterID` и положительный `CredentialVersion`. Он запрещает любые технические principal/binding поля.
4. Resolver получает локального пользователя из текущей серверной auth session, проверяет его enabled/password-change state и каждый требуемый Action permission по доверенным Action Catalog facts. Для каждого target cluster он должен найти ровно одну пригодную user-scoped credential metadata запись и сохранить её точную версию.
5. Локальный пользователь не получает Kubron Grant или Delegation через этот вариант. Technical Team/Service principals продолжают использовать исходный технический путь без ослабления проверок.
6. Если локальная auth session, user-scoped credential или точная версия недоступны/неоднозначны, resolution завершается fail-closed.

## Отклонённые альтернативы

- Создание фиктивных Team/Service principals и CredentialBindings для локального пользователя.
- Запись локального пользователя как ServicePrincipal без соответствующей технической identity и Team delegation.
- Использование одного лишь `LocalUserID` без точной версии cluster credential.
- Автоматическое разрешение действий локальному пользователю без проверки Action Catalog permissions.

## Последствия

- Wire contract позволяет честно представлять локальную user identity, не смешивая её с технической identity.
- Старые technical Plan JSON и их canonical representation остаются совместимыми.
- Resolver и RevisionValidator обязаны отдельно проверять локальную auth session/RBAC и точную версию user-scoped credential.
- Этот ADR не включает Kubernetes execution adapters и не расширяет разрешённые mutating execution paths.
