# 12 — Goal Planner и декомпозиция на типизированные Actions

Начинать только после принятия ADR-0051.

1. Реализовать Goal domain поверх существующих Operation и Action Catalog.
2. Декомпозировать Goal только на зарегистрированные, версионируемые типизированные Actions.
3. Никогда не генерировать произвольные shell, scripts, kubectl commands или динамически загружаемые Actions.
4. Проверять точную версию Action и типизированные входные данные.
5. Ограничивать глубину и размер decomposition, длительность, budget и blast radius.
6. До создания Plan проверять достижимость цели доступными Actions.
7. Неподдерживаемые цели должны явно отклоняться; нельзя приблизительно выполнять мутацию.
8. Проверять достижимость target, ownership, dependencies, conflicts и preconditions.
9. Создавать Plan через существующий Plan service и сохранять обычные approval/authorization gates.
10. Сохранять в provenance исходный Goal, версию planner, evidence, выбранные Actions и обоснование выбора.
11. Считать результат Planner недоверенным вводом; внутреннее происхождение не является авторизацией.

Тесты: поддерживаемые/неподдерживаемые цели, отсутствующие Actions, выход за scope, превышение лимитов, prompt injection в evidence, неверные typed inputs, недостижимые targets, конфликтующие Actions и устаревшие evidence.

Результат: ограниченный typed planner, provenance и safety tests.
