# Единый вход через OpenID Connect

Kubron поддерживает стандартный OpenID Connect Authorization Code Flow с PKCE в веб-сервере и десктопном приложении. Подойдут Keycloak, Authentik, Microsoft Entra ID и другие совместимые IdP.

## Настройка веб-сервера

Зарегистрируйте OIDC-клиент типа **confidential / web application** с включённым Authorization Code Flow. Redirect URI должен точно совпадать с:

```text
<KUBRON_PUBLIC_URL>/auth/sso/callback
```

Например: `https://kubron.example.com/auth/sso/callback`. `KUBRON_PUBLIC_URL` — публичный HTTPS origin Kubron без пути, query, fragment и учётных данных. Не используйте внутренний адрес Service или Pod.

| Переменная | По умолчанию | Назначение |
|---|---|---|
| `KUBRON_PUBLIC_URL` | — | Публичный HTTPS origin; обязателен при включённом SSO. |
| `KUBRON_OIDC_ISSUER` | — | Точный issuer URL из OIDC discovery. |
| `KUBRON_OIDC_CLIENT_ID` | — | Client ID веб-клиента. |
| `KUBRON_OIDC_CLIENT_SECRET` | — | Секрет confidential-клиента; передавайте через Kubernetes Secret или secret manager. |
| `KUBRON_OIDC_SCOPES` | `openid profile email` | OIDC scopes через пробел. |
| `KUBRON_OIDC_USERNAME_CLAIM` | `preferred_username` | Claim ID-токена, используемый как имя пользователя Kubron. |
| `KUBRON_OIDC_GROUPS_CLAIM` | `groups` | Claim ID-токена со списком групп. |
| `KUBRON_OIDC_ADMIN_GROUPS` | — | Группы через запятую для роли `admin`. |
| `KUBRON_OIDC_OPERATOR_GROUPS` | — | Группы через запятую для роли `operator`. |
| `KUBRON_OIDC_DEFAULT_ROLE` | `user` | Роль по умолчанию: `admin`, `operator` или `user`. |
| `KUBRON_OIDC_AUTO_CREATE` | `true` | Создавать passwordless-пользователя для новой identity. |
| `KUBRON_OIDC_LINK_EXISTING` | `false` | Связывать identity с локальной записью по значению username claim. При включении имя берётся только из username claim, без замены на email. |
| `KUBRON_OIDC_DISABLE_LOCAL_LOGIN` | `false` | Отключить вход по паролю в веб-интерфейсе. |
| `KUBRON_OIDC_BUTTON_LABEL` | — | Необязательная подпись кнопки входа. |
| `KUBRON_OIDC_CA_FILE` | — | Путь к дополнительному PEM CA bundle для закрытого IdP. |

Полный справочник есть в разделе [конфигурации сервера](/ru/server/configuration). Для Helm используйте блок `sso.*` и ссылку на существующий Secret:

```yaml
sso:
  enabled: true
  publicURL: https://kubron.example.com
  issuer: https://id.example.com/realms/kubron
  clientId: kubron-web
  clientSecret:
    existingSecret: kubron-oidc
    key: client-secret
  adminGroups: [kubron-admins]
  operatorGroups: [kubron-operators]
  defaultRole: user
  autoCreate: true
  apiAudience: https://kubron.example.com/api
  apiTokenMode: jwt
  apiClientIds: [kubron-desktop]
  apiScopes: [kubron.api]
```

Создайте Secret отдельно в namespace релиза. Чарт передаёт секрет через `secretKeyRef`; значение не попадает в ConfigMap и отрендеренный values:

```sh
kubectl -n kubron create secret generic kubron-oidc \
  --from-literal=client-secret='ВАШ_CLIENT_SECRET'
```

## Настройка IdP

### Keycloak

- Создайте OIDC Client с включённой Client authentication (confidential client) и Standard Flow.
- В Valid redirect URIs укажите точный callback Kubron.
- Добавьте protocol mapper **Group Membership** с именем claim `groups`, включите его в ID token и выключите **Full group path**, если сопоставляете короткие имена групп.
- Для имени пользователя используйте `preferred_username`.

### Authentik

- Создайте confidential OAuth2/OpenID Provider с Authorization Code Flow и точным callback URI.
- Создайте связанное Application и сохраните Client ID/Client Secret в конфигурации сервера.
- Добавьте scope mapping, который возвращает группы пользователя массивом строк в claim `groups` внутри ID token. Для другого имени настройте `KUBRON_OIDC_GROUPS_CLAIM`.
- Для имени используйте `preferred_username` или укажите фактический claim явно.

