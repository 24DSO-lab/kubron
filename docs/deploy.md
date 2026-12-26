# Развёртывание kubron-server

Веб-сервер Kubron поставляется как контейнерный образ и Helm-чарт `deploy/helm/kubron`.
Модель угроз и требования к безопасности: раздел 8 плана разработки, решения — ADR-0035
(сессии), ADR-0039 (хранилище), ADR-0035 (секреты).

## Что нужно заранее

| Что | Зачем |
| --- | --- |
| PostgreSQL 14+ (внешний) | Пользователи, кластеры, журнал аудита, веб-сессии, состояние Helm. Миграции сервер применяет сам при старте |
| Ключ шифрования | Шифрует kubeconfig и токены Argo CD в БД (`KUBRON_SECRET_KEY`) |
| Обратный прокси с TLS | Сервер сам TLS не терминирует; без TLS cookie сессии идёт открытым текстом |

## Ключ шифрования

Формат: `id:base64`, где base64 кодирует ровно 32 случайных байта, а `id` — метка ключа (буквы,
цифры, `_ . -`, до 32 символов). Метка хранится в БД открытым текстом и нужна при ротации.

```sh
echo "k1:$(openssl rand -base64 32)"
```

Сохраните результат в менеджере паролей или KMS **до** первого запуска. Потеря ключа означает
потерю всех сохранённых секретов (kubeconfig, токены): прочитать их без ключа нельзя, подбор не
поможет. Приложение и чарт ключ не генерируют именно поэтому.

Ротация: новый ключ — в `KUBRON_SECRET_KEY`, прежний — в `KUBRON_SECRET_KEY_PREVIOUS` (через
запятую, если их несколько); затем `kubron-server rekey` перешифрует записи новым ключом.
Прежний ключ можно убирать только после `rekey`.

## Публичный URL и вход через OIDC

`KUBRON_PUBLIC_URL` — внешний origin Kubron, на который IdP возвращает браузер. Он используется
для двух независимых потоков: входа пользователя в сам Kubron через SSO и browser-callback при
входе пользователя в Kubernetes-кластер. Подробная настройка пользовательского SSO и IdP:
[docs/sso.md](sso.md).

Для веб-SSO redirect URI в IdP должен быть точно:

```text
<KUBRON_PUBLIC_URL>/auth/sso/callback
```

Например, `https://kubron.example.com/auth/sso/callback`. Для browser-callback при входе в кластер
используется отдельный URI `<KUBRON_PUBLIC_URL>/auth/cluster/callback`.

Задайте `KUBRON_PUBLIC_URL` как абсолютный публичный origin без пути, учётных данных, query или
fragment. В production разрешён только `https`; `http` допускается исключительно для локальной
разработки с localhost или loopback IP. Значение должно совпадать с адресом, по которому браузер
открывает Kubron, а не с внутренним адресом Service/Pod.

В Docker передайте переменную окружения. В Helm для SSO используйте `sso.publicURL`; если нужен
только cluster browser-callback без пользовательского SSO, используйте `kubron.extraEnv`:

```yaml
kubron:
  extraEnv:
    - name: KUBRON_PUBLIC_URL
      value: "https://kubron.example.com"
```

TLS завершается на обратном прокси. Настройте его на передачу callback-запросов без изменения query-параметров.

## Вход пользователя Google в GKE (необязательно)

По умолчанию GKE входит по ключу сервисного аккаунта. Чтобы пользователи входили своим аккаунтом Google,
зарегистрируйте OAuth-клиент в Google Cloud (APIs & Services, Credentials) и передайте его серверу:

```sh
KUBRON_GKE_OAUTH_CLIENT_ID=1234567890-abcdef.apps.googleusercontent.com
KUBRON_GKE_OAUTH_CLIENT_SECRET=...   # секрет: храните в Secret, не в values
```

- **С `KUBRON_PUBLIC_URL`:** тип клиента «Web application», в «Authorized redirect URIs» добавьте
  `<KUBRON_PUBLIC_URL>/auth/cluster/callback`. Браузер возвращается прямо на сервер.
- **Без `KUBRON_PUBLIC_URL`:** тип клиента «Desktop app»; пользователь вставит адрес страницы, на которую Google
  вернул браузер (адрес вида `http://127.0.0.1:<порт>/?...`, страница не откроется, это ожидаемо).
- Запрашиваются scope `openid`, `userinfo.email` и `cloud-platform`. Scope `cloud-platform` для Google чувствительный:
  для внешних пользователей приложение может потребовать проверки (verification), а в режиме Testing у Google есть
  ограничения на число пользователей и срок refresh-токена. Проверьте актуальные условия в документации Google
  (OAuth consent screen) до выкладки.
- Секрет не попадает в логи, события, API и в адрес, который открывается в браузере. Значение `KUBRON_GKE_OAUTH_CLIENT_SECRET`
  без `KUBRON_GKE_OAUTH_CLIENT_ID` сервер не принимает при запуске.
- Переменные не заданы: ничего не меняется, вход идёт по ключу сервисного аккаунта. Ключи, сохранённые раньше,
  продолжают работать и при заданном клиенте.

Helm:

```yaml
kubron:
  extraEnv:
    - name: KUBRON_GKE_OAUTH_CLIENT_ID
      value: "1234567890-abcdef.apps.googleusercontent.com"
    - name: KUBRON_GKE_OAUTH_CLIENT_SECRET
      valueFrom:
        secretKeyRef: {name: kubron-gke-oauth, key: client-secret}
```

## Запуск через Docker

Образ: distroless, пользователь `65532`, порт `8080`, настройка только через переменные окружения.

```sh
docker build -t kubron:dev --build-arg VERSION=0.3.0 .

docker run -d --name kubron -p 127.0.0.1:8080:8080 \
  --read-only --tmpfs /home/nonroot:uid=65532,gid=65532 --tmpfs /tmp \
  --cap-drop ALL --security-opt no-new-privileges \
  -e KUBRON_ALLOW_REMOTE=1 \
  -e KUBRON_SECRET_KEY='k1:…' \
  -e KUBRON_DATABASE_URL='postgres://kubron:…@db.example.com:5432/kubron?sslmode=verify-full' \
  kubron:dev
```

- Образ слушает `0.0.0.0:8080` (`KUBRON_LISTEN`), поэтому нужен `KUBRON_ALLOW_REMOTE=1`: без него
  сервер откажется стартовать на не-loopback адресе. Порт публикуйте только на `127.0.0.1` или
  во внутреннюю сеть, где стоит прокси с TLS.
- Строку подключения и ключ передавайте через окружение или секреты оркестратора, а не флагами:
  аргументы видны в списке процессов.
- Без `KUBRON_DATABASE_URL` сервер работает с файловым хранилищем в `HOME` (`/home/nonroot/.kubron`).
  Это режим для знакомства: данные пропадут вместе с tmpfs.
- Helm и клиентские библиотеки Kubernetes пишут в `HOME`, `XDG_*` и `TMPDIR`. Образ задаёт их
  внутри `/home/nonroot` и `/tmp`; при `--read-only` монтируйте оба каталога как tmpfs/том.

## Установка через Helm

