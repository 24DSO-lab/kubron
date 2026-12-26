# ADR-0023: Kubernetes integrations и общие прикладные возможности

- Статус: Implemented
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0005, 0015, 0017, 0023, 0028…0030

## Решение

Kubron интегрирует Kubernetes и экосистемные инструменты через общий Cluster Manager, credential Broker, platform Reader/Writer, tenant authorization, audit и единый Application Core. Интеграции не создают собственные connection pools, identity systems или permission bypasses.

### Kubernetes и GitOps

- Поддерживаются Kubernetes resource workflows, Argo CD и Flux CD. Для Flux используются его собственные CRD/conditions/inventory/reconcile semantics; он не моделируется как Argo Application.
- Helm repositories, OCI registries и operation history в Web хранятся в PostgreSQL в Team scope; Desktop/local mode использует File storage. Репозиторные credentials шифруются. Кэш индексов может быть локальным и воспроизводимым.
- Server-side URL fetches для Helm/OCI проходят SSRF controls; внутренние и link-local адреса не разрешаются произвольным пользовательским URL.
- Web port-forward не открывает произвольный host port на сервере. Доступ идёт через изолированный per-session/per-stream proxy/origin, ticket и audit. Любая проксируемая страница считается недоверенным контентом и не должна разделять привилегированный origin Kubron.
- Interactive exec/terminal — отдельная capability, ограничиваемая администратором и аудитом; это единственное продуктовое исключение из Desktop/Web feature parity, поскольку зависит от shell/TTY и среды выполнения.

### Intelligence и Lifecycle

- Диагностика, dependency graph, метрики, correlation и feedback используют общую платформу доступа и evidence. Не создаётся второй cluster manager или параллельный auth/audit path.
- Intelligence по умолчанию read-only. Выводы и рекомендации являются evidence-based suggestions, а не полномочиями на mutation.
- Lifecycle включает Upgrade Readiness, deprecated API checks и configuration drift baseline. Baseline создаётся явным действием пользователя, версионируется и не применяется к кластеру автоматически.
- Встроенный metrics stack является необязательным источником evidence; отсутствие метрик не превращается в выдуманное доказательство. Метрики читаются только при наличии соответствующего cluster access.
- Feedback по расследованиям остаётся в tenant scope; автоматическая отправка пользовательских данных разработчикам не вводится.

### Прочие прикладные функции

- Проверка обновлений сообщает доступную версию и способ обновления; приложение не обновляет само себя и не меняет server image.
- Bug report использует настраиваемые каналы доставки и локальную durable очередь при временной недоступности; чувствительные данные и скриншоты остаются под контролем пользователя и настроенной политики.
- Новые Kubernetes integrations обязаны использовать существующие platform access, tenant boundaries, credential resolution, audit, i18n и persistence adapters.

## Текущее состояние

Argo CD/Flux, Helm service state, web port-forward isolation, update check и bug-report relay описаны как реализованные capabilities. Конкретный feature status определяется кодом и CI, а не старой фазой из исторического ADR. Любая новая интеграция требует собственных typed contracts и security tests.
