# ADR-0021: Release, deployment, HA и operational security

- Статус: Implemented, кроме явно отмеченных operator-owned configuration
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0015, 0016, 0019…0022, 0069, 0078 и operational части ADR-0028

## Release и supply chain

- Одна версия связывает Desktop artifacts, server image, Helm chart и SBOM. Release pipeline запускает полный CI до публикации.
- Container/chart artifacts сканируются, снабжаются SBOM, provenance attestations и keyless signatures. Неизменяемый опубликованный release нельзя молча перезаписывать.
- Обновление приложения — уведомление и инструкция/ссылка; Kubron не заменяет server image и не устанавливает Desktop binary без подтверждения пользователя.

## Web deployment и HA

- Web HA требует PostgreSQL как durable source of truth для sessions, tenant-owned state, Runs и coordination. In-memory process state может быть восстанавливаемым cache, но не authority.
- Межрепличные события — ускорение; корректность обеспечивается durable DB state и reconciliation.
- Helm state (включая репозитории и credentials) хранится в tenant/team-scoped PostgreSQL, воспроизводимые caches могут быть локальными.
- TLS termination/proxy trust — явная граница. Серверный default остаётся fail-closed; Helm defaults доверяют внешнему proxy только при условии, что Pod/Service защищён сетью и недоверенные клиенты не могут обходить proxy. Origin сравнивает scheme + authority через одну доверенную ProxyTrust реализацию.
- Metrics endpoint по умолчанию выключен и защищается сетевой границей. Logs структурированы; секреты редактируются. Critical Audit — отдельный поток, не заменяется stdout mirror.

## HTTP и credentials security

- Web использует строгие cookie/CSRF/Origin/Host/CSP/security headers, rate limits и redacted server errors. Proxy headers принимаются только от явно доверенных hops/addresses.
- Пароли хешируются Argon2id; legacy hashes мигрируют при успешном входе.
- Stored secrets шифруются envelope encryption с ротацией ключа; plaintext credentials в БД/логах запрещены.
- PostgreSQL migrations сериализуются и проверяются на upgrade/rollback там, где rollback безопасен.

## Operator-owned configuration

Production Autonomous Web dispatch требует корректных deployment configuration и Organization-owned ServicePrincipal mapping; значения deployment identity и principal IDs задаются оператором и не должны выдумываться в документации. Реальная раскатка в пользовательский кластер не считается выполненной только по зелёному CI/kind test.