### Microsoft Entra ID

- Создайте App registration и добавьте платформу **Web** с точным callback URI.
- Создайте client secret и сохраните его в Kubernetes Secret или secret manager.
- Добавьте group claims в ID token. В manifest приложения параметр `groupMembershipClaims` может быть `ApplicationGroup` (рекомендуется для ограниченного набора назначенных групп), `SecurityGroup` или `All`.
- Entra ID ограничивает group claims в JWT 200 группами. При превышении вместо массива `groups` возвращаются claims переполнения. Kubron не обращается к Microsoft Graph для разрешения overage: назначайте ограниченный набор групп и проверяйте содержимое ID token.
- Username по умолчанию берётся из `preferred_username`. Если вместо групп используются app roles, задайте `KUBRON_OIDC_GROUPS_CLAIM=roles` и сопоставляйте точные значения ролей.

## Учётные записи и роли

Ключ внешней identity — пара `(issuer, sub)`. Username и email — атрибуты, а не идентификаторы. По умолчанию Kubron не объединяет внешнюю identity с существующим локальным пользователем.

- При `KUBRON_OIDC_AUTO_CREATE=true` новая identity получает passwordless-учётную запись.
- `KUBRON_OIDC_LINK_EXISTING=true` разрешает связывание по совпадающему username. Это риск захвата локальной записи, если пользователи могут сами выбирать или менять имя в IdP. Включайте только при строгом административном контроле уникальных имён.
- Сопоставление групп точное. Сначала проверяются группы администраторов, затем операторов; иначе применяется роль по умолчанию.
- Если настроены группы ролей и claim с группами есть в ID token, IdP — источник истины для роли при каждом входе: пользователь без совпавшей группы получает роль по умолчанию, поэтому удаление из привилегированной группы понижает роль. Если claim с группами в токене отсутствует (например, overage в Entra ID), роль не меняется. Kubron защищает последнего активного администратора от понижения роли.
- Если username claim отсутствует или недопустим, используется local-part `email`, кроме случая явного `email_verified=false`; провайдеры без этого claim (например, Entra ID) допускаются. При `KUBRON_OIDC_LINK_EXISTING=true` эта замена отключена: имя берётся только из username claim, а если его нет или оно недопустимо, вход отклоняется. Так local-part email не может занять имя существующей локальной записи.
- При `KUBRON_OIDC_DISABLE_LOCAL_LOGIN=true` на новой установке локальный администратор из первичной настройки не сможет войти по паролю. Заранее задайте `KUBRON_OIDC_ADMIN_GROUPS` или включайте флаг после первого входа через SSO.
- До включения SSO создайте первого локального администратора обычным способом.

## Безопасность и эксплуатация

- Проверяются PKCE S256, state, nonce, issuer, audience, срок действия и подпись ID token.
- Состояние входа зашифровано в короткоживущей HttpOnly cookie с SameSite=Lax; для HTTPS cookie Secure.
- Запросы discovery, token и JWKS выполняются через сетевой клиент Kubron с SSRF-защитой. В веб-режиме требуется HTTPS; проверяются endpoint и перенаправления, proxy из окружения не используются.
- Все реплики должны иметь одинаковый стабильный `KUBRON_SECRET_KEY`: из него выводится ключ шифрования cookie потока входа. Без него используется случайный ключ процесса; режим допустим только для одной реплики, а перезапуск аннулирует незавершённый вход.
- Не помещайте client secret в Git, Helm values, ConfigMap, аргументы командной строки или тикеты.
- Для аварийного возврата к парольному входу задайте `KUBRON_OIDC_DISABLE_LOCAL_LOGIN=0` (или удалите переменную) и перезапустите сервер.

Для закрытого IdP проверьте egress NetworkPolicy к issuer и всем hostname authorization/token/JWKS из discovery. При `kubron.clusterAddrPolicy: strict` явно разрешите адрес IdP.

## Диагностика

| Симптом | Что проверить |
|---|---|
| Несовпадение issuer (`iss mismatch`) | Значения issuer в конфигурации, discovery и claim `iss` ID token должны совпадать точно. |
| IdP отклоняет redirect URI | Проверьте внешний HTTPS origin и точный callback URI в настройках IdP. |
| Провайдер недоступен | DNS, TLS/CA, egress NetworkPolicy и доступность discovery/token/JWKS из Pod. |
| Нет username | Claim имени или допустимый local-part email (при `email_verified=false` не используется); имя Kubron должно соответствовать правилам 3–32 символа. |
| Пустые группы или неверная роль | Имя claim, содержимое ID token, точные group ID/имена и overage в Entra. |
| Пользователь не создан | Auto-create, наличие первого локального пользователя, конфликт username и LinkExisting. |

