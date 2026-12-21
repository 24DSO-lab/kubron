# Единый вход (SSO) через OpenID Connect

Kubron поддерживает стандартный OpenID Connect Authorization Code Flow с PKCE для веб-сервера и десктопного приложения. Подойдут Keycloak, Authentik, Microsoft Entra ID и другие совместимые IdP. Специальные плагины для конкретного поставщика не нужны.

## Что понадобится

Для веб-версии:

- работающий `kubron-server` за HTTPS reverse proxy;
- публичный origin Kubron, например `https://kubron.example.com`;
- OIDC-клиент типа **confidential / web application** с Authorization Code Flow и client secret;
- PostgreSQL и стабильный `KUBRON_SECRET_KEY` — как и для обычного сервисного режима.

Для десктопа используется отдельный **public client** без client secret. Desktop запускает системный браузер и принимает callback на loopback-адресе с динамическим портом.

SSO не заменяет первичную настройку: пока в Kubron нет пользователей, сначала создайте первого локального администратора.

## Настройки веб-сервера

Redirect URI для веб-клиента должен в точности совпадать с:

```text
<KUBRON_PUBLIC_URL>/auth/sso/callback
```

Например: `https://kubron.example.com/auth/sso/callback`.

`KUBRON_PUBLIC_URL` — только origin: схема, hostname и необязательный порт. Не добавляйте путь, query, fragment или учётные данные. В production используйте HTTPS. Значение должно соответствовать внешнему адресу, по которому браузер открывает Kubron, а не внутреннему адресу Service/Pod.

### Переменные окружения

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `KUBRON_PUBLIC_URL` | — | Публичный HTTPS origin Kubron; обязателен при включённом OIDC. |
| `KUBRON_OIDC_ISSUER` | — | Issuer URL из OIDC discovery. Его точное значение должно совпадать с claim `iss`. |
| `KUBRON_OIDC_CLIENT_ID` | — | Client ID веб-клиента. |
| `KUBRON_OIDC_CLIENT_SECRET` | — | Секрет confidential-клиента. Передавайте через Secret/secret manager, не через ConfigMap или командную строку. |
| `KUBRON_OIDC_SCOPES` | `openid profile email` | Список scopes через пробел. |
| `KUBRON_OIDC_USERNAME_CLAIM` | `preferred_username` | Claim ID-токена, используемый как имя пользователя Kubron. |
| `KUBRON_OIDC_GROUPS_CLAIM` | `groups` | Claim ID-токена со списком групп. |
| `KUBRON_OIDC_ADMIN_GROUPS` | — | Имена групп, которым назначается роль `admin`; разделитель — запятая или точка с запятой. |
| `KUBRON_OIDC_OPERATOR_GROUPS` | — | Имена групп для роли `operator`. Группа администратора имеет приоритет. |
| `KUBRON_OIDC_DEFAULT_ROLE` | `user` | Роль, если привилегированная группа не совпала: `admin`, `operator` или `user`. |
| `KUBRON_OIDC_AUTO_CREATE` | `true` | Автоматически создавать passwordless-пользователя для новой внешней identity. |
| `KUBRON_OIDC_LINK_EXISTING` | `false` | Разрешить связывать IdP identity с существующим локальным пользователем по имени из username claim. При включении имя берётся только из username claim, без замены на email. |
| `KUBRON_OIDC_DISABLE_LOCAL_LOGIN` | `false` | Отключить парольный вход в веб-интерфейсе. Требует включённого OIDC. |
| `KUBRON_OIDC_BUTTON_LABEL` | — | Необязательная подпись кнопки входа. |
| `KUBRON_OIDC_CA_FILE` | — | Путь к дополнительному PEM CA bundle для закрытого IdP. Файл должен быть доступен контейнеру. |

Пример для Docker Compose и манифестов Kubernetes находится в [examples/sso](../examples/sso/).

### Helm

