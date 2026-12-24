# 05 — Production activation и приёмка Trigger

Завершить production readiness уже существующих Trigger ingress, durable Inbox и worker. Не переписывать их.

1. Изучить Trigger README, ingress, PostgreSQL store, worker, AutonomousService и текущую production composition.
2. Проверить wiring Source registry → ingress → durable Inbox → worker → ReceiptProcessor.
3. Доказать, что ingress и worker используют предусмотренный PostgreSQL store и согласованные транзакционные границы.
4. Получать Source, ServicePrincipal, Mapping и Target facts только из доверенных серверных источников.
5. Требовать явную Organization-to-ServicePrincipal configuration.
6. Worker не должен иметь Runner/Action-adapter capability и не должен самостоятельно выполнять Kubernetes Actions.
7. Создание Plan должно идти через AutonomousService и сохранять полный provenance, revision и fencing evidence.
8. Проверить idempotency обработки receipt и Plan commit, lease/fencing и транзакционную семантику.
9. Включать worker только при наличии всех обязательных зависимостей и конфигурации. Отсутствующие зависимости должны приводить к fail-closed с наблюдаемой причиной отключения.
10. Пока #04 не принят и не реализован, положительное mutating execution остаётся заблокированным. Production Action allowlist оставить пустым.
11. Добавить метрики, диагностику и безопасное восстановление после перезапуска.

Тесты: полный путь ingress-to-receipt, duplicate/conflicting digest, invalid signature, отозванный Source, expiry, lease takeover, падение worker, неоднозначный commit, повторная обработка, отсутствие config/facts и отзыв во время обработки. Доказать, что отказ не создаёт исполняемый Run.

Результат: evidence production readiness и необходимые исправления. Чётко разделить проверенное поведение и намеренно отключённые сценарии.
