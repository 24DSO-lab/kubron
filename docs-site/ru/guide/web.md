# Web-версия

Web-версия запускает Kubron как собственный сервер и предоставляет интерфейс в браузере. Она предназначена для команд и общих сред, где нужны учётные записи пользователей, роли, разрешения и журнал аудита.

**Модель размещения:** Kubron не предоставляет готовый облачный SaaS-сервис. Сервер разворачивает и обслуживает ваша команда в собственной инфраструктуре.

## Два режима {#modes}

`kubron-server` работает в одном из двух режимов. Не каждый сервер — командный.

| | Личный режим | Сервисный режим |
|---|---|---|
| Хранилище | Файлы (`~/.kubron` или `KUBRON_DATA_DIR`) | PostgreSQL |
| Типичное использование | Один человек, знакомство, прослушивание loopback | Команда или общая среда |
| Учётные записи | Локальные пользователи и роли | Локальные пользователи, роли и **команды** |
| Несколько реплик (высокая доступность) | Нет | Да |
| Ключ шифрования `KUBRON_SECRET_KEY` | Не нужен | Нужен всегда, когда используется база |
| Токен первичной настройки для первого администратора | На loopback не нужен | Нужен по сети |
| Как запускается | `kubron-server --listen 127.0.0.1:8080` | С `KUBRON_DATABASE_URL` либо на не-loopback адресе |

::: warning Для командной работы нужен PostgreSQL
Команды, изоляция команд и несколько реплик требуют PostgreSQL (сервисный режим). Файловое хранилище рассчитано на одного человека и на знакомство с Kubron.
:::

## Выберите способ запуска

### Локальное знакомство

Для локальной оценки сервер может использовать файловое хранилище и слушать только loopback-интерфейс:

[Быстрый запуск Web локально](/ru/server/quick-start). Он включает запуск одного пользователя из исходников и многопользовательскую пробу в Docker Compose с PostgreSQL.

Этот вариант предназначен для знакомства с продуктом, а не для production.

### Развёртывание для команды

Для совместной работы используйте опубликованный контейнерный образ или Helm chart. Production-развёртывание требует PostgreSQL, постоянного ключа шифрования, TLS на доверенном reverse proxy или ingress и соответствующих сетевых ограничений.

[Инструкция по развёртыванию в Docker и Kubernetes](/ru/server/deploy).

## Чем Web отличается от Desktop?

- Пользователи открывают Kubron в браузере, а не запускают desktop-приложение.
- Сервер управляет учётными записями, ролями, разрешениями, сессиями и журналом аудита.
- PostgreSQL хранит общее состояние приложения; kubeconfig и GitOps credentials шифруются при хранении.
- При использовании PostgreSQL сервер можно запускать в нескольких репликах.

Перед публикацией сервиса изучите [обзор Web-версии](/ru/server/) и [требования безопасности](/ru/features/security).

## Подключить кластер

После входа добавьте кластер через интерфейс Kubron. Сервер не может читать файлы с вашего компьютера и никогда не запускает команды из kubeconfig; поддерживаемые виды учётных данных описаны в разделе [Подключение к Kubernetes](/ru/features/cluster-auth#web). Доступные операции определяются разрешениями пользователя и Kubernetes RBAC, настроенным на сервере.

## Что дальше

- [Возможности Kubron](/ru/features/)
- [Справочник конфигурации](/ru/server/configuration)
- [Выбрать другую версию](/ru/guide/getting-started)

## Рабочее пространство Autonomous

В Web-навигации доступно организационное рабочее пространство Autonomous. Оно использует существующие Application Core services и PostgreSQL-хранилища; отдельные Policy, Identity, Target, Plan, Approval или Run engines не создаются.

- **Создание Plan:** раздел Plans & runs загружает неизменяемый каталог Operation/Action с сервера, показывает схему входных данных каждого Action, создаёт и обновляет Draft с проверкой ревизии и выполняет Commit только после явного просмотра. Метаданные каталога служат редактору; сервер самостоятельно разрешает доверенные факты и проверяет права при каждой мутации.
- **Обзор и Policies:** просмотр сохранённого снимка Policies/Profiles/Bindings, создание, изменение и деактивация Policies, Profiles и Bindings. Основные поля формы управляют режимом, риском и evidence; расширенный JSON-редактор предоставляет полную схему constraints. Мутации проходят через существующие аудируемые application services и проверку revision. Политика нижнего уровня может только ограничивать родительскую. Верхний предел режима не является разрешением на исполнение.
- **Identities и grants:** используется существующий экран Technical identities для организационных ServicePrincipal, Action Grants и credential bindings. Source execution identity отделена. Локальное provisioning Desktop Processor и управление LocalPermissionGrant через Web RPC недоступны.
- **Targets:** просмотр, создание, изменение и деактивация Target Groups с явными Members или ограниченными декларативными Queries. Доступны read-only preview и публикация неизменяемых Target Snapshots только после полного resolution. Публикация snapshot защищена ревизией Target Group.
- **Plans и Runs:** создание Plan draft по доверенному snapshot и точному catalog Action input, commit через существующий Plan service, загрузка неизменяемых Plans, запись reviewer decisions и создание Runs через существующий Run Engine. Backend продолжает проверять reviewer separation, повторную проверку revisions, SecurityGate, независимый Kubernetes RBAC и atomic dispatch boundary.
- **Triggers:** регистрация и изменение подписанных Trigger sources уровня Organization, включение/отключение/отзыв, просмотр durable receipt state и связанных Plan/Run IDs. Source ServicePrincipal, его Action Grant и credential binding настраиваются отдельно в Technical identities. Методы Desktop Processor в Web UI не предоставляются.

**Обработка Trigger:** Web-сервер содержит собственный PostgreSQL-backed receipt Processor с fencing и периодическим inbox job. Он работает fail-closed и запускается только при явной настройке `KUBRON_PHASE6_PROCESSOR_PRINCIPALS` (`organization-id=service-principal-id`) и наличии полной доверенной dispatch/evidence composition. Без этой конфигурации Web Trigger ingress и inbox processing остаются отключёнными; receipt нельзя считать обработанным. Этот серверный Processor не связан с локальным Desktop Processor provisioning. При приёмке deployment необходимо проверить цепочку receipt → Plan → Run, повторные попытки и восстановление после перезапуска.

История Runs ограничена tenant scope и поддерживает постраничный просмотр Runs и Steps, а также проекцию последней Attempt. Credential-данные, lease owners и fencing tokens не возвращаются. В Autonomous Critical Audit фильтры по тексту, ресурсу, исходу, типу ресурса и типу субъекта применяются на сервере; cursor pagination сохраняет выбранную область владельца. Общий Audit view сохраняет собственные проверки доступа и фильтры.

Desktop и Web используют общие доменные и security services, но Desktop Processor остаётся локальной Desktop-only identity. Web не может создать, отозвать или перенастроить её и не требует Desktop или локального Web Server процесса.