Чарт поддерживает отдельный блок `sso.*`. Минимальный пример:

```yaml
sso:
  enabled: true
  publicURL: https://kubron.example.com
  issuer: https://id.example.com/realms/kubron
  clientId: kubron-web
  clientSecret:
    existingSecret: kubron-oidc
    key: client-secret
  adminGroups:
    - kubron-admins
  operatorGroups:
    - kubron-operators
  defaultRole: user
  autoCreate: true
  disableLocalLogin: false
```

Создайте Secret заранее, не помещайте client secret в values:

```sh
kubectl -n kubron create secret generic kubron-oidc \
  --from-literal=client-secret='ВАШ_CLIENT_SECRET'
```

Для доступа Native Desktop к API добавьте следующие необязательные параметры в тот же блок `sso`.
Публичный client ID должен совпадать с регистрацией клиента в IdP:

```yaml
  apiAudience: https://kubron.example.com/api
  apiTokenMode: jwt
  apiClientIds: [kubron-desktop]
  apiScopes: [kubron.api]
```

Затем примените values обычным `helm upgrade --install`. Чарт передаёт секрет в контейнер только через `secretKeyRef`; он не попадает в ConfigMap и отрендеренный манифест values. Существующий Secret должен находиться в том же namespace, что и релиз.

Для ограниченной egress NetworkPolicy проверьте доступ к issuer и всем hostname, которые IdP публикует в discovery для authorization, token и JWKS. Если `kubron.clusterAddrPolicy: strict`, добавьте адрес IdP в `kubron.clusterAddrAllowCidrs`. Не разрешайте доступ к cloud metadata и link-local диапазонам.

## Настройка популярных IdP

### Keycloak

1. Создайте Realm и новый Client.
2. Выберите протокол OpenID Connect и тип клиента **OpenID Connect**; включите Client authentication, чтобы получить confidential client.
3. Включите Standard Flow (Authorization Code). PKCE должен использовать S256; если настройка PKCE обязательна на стороне клиента, выберите S256.
4. В Valid redirect URIs добавьте точный адрес `<KUBRON_PUBLIC_URL>/auth/sso/callback`. Не используйте wildcard для веб callback.
5. Скопируйте Client ID и Client Secret в настройки сервера/Secret.
6. Добавьте protocol mapper **Group Membership** в client scope или непосредственно в client. Укажите token claim name `groups`, включите добавление в ID token и выключите **Full group path**, чтобы в claim приходили короткие имена групп.
7. Используйте `preferred_username` как username claim. Если группы не нужны, mapper можно не добавлять.

Issuer обычно имеет вид `https://id.example.com/realms/<realm>`; используйте точное значение из поля issuer discovery, включая путь Realm.

### Authentik

1. Создайте OAuth2/OpenID Provider и выберите confidential client.
2. Разрешите Authorization Code Flow и задайте точный Redirect URI `<KUBRON_PUBLIC_URL>/auth/sso/callback`.
3. Создайте Application, связанную с Provider, и скопируйте Client ID и Client Secret.
4. Добавьте scope mapping для групп (например, на основе группы пользователя), который возвращает список строк в claim `groups`; scope должен входить в ID token. Если используете собственное имя claim, укажите его в `KUBRON_OIDC_GROUPS_CLAIM`.
5. Для имени пользователя используйте `preferred_username` либо явно задайте фактический claim через `KUBRON_OIDC_USERNAME_CLAIM`.

В Authentik redirect URI для веб-версии — точное значение, не регулярное выражение. Регулярное выражение loopback callback относится только к desktop public client.

### Microsoft Entra ID

