# ADR-0063: Явные Kubron RBAC требования для локального пользователя в Action Catalog

- Статус: Implemented (2026-12-26)
- Дата: 2026-12-04
- Область: Phase 3 — Trusted Plan Facts
- Связано: ADR-0035, ADR-0037, ADR-0043, ADR-0044, ADR-0062

## Контекст

Desktop/File работает в локальной single-user области без Team Directory и без Organization grants. PrincipalUser уже существует как тип ссылки, но технические Identity/Grant пути намеренно не принимают пользователя как технического principal. Нельзя устранять это ограничение подменой пользователя ServicePrincipal, созданием фиктивного credential binding или пропуском authorization.

Action Catalog описывал capability requirements и технические Grants, но не содержал явного требования к локальному Kubron RBAC для пользователя. Resolver поэтому не мог определить, какое право приложения требуется для конкретного Action.

## Решение

1. Контракт typed Action расширяется RequiredLocalPermissions — непустым, уникальным набором известных Kubron permission identifiers, который входит в canonical Catalog Version.
2. Поле обязательно для нового Action contract. Изменение набора permissions меняет digest каталога; изменение семантики существующего Action требует новой версии Action.
3. Это поле — только trusted requirement. Оно не является grant и не подтверждает, что пользователь обладает правом.
4. Resolver проверяет эти permissions только для локального PrincipalUser по текущей серверной сессии и локальному RBAC. Неизвестный permission, отсутствующий пользователь, отсутствующая роль или неполный RBAC context приводят к отказу.
5. PrincipalTeam и PrincipalService продолжают проходить существующие IdentityBinding, CredentialBinding, Grant и Delegation проверки. Local permissions не заменяют эти механизмы и не создают обход Team delegation.
6. Mutating Actions остаются недоступны для исполнения в Phase 3 независимо от результата RBAC. Наличие permission requirement не регистрирует execution adapter.

## Отклонённые альтернативы

- Представлять локального пользователя как ServicePrincipal: смешивает человеческую и техническую authority.
- Создавать фиктивные IdentityBinding/CredentialBinding для локального пользователя: выдаёт отсутствующие факты и нарушает provenance.
- Считать локального пользователя автоматически разрешённым: обходит RBAC.
- Использовать только capability identifiers: они не являются Kubron RBAC permissions и не дают точного правила для локального пользователя.

## Последствия

- Action Catalog contract version повышается; новые definitions обязаны явно указать локальные permissions.
- ActionFacts предоставляет локальные permissions как immutable trusted facts.
- Следующий этап resolver должен проверить их через серверный локальный principal context и отдельно сохранить/проверить технические Grants для Team/Service principals.


## Статус реализации (2026-12-26)

Решение реализовано в Action Catalog и Plan resolver. `RequiredLocalPermissions` входит в trusted Action facts; `plan.AuthorizeLocalAction` проверяет совпадение actor с активной текущей сессией, известность каждого permission и наличие требуемых прав. Desktop trusted-facts resolution использует этот путь, а локальный RBAC digest участвует в revision validation. Регрессии покрыты `local_authorization_test.go`, `desktop_facts_test.go` и Phase 3 Plan lifecycle tests. Реализация вошла в Phase 3/5 интеграцию; CI на принятом Phase 5 HEAD PR #385 прошёл, включая Go, PostgreSQL, frontend, race и E2E jobs. ServicePrincipal local grants из ADR-0077 — отдельный дополнительный механизм и не заменяют этот user-session contract.
