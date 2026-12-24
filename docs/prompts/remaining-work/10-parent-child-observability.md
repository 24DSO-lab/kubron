# 10 — Наблюдение за Parent/Child outcomes в Web и Desktop

Реализовать безопасное наблюдение за orchestration.

1. Отображать Parent Run, child Runs, cluster scope, waves и прогресс Steps.
2. Различать success, failure, blocked, cancelled, partial success и Unknown.
3. Не скрывать ошибку отдельного кластера за агрегированным success.
4. Предоставлять безопасные ссылки на Plan, Approval, Run и audit evidence.
5. Авторизовать каждый child resource независимо. Видимость Parent не предоставляет доступ к child.
6. Исключить утечки данных других Teams через details, counts, filters, cursors и metadata.
7. Ограничивать размеры ответов и использовать pagination.
8. Источником истины для aggregate state является сервер; UI не должен самостоятельно его придумывать.
9. Поддержать Web и Desktop и локализовать все новые пользовательские сообщения.
10. Понятно объяснять Unknown и необходимость reconciliation.

Тесты: разные owner scopes, partial success, Unknown, cross-Team access, недоступный child, pagination, устаревшее состояние UI и потеря сети.

Результат: безопасные observation APIs и Web/Desktop UI.