1. Создайте App registration и добавьте платформу **Web**.
2. В Redirect URI укажите `<KUBRON_PUBLIC_URL>/auth/sso/callback`.
3. Создайте client secret в Certificates & secrets и сохраните его в Kubernetes Secret или secret manager. Не вставляйте его в values-файл.
4. В Token configuration добавьте групповой claim в ID token. Для manifest приложения используется `groupMembershipClaims`: предпочтительно `ApplicationGroup` с явно назначенными группами приложения; `SecurityGroup` или `All` допустимы, если это соответствует вашей политике.
5. Entra ID ограничивает число групп, помещаемых в JWT. При превышении лимита вместо списка `groups` возвращаются claims переполнения (overage). Kubron не обращается к Microsoft Graph для разрешения overage, поэтому назначайте приложению ограниченный набор групп и проверяйте, что в ID token действительно есть массив `groups`.
6. Используйте `preferred_username` как username claim. Для role mapping передавайте в `KUBRON_OIDC_ADMIN_GROUPS` и `KUBRON_OIDC_OPERATOR_GROUPS` точные значения group ID, которые приходят в claim.

Не путайте групповой claim `groups` с app roles claim `roles`: если Entra настроен выдавать app roles, укажите `KUBRON_OIDC_GROUPS_CLAIM=roles` и сопоставляйте точные значения ролей.

## Пользователи и роли

Каноническая внешняя идентичность — пара `(issuer, sub)`. Username и email — атрибуты, а не идентификаторы пользователя. По умолчанию Kubron не объединяет внешнюю identity с существующей локальной записью по имени.

- При `KUBRON_OIDC_AUTO_CREATE=true` новая внешняя identity создаёт passwordless-пользователя.
- При `KUBRON_OIDC_LINK_EXISTING=true` Kubron может связать identity с существующей локальной записью с тем же username. Включайте это только если IdP доверенный, выдаёт уникальные и управляемые администратором имена и запрещает пользователям самостоятельно выбирать/менять их. Иначе пользователь IdP может получить доступ к одноимённой локальной учётной записи.
- Сопоставление групп точное. Сначала проверяются группы администраторов, затем операторов; иначе используется `KUBRON_OIDC_DEFAULT_ROLE`.
- Если настроены группы для ролей и claim с группами присутствует в ID token, IdP становится источником истины для роли при каждом входе: пользователь без совпавшей группы получает роль по умолчанию, то есть удаление из привилегированной группы понижает роль. Если claim с группами отсутствует в токене вовсе (например, overage в Entra ID), роль не меняется, а вход продолжается. Kubron не позволит понизить последнего активного администратора.
- Если username claim отсутствует или недопустим, имя берётся из local-part `email`, кроме случая, когда IdP явно передал `email_verified=false`. Провайдеры без claim `email_verified` (например, Entra ID) считаются допустимыми. При `KUBRON_OIDC_LINK_EXISTING=true` такая замена отключена: имя берётся только из username claim, а при его отсутствии или недопустимом значении вход отклоняется. Так local-part чужого email не может занять имя существующей локальной учётной записи.
- При `KUBRON_OIDC_DISABLE_LOCAL_LOGIN=true` на новой установке локальный администратор, созданный первичной настройкой, не сможет войти по паролю. Заранее задайте `KUBRON_OIDC_ADMIN_GROUPS` и убедитесь, что ваша учётная запись входит в эту группу, либо включайте флаг после первого входа через SSO.
- Первого администратора создайте через обычную первичную настройку до включения SSO.

## Модель безопасности