Проверяйте структурированные журналы `kubron-server` и события входа в IdP. Kubron не должен записывать authorization code, токены, client secret или полный callback URL. Не публикуйте callback URL с одноразовым `code`.

## Desktop

Для Desktop создайте отдельный public OIDC client без client secret. В настройках Kubron задайте issuer, client ID, claims и сопоставление ролей. В IdP зарегистрируйте loopback redirect, который показывает интерфейс: `http://127.0.0.1:<port>/callback`. Authentik может требовать regex вида `^http://127\\.0\\.0\\.1:[0-9]+/callback$`.

Desktop использует системный браузер и PKCE; настройки хранятся локально. Переменные окружения веб-сервера не настраивают вход Desktop. Привязка существующей локальной записи по имени в Desktop не поддерживается: если локальный пользователь с таким именем уже есть, вход через SSO будет отклонён, поэтому используйте username claim, дающий другое имя, или создайте отдельную учётную запись.


## Native Desktop и доступ к Server API

Native Desktop использует отдельный публичный OIDC client без client secret. Он передаёт access
token в заголовке `Authorization: Bearer` для защищённых Phase 6 API конфигурации и наблюдения.
Это отдельный механизм от локального входа в Desktop и browser cookie/CSRF session. Он не
заменяет аутентификацию Web RPC и подписанный протокол Trigger Ingress.

Чтобы включить этот необязательный транспорт, задайте все четыре переменные:

| Переменная | Назначение |
|---|---|
| `KUBRON_OIDC_API_AUDIENCE` | Точная audience, обязательная в access token. |
| `KUBRON_OIDC_API_TOKEN_MODE` | Явный профиль проверки токена; в этой версии поддерживается только `jwt`. |
| `KUBRON_OIDC_API_CLIENT_IDS` | Allowlist public Desktop client ID через запятую; проверяется claim `client_id`. |
| `KUBRON_OIDC_API_SCOPES` | Обязательные scopes через пробел; каждый должен присутствовать в токене. |

Сервер принимает только подписанные JWT access tokens стандарта RFC 9068. Обязателен JOSE
`typ=at+jwt`; проверяются issuer, подпись через актуальные JWKS, audience, срок действия,
время выпуска, client ID и все настроенные scopes. Срок токена не может превышать пять минут.
ID tokens и opaque tokens отклоняются. Требуется PostgreSQL: на каждом запросе сервер находит
существующего активного пользователя по точной паре `(issuer, sub)`. Аккаунты не создаются и
не связываются по email или username из токена. Отключённый или удалённый пользователь сразу
теряет доступ; максимальный срок токена ограничивает остаточное окно, если IdP не предоставляет
онлайн-проверку отзыва.

Публичный Desktop client должен быть зарегистрирован для заданных API audience/scopes и выдавать
RFC 9068 JWT access tokens с claim `client_id`. Не помещайте токены в URL и не встраивайте
client secret в Desktop. Если IdP выдаёт opaque tokens или не поддерживает необходимые claims,
этот JWT-режим v1 несовместим; сервер откажет в доступе, а не будет принимать ID token.


Для каждой изменяющей Phase 6 API-команды обязателен уникальный заголовок `Idempotency-Key`
(16–128 символов, без пробелов). Повторяйте тот же ключ при retry и readback; после timeout
нельзя генерировать новый ключ. Соответствующие GET-маршруты сначала проверяют durable Critical
Audit outcome и только затем возвращают ресурс. Подтверждённый отказ возвращает `409`;
неразрешённый результат — `202 unknown` или `503 unknown`, если хранилище outcome недоступно.
`unknown` не означает ни успех, ни доказательство отсутствия мутации. Исходный ключ не хранится
и не записывается в логи.


Bearer-запросы принимаются только по HTTPS: напрямую через TLS либо через корректно настроенный
доверенный TLS-терминирующий proxy. Обычный HTTP отклоняется. В этой версии поддерживается только
явный профиль `jwt`; introspection не реализован. Не включайте транспорт для IdP, которому
требуется introspection или который выдаёт opaque tokens.

Для readback передавайте тот же `Idempotency-Key` в `GET /api/triggers/sources/{keyId}`,
`GET /api/autonomy/kill-switches` или `GET /api/autonomy/rollouts`; для двух последних маршрутов
сохраните исходные scope query-параметры. `GET /api/triggers/receipts/{receiptId}` доступен только для чтения и не использует ключ мутации.
