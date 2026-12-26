# ADR-0075: Native Desktop-to-Server transport

- Статус: Implemented (2026-12-26; native authenticated Desktop-to-Server transport and protected remote observation/configuration)
- Дата: 2026-12-21
- Область: Phase 6 — Desktop remote configuration and observation
- Связано: ADR-0002, ADR-0003, ADR-0011, ADR-0018, ADR-0059, ADR-0072, ADR-0073
- Владельцы реализации: Lane E (server authentication/API), Lane F (native Desktop client)

## Контекст

Phase 6 допускает Desktop как клиент управления поддерживаемой server-owned конфигурацией и наблюдения за server-owned Runs. Browser cookie/CSRF transport и Wails in-process bindings не образуют безопасный native Desktop-to-Server security boundary. Вариант транспорта должен сохранять tenant isolation, server-side authorization, независимый жизненный цикл Web Runs и существующие Phase 5 Desktop contracts.

ADR-0059 уже определяет OIDC Authorization Code + PKCE для Desktop sign-in, включая loopback callback. Однако его Desktop identity/session предназначены для локального Desktop login и сами по себе не являются сессией или полномочием на удалённый Kubron Server. Нельзя автоматически переиспользовать локальную identity, локальную cookie или token с неверной audience для server API.

## Решение

### 1. Transport model

1. Desktop использует отдельный native HTTP(S) client для обращения к явно настроенному Kubron Server API.
2. Аутентификация — OIDC Authorization Code Flow с PKCE S256 через системный браузер и публичный Desktop client без client secret. Для callback разрешено переиспользовать проверенный loopback listener/flow из ADR-0059; redirect URI точный, listener привязан только к loopback и закрывается после callback, отмены или завершения приложения.
3. Полученный access token должен быть предназначен именно для Kubron Server API: server проверяет точные issuer и API audience, подпись/интроспекцию, expiration, scopes/claims и применимые session/revocation facts. ID token не является API bearer token. Локальная Desktop identity, browser cookie, CSRF token и Kubernetes credentials не заменяют этот access token.
4. Если IdP поддерживает refresh token для зарегистрированного public client, Desktop использует rotation/reuse detection согласно provider contract. Если refresh недоступен или не может быть безопасно подтверждён, Desktop повторно проходит интерактивный Authorization Code + PKCE flow; не изобретать собственный refresh protocol.
5. Server-side token validation принимает только явно настроенный профиль issuer/audience и поддерживаемый token validation mode (подписанный JWT с актуальными JWKS либо introspection, если это требуется провайдером). Неизвестный формат, недоступная проверка, stale ключи без безопасного refresh, неверная audience/issuer или истёкший/отозванный токен означают deny. Не ослаблять проверку ради совместимости с конкретным IdP.
6. Kubron Server разрешает каждый API request на основании проверенной server principal и актуальной authorization model. Organization, Team, Deployment scope и operator status выводятся из server-side identity/session/authorization context; клиентские tenant/deployment поля не являются authority.
7. Native API использует явный Bearer authorization contract. Не использовать browser cookies, browser profile, CSRF cookie flow или Wails RPC bindings как сетевой transport. Access/refresh tokens не помещать в URL, query, UI state, logs, crash reports или обычное локальное хранилище.

### 2. Server identity and endpoint trust

1. Пользователь явно настраивает адрес Kubron Server и подтверждает его как отдельную server connection. Credentials привязываются к canonical server origin и issuer/client configuration; они не переиспользуются при смене host, port, scheme, issuer или server identity.
2. Только HTTPS для удалённого сервера. Проверять системную цепочку доверия сертификата и hostname. Запрещены InsecureSkipVerify, HTTP downgrade, автоматическое принятие недоверенного сертификата, отключение hostname verification и переход на другой origin через redirect.
3. Redirects для authenticated API requests отключены. Клиент не пересылает Authorization header на другой origin и не следует redirect для mutation. Ошибка endpoint identity требует явного повторного подтверждения пользователем и не должна автоматически переносить credentials.
4. Не вводить certificate pinning как обязательную схему v1: системная TLS verification является базовой. Любое будущее исключение/enterprise pinning требует отдельного решения и безопасного lifecycle ротации.
5. Discovery/JWKS/introspection и другие IdP network calls на стороне Server обязаны соблюдать существующую SSRF/TLS policy ADR-0018 и internal/idpnet; Desktop не может передавать произвольный IdP endpoint в server request.

### 3. Credential lifecycle