- Вход использует Authorization Code + PKCE S256, случайные `state` и `nonce`, проверку подписи JWKS, `iss`, `aud`, `exp` и `nonce`. Если IdP возвращает `iss` в callback (RFC 9207), он сверяется с настроенным issuer.
- Состояние потока хранится в зашифрованной аутентифицированной cookie на 10 минут; cookie HttpOnly, SameSite=Lax и Secure при HTTPS.
- Внешние discovery/token/JWKS запросы идут через сетевую политику Kubron: серверный IdP должен использовать HTTPS, проверяются адреса endpoint и перенаправления, сетевые proxy из окружения не используются. Для частного CA используйте `KUBRON_OIDC_CA_FILE`.
- В нескольких репликах задайте одинаковый стабильный `KUBRON_SECRET_KEY` на всех репликах: он выводит общий ключ шифрования cookie потока входа. Без него используется случайный ключ процесса — такой режим подходит только для одной реплики, а перезапуск аннулирует незавершённый вход.
- Client secret храните только в Secret/secret manager. Не помещайте его в ConfigMap, Git, Helm values, командную строку или тикеты. В журнале Kubron секрет редактируется.
- `KUBRON_OIDC_LINK_EXISTING` повышает риск захвата существующей локальной записи при слабой политике имён в IdP. Оставляйте выключенным, если нет строгой административной гарантии уникальности и контроля username.
- Для аварийного возврата к локальному входу установите `KUBRON_OIDC_DISABLE_LOCAL_LOGIN=0` (или удалите переменную) и перезапустите сервер. Сначала убедитесь, что reverse proxy и локальная учётная запись администратора доступны.

## Диагностика

| Симптом | Что проверить |
|---|---|
| `iss mismatch` / issuer mismatch | Issuer в конфигурации должен побайтово совпадать с `iss` в ID token и issuer из discovery. Проверьте Realm/tenant и завершающий slash. |
| Ошибка redirect URI | Redirect URI в IdP должен совпадать с `<KUBRON_PUBLIC_URL>/auth/sso/callback`; проверьте внешний scheme/host и TLS proxy. |
| IdP недоступен / вход недоступен | Проверить DNS, TLS/CA, egress NetworkPolicy, адреса discovery/token/JWKS и доступность IdP с Pod. |
| Нет username | Проверьте, что ID token содержит выбранный `KUBRON_OIDC_USERNAME_CLAIM` или допустимый `email` (при `email_verified=false` он не используется); имя должно соответствовать ограничениям Kubron (3–32 символа, латиница, цифры, точка, дефис, подчёркивание). |
| Группы пустые | Убедитесь, что IdP помещает группы в ID token, claim name совпадает с `KUBRON_OIDC_GROUPS_CLAIM`, а для Entra не сработал overage. |
| Пользователь не создан | Проверьте `KUBRON_OIDC_AUTO_CREATE`, наличие первого локального пользователя и отсутствие конфликта username. |
| Пользователь не получает ожидаемую роль | Сверьте точные значения групп в ID token и `KUBRON_OIDC_ADMIN_GROUPS` / `KUBRON_OIDC_OPERATOR_GROUPS`; проверьте, что IdP действительно отправляет обновлённые группы. |

Смотрите структурированные журналы `kubron-server` и сообщения reverse proxy/IdP. Kubron не должен записывать authorization code, ID/access/refresh token, client secret или полное содержимое callback URL. Не публикуйте callback URL из адресной строки: в нём может находиться одноразовый code.

## Desktop

В десктопном приложении настройте отдельный public OIDC client без client secret. В настройках Kubron задайте issuer, client ID, username/groups claims и сопоставление ролей. В IdP зарегистрируйте loopback redirect, который показывает интерфейс настроек: `http://127.0.0.1:<port>/callback`. Для Authentik может потребоваться regex redirect URI вида `^http://127\\.0\\.0\\.1:[0-9]+/callback$`.

Desktop использует PKCE и системный браузер; client secret не поддерживается и не нужен. Параметры хранятся локально в файле с правами `0600`; пользователи и сессии десктопа не общие с веб-сервером. В десктопе привязка существующей локальной записи по имени не поддерживается: если локальный пользователь с таким именем уже есть, вход через SSO будет отклонён (`not_provisioned`). Используйте username claim, дающий другое имя, или создайте отдельную учётную запись.


## Доступ Native Desktop к API Kubron Server

Native Desktop использует отдельный публичный OIDC-клиент (без client secret) и передаёт API
access token в заголовке `Authorization: Bearer …`. Этот механизм отличается от существующего
локального входа Desktop и от Web-сессии на cookie/CSRF. Сервер принимает такой токен только
на защищённых API Phase 6 для конфигурации и наблюдения. Bearer-токен не заменяет cookie-сессию
Web RPC и подписанный протокол Trigger Ingress.

