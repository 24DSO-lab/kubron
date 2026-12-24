# 09 — Lifecycle, отмена и восстановление Parent Run

Реализовать durable lifecycle и recovery для Parent Run.

1. Определить явные aggregate lifecycle states и допустимые переходы.
2. Cancellation запрещает запуск новых child Runs и новых Steps.
3. Cancellation не должна обещать отмену или откат уже отправленного Kubernetes request.
4. Выполнять reconciliation активных и Unknown child; никогда не повторять внешние side effects вслепую.
5. Не выполнять автоматический rollback успешно завершённых кластеров, если другой кластер завершился ошибкой.
6. Сохранять partial success как отдельный наблюдаемый outcome.
7. Failure policy является частью immutable manifest.
8. При соответствующих cancellation/failure gates прекращать создание следующих waves.
9. Восстанавливать Parent state после падения процесса и lease takeover.
10. Parent не может перейти в terminal success, пока любой child не завершён или имеет Unknown outcome.
11. Сохранять audit и provenance links на протяжении всего lifecycle.

Тесты: cancellation до/во время/между child runs, смешанные success/failure, Unknown, падение coordinator, reconciliation после рестарта, повторная cancellation и безопасность terminal state.

Результат: lifecycle implementation и failure/recovery tests.
