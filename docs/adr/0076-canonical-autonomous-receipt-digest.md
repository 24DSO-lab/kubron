# ADR-0076: Канонический digest принятого Trigger receipt

- Статус: In Progress
- Дата: 2026-12-21
- Область: Phase 6 — Trigger Ingress, Autonomous Plan и Run provenance
- Связано: ADR-0072, ADR-0074

## Контекст

Lane A сохраняет durable receipt с неизменяемой provenance события и изменяемым состоянием обработки. Lane D включает \`ReceiptProvenance.Digest\` в immutable Plan и Run binding, однако до этого решения digest оставался значением, которое должен был придумать facts resolver: у receipt не было собственного канонического digest и авторитетного способа его повторно вычислить.

Digest должен быть одинаковым при повторной доставке и после takeover lease. Он должен связывать ровно те данные, которые определяют принятое событие и доверенную конфигурацию источника, но не изменяться из-за переходов очереди.

## Решение

1. \`trigger.ReceiptDigest\` вычисляет SHA-256 по domain-separated каноническому потоку \`kubron/trigger/receipt/v1\\0\`.
2. Поля кодируются в фиксированном порядке. Каждое поле предваряется четырёхбайтовой длиной в big-endian. Результат имеет формат \`sha256:<lowercase hex>\`.
3. Digest включает tenant/source/trigger identity, PayloadDigest, SourceType, KeyID, SourceRevision, MappingDigest, SourcePrincipal, mutation/audit provenance, EventType/EventVersion, ObservedAt в UTC RFC3339Nano, TargetReference и CorrelationID.
4. Digest исключает \`State\`, \`CreatedAt\`, \`UpdatedAt\`, lease owner/expiry, fencing epoch, rejection reason и Plan/Run handoff. Это изменяемые данные жизненного цикла, и их изменение не должно превращать повторно захваченный receipt в другое событие.
5. Перед вычислением проверяется \`Receipt.ValidateSnapshot\`; некорректный receipt не получает digest.
6. \`trigger.ReceiptReaderByID\` формализует tenant-scoped readback. PostgreSQL TriggerBackend реализует его через уже существующий \`GetReceiptByID\`.
7. Facts resolver обязан записывать этот digest в \`plan.ReceiptProvenance\`. Run processing verifier обязан вычислять его повторно из авторитетного receipt. Сам digest не является authorization и не заменяет transaction-bound receipt/source/processor проверки.

## Отклонённые альтернативы

- Использовать PayloadDigest как ReceiptDigest: он не связывает SourceRevision, mapping и принятый tenant/source identity.
- Хешировать JSON snapshot целиком: digest менялся бы при lease/state/fencing transitions и зависел бы от сериализации mutable storage document.
- Использовать только ReceiptID: ID обеспечивает дедупликацию, но не связывает содержимое provenance.

## Последствия

- Digest остаётся стабильным при lease takeover и replay, но меняется при изменении любого immutable accepted-provenance поля.
- Facts resolver и Run verifier используют одну функцию Lane A; второй независимый алгоритм digest запрещён.
- Реализация полного verifier и его transaction-bound повторная проверка остаются обязательными до включения Trigger ingress.


## Статус реализации (2026-12-26)

Каноническая `trigger.ReceiptDigest` реализована в `internal/trigger/canonical.go`; production facts resolver записывает её в `ReceiptProvenance.Digest`. PR #415 добавил привязку digest к Plan provenance и preflight checks, PR #416 — проверки отказа при несовпадающих verifier facts и committed provenance. ADR остаётся In Progress: Lane E readiness/Phase 6 acceptance по-прежнему не закрыты, production ReceiptProcessor и Trigger ingress не включены, а окончательная transaction-bound повторная проверка authoritative receipt должна быть доказана в production composition до активации.