Настройте вместе все четыре переменные ниже. Они необязательны; если они не заданы,
Native Bearer-аутентификация отключена.

| Переменная | Назначение |
|---|---|
| `KUBRON_OIDC_API_AUDIENCE` | Точное значение audience API в claim `aud` access token. |
| `KUBRON_OIDC_API_TOKEN_MODE` | Явный профиль проверки токена; эта версия поддерживает только `jwt`. |
| `KUBRON_OIDC_API_CLIENT_IDS` | Разделённый запятыми allowlist зарегистрированных публичных Desktop client ID; значения должны совпадать с claim `client_id`. |
| `KUBRON_OIDC_API_SCOPES` | Разделённый пробелами список scopes, которые должен содержать каждый принимаемый API token. |

Серверная часть v1 принимает только подписанные JWT access tokens по RFC 9068: JOSE-заголовок
должен содержать `typ=at+jwt`. Проверяются issuer, подпись через актуальные discovery/JWKS,
точная audience API, срок действия, время выпуска, разрешённый `client_id` и каждый настроенный
scope. Срок жизни токена не должен превышать пять минут. ID tokens и opaque access tokens
отклоняются. Для Bearer API требуется PostgreSQL: при каждом запросе сервер сопоставляет точную
пару `(issuer, sub)` с существующей активной записью пользователя. Учётные записи не создаются
автоматически и не связываются по claims, email или username. Отключение или удаление локального
пользователя запрещает последующие запросы; если IdP не поддерживает онлайн-отзыв access token,
максимальный срок его действия ограничивает остаточное окно доступа пятью минутами.

Публичный Desktop-клиент в IdP должен быть зарегистрирован для запроса настроенной API
audience и scopes и получения JWT access tokens по RFC 9068 с claim `client_id`. Не используйте
ID token в качестве API token, не передавайте токены в URL и не встраивайте client secret в
Desktop-приложение. Если IdP выдаёт opaque tokens или не поддерживает требуемые claims, режим
JWT v1 несовместим с ним; сервер откажет в доступе, а не будет угадывать тип токена или принимать ID token.


Все изменяющие запросы Phase 6 API (`POST /api/triggers/sources`, `POST /api/autonomy/kill-switches`
и `POST /api/autonomy/rollouts`) требуют уникальный заголовок `Idempotency-Key` длиной 16–128
символов без пробелов. Для повтора той же команды передавайте в точности тот же ключ; после
тайм-аута не создавайте новый. Соответствующие GET-маршруты readback принимают тот же заголовок
и проверяют долговечный результат Critical Audit до возврата ресурса. Подтверждённый успех
возвращает ресурс, подтверждённая ошибка — `409`, неразрешённый результат — `202` (`unknown`)
или `503` (`unknown`, если хранилище результатов недоступно). Не трактуйте `unknown` как успех
или как доказательство того, что мутация не произошла. Исходный ключ идемпотентности не
сохраняется и не попадает в логи.


Bearer-запросы принимаются только по HTTPS — напрямую через TLS либо через корректно настроенный
доверенный TLS-терминирующий proxy. Обычный HTTP отклоняется. В этой версии поддерживается
только явный профиль проверки `jwt`; introspection не реализован. Если IdP требует introspection
или выдаёт opaque tokens, не задавайте эти переменные до реализации соответствующего режима.

Для readback повторно передавайте тот же `Idempotency-Key` в `GET /api/triggers/sources/{keyId}`,
`GET /api/autonomy/kill-switches` (с исходными scope query-параметрами) или
`GET /api/autonomy/rollouts` (также с исходными scope query-параметрами). `GET /api/triggers/receipts/{receiptId}` доступен только для чтения и не использует ключ мутации.
