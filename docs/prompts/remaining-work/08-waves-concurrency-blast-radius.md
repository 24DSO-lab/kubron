# 08 — Волны исполнения, зависимости и Blast Radius

Реализовать планирование child Runs на основании immutable Parent manifest из задания #06.

1. Waves, dependencies и gate conditions фиксируются до начала исполнения.
2. Следующая wave не может стартовать, пока gate conditions не подтверждены авторитетным источником.
3. Обеспечить лимит максимального числа одновременно выполняемых child Runs и ограничения blast radius по cluster/Team/target scope.
4. Runtime не может изменять manifest; изменение топологии исполнения требует нового Parent Run.
5. Failed, blocked, cancelled и Unknown outcomes должны различаться. Unknown никогда не считается успехом.
6. При превышении лимитов fail-closed; нельзя обходить ограничения ради продолжения работы.
7. Сохранять idempotency и fencing при работе нескольких coordinator instances.

Тесты: ошибка dependency, false/unknown gate, concurrency и blast-radius limits, падение coordinator между waves, конкурирующие coordinators и предотвращение преждевременного запуска следующей wave.

Результат: coordinator и PostgreSQL race/concurrency tests.
