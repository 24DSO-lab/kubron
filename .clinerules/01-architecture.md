# Архитектура и границы слоёв

Go-модуль: `github.com/24DSO-lab/kubron`. Модулей три: корневой, `pkg/ext` (публичный API расширений), `examples/ext-authenticator` (пример внешнего модуля).

## Слои
| Слой | Пакеты | Ответственность |
|---|---|---|
| Фасад | `internal/app` | экспортированные методы `*App`: проверка прав → разбор аргументов → вызов домена → маппинг ошибок. Бизнес-логику сюда не писать |
| Домены | `internal/k8s`, `internal/plan`, `internal/run`, `internal/auth`, `internal/tenant`, `internal/incident`, `internal/opsplatform`, ... | логика и контракты |
| Хранилище | `internal/pgstore`, `internal/store` (адаптеры) | PostgreSQL (ADR-0007) |
| Веб-транспорт | `internal/server` | HTTP/WebSocket, Wails не импортирует |
| Платформа | `internal/platform/wails`, `internal/platform/web` | оболочки: десктоп и сервер |

## Обязательные границы (проверяются тестами)
- **Wails:** `internal/app/imports_test.go` проверяет конкретные ограничения импортов пакета `internal/app`. Не трактуй этот тест как доказательство глобального запрета Wails во всех остальных пакетах; соблюдай существующие платформенные границы и проверяй фактические импорты перед изменениями.
- **`internal/pgstore` не импортирует** `internal/k8s` и `internal/app`; адаптация доменных интерфейсов к хранилищу — в `internal/store`.
- **`internal/server` не импортирует** Wails.
- **`pkg/ext` — только stdlib** (ADR-0013): ни импортов из `internal/`, ни сторонних зависимостей.
- Доменные пакеты не импортируют `internal/app`.

## Операционные модули (ADR-0026)
- Читают кластер только через `opsplatform.Reader` (`internal/opsplatform/contract.go`): get/list по allowlist, `Secret` не читается (`ErrForbidden`), собственные deadline и лимитер параллелизма.
- Клиентов получают у `Manager.ConnectionFor`; сами `rest.Config` и клиентов не строят.
- Свои потребительские интерфейсы (`internal/depgraph`, `internal/diagnose`, `internal/readiness`) — подмножества платформенного `Reader`, реализация — в слое связки (`internal/app/*_adapters.go`).

## Когда нужен ADR
Существенное решение (контракт, безопасность, схема хранения, публичный API расширений, крупные зависимости) фиксируется новым ADR в `docs/adr/NNNN-краткое-имя.md` по образцу существующих (заголовок, статус, дата, связи). Принятые ADR не редактируются — это история решений.
