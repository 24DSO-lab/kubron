# 03 — Владение Team, авторизация и видимость

Реализовать видимость и управление Runs, Steps и поддерживаемой Autonomy configuration в пределах Team.

1. Изучить относящиеся к задаче ADR по ownership/delegation и существующие Run/config APIs.
2. Определить единый серверный owner-resolution contract для Organization-owned и Team-owned ресурсов.
3. Никогда не считать OrganizationID/TeamID из клиентского query/header доказательством доступа.
4. Независимо проверять Team membership, роль, grants и delegation для каждого ресурса и каждой операции.
5. Organization Admin получает только явно определённые полномочия Organization-уровня. Не выводить из них автоматический доступ ко всем Teams.
6. Владение Parent Run не должно давать доступ к child Runs другой Team.
7. Межкомандный доступ требует существующей явной delegation model.
8. Не допускать утечки самого факта существования ресурса через ошибки, counts, pagination cursors, metadata или различимое поведение ответов.
9. Охватить list, detail, Steps, pagination, filtering, чтение/запись конфигурации и связанные endpoints.
10. Сохранить поведение и совместимость Organization-owned ресурсов.
11. Desktop должен отображать реальные owner scopes. Фильтрация на клиенте не является границей авторизации.

Тесты должны охватывать две Teams в одной Organization, Team Admin, Organization Admin, обычного пользователя, ServicePrincipal, отозванные membership/delegation, поддельные IDs, угадывание Run ID и изоляцию pagination.

Результат: owner-resolution/authorization contract, API, Desktop UI и security tests.
