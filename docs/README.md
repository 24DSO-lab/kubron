# Документация Kubron

Карта документов репозитория. Пользовательский сайт документации (VitePress) живёт отдельно, в [docs-site/](../docs-site).

## Для пользователей

| Документ | О чём |
|---|---|
| [cluster-sign-in.md](cluster-sign-in.md) | Способы входа в Kubernetes-кластер |
| [intelligence.md](intelligence.md) | Расследования Kubron Intelligence |
| [lifecycle-readiness.md](lifecycle-readiness.md) | Готовность к обновлению Kubernetes |
| [baseline.md](baseline.md) | Baseline конфигурации и drift |
| [goal-planner.md](goal-planner.md), [goal-verification.md](goal-verification.md) | Goal planning и проверка результата |
| [bug-report.md](bug-report.md) | Сообщение об ошибке |

## Для эксплуатации сервера

| Документ | О чём |
|---|---|
| [deploy.md](deploy.md) | Развёртывание kubron-server и Helm |
| [sso.md](sso.md) | OIDC SSO и роли |
| [ha.md](ha.md), [ha-sessions.md](ha-sessions.md) | Высокая доступность и сессии |
| [backup.md](backup.md) | Резервное копирование и восстановление |
| [logging.md](logging.md), [metrics.md](metrics.md) | Журналы, аудит и Prometheus |
| [http-security.md](http-security.md) | HTTP security boundary |
| [trigger-production-readiness.md](trigger-production-readiness.md) | Конфигурация production Autonomous trigger ingress |

## Для разработчиков

| Документ | О чём |
|---|---|
| [frontend-views.md](frontend-views.md) | Реестр frontend views и добавление экранов |
| [adr/](adr/README.md) | 12 действующих архитектурных решений и карта объединения исторических ADR |
| [i18n.md](i18n.md) | Правила локализации |
| [intelligence-contracts.md](intelligence-contracts.md), [intelligence-operations.md](intelligence-operations.md) | Контракты и эксплуатация Intelligence |
| [intelligence-rule-improvement.md](intelligence-rule-improvement.md) | Улучшение диагностических правил |
| [integrated-acceptance-report.md](integrated-acceptance-report.md), [phase-6-acceptance-report.md](phase-6-acceptance-report.md) | Исторические отчёты acceptance |
| [e2e.md](e2e.md) | Smoke E2E |
| [releasing.md](releasing.md) | Процесс выпуска релиза |
| [../CONTRIBUTING.md](../CONTRIBUTING.md) | Вклад, DCO и требования к изменениям |

## Где фиксировать решения

- Действующие архитектурные контракты находятся только в [docs/adr/README.md](adr/README.md) и 12 перечисленных там ADR.
- Исторические номера объединены в действующие документы; их подробные старые редакции доступны через Git history.
- ADR — компактные living decision records: обновляйте соответствующий ADR при изменении принятого решения или фактического состояния. Новый ADR создавайте только для самостоятельного долговременного решения, которое нельзя логично включить в существующий контракт.
- Временные prompts, lane handoffs и implementation notes не являются ADR и удаляются после завершения работы.
- Пользовательские руководства и справка публикуются в docs-site/, если не нужны разработчикам или операторам репозитория.
