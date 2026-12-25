# Интегрированная приёмка и готовность к выпуску

Дата проверки: 2026-12-25

## Итог

Приёмка не даёт оснований заявить готовность к выпуску. Основные локальные проверки прошли, включая Run Engine интеграции и миграции на PostgreSQL 16. Не проверены полный Linux CI и CodeQL, E2E в Kubernetes, race-инструментация и релизные пакеты Windows/macOS/Linux. Полный Go suite на Windows завершился ошибками платформенно-зависимых тестов файловых прав и открытых файлов; Linux suite не запускался.

## Версии и ветка

- Ветка: `integrated-acceptance-release-readiness`.
- Локальная базовая `refactor` на момент проверки: `fbd7147b13604835fd21946e0dff839c88596500`.
- Протестированный source SHA: `fbd7147b13604835fd21946e0dff839c88596500`.
- Рабочая ветка создана от прежнего локального refactor `64ea9166`, затем fast-forward обновлена до актуального `fbd7147b` до начала тестирования.
- Изменения в приложении и схеме не вносились; этот файл содержит только результаты приёмки.

## Проверенные результаты

| Проверка | Результат | Ограничения |
| --- | --- | --- |
| `go vet ./...` | Пройдено | Windows/amd64, Go 1.27.5 |
| `go build ./...` | Пройдено | Windows/amd64, без Linux build tags |
| `npm.cmd run test` | 107 файлов, 1129 тестов пройдено | Node 26.14.0; доступны установленные зависимости |
| `npm.cmd run lint` | Пройдено | — |
| `npm.cmd run build` | Пройдено | Есть предупреждения Vite про крупные chunks, codicon Monaco и ineffective dynamic import; ошибок сборки нет |
| `go test -count=1 ./internal/pgstore ./internal/migrate ./internal/secretbox ./internal/run/engine/domainrepo` | Пройдено | PostgreSQL integration checks на сервере, доступном через локальный `kubron_test`; версия сервера здесь не служит доказательством PostgreSQL 16 |
| Run Engine PostgreSQL CI-группа (`internal/app`, 14 групп из `.github/workflows/ci.yml`) | Пройдено | PostgreSQL 16, отдельный временный Docker-контейнер; `go test -count=1 -parallel=1`; включает две реплики, recovery и transaction rollback |
| `scripts/check-migrations.sh` | Пройдено: два цикла полного up/down | PostgreSQL 16; все миграции 0001–0041 применились и откатились на пустой изолированной БД |
| Upgrade schema 0040→0041 | Пройдено на fixture | PostgreSQL 16; после применения 0001–0040 добавлена Goal-запись, применена 0041, запись сохранилась. Это не проверка полного production backup |

Тесты production Run Engine сохранили утверждения о пустом production Action allowlist и fail-closed поведении. Тесты восстановления проверили, что потеря подтверждения и Unknown не приводят к повторному dispatch.

## Незавершённые проверки и дефекты

1. Полный `go test ./...` на Windows завершился с ошибками в `internal/audit`, `internal/credential` и `internal/k8s`: проверки POSIX file mode/read-only directory и удаления файлов, остающихся открытыми, не прошли на Windows. Это наблюдаемый результат; требуется прогон полного CI suite на Linux и отдельное решение, поддерживает ли проект эти тесты на Windows.
2. Run Engine integration suite против PostgreSQL 19 не был надёжным доказательством: две transaction-abort проверки прямо требуют PostgreSQL 16, а в другом прогоне часть соединений к тестовым БД сбрасывалась. Полный указанный CI-набор на изолированном PostgreSQL 16 прошёл.
3. Не запускались полный race suite (`CGO_ENABLED=0` в Windows Go, Go отсутствует в Oracle Linux WSL), CodeQL, полный frontend E2E с kind, migration recovery после намеренно прерванного обновления и релизные сборки всех трёх платформ.
4. Workflow `.github/workflows/release.yml` описывает сборки на Linux/Windows/macOS, а `.github/workflows/ci.yml` содержит CI и PostgreSQL 16 job. Фактических GitHub Actions run IDs/ссылок для этого SHA нет: ветка локальная и не отправлялась в remote.
5. Проверка upgrade 0040→0041 использовала синтетическую сохранённую Goal-запись. Совместимость с полным слепком предыдущей production-схемы и реальными данными отдельно не доказана.

## Security-приёмка

На проверенной PostgreSQL 16 CI-группе production allowlist остался пустым; тесты Run Engine подтвердили fail-closed отказ при потере зависимостей/подтверждений и проверили recovery без повторного dispatch. Эти результаты не заменяют полный Linux CI, CodeQL и E2E security run. Производственные mutating Actions не включались.

## Решение

Релизную готовность не подтверждать до получения полного зелёного CI, CodeQL, race, E2E и migration/release checks на указанных runner-платформах, а также до разбора Windows Go test failures и проверки upgrade на копии production schema с данными.