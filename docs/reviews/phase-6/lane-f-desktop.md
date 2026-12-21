# Phase 6 — Lane F: состояние реализации

База: `refactor` `8d08759` (Lane E merged). Native Desktop использует Bearer access token; серверная проверка включается отдельной OIDC API-конфигурацией.

## Используемые API

Все маршруты — `internal/webphase6` (Lane E). Web UI использует cookie-сессию и CSRF; Desktop — Bearer access token. Сервер принимает Bearer только при полной настройке `KUBRON_OIDC_API_*` (см. `docs/sso.md`).

| Маршрут | Метод | DTO | Из Desktop |
|---|---|---|---|
| `/api/triggers/sources` | GET, POST | `trigger.Source` | список; включить, отключить, отозвать |
| `/api/triggers/sources/{keyID}` | GET | `trigger.Source` | readback |
| `/api/autonomy/kill-switches` | GET, POST | `autonomy.KillSwitchRecord` | чтение, переключение |
| `/api/autonomy/rollouts` | GET, POST | `autonomy.RolloutRecord` | чтение, возврат в observe-only |

Ошибки: `401` — одно обновление token для чтения, изменения не повторяются; `403`, `404`, `400`, `409`, `429` — отдельные
состояния; `5xx`, редирект, сбой сети или `202` для POST — Unknown и readback того же source/scope. Каждый POST Lane E
требует `Idempotency-Key`: Desktop генерирует криптографически случайный ключ на команду и не повторяет мутацию.
`expectedRevision` дополнительно защищает от записи поверх устаревшего состояния.

## Transport (ADR-0075)

- OIDC Authorization Code + PKCE S256, публичный клиент, loopback callback ADR-0059. В IdP нужен redirect URI
  `http://127.0.0.1:<любой порт>/callback`.
- Issuer, client ID, audience и scopes задаёт пользователь: сервер их не публикует. Сервер принимает JWT и проверяет `iss`, `aud`, allowlist client IDs и обязательные scopes; затем разрешает пару `(issuer, subject)` в уже существующего локального пользователя. Bearer-вход не создаёт и не связывает учётные записи.
- HTTPS с системными корнями, без редиректов и без proxy из окружения (как в `internal/idpnet`).
- Access token — в памяти, refresh credential — в хранилище ОС (`go-keyring`); если оно недоступно, вход только в памяти.
- Изменения закрыты (в Go и в UI), пока сервер не принял token хотя бы на одном чтении.

## Видимость

| Scope | Кто разрешает |
|---|---|
| Kill Switch global и серверные Actions | сервер: deployment operator |
| Organization, Trigger Source | сервер: `users.manage` |
| Cluster, Rollout | сервер: `cluster.manage` и владение кластером |

`DeploymentID` клиент не передаёт. Organization ID и Cluster ID — только селекторы, права проверяет сервер. Подключение и
credential изолированы по локальному пользователю, origin, issuer, client ID и audience.

## Зависимости и пробелы

| Чего нет | Владелец |
|---|---|
| Discovery настроек входа и «кто я / моя Organization» | Lane E |
| API Policy, Profile, Binding, Budget, Time Window | Lane E (домен B) |
| List/detail Run, Step, provenance, budget и verification состояния | Lane D (DTO), Lane E (маршруты) |
| Редактор создания Trigger Source и стадий canary/expansion | Lane F, следующий шаг |

## Жизненный цикл

Пакет `internal/desktopremote` не импортирует Run Engine, Kubernetes, хранилища и `jobs` (проверяется тестом), не имеет
фоновых задач и при закрытии приложения отменяет запросы. Phase 5 runtime не изменён.

## Проверки

Go 1.27.3 и vendor из `.test` ветки `master` (1.27.5 там нет; vendor отстаёт от `go.mod`). Для прогона во временной копии
`go.mod` приведён к vendor; в репозитории `go.mod` не менялся.

| Команда | Результат |
|---|---|
| `go vet . ./internal/desktopremote` | чисто |
| `go test -race ./internal/desktopremote` | ok |
| `go test ./internal/... ./cmd/...` | ok, кроме `internal/sso`: в vendor нет `go-jose` |
| `npm test` | 1118 тестов ok |
| `npm run i18n:check` | OK |
| `npm run lint` | ошибок нет |
| `vue-tsc --noEmit` | новых ошибок нет; 53 ошибки есть и на базе (нет `wailsjs`) |

Не выполнялось: `internal/app/desktop_sso_test.go` (нет `go-jose`), тесты с PostgreSQL, e2e, `wails build`, проверка UI в
запущенном приложении, работа с настоящими хранилищем ОС и IdP.