```sh
kubectl create namespace kubron

# 1. Secret с ключом и строкой подключения (создаёт человек, не чарт)
kubectl -n kubron create secret generic kubron-secrets \
  --from-literal=KUBRON_SECRET_KEY='k1:…' \
  --from-literal=KUBRON_DATABASE_URL='postgres://kubron:…@db.example.com:5432/kubron?sslmode=verify-full'

# 2. Установка (образ по умолчанию — ghcr.io/24dso-lab/kubron)
helm install kubron deploy/helm/kubron -n kubron \
  --set secrets.existingSecret=kubron-secrets \
  --set image.tag=0.3.0
```

При теге `vX.Y.Z` workflow `.github/workflows/publish.yml` публикует образ
(`ghcr.io/24dso-lab/kubron`) и чарт (`oci://ghcr.io/24dso-lab/charts/kubron`) в ghcr.io — это и есть
`image.repository` чарта по умолчанию. Для собственной сборки соберите образ из `Dockerfile`,
загрузите в свой реестр и задайте `--set image.repository=…`.

Основные настройки — в `values.yaml` (с комментариями), допустимые значения проверяет
`values.schema.json`. Готовые наборы: `deploy/helm/kubron/ci/*-values.yaml`.

| Задача | Значения |
| --- | --- |
| Доступ снаружи с TLS | `ingress.enabled=true`, `ingress.className`, `ingress.hosts`, `ingress.tls` |
| Другое имя ключей в Secret | `secrets.keys.secretKey`, `secrets.keys.databaseUrl` |
| Работа с кластером, где запущен сам Kubron | `inCluster.enabled=true`, при необходимости `rbac.create=true` |
| Ограничить сеть | `networkPolicy.ingress.from`, `networkPolicy.egress.*` |

`secrets.create=true` создаёт Secret из values и годится только для разработки: ключ окажется в
истории релиза Helm. Ключ при этом всё равно не генерируется.

### Ingress и WebSocket

Helm-чарт по умолчанию ставит `KUBRON_TRUST_PROXY=1` независимо от способа публикации
(значение можно явно переопределить через `kubron.trustProxy: false`). Это позволяет работать
за TLS-балансировщиком или внешним прокси, в том числе без Ingress: сервер использует
`X-Forwarded-Proto` для определения внешней схемы и выставляет cookie `Secure`.

**Важно:** включайте доверие к прокси только если запросы к Service/Pod не могут обходить
доверенный прокси. Иначе клиент сможет подделать `X-Forwarded-Proto` (а также повлиять на
определение клиентского IP). Ограничьте входящий трафик с помощью
`networkPolicy.enabled=true` и `networkPolicy.ingress.from`, либо другим сетевым контролем.
Для отключения задайте `kubron.trustProxy: false`.

События и терминал идут по WebSocket (`/api/ws`, `/api/terminal/*`). Для ingress-nginx нужны
большие таймауты, иначе соединения рвутся через 60 секунд; готовый набор аннотаций, включая
привязку по cookie, лежит в `ci/ingress-values.yaml`.

### Первый запуск и токен первичной настройки

Пока в БД нет пользователей, анонимный `SetupAdmin` превратился бы в захват сервера, поэтому в сервисном режиме он
принимает только запросы с токеном (`X-Kubron-Setup-Token`, переменная `KUBRON_SETUP_TOKEN`, не короче 16 символов).
Чарт включает токен по умолчанию (`setup.enabled`):

- без настроек чарт создаёт Secret `<release>-setup` со случайным токеном (`setup.tokenLength`, по умолчанию 32).
  Значение сохраняется при `helm upgrade` (чарт читает его через `lookup`). Прочитать:

  ```sh
  kubectl -n <namespace> get secret <release>-setup -o jsonpath='{.data.KUBRON_SETUP_TOKEN}' | base64 -d
  ```

- `setup.existingSecret` и `setup.tokenKey` — свой Secret с токеном. **Для GitOps обязательно**: Argo CD и
  `helm template` рендерят чарт без доступа к кластеру, `lookup` пуст, и сгенерированный токен менялся бы при каждом
  рендере;
- `secrets.keys.setupToken` — токен лежит в основном Secret (`secrets.existingSecret`) под этим ключом.

Токен вводится на экране «Добро пожаловать». Без сети администратора можно создать прямо в БД; пароль передавайте
через stdin или `KUBRON_ADMIN_PASSWORD`, не аргументом командной строки (он попал бы в историю оболочки и список
процессов):

```sh
kubectl -n <namespace> exec -i deploy/<release> -- /kubron-server create-admin --username admin < password.txt
```

После создания первого администратора токен не используется; Secret `<release>-setup` можно удалить вместе с
`setup.enabled=false`.

### Домены, допустимые Host и привязка к реплике

- **Допустимые Host.** Чарт задаёт `KUBRON_ALLOWED_HOSTS` сам: это хосты из `ingress.hosts` (при `ingress.enabled`),
  `*.pf.<portForward.baseDomain>` (при port-forward) и `kubron.allowedHosts`. Сервер обслуживает только запросы с этими
  значениями заголовка `Host`: так нельзя подменить адрес в ссылках, cookie и кэше прокси. Если доступ идёт без Ingress
  (через Service или LoadBalancer), перечислите свой адрес в `kubron.allowedHosts`, иначе список останется пустым (чарт
  предупредит в `NOTES.txt`).
- **Доверие к прокси.** Helm-чарт по умолчанию включает `KUBRON_TRUST_PROXY=1` (`kubron.trustProxy: false`
  отключает его). Включайте только когда Pod достижим лишь через доверенный прокси: иначе клиент может подделать
  `X-Forwarded-Proto` и адрес для ограничения попыток входа. При необходимости ограничьте вход через
  `networkPolicy.ingress.from`. Число доверенных прокси — `KUBRON_TRUSTED_PROXY_HOPS` или
  `KUBRON_TRUSTED_PROXIES` (`kubron.extraEnv`; `docs/http-security.md`).
- **Привязка по cookie на Ingress** (`nginx.ingress.kubernetes.io/affinity: cookie`, пример в `ci/ingress-values.yaml`)
  рекомендуется для обоих хостов: основного и `*.pf.<baseDomain>`. Любая реплика обслуживает любой запрос, но терминалы,
  логи и потоки port-forward живут на реплике, которая их открыла: запрос к чужой реплике получает `409 stream_elsewhere`
  (или `421` для потока port-forward) и повторяется. Билет port-forward одноразовый в пределах одной реплики, поэтому
  привязка потока к реплике обязательна, а не оптимизация. Привязка уменьшает число таких повторов.

### NetworkPolicy

По умолчанию входящий трафик разрешён из namespace `ingress-nginx`, исходящий — DNS, PostgreSQL (порт 5432),
API-серверы кластеров и провайдеры OIDC. Политика требует CNI с поддержкой NetworkPolicy.

| Правило egress | По умолчанию | Настройка |
| --- | --- | --- |
| DNS (53) | kube-dns в `kube-system` | `networkPolicy.egress.dns.to` |
| PostgreSQL (5432) | куда угодно: **сузьте** до своей БД | `postgres.cidrs` (список CIDR) или `postgres.to` (готовые правила), `postgres.ports` |
| API-серверы кластеров (443, 6443) | любые адреса **кроме** `169.254.0.0/16` и `fd00:ec2::254/128`, плюс любые поды кластера | `clusterApi.cidrs` (рекомендуется), `clusterApi.to`, `clusterApi.except`, `clusterApi.ports`, `clusterApi.allowCluster` |
| IdP на нестандартных портах | порт 443 уже входит в правило API-серверов; отдельного правила нет | `idp.ports` (например `[8443]`), `idp.cidrs`, `idp.to` |