1. Access token держится в памяти и имеет ограниченный срок жизни. Refresh credential сохраняется только в системном credential vault поддерживаемой ОС (Windows Credential Manager, macOS Keychain, Linux Secret Service или эквивалентный штатный backend).
2. Если безопасный OS vault недоступен, запрещено fallback-сохранение refresh credential в plaintext, config, SQLite, browser storage или обычный файл. Разрешена только явно обозначенная memory-only session с повторной аутентификацией после завершения приложения.
3. Logout удаляет локальные credentials и отзывает refresh/session credential у поддерживаемого provider/server endpoint; если remote revocation временно недоступна, локальное удаление всё равно выполняется, а server access token ограничен коротким сроком действия и серверной revocation/session policy.
4. При смене server endpoint/issuer, явном disconnect или account switch клиент не отправляет ранее сохранённый token новому endpoint. Удаление connection не должно удалять чужие или другие server credentials.
5. Token refresh выполняется single-flight для одной server connection. Refresh failure, reuse detection, invalid_grant или неоднозначный результат переводит connection в re-auth-required/unknown state; не запускать бесконечные refresh loops.

### 4. Request, mutation and recovery semantics

1. Каждая операция использует только документированные Lane E API routes, DTO и error codes. Клиент не конструирует новые endpoint contracts и не передаёт server-owned trust facts.
2. Read requests могут повторяться ограниченно после восстановления соединения. Mutation requests используют стабильный idempotency/command key, если это предусмотрено API.
3. Timeout/disconnect после возможной отправки mutation означает Unknown до readback по тому же ключу. Нельзя повторять mutation с новым ключом, объявлять success по optimistic UI state или считать отсутствие ответа доказательством отказа.
4. Server остаётся владельцем Critical Audit, tenant authorization, SecurityGate, Budget, Kill Switch, Rollout и dispatch boundary. Desktop только показывает подтверждённое server state.
5. DTO и error semantics должны иметь явную версию/совместимость. Неизвестная версия или неизвестный security-relevant state fail closed.

### 5. Lifecycle and separation

1. Native transport не меняет существующий Phase 5 Desktop local Run Engine и не объединяет его с server-owned Runs.
2. Desktop не запускает Autonomous worker, inbox processor, daemon или фоновый процесс после закрытия приложения.
3. Закрытие Desktop закрывает локальные соединения и очищает in-memory access tokens; оно не отменяет и не останавливает уже созданные server-owned Runs.
4. Wails WebView остаётся локальной UI оболочкой. Не добавлять remote origin в Wails binding allowlist, не загружать удалённый Web UI и не ослаблять CSP/origin/navigation controls.
5. Не создавать второй Plan/Run lifecycle, authorization model, Budget ledger, Audit journal или Kill Switch repository.

## Рассмотренные альтернативы

- Remote Web UI внутри Wails WebView: отклонён для v1. Wails bindings и WebView origin/navigation boundaries не являются native authenticated transport; изоляция remote content от runtime channels не доказана.
- Browser cookie/CSRF RPC: отклонён как native Desktop transport. Browser session/profile и CSRF lifecycle не должны переноситься в Desktop.
- External system browser без native API client: подходит для handoff, но не обеспечивает встроенные Desktop configuration/observation workflows.
- Kubeconfig или локальная Kubernetes identity: отклонены; они не аутентифицируют пользователя в Kubron Server и не дают права на server API.
- mTLS client certificates: не выбраны для базового пользовательского Desktop login; могут быть отдельным deployment-specific механизмом после самостоятельного ADR.

## Последствия и критерии реализации

- Lane E владеет server-side token validation/session integration, protected API authentication middleware, principal mapping, authorization, revocation/expiry behavior и contract tests.
- Lane F владеет native HTTP client, системным browser PKCE flow, endpoint trust UX, OS credential vault integration, token refresh/re-auth lifecycle, typed API client и transport tests.
- До появления работающего server-side API authentication contract Lane F может реализовать независимый transport foundation/tests, но не подменять его mock/fake auth и не объявлять remote integration завершённой.
- Для тестов обязательны: wrong issuer/audience, expired/revoked token, JWKS rotation/introspection unavailable, TLS hostname/certificate failure, redirect/cross-origin leakage, endpoint/account switch, vault unavailable, refresh rotation/reuse failure, logout, tenant isolation, idempotent mutation/readback after Unknown и server restart.
- ADR-0059 продолжает регулировать OIDC sign-in и локальную Desktop identity. ADR-0075 добавляет отдельное назначение token для Kubron Server API; один flow или identity не должен неявно подменять другой.
- Принятие ADR не разрешает включать Production Actions. Production Action allowlist Phase 6 остаётся пустой.