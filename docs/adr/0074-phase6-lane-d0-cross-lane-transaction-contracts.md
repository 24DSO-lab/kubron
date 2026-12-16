# ADR-0074: Phase 6 Lane D0 — межслойные provenance, budget и rollout transaction contracts

- Статус: In Progress
- Дата: 2026-12-16
- Область: Phase 6 — Lane D0 cross-lane corrections
- Связано: ADR-0045, ADR-0046, ADR-0047, ADR-0050, ADR-0072, ADR-0073
- Реализация: Draft PR #393; требуется архитектурная проверка и PostgreSQL integration run до принятия.

## Контекст

Lane A/B/C реализованы независимо. Перед Lane D требуется зафиксировать общую точку согласованности: событие не должно пережить изменение source mapping/principal; budget reservation должен ссылаться на существующий durable Attempt и полную identity; rollout stop criteria должны сериализоваться с dispatch; а все изменения Plan-vector facts должны конфликтовать с финальной проверкой через organization revision fence.

## Решение

### 1. Trigger provenance

- `Source.Revision` остаётся единственной версией Source и включает mappings. Отдельная `MappingRevision` не вводится.
- При Accept durable inbox receipt сохраняет `SourceRevision`, canonical SHA-256 digest mappings, principal reference, source mutation ID, успешные Critical Audit event IDs и Source, и principal, key ID и безопасные event metadata.
- Claim блокирует source/principal до inbox row и проверяет точное совпадение snapshot. Старое событие никогда не переназначается на новые mappings или новую principal revision.
- `ProcessingContext` — immutable typed view с копией mapping candidates, principal, principal audit revision, mapping digest и inbox fencing epoch. `ValidateProcessingContext` — preflight; `TriggerBackend.ValidateProcessingContextTx` повторно проверяет receipt/source/principal под Organization fence `FOR SHARE` и row locks, проверяет lease через DB `clock_timestamp()` и удерживает блокировки в той же транзакции, которая создаёт Plan.

### 2. Budget reservation identity and settlement

- PostgreSQL reservation key v2 включает tenant, budget owner, Run owner, Plan ID+digest, Run/Step/Attempt IDs, Budget ID+revision+dimension, Action ID+version и полный target identity digest.
- PostgreSQL loader сверяет key с каждым соответствующим столбцом и rule snapshot; одного совпадения digest недостаточно.
- Action-attempt reservation допускается только после существования durable Attempt и `durable_attempt_reservations.status='recorded'` для того же Run/Step/Attempt/owner/Plan.
- `ReserveInTransaction`, `SettleInTransaction` и `ConsumeAttemptInTransaction` используют caller-owned transaction и savepoints. `SettlementReceipt.Replayed` явно различает повтор уже выполненного settlement от новой transition.
- После committed dispatch boundary `SettlementUnknown` переводит Action attempt в `Consumed`; Concurrent Run capacity остаётся `HeldUnknown` до terminal reconciliation. Reconciliation не возвращает уже потреблённую Action attempt квоту.
- File ledger сохраняет legacy key canonicalization; PostgreSQL v2 не меняет старые File ledger keys.
- `ReserveInTransactionAtDatabaseTime` использует PostgreSQL `clock_timestamp()`, разрешает окно от DB time и повторно проверяет границу после budget locks. Если окно пересекло границу — savepoint откатывается. `ReadDatabaseTimeTx` предназначен для финальной проверки после всех decision locks.

### 3. Rollout outcomes and StopCriteria

- Outcome writers сначала берут `LockRolloutOutcomeTx` (тот же rollout advisory lock, rank 4), до Run/Step/Attempt row locks. Они не вызывают `GuardDispatchTx` и не читают Kill Switch как условие разрешения reconciliation.
- `RecordRolloutStepOutcomeTx` работает в том же caller-owned tx и сохраняет append-only outcome version для Step. `failed` и `unknown` участвуют в StopCriteria; `resolved` supersedes более ранний Unknown/Failed для текущего счёта, но не снимает уже сработавший stop latch.
- StopCriteria считает latest outcome каждого Step, а не число Attempts, в half-open окне `(clock_timestamp() - window, clock_timestamp()]`.
- Stop state привязан к точной rollout revision, хранится durable и монотонен. `GuardDispatchTx` отказывает в следующем dispatch при активном stop state.
- Rollout-aware Run APIs (`TransitionStepWithRollout`, `ReconcileInterruptedWithRollout`) проверяют server-owned `RolloutBinding` против Run Plan digest и точных Step/action/target/identity binding fields; lock и outcome write входят в одну транзакцию с Step CAS.

### 4. Organization revision fence

- Любой изменяемый Plan-vector fact должен быть сериализован с финальной проверкой Plan: writer берёт `organization_revision_fences FOR UPDATE` до domain row locks/mutation; final execution boundary использует `LockOrganizationRevisionFenceTx(..., RevisionFenceShare)` и затем повторно проверяет exact revisions.
- Application writers с AFTER-trigger fence дополнительно берут fence заранее; BEFORE-trigger sources продолжают использовать DB trigger как pre-write fence.
- Внешнее Kubernetes RBAC/provider state не может быть защищено PostgreSQL fence: оно требует bounded-age preflight для точного principal/cluster/action непосредственно перед boundary и fail-closed при stale/missing facts.

### 5. Migration boundary

- Новые rollout outcome/stop-state таблицы остаются в Lane C proposal SQL. Номер активной миграции не назначается в D0; Lane E интегрирует все proposals после проверки ownership и lock order.
- Никакой proposal SQL не копируется в активный migration chain до архитектурного согласования.

## Последствия

- Lane D обязан использовать rollout-aware Step transition/reconciliation APIs для каждого Run, созданного из rollout-bound Plan, и `ReserveInTransactionAtDatabaseTime` для budget reservation.
- Lane D обязан вызвать `ReadDatabaseTimeTx` после advisory locks, revision fence, budget locks и Run/Step/Attempt locks, затем выполнить последнюю TimeWindow/StopCriteria проверку непосредственно перед fenced CAS/evidence write.
- Trigger-to-Plan orchestration пока не существует в текущем runtime; Lane D должен вызвать `ValidateProcessingContext` непосредственно перед Plan creation.
- Перед принятием ADR обязательны PostgreSQL integration tests на независимых connections, concurrency/deadlock tests и полная CI validation.
