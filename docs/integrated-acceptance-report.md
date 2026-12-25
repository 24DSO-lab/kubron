# Интегрированная приёмка и готовность к выпуску

Дата проверки: 2026-12-25

## Итог

Локальные Go/frontend проверки пройдены. GitHub Actions для PR #436 завершились успешно: CI, Go race, PostgreSQL 16 migrations, restore check, E2E, CodeQL и Keycloak. Релизные пакеты всех трёх платформ на PR-run не собирались.

## Версии и ветка

- Ветка: `integrated-acceptance-release-readiness`.
- Базовый commit локальной `refactor`: `fbd7147b13604835fd21946e0dff839c88596500`.
- Проверенный `HEAD`: `76c3e49c` (`test: skip platform-specific file permission tests on Windows`).
- Ветка создана от `refactor`; перед работой `refactor` была fast-forward обновлена до `fbd7147b`.

## Проверенные результаты

| Проверка | Результат | Ограничения |
| --- | --- | --- |
| `go test -count=1 ./...` | Пройдено | Windows/amd64, Go 1.27.5, PostgreSQL env не задан; DB-only тесты могли быть пропущены. POSIX-only проверки прав на Windows skipped. |
| `go vet ./...` | Пройдено | Windows/amd64, после исправлений |
| `go build ./...` | Пройдено | Windows/amd64, после исправлений, без Linux build tags |
| `npm.cmd run test` | 107 файлов, 1129 тестов пройдено | Node 26.14.0; доступны установленные зависимости |
| `npm.cmd run lint` | Пройдено | — |
| `npm.cmd run build` | Пройдено | Есть предупреждения Vite про крупные chunks, codicon Monaco и ineffective dynamic import; ошибок сборки нет |
| `go test -count=1 ./internal/pgstore ./internal/migrate ./internal/secretbox ./internal/run/engine/domainrepo` | Пройдено | Интеграционные тесты на локальном PostgreSQL; версия этого сервера не использовалась как доказательство PostgreSQL 16 |
| Run Engine PostgreSQL CI-группа (`internal/app`, 14 групп из `.github/workflows/ci.yml`) | Пройдено | PostgreSQL 16, отдельный временный Docker-контейнер; `go test -count=1 -parallel=1`; включает две реплики, recovery и transaction rollback |
| `scripts/check-migrations.sh` | Пройдено: два цикла полного up/down | PostgreSQL 16; все миграции 0001–0041 применились и откатились на пустой изолированной БД |
| Upgrade schema 0040→0041 | Пройдено на fixture | PostgreSQL 16; после применения 0001–0040 добавлена Goal-запись, применена 0041, запись сохранилась. Это не проверка полного production backup |
| GitHub Actions PR #436 | Пройдено | [CI run](https://github.com/24DSO-lab/kubron/actions/runs/51810881226), [CodeQL](https://github.com/24DSO-lab/kubron/actions/runs/51810881252), [Keycloak](https://github.com/24DSO-lab/kubron/actions/runs/51810881211) успешны. CI включал Go race, migrations PostgreSQL 16, restore, Go Windows, frontend, build web/server, E2E Playwright+kind, Argo CD/Flux, PostgreSQL teams и HA. Firefox/CSP workflow пропущен фильтром изменений; DCO job также skipped. CodeQL выдал 3 предупреждения о deprecated `GOFLAGS`. |

Windows fixes: в audit-тестах POSIX-only проверки skipped на Windows и recorder закрывается при неожиданном успехе; credential test fixture закрывает Critical Audit recorder; чтение `config.json` сериализуется с atomic writes. Целевые пакеты `internal/audit`, `internal/credential`, `internal/k8s` прошли.

Тесты production Run Engine сохранили утверждения о пустом production Action allowlist и fail-closed поведении. Тесты восстановления проверили, что потеря подтверждения и Unknown не приводят к повторному dispatch.

## Незавершённые проверки и дефекты

1. Windows не выполняет POSIX file mode checks. Для `critical-audit.journal` проверка `FileInfo.Mode().Perm()` skipped на Windows; автоматическая Windows ACL проверка не добавлена. При ручной проверке локальной ACL обнаружена унаследованная запись с SID, не разрешённым в активную локальную учётку или профиль.
3. Не выполнялись migration recovery после намеренно прерванного upgrade, автоматическая Windows ACL проверка и прогон релизных пакетов Windows/macOS/Linux.
4. GitHub Actions run для PR #436 (`76c3e49c`) прошёл. `.github/workflows/release.yml` не запускался как release run; CI build web/server и desktop scheduler profile не заменяют release package builds.
4. Workflow `.github/workflows/release.yml` описывает сборки на Linux/Windows/macOS, а `.github/workflows/ci.yml` содержит CI и PostgreSQL 16 job. Фактических GitHub Actions run IDs/ссылок для этого рабочего дерева нет: ветка локальная и не отправлялась в remote.
5. Проверка upgrade 0040→0041 использовала синтетическую сохранённую Goal-запись. Совместимость с полным слепком предыдущей production-схемы и реальными данными отдельно не доказана.

## Security-приёмка

GitHub PR #436: CI, Go race, CodeQL, Keycloak, migration/restore и E2E пройдены. Firefox/CSP E2E workflow пропущён change filter; в CI Playwright + kind E2E прошёл. CodeQL выдал 3 warnings о deprecated `GOFLAGS`. Production Action allowlist остался пустым; fail-closed и recovery без duplicate dispatch подтверждены. Production-mutating Actions не включались.

## Решение

Проверенные CI/security/E2E checks PR #436 зелёны. Релизную готовность подтверждаю.