**Исключения по умолчанию.** Адреса `169.254.0.0/16` (link-local, в том числе метаданные облака `169.254.169.254`) и
`fd00:ec2::254/128` (метаданные AWS по IPv6) закрыты всегда, пока вы не заменили правило своим `to`: пользователь Kubron
не должен суметь направить сервер на metadata-сервис. Это **второй рубеж**: первый — политика адресов приложения
(`kubron.clusterAddrPolicy`, раздел «Адрес API-сервера кластера»), и он проверяет адрес на каждом соединении, а не
только в сети. Исключения IPv4 и IPv6 пишутся одним списком, чарт раскладывает их по `0.0.0.0/0` и `::/0`.

**Сузьте до своих сетей.** Лучший вариант — перечислить сети, где живут ваши кластеры и IdP:

```yaml
networkPolicy:
  egress:
    postgres:
      cidrs: [10.30.0.0/24]
    clusterApi:
      cidrs: [10.20.0.0/16, 192.168.50.0/24]
    idp:
      ports: [8443]
      cidrs: [10.40.0.0/24]
```

Приоритет внутри правила: `to` (готовые правила NetworkPolicy, заменяют всё) > `cidrs` > «любые адреса, кроме `except`».
Готовый пример — `deploy/helm/kubron/ci/restricted-values.yaml`.

**CNI.** `ipBlock` по спецификации описывает внешние адреса, и часть CNI (например Cilium) не относит к нему адреса
узлов и подов своего кластера. Поэтому правило API-серверов по умолчанию содержит и `namespaceSelector: {}` (любые поды
на тех же портах): оно нужно, когда API-сервер или IdP работают подом в этом же кластере. Если API-сервер вашего
кластера — адрес узла управляющего слоя (режим `in-cluster`) и CNI его не пропускает, добавьте правило своей CNI через
`networkPolicy.egress.extra` или задайте `clusterApi.to`. Какие именно правила нужны, зависит от CNI; проверьте
подключение к кластеру после установки.

### Метрики

`metrics.enabled=true` включает `/metrics` на отдельном порту (`metrics.port`, 9090), отдельный Service
`<release>-metrics` и правило NetworkPolicy, пускающее на этот порт только `networkPolicy.metrics.from`
(по умолчанию namespace `monitoring`). Ingress порт метрик не получает. Для Prometheus Operator
`metrics.serviceMonitor.enabled=true`. Список метрик и запросы — `docs/metrics.md`.

### Журнал и аудит

Журнал процесса — JSON в stderr (`kubron.logLevel`, `kubron.logFormat`), у каждого запроса есть
`request_id` (заголовок `X-Request-Id`). `kubron.auditStdout=true` дублирует аудит JSON-строками в stdout
для внешнего сборщика. Подробности и гарантии по секретам — `docs/logging.md`.

### RBAC режима in-cluster

`inCluster.enabled=true` монтирует токен ServiceAccount (по умолчанию он не монтируется): Kubron ходит в кластер, где
запущен сам, под этим ServiceAccount. `rbac.create=true` создаёт ClusterRole и привязывает её к ServiceAccount.

**Профиль — потолок прав для всех пользователей.** Токен один на всех: подмены личности нет (ADR-0035), а права людей
ограничивают только роли и команды самого Kubron. Поэтому RBAC ServiceAccount определяет максимум, который сможет сделать
в этом кластере любой пользователь, включая администратора Kubron: если профиль не разрешает запись, запись не получится
ни у кого. Выбирайте минимально достаточный профиль (`rbac.profile`):

