# Git, PR, CI, релиз

## Ветки и коммиты
- Повседневная работа — в `refactor` (или feature-ветке) через pull request.
- `dev` — готовое к релизу, `master` — выпущенное. **PR в `master` не открывать** (см. `docs/releasing.md`).
- Сообщения коммитов — английские, в стиле `feat: ...`, `fix: ...`, как в репозитории.

## DCO
- Для PR **из форка** каждый коммит содержит `Signed-off-by`: `git commit -s -m "..." `.
- Забыл — `git commit --amend -s --no-edit` либо `git rebase --signoff <base>`.
- Коммиты коллабораторов репозитория подпись не требуют; CI проверяет DCO только для форков (`scripts/check-dco.sh`).

## Шапки лицензии
- Каждый `.go`, `.ts`, `.vue` начинается с:
  ```
  // Copyright 2026 The Kubron Authors
  // SPDX-License-Identifier: Apache-2.0
  ```
- Массово: `python3 scripts/license-headers.py --fix`. Без шапок CI падает (джоба `headers`).

## CHANGELOG
- Видимые пользователю изменения — в `CHANGELOG.md` под `[Unreleased]`; `node scripts/changelog.mjs check` в CI.

## ADR
ADR нужен, если изменение: (1) трудно/дорого откатить (формат хранения, схема, публичный RPC-контракт, формат хеша); (2) затрагивает несколько частей системы (ядро и обе оболочки, сервер и чарт, безопасность); (3) содержит реальный выбор между вариантами; (4) меняет/заменяет прежний ADR.
- Формат краткий: контекст, выбор, что отвергнуто и почему.
- **Принятый ADR не редактируется** — пишется новый, отменяющий прежний.
- Мелкие решения — в описании PR.

## Зависимости
- Разрешены: Apache-2.0, MIT, BSD-2/3-Clause, ISC (для Go также MPL-2.0). GPL/AGPL/SSPL и прочее — только после обсуждения.
- Проверки: Go — `go-licenses`, фронтенд — `license-checker-rseidelsohn`; `npm audit --omit=dev --audit-level=high`, `govulncheck`, `scripts/check-ignores.py` (исключения из проверок обосновываются).

## Проверки перед PR
- Сверяйся с актуальным `CONTRIBUTING.md` и CI. Команды ниже показывают проверки, близкие к CI; при изменении workflow обновляй этот список.
- Go из корневого модуля (CI использует build tag `webkit2_41`):
  ```bash
  go vet -tags webkit2_41 ./...
  go test -tags webkit2_41 ./...
  go test -race -tags webkit2_41 ./internal/...
  ```
- `pkg/ext` и `examples/ext-authenticator` — отдельные Go-модули; корневой `./...` их не включает. Запускай проверки отдельно из соответствующих каталогов:
  ```bash
  (cd pkg/ext && go vet ./... && go test ./...)
  (cd examples/ext-authenticator && go vet ./... && go test ./...)
  ```
- Frontend:
  ```bash
  cd frontend && npm test && npm run i18n:check && npm run lint
  ```
- Если `frontend/dist` отсутствует и нужен только stub для Go-проверок: `mkdir -p frontend/dist && touch frontend/dist/.keep`.
- `gofmt -l .` можно использовать как диагностику, но учитывай Windows checkout с `i/lf w/crlf`: не запускай массовый форматтер и не меняй окончания строк ради локального списка. CI проверяет Linux checkout.

## CI (`.github/workflows/ci.yml`)
Джобы: `dco`, `headers`, `licenses`, `go` (build/vet/test), `go-race`, `migrations` (PostgreSQL 16), `restore-check`, `windows`, `vulncheck`, `deps-audit`, `lint` (`golangci-lint` v2, конфиг `.golangci.yml`), `frontend` (test, type-check, build), `build-web`, `e2e`, `e2e-pg`, `e2e-ha`, `record-verified`.
- Сборка, vet и тесты Go корневого модуля в CI идут с тегом `-tags webkit2_41`; локальные команды без тега могут расходиться с CI.
- `golangci-lint` использует `default: standard` + `gosec`; в gosec отключены G101, G104, G115, G117, G304, G703 (обосновано в конфиге). **Конфиг не ослаблять.**
- Фазз-тесты — ночная джоба `fuzz.yml`; локально: `go test -run '^$' -fuzz FuzzName -fuzztime 30s ./internal/<пакет>`.

## Релиз
Два шага: `scripts/release.sh X.Y.Z --prepare` в рабочей ветке до мержа в `dev`, затем `scripts/release.sh X.Y.Z` из `dev`, когда он зелёный. Детали — `docs/releasing.md`.
