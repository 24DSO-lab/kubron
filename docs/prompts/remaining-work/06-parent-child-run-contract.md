# 06 — Доменный контракт Parent Run / Child Run

Реализовать durable orchestration для нескольких кластеров на основании принятого ADR-0048.

1. Изучить существующие Run, Plan, Run Engine, File/PostgreSQL persistence и связанные ADR.
2. Parent Run — отдельный aggregate, а не обычный исполняемый Run с фиктивным Plan. Для исполняемых Runs поле `durable_runs.plan_id` остаётся обязательным.
3. Parent владеет immutable orchestration manifest, ссылками на child slots и aggregate lifecycle.
4. Manifest определяет child slots, cluster scopes, waves, dependencies, gates, concurrency/blast-radius limits и failure policy.
5. Сохранять parent-child links и tenant-scoped idempotency.
6. Создавать Parent и manifest атомарно.
7. У Parent нет Kubernetes Execution Identity; он никогда не передаёт credentials дочерним Runs.
8. Каждый child — обычный исполняемый Run со своими Plan, Approval и Execution Identity.
9. Owner scope Parent не предоставляет видимость или полномочия на ресурсы чужой Team.
10. Реализовать durable coordinator lease, fencing, claim, recovery и reconciliation.
11. Coordinator только создаёт и координирует child Runs; Steps дочерних Runs исполняет существующий Run Engine.
12. Не создавать второй Run Engine или параллельную state machine для Actions.

Тесты: idempotency, дублирующий child slot, crash/restart, lease takeover, устаревший coordinator, ошибка создания child, cross-Team visibility, конкурентные PostgreSQL claims и восстановление File backend.

Результат: доменный контракт, persistence, тесты и API handoff для #07–#10.