| Профиль | Что разрешено ServiceAccount | Что работает в Kubron |
| --- | --- | --- |
| `readonly` (по умолчанию) | `get/list/watch` по группам API, которые читает Kubron (workload'ы, сеть, хранилище, RBAC-объекты, CRD, метрики), **без `secrets`** | просмотр (`read`) |
| `operator` | `readonly` плюс: `patch/update` Deployment, StatefulSet, DaemonSet (restart, rollback), `scale` Deployment и StatefulSet, `create/delete` Job (повтор), `patch` узлов (cordon) | просмотр и безопасные операции (`operate`): restart, scale, rollback, повтор Job, cordon |
| `custom` | только `rbac.customRules` либо существующая ClusterRole (`rbac.existingClusterRole`) | то, что вы выдали |

Правила профилей выведены из вызовов Kubernetes API в коде (`internal/k8s`) для прав `read` и `operate`; шаблоны лежат в
`values.yaml` (`rbac.readonlyRules`, `rbac.operatorRules`).

**Что читает Kubron Intelligence.** Для расследований, графа зависимостей и корреляции профилю `readonly` достаточно
чтения (`get`, `list`) следующих видов; все они уже входят в `rbac.readonlyRules`, дополнять роль для второй итерации
Intelligence не нужно:

| Группа API | Ресурсы | Зачем |
| --- | --- | --- |
| core | `pods`, `pods/log`, `events`, `namespaces`, `nodes`, `services`, `persistentvolumeclaims`, `persistentvolumes` | цели, цепочки, хранилище, Node |
| core | `configmaps` | проверка существования ссылки Pod; `data` и `binaryData` отбрасываются при чтении, значения нигде не сохраняются |
| `apps` | `deployments`, `replicasets`, `statefulsets`, `daemonsets` | цели и владельцы Pod |
| `batch` | `jobs`, `cronjobs` | цели и владельцы Pod |
| `networking.k8s.io` | `ingresses`, `ingressclasses` | цель Ingress, связь Ingress → Service и класс |
| `autoscaling` | `horizontalpodautoscalers` | цель HPA, связь HPA → workload |
| `discovery.k8s.io`, `storage.k8s.io` | `endpointslices`, `storageclasses` | endpoints Service, класс хранилища |

`secrets` в список не входят и не добавляются: Intelligence их не читает. `controllerrevisions` не нужны.
Расследование цепочки добавляет запросы чтения (не более 40 дополнительных на расследование, ADR-0024 §3), поэтому
нагрузка на API-сервер ограничена и растёт только с числом открываемых расследований.

Если права на какой-то вид нет (свой профиль `custom`, роль `view` без нужных групп, выдача только в отдельных
namespace), расследование не падает: объекты помечаются `Unknown` с причиной `forbidden`, а отчёт содержит
`MissingContext`. В режиме namespace-scoping недоступно чтение Node и кластерных видов (Node, IngressClass,
StorageClass, PersistentVolume), и список затронутых Pod узла помечается неполным.

**Что профили не покрывают намеренно.** Терминал пода (`pods/exec`, `pods/attach`), port-forward, оболочка узла (создаёт
привилегированный под), drain (`pods/eviction`), правка и удаление произвольных объектов, Helm (релизы хранятся в Secret'ах
и применяют произвольные манифесты) требуют широких прав, и выдавать их по умолчанию нельзя. Включайте их осознанно через
`custom`. Отладочные контейнеры требуют ещё и `patch` на `pods/ephemeralcontainers`. Права Kubron `exec`, `nodeshell`, `debug`,
`portforward`, `write` при этом всё равно можно отключить для всех: `kubron.disableExec`, `kubron.disableNodeShell`,
`kubron.disableDebug`, `kubron.disablePortForward`.

- **Значения Secret.** По умолчанию ServiceAccount не читает `secrets`, поэтому значения Secret недоступны никому.
  `rbac.allowSecretsRead=true` добавляет `get/list/watch` на `secrets` кластера для любого профиля: после этого их увидят
  все, у кого в Kubron есть право `secrets.read` (роли `operator` и `admin`).
- **Пользовательские ресурсы** (CRD, Argo CD `Application`, объекты Flux и др.) в профили не входят: добавьте нужные
  группы в `rbac.extraRules`. Готовый фрагмент для Flux — в разделе ниже.
- **Существующая роль.** `rbac.profile=custom` и `rbac.existingClusterRole=view` привязывают ServiceAccount к встроенной
  роли `view` без собственной ClusterRole. Встроенная `view` не включает `secrets`, а `edit` и `admin` включают и дают запись:
  привязывайте их только когда это действительно нужно.
- **Смена профиля** применяется сразу при `helm upgrade`; перезапуск подов не нужен, права проверяет API-сервер.

#### Права для Flux CD

Профили `rbac.profile` правил Flux не содержат (как и для Argo CD): объекты Flux читаются и меняются только если вы
добавили правила в `rbac.extraRules`. Правила попадают в ClusterRole чарта; при `rbac.existingClusterRole` они не
используются, и нужные права выдаются в самой привязанной роли. Фрагмент ниже разбит по уровням: оставьте только то,
что нужно.

```yaml
rbac:
  extraRules:
    # Чтение (право Kubron `read`): списки, детали, дашборд, граф. Нужны все три глагола: список строится из informer'а.
    - apiGroups: [kustomize.toolkit.fluxcd.io]
      resources: [kustomizations]
      verbs: [get, list, watch]
    - apiGroups: [helm.toolkit.fluxcd.io]
      resources: [helmreleases]
      verbs: [get, list, watch]
    - apiGroups: [source.toolkit.fluxcd.io]
      resources: [gitrepositories, ocirepositories, helmrepositories, helmcharts, buckets]
      verbs: [get, list, watch]
    - apiGroups: [notification.toolkit.fluxcd.io]
      resources: [alerts, providers, receivers]
      verbs: [get, list, watch]
    - apiGroups: [image.toolkit.fluxcd.io]
      resources: [imagerepositories, imagepolicies, imageupdateautomations]
      verbs: [get, list, watch]

    # Reconcile (право Kubron `operate`), suspend и resume (право `write`): merge-patch аннотации и `spec.suspend`.
    - apiGroups: [kustomize.toolkit.fluxcd.io]
      resources: [kustomizations]
      verbs: [patch]
    - apiGroups: [helm.toolkit.fluxcd.io]
      resources: [helmreleases]
      verbs: [patch]
    - apiGroups: [source.toolkit.fluxcd.io]
      resources: [gitrepositories, ocirepositories, helmrepositories, helmcharts, buckets]
      verbs: [patch]
    - apiGroups: [image.toolkit.fluxcd.io]
      resources: [imagerepositories, imageupdateautomations]
      verbs: [patch]

    # Удаление (право Kubron `write`): только Kustomization и HelmRelease.
    - apiGroups: [kustomize.toolkit.fluxcd.io]
      resources: [kustomizations]
      verbs: [delete]
    - apiGroups: [helm.toolkit.fluxcd.io]
      resources: [helmreleases]
      verbs: [delete]
```

- **Чтение без изменений.** Достаточно первого блока: раздел Flux покажет статусы, ресурсы и граф, а кнопки действий
  закончатся ошибкой Kubernetes RBAC (`forbidden`). Права Kubron (`operate`, `write`) выдают возможность в самом Kubron,
  но не отменяют RBAC кластера: нужны оба уровня.
- **Prune и uninstall.** Удаление `Kustomization` с `prune: true` и `HelmRelease` выполняют контроллеры Flux под своими
  учётными записями; ServiceAccount Kubron для этого лишних прав не получает. Само удаление объекта Flux Kubron откатить
  не может: восстановление идёт из Git.
- **Секреты.** Правила не затрагивают `secrets`: значения `spec.values`, `valuesFrom` и подстановок `postBuild`
  в Kubron не отдаются независимо от `rbac.allowSecretsRead`.

## Несколько реплик (HA)

Сервер рассчитан на две и более реплик: веб-сессии и пользователи хранятся в PostgreSQL и общие для
всех реплик, изменения (выход, смена пароля, права, состояния кластеров) расходятся между репликами
через `LISTEN/NOTIFY`, а остановка реплики — корректный draining. Эксплуатация — `docs/ha.md`,
сессии — `docs/ha-sessions.md`, решения — ADR-0021.

- **Прямое соединение с PostgreSQL для слушателя.** pgbouncer в режиме `transaction` не поддерживает
  `LISTEN`: прямой адрес задаётся `KUBRON_DB_LISTEN_URL` (только окружение; публикация событий идёт
  через обычный пул).
- **Идентификатор реплики.** `KUBRON_REPLICA_ID` / `--replica-id`; без него — «имя узла + случайный
  суффикс процесса». Заданный вручную должен быть уникален среди реплик.
- **Остановка (SIGTERM).** Реплика перестаёт принимать новые WebSocket и терминалы (`503`), ждёт
  `KUBRON_DRAIN_DELAY` (за Ingress/Service рекомендуется `5s`; меньше `terminationGracePeriodSeconds`
  пода минус 10 с) и закрывает соединения кодом `1012`; веб-клиент переподключается сам.
- **Потери при гибели реплики.** Открытые терминалы, логи и port-forward пропадают вместе с
  процессом и открываются заново; входы, настройки и права не теряются.
- **Чарт.** По умолчанию `replicaCount: 2`: создаются PodDisruptionBudget (`minAvailable: 1`) и мягкое
  правило размещения реплик на разных узлах (`topologySpreadConstraints` и `affinity` заменяют его).
  `kubron.drainDelay` (по умолчанию `5s`) задаёт `KUBRON_DRAIN_DELAY`; `secrets.keys.dbListenUrl` — ключ Secret
  с прямым адресом PostgreSQL для `LISTEN`. Привязка по cookie на Ingress (пример в `values.yaml`) уменьшает
  число повторных открытий терминалов и логов, но не обязательна. `replicaCount: 1` допустим; тогда PDB не
  создаётся. Готовые наборы — `ci/replicas-values.yaml`, `ci/single-values.yaml`.

## Phase 6: Web Trigger Ingress и server-owned deployment identity

При PostgreSQL-конфигурации сервер регистрирует `POST /api/triggers`; endpoint только проверяет подпись источника и сохраняет durable receipt. Он не выполняет Kubernetes-действий. Inbox worker использует durable lease/fencing только на время проверки receipt и атомарного handoff в Plan/Run. После фиксации handoff receipt завершается; server-owned Run продолжает выполняться независимо от worker lease и HTTP/Desktop lifecycle. `webphase6.NewInboxJob` адаптирует worker к существующему leader-locked jobs runner; он подключается только вместе с полностью сконфигурированным receipt processor.\n\nМиграции Trigger Inbox, Budget Ledger и Autonomy Controls активированы как `0035`–`0037`; rollback отказывается удалять уже записанные receipts, reservations и control history.

Для будущего включения Autonomous Web runtime предусмотрены только server-side переменные:

- `KUBRON_DEPLOYMENT_ID` — стабильный ID deployment.
- `KUBRON_DEPLOYMENT_AUDIT_ORGANIZATION_ID` — Organization для Critical Audit операций deployment-wide scope.
- `KUBRON_DEPLOYMENT_OPERATOR_IDS` — явный список user ID deployment operators через запятую; этот список не даёт прав на tenant-owned scope.

Первые две переменные задаются вместе. При отсутствии или некорректности deployment identity deployment-wide controls и Autonomous dispatch должны оставаться fail-closed. Значения не принимаются через HTTP/RPC. Само наличие этих переменных пока не включает autonomous processing: для запуска worker требуется завершённая trusted target/facts resolver composition и повторная проверка `ValidateProcessingContextTx` в транзакции создания Plan.

## Port-forward в веб-режиме

В сервисном режиме port-forward работает через HTTP-прокси (ADR-0023): порт на хосте сервера не
открывается, каждый поток получает свой origin `https://{id}.pf.<base-domain>`. Что нужно:

- `KUBRON_PF_BASE_DOMAIN` — базовый домен (например `kubron.example.com`; поток —
  `{id}.pf.kubron.example.com`). **Используйте отдельный регистрируемый домен** (не поддомен домена Kubron): JS проксированного
  приложения работает на `*.pf.<base-domain>` и на вложенном поддомене может подменить (cookie tossing) cookie родительского
  домена. Префикс `__Host-` у cookie сессии защищает при HTTPS, но отдельный домен убирает класс атак целиком;
- DNS-запись `*.pf.<base-domain>`, wildcard-сертификат и правило Ingress для этого хоста;
- HTTPS: режим `proxy` требует TLS (`KUBRON_PF_SCHEME=http` допускается только на loopback).

В Helm-чарте это блок `portForward` (`baseDomain`, `scheme`, `idleTimeout`, `maxDuration`): при `ingress.enabled` чарт сам
добавляет в Ingress правило для хоста `*.pf.<baseDomain>` на тот же сервис (хост выбирает сам сервер). Wildcard-сертификат
нужно указать в `ingress.tls` (`*.pf.<baseDomain>`), DNS-запись `*.pf.<baseDomain>` создаётся вне чарта; пример значений —
`deploy/helm/kubron/ci/portforward-values.yaml`. Привязка по cookie (`nginx.ingress.kubernetes.io/affinity: cookie`) действует
и на этот хост: поток живёт на реплике, открывшей его, чужая реплика отвечает `421`, и браузер повторяет запрос.

Если Argo CD опубликован (Ingress), укажите его адрес в настройках кластера («Argo CD → Адрес»): `OpenArgoUI`
откроет его напрямую, поток не создаётся и порты не нужны — это предпочтительный вариант, а прокси остаётся запасным.
Принимаются только `http(s)`-адреса без логина, query и fragment.

Несколько реплик: поток port-forward живёт на реплике, которая его открыла. Для хоста `*.pf.<base-domain>` включите на
Ingress привязку по cookie (`nginx.ingress.kubernetes.io/affinity: cookie`); запрос, попавший на другую реплику,
получает `421`, а `GetPortForwardURL` и `StopPortForward` — `409 stream_elsewhere` (интерфейс повторяет их сам).

Без `KUBRON_PF_BASE_DOMAIN` port-forward в сервисном режиме выключен (предупреждение в логе);
явно отключается `KUBRON_DISABLE_PORT_FORWARD`. Длительность потока ограничена
`KUBRON_PF_IDLE_TIMEOUT` и `KUBRON_PF_MAX_DURATION`; начало и конец потока попадают в аудит
(`portforward.start/stop`). Трафик потока идёт через API-сервер кластера (SPDY), поэтому
дополнительного egress в NetworkPolicy не нужно.

## Терминалы и оболочка узла

Терминал пода (exec/attach) требует права `exec`. Оболочка на узле — привилегированный под с оболочкой
хоста — требует отдельного права `nodeshell`, по умолчанию его есть только у роли администратора.
Отладочный (ephemeral) контейнер в работающем поде требует отдельного права `debug` (по умолчанию только у
администратора) и `exec` для терминала; образы можно ограничить списком `KUBRON_DEBUG_IMAGES`. Kubernetes не умеет
удалять ephemeral-контейнеры, поэтому каждый запуск остаётся в spec пода до его удаления.
Администратор сервера может отключить возможности для всех независимо от ролей:
`KUBRON_DISABLE_EXEC` (терминалы подов, оболочка узла и отладочные контейнеры), `KUBRON_DISABLE_NODE_SHELL`,
`KUBRON_DISABLE_DEBUG`, `KUBRON_DISABLE_PORT_FORWARD`; интерфейс скрывает недоступное по `GetCapabilities`, а методы отвечают
понятной ошибкой. Терминал закрывается по абсолютному сроку `KUBRON_TERMINAL_MAX_DURATION` (по умолчанию
8h) и после простоя без ввода `KUBRON_TERMINAL_IDLE_TIMEOUT` (30m); `0` снимает ограничение. Начало и конец
сессии пишутся в аудит (`terminal.start/stop`, `nodeshell.start/stop`: пользователь, кластер, namespace/под,
причина и длительность).

Число одновременных сессий одного пользователя ограничено: `KUBRON_MAX_TERMINALS` (по умолчанию 8),
`KUBRON_MAX_LOG_STREAMS` (20) и `KUBRON_MAX_PORT_FORWARDS` (10); `0` снимает ограничение. В чарте это
`kubron.maxTerminals`, `kubron.maxLogStreams` и `kubron.maxPortForwards` (пусто — значение по умолчанию).

## Helm: состояние и доступ к сети

**Где хранится состояние.** В сервисном режиме (кластеры в PostgreSQL) репозитории Helm, OCI-реестры
и журнал операций хранятся в БД (миграция `0005`) и принадлежат **команде**: участники команды видят
репозитории и журнал кластеров своей команды, чужие — нет (чужое имя или идентификатор операции
отвечает «не найдено»). Репозиторий с тем же именем может быть у каждой команды. Пароли репозиториев
и реестров шифруются тем же ключом, что и секреты кластеров (`secretbox`), поэтому `kubron-server rekey`
перешифровывает и их; они не возвращаются через API и не пишутся в логи. Журнал хранит 200 последних
операций на команду и переживает удаление кластера. Операции Helm попадают в журнал аудита с `teamId`
и `clusterId`. Файлы `helm/repositories.yaml`, `oci.yaml`, `registry-config.json` и `operations.json`
в сервисном режиме не используются; существующие файлы в БД автоматически не переносятся
(репозитории нужно добавить заново). Десктоп и режим без БД работают с файлами, как раньше.

**Несколько реплик.** Кэш индексов репозиториев и тегов OCI лежит в `emptyDir` каждой реплики. Репозиторий,
добавленный на одной реплике, на другой докачивается сам при первом поиске, просмотре версий или установке; список
репозиториев и проверка обновлений не ждут сеть и подгружают кэш в фоне (до этого показывается подсказка
«запустите Update»). «Обновить» обновляет кэш только реплики, принявшей запрос, поэтому реплики могут ненадолго
показывать разные версии чартов. Решение описано в ADR-0023, раздел «Решения, принятые после реализации».

**Защита от SSRF.** Адреса репозиториев и реестров задаёт пользователь, поэтому сервер проверяет
адрес **на каждом соединении** (а не только разбором URL): подмена DNS между проверкой и соединением
и редиректы не обходят запрет. Всегда запрещены loopback, link-local (в том числе `169.254.169.254`
и `fd00:ec2::254`), `0.0.0.0/8`, multicast; адреса вида `2130706433`, `0177.0.0.1`, `::ffff:127.0.0.1`
и IPv4 внутри NAT64/6to4 приводятся к обычному виду. Допустимы только схемы `http` и `https`.
Запрос к запрещённому адресу выглядит для пользователя как обычная «connection refused»;
причина (адрес и класс, без URL и учётных данных) пишется только в серверный лог. Прокси из окружения
(`HTTP_PROXY`) для запросов Helm не используется.

| Переменная | Значение |
| --- | --- |
| `KUBRON_HELM_ADDR_POLICY` | `strict` (по умолчанию): дополнительно запрещены частные диапазоны `10/8`, `172.16/12`, `192.168/16`, `fc00::/7`, `100.64/10`; `permissive`: только «всегда запрещено»; `off`: проверка выключена |
| `KUBRON_HELM_ALLOW_CIDRS` | Исключения: CIDR или адреса через запятую, например `10.20.0.0/16`. Снимают запрет с loopback, link-local и частных диапазонов, но **не** с адресов метаданных облака, unspecified и multicast |

Опечатка в значении не выключает защиту: сервер не запустится с понятной ошибкой.

**Внимание при обновлении.** По умолчанию действует `strict`: репозиторий чартов на внутреннем адресе
(`10.x`, `192.168.x`) перестанет открываться, пока его сеть не добавлена в `KUBRON_HELM_ALLOW_CIDRS`.
Задайте переменные через `kubron.extraEnv` значений чарта (список в формате `container.env`).

### Адрес API-сервера кластера

Адрес API-сервера берётся из kubeconfig, который прислал пользователь, поэтому им тоже можно воспользоваться
как SSRF (направить сервер на metadata-сервис или внутреннюю службу). В сервисном режиме (БД или адрес не на
loopback) проверка **включена по умолчанию** (`permissive`); режим одного пользователя на loopback по умолчанию без
проверки. Отключить её в сервисном режиме можно только явно (`off`), сервер пишет предупреждение в журнал.

| Переменная | Значение |
| --- | --- |
| `KUBRON_CLUSTER_ADDR_POLICY` | `permissive` (по умолчанию в сервисном режиме: запрещены loopback, link-local и метаданные облака; частные сети разрешены), `strict` (дополнительно закрыты частные диапазоны) или `off` (по умолчанию вне сервисного режима) |
| `KUBRON_CLUSTER_ADDR_ALLOW_CIDRS` | Исключения, как у Helm: снимают запрет с loopback и link-local, но не с метаданных облака; для CI на kind: `127.0.0.0/8` |

Что проверяется при включении: адрес в kubeconfig при добавлении и при каждом подключении, пробное подключение,
а также каждое соединение клиента (запросы к API, discovery, informers, Helm, терминал и port-forward).
`proxy-url` в kubeconfig не допускается (запрос ушёл бы на прокси, а проверялся бы только его адрес),
прокси из окружения не используется. Подключение `in-cluster` проверке не подлежит: адрес сервера задаёт сам

кластер. Тем же правилам подчиняется и адрес провайдера аутентификации (IdP) при входе через брокер, включая `token_endpoint` из его ответа; IdP во внутренней сети при `strict` нужно добавить в исключения. Рекомендуемый профиль для IdP — `permissive`: loopback, link-local и метаданные облака закрыты, внутренний IdP работает без настройки.

кластер. Тем же правилам подчиняются все обращения OIDC-провайдера к IdP (discovery, authorization, token, device, JWKS, userinfo и отзыв), включая endpoint-адреса из discovery-ответа. Нативный провайдер AKS использует тот же защищённый клиент для device-code, client-credentials, password и refresh запросов к Azure authority. Адреса проверяются на каждом соединении и каждом redirect; прокси из окружения отключены, действуют таймаут и лимит ответа. IdP во внутренней сети при `strict` нужно добавить в исключения. Рекомендуемый профиль — `permissive`: loopback, link-local и метаданные облака закрыты, внутренний IdP работает без настройки. На десктопе разрешены HTTP и loopback, как предусмотрено `idpnet`; веб-сервер принимает только HTTPS.


## Проверка образа и чарта

Каждый релиз (тег `vX.Y.Z`) собирается в GitHub Actions (`release.yml` → `publish.yml`), и перед `push` образ проходит
Trivy (HIGH/CRITICAL с готовым исправлением останавливают публикацию). К опубликованным образу и чарту прилагаются:

| Что | Где | Чем проверять |
| --- | --- | --- |
| Подпись cosign (keyless, Sigstore): личность — workflow `publish.yml` на теге | OCI-реестр рядом с образом и чартом | `cosign verify`, политики admission-контроллеров (Kyverno и др.) |
| Аттестация происхождения (SLSA provenance) | GitHub и реестр | `gh attestation verify` |
| Аттестация SBOM (образ — SPDX, чарт — CycloneDX) | GitHub и реестр | `gh attestation verify --predicate-type …` |
| Файлы SBOM `kubron-sbom_<версия>_{image,chart,desktop}.*.json` | GitHub Release | скачать из релиза; суммы — в `SHA256SUMS.txt` |

Проверяйте **digest**, а не только тег: тег `latest` и теги версий в реестре изменяемы, подпись относится к digest.

```sh
VERSION=0.7.0                       # версия без «v»
IMAGE=ghcr.io/24dso-lab/kubron
CHART=ghcr.io/24dso-lab/charts/kubron

# 1. Происхождение образа: собран workflow publish.yml этого репозитория
gh attestation verify "oci://$IMAGE:$VERSION" --repo 24DSO-lab/kubron \
  --signer-workflow 24DSO-lab/kubron/.github/workflows/publish.yml

# 2. SBOM образа (SPDX) и чарта (CycloneDX) как проверенные аттестации
gh attestation verify "oci://$IMAGE:$VERSION" --repo 24DSO-lab/kubron \
  --predicate-type https://spdx.dev/Document/v2.3
gh attestation verify "oci://$CHART:$VERSION" --repo 24DSO-lab/kubron \
  --predicate-type https://cyclonedx.org/bom

# 3. Подпись cosign образа и чарта. Личность: workflow publish.yml на теге vX.Y.Z
IDENTITY='^https://github\.com/24DSO-lab/kubron/\.github/workflows/publish\.yml@refs/tags/v[0-9].*$'
cosign verify "$IMAGE:$VERSION" \
  --certificate-identity-regexp "$IDENTITY" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
cosign verify "$CHART:$VERSION" \
  --certificate-identity-regexp "$IDENTITY" \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Регулярное выражение сознательно требует тег `refs/tags/v…`: ручные пробные сборки (`0.0.0-dev.<sha>`) подписываются с ветки
и проверку не пройдут. Подпись сделана cosign 3.x.

Для установки по digest (рекомендуется в production): `helm install … --set image.digest=sha256:…` (значение имеет приоритет
над `image.tag`).

**Политика admission-контроллера.** Пример для Kyverno: запретить запуск образов Kubron без подписи нашего workflow
(проверьте поля под версию вашего Kyverno):

```yaml
apiVersion: kyverno.io/v1
kind: ClusterPolicy
metadata:
  name: verify-kubron-image
spec:
  webhookTimeoutSeconds: 30
  rules:
    - name: verify-signature
      match:
        any:
          - resources:
              kinds: [Pod]
      verifyImages:
        - imageReferences:
            - "ghcr.io/24dso-lab/kubron*"
          failureAction: Enforce
          mutateDigest: true
          attestors:
            - entries:
                - keyless:
                    issuer: https://token.actions.githubusercontent.com
                    subjectRegExp: '^https://github\.com/24DSO-lab/kubron/\.github/workflows/publish\.yml@refs/tags/v[0-9].*$'
                    rekor:
                      url: https://rekor.sigstore.dev
```

Раз в неделю workflow `scheduled-scan.yml` сканирует последний стабильный образ Trivy и открывает issue с меткой `security`,
если для HIGH/CRITICAL уже есть исправление. Сторонние зависимости (Go, npm) проверяют `govulncheck`, `npm audit` и
osv-scanner в CI; исключения сканеров — только в `.trivyignore` и `osv-scanner.toml`, с обоснованием и сроком до 180 дней
(`scripts/check-ignores.py`).

## Вход в кластеры: что настроить в IdP


Пользователи входят в кластеры через окно входа (см. [docs/cluster-sign-in.md](cluster-sign-in.md)). От
администратора требуется следующее.

* **Device grant (RFC 8628).** Для входа «по коду устройства» у OIDC-клиента в IdP должен быть включён
  Device Authorization Grant (в Keycloak: клиент → «OAuth 2.0 Device Authorization Grant Enabled»). Если IdP
  отвечает `unauthorized_client`, пользователь переходит на вход через браузер (`paste-redirect`), если он
  настроен.
* **Redirect URI.** Для входа «через браузер» (`paste-redirect`) регистрировать новые redirect URI **не нужно**:
  используется тот, что указан в kubeconfig (например, `http://localhost:8000`). Пользователь копирует адрес,
  на который перешёл браузер, из адресной строки. IdP должен принимать этот адрес как есть.
* **Веб-клиент для возврата на сервер (`browser-callback`).** Задайте `KUBRON_PUBLIC_URL` (см. выше), а в разделе
  «Пользователи» (администратор организации, `SetWebOIDCClient`) укажите публичный client id веб-клиента **и issuer**
  IdP, у которого он зарегистрирован. В IdP зарегистрируйте redirect URI `<KUBRON_PUBLIC_URL>/auth/cluster/callback`.
  Клиент применяется только к кластерам, в kubeconfig которых указан тот же issuer и вход через authorization code
  (`grant` `authcode` или не указан). Кластеры с другим issuer и другие виды входа (`password`, `device-code`,
  `authcode-keyboard`, `legacy-refresh`) используют клиент из своего kubeconfig. Настройка прежнего вида (только
  client id, без issuer) не применяется: задайте issuer. Пока что-то из этого не задано, работает вход
  `paste-redirect`. При смене или удалении клиента пользователи, входившие через него, входят заново (refresh-токен
  привязан к клиенту). Один веб-клиент покрывает один IdP.
* **Refresh-токен и `offline_access`.** Чтобы вход не повторялся при каждом подключении, IdP должен выдавать
  refresh-токен. Для Dex у клиента нужен scope `offline_access`: добавьте в kubeconfig
  `--oidc-extra-scope=offline_access`. Без него пользователю придётся входить заново, когда истечёт ID-токен.
* **IdP по `http` в серверном режиме не работает.** Адрес IdP должен быть `https`: `http` и loopback допускаются
  только в десктопе (политика C.1). Для тестового IdP поднимите TLS или проверяйте вход в десктопе.
* **Общая учётная запись команды.** Администратор кластера при добавлении или правке кластера команды ставит
  «Общая учётная запись команды». Вход под ней вводит администратор кластера один раз при подключении (проверяет
  провайдер входа), результат хранится зашифрованным и используется всей командой; остальные участники, пока
  входа нет, видят «обратитесь к администратору кластера». Если пароль в провайдере сменился, в окне правки
  кластера нажмите «Забыть общий вход»: следующее подключение попросит войти заново. Пароль в Kubron
  нигде не вводится отдельно от окна входа и не попадает в журнал.
* **Плагины.** Сервер плагины не запускает (веб-режим): пользователи получают токен на своём компьютере и
  вставляют его в окно «Получение токена вручную». Установка клиентских утилит на сервер не нужна.
* **Десктоп.** Плагины из kubeconfig запускаются только после подтверждения пользователя; решения
  «Всегда» хранятся в `exec-trust.json` в каталоге данных приложения. Чтобы сбросить доверие, удалите файл.
* **Сетевая политика.** Все обращения к IdP идут через политику `netpolicy.ScopeClusterAPI` (задача C.1):
  разрешите серверу адреса discovery, authorization, token, device и JWKS вашего IdP.

Пользователи входят в кластеры через окно входа (см. [руководство пользователя](cluster-sign-in.md)). Для веб-сервера
настройте egress к IdP и параметры клиента; для десктопа loopback и локальные HTTP-адреса допускаются только на машине
пользователя.

* **Issuer и TLS.** В веб-режиме issuer должен использовать HTTPS с сертификатом, которому доверяет сервер. Не используйте
  `insecure-skip-tls-verify`: Kubron отклоняет этот параметр для веб-входа. CA IdP можно передать встроенными данными
  kubeconfig; файловые пути на сервере не читаются.
* **Authorization Code + PKCE.** Для браузерного входа включите Authorization Code Flow и PKCE S256 на клиенте IdP.
  В режиме `paste-redirect` redirect URI формируется из `--listen-address` (по умолчанию `127.0.0.1:8000`, затем `127.0.0.1:18000`)
  и `--oidc-redirect-url-hostname` (по умолчанию `localhost`); IdP должен разрешать получившийся URI. Пользователь копирует полный адрес
  возврата из адресной строки и вставляет его в Kubron. Новая callback-страница на сервере для этого режима не нужна.
* **Device grant (RFC 8628).** Если пользователи должны входить по коду устройства, включите Device Authorization Grant
  на публичном OIDC-клиенте. Kubron обнаруживает endpoint через discovery, учитывает `interval` и `slow_down`; если
  IdP не поддерживает grant или отвечает `unauthorized_client`, Kubron автоматически предлагает совместимый
  браузерный способ.
* **Password grant.** Используйте только если ваш IdP и политика безопасности допускают Resource Owner Password Credentials.
  Для Keycloak это Direct Access Grants. Пароль личного пользователя не сохраняется; для явно выбранной общей
  технической учётной записи команды сохранённые данные шифруются.
* **Сетевой доступ.** Разрешите серверу обращаться к issuer и к endpoint-адресам, полученным из OIDC discovery:
  authorization, token, device authorization, JWKS и, если используются, userinfo/revocation. Проверка адресов и
  редиректов повторяется на каждом запросе по политике `netpolicy.ScopeClusterAPI`; сетевые прокси из окружения не
  используются. Учитывайте, что часть endpoint может размещаться на отдельном hostname.
* **Плагины.** Сервер никогда не запускает произвольные команды из kubeconfig. Для неподдерживаемого `exec` пользователь
  запускает показанную команду на своём компьютере и вставляет токен или `ExecCredential` JSON. На десктопе команда
  выполняется только после явного подтверждения пользователя; серверные утилиты устанавливать не нужно.
* **Секреты и ключ.** В режиме PostgreSQL задайте стабильный `KUBRON_SECRET_KEY` и храните его отдельно от резервной копии
  БД. Ротация выполняется `kubron-server rekey`; не удаляйте прежний ключ, пока не завершено перешифрование.


## Резервное копирование

Ключ и БД копируются **отдельно друг от друга и хранятся в разных местах**: копия БД без ключа бесполезна для
секретов, а копия ключа рядом с копией БД лишает ключ смысла. Порядок копирования, восстановление, ротация ключа и
`rekey` — в `docs/backup.md`. Сервер при старте проверяет, что ключ читает данные в БД, и не запускается с
неверным ключом; восстановление из копии проверяет job `restore-check` в CI.

## Ограничения

- **Потоки при перезапуске.** Веб-сессии хранятся в PostgreSQL и переживают перезапуск и обновление
  пода: повторный вход не нужен. Открытые терминалы, логи и port-forward живут в процессе и
  пропадают вместе с ним: при корректном завершении соединения закрываются кодом `1012`, клиент
  переподключается к живой реплике. Для обновления используется `RollingUpdate` с
  `maxUnavailable: 0`; миграции применяются под advisory-lock, а прежняя версия работает с более
  новой схемой в режиме совместимости.
- **Кэш Helm не постоянный.** Список репозиториев, OCI-реестры с учётными данными и журнал операций
  Helm лежат в PostgreSQL (см. «Helm: состояние и доступ к сети»), поэтому PVC под Helm не нужен.
  В `HOME` пода (`emptyDir`) остаётся только кэш индексов и списков тегов: он воспроизводим и после
  пересоздания пода скачивается заново (кнопка «Обновить» в разделе репозиториев).
- **Пробы.** `startupProbe` и `livenessProbe` — `/healthz`: процесс жив, порт слушается; БД он не
  проверяет, поэтому её недоступность не приводит к перезапуску подов. `readinessProbe` — `/readyz`:
  `200`, если реплика принимает трафик, и `503`, если БД не отвечает (проверка до 2 с, результат
  кэшируется на 1 с) или реплика останавливается (draining после SIGTERM, см. `docs/ha.md`). Ответ —
  JSON без подробностей ошибки (эндпоинт открыт без входа):
  `{"status":"not_ready","draining":false,"checks":{"database":"fail"}}`. Без PostgreSQL
  (файловое хранилище) проверка БД пропускается (`"skipped"`). Поэтому при остановке реплика снимается
  с Service сразу, а `KUBRON_DRAIN_DELAY` лишь оставляет время на распространение изменения.

## Проверка перед выкладкой

```sh
scripts/check-chart.sh                          # helm lint, template, kubeconform, смысловые проверки
hadolint --config .hadolint.yaml Dockerfile
docker build -t kubron:dev .
```

Те же шаги выполняет workflow `.github/workflows/deploy.yml`, который, кроме того, ставит чарт в
kind с PostgreSQL и существующим Secret.

## Версия RPC-контракта

Страница веб-интерфейса собирается вместе с сервером и знает его версию (в образе — `--build-arg VERSION`, она же
`-X main.version`, она же `VITE_KUBRON_BUILD` для Vite). Страница шлёт её в заголовке `X-Kubron-Build` (RPC) и в параметре
`build` (WebSocket `/api/ws` и `/api/terminal/{id}`). Если версия не совпадает с версией сервера, он отвечает `409` с кодом
`contract_mismatch`, а страница один раз в минуту перезагружается сама: так после обновления сервера открытая вкладка не
вызывает методы, которых уже нет или чьи аргументы изменились.

- Версия `dev` (сборка из исходников, `npm run dev:web`, `go run`) отключает проверку; так же ведут себя вызовы без заголовка
  (curl, проверки здоровья).
- При постепенном обновлении (rolling update) вкладка, попавшая на реплику другой версии, получит `409` и перезагрузится.
- Образ собирается одним `VERSION` для Go и фронтенда; собирать их с разными значениями нельзя.

## Проверка обновлений

Сервер раз в сутки спрашивает `api.github.com` о последнем релизе (ADR-0023). Номер текущей версии показан в шапке страницы всем
пользователям; администратор (право `users.manage`) видит баннер, если вышла новая версия, и окно «Версия и обновления» с командами
для вашего способа установки. Сервер ничего не обновляет сам.

| Способ установки | Как определяется | Что показывается |
| --- | --- | --- |
| Helm | чарт задаёт `KUBRON_INSTALL_METHOD=helm`, `KUBRON_HELM_RELEASE`, `KUBRON_HELM_NAMESPACE` | `helm upgrade <релиз> oci://ghcr.io/<владелец>/charts/kubron --version <версия> --namespace <ns> --reset-then-reuse-values` |
| Kubernetes без Helm | есть `KUBERNETES_SERVICE_HOST` | тег нового образа для манифестов, Kustomize или GitOps |
| Docker, Podman, Compose | признаки контейнера (`/.dockerenv`, cgroup) | `docker pull` и `docker compose pull && docker compose up -d` |
| Бинарный файл | остальное | ссылка на релиз |

Если автоопределение ошиблось (например, образ запущен через свой оркестратор), задайте способ явно переменной
`KUBRON_INSTALL_METHOD` (`helm`, `kubernetes`, `docker`, `binary`).

**Отключение.** `KUBRON_UPDATE_CHECK=off` (в чарте `kubron.updateCheck: false`) запрещает любые исходящие запросы проверки.
Отключайте её в изолированных сетях. Сборка без версии (`dev`) ничего не проверяет. Значение, отличное от `on` и `off`, — ошибка
запуска.

**NetworkPolicy.** Правило API-серверов по умолчанию пропускает порт 443 на любые адреса, и до GitHub сервер дойдёт. Если вы
сузили `networkPolicy.egress.clusterApi.cidrs`, добавьте правило для `api.github.com` в `networkPolicy.egress.extra` или
отключите проверку; иначе в окне обновлений будет ошибка сети.

Запросы идут без токена: лимит GitHub (60 в час на адрес) не расходуется, потому что используются условные запросы (`ETag`), а ручная
проверка не чаще раза в минуту.
