# ADR-0074: Phase 6 Lane D0 — межслойные provenance, budget и rollout transaction contracts

- Статус: In Progress (D0 acceptance gated on current-head CI and PostgreSQL/race validation)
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
- Исключение, санкционированное владельцем репозитория для закрытия P1.3: активная миграция `0032_revision_fence_truncate` (statement-level `BEFORE TRUNCATE` fence, см. ниже). Proposal Trigger Ingress перенумерован в `0033_trigger_ingress` и остаётся неактивным; он добавляет TRUNCATE-trigger для `trigger_sources` поверх функции из 0032.

## Реализация D0 и проверяемые инварианты

### Durable Rollout Binding в Run/Step snapshots

- Rollout binding хранится непосредственно в JSON snapshots; новая SQL-колонка или migration proposal для этого не требуется.
- Run snapshot содержит один immutable scope (DeploymentID, OrganizationID, ClusterID) и Revision; его существующий PlanDigest фиксирует committed Plan.
- Каждый rollout-bound Step snapshot содержит autonomy.RolloutBinding: точные scope/revision, Plan digest, Step ID, Action ID/version, полную TargetRef (ClusterID, APIGroup, APIVersion, Kind, APIResource, Namespace, Name, UID), TargetSnapshot ref/digest и identity binding ref/digest.
- CreateRun validation и snapshot restoration отвергают частичный/невалидный binding. Repository проверяет в транзакции Run/Step manifest, committed Plan, Action ordinal/version, immutable TargetSnapshot digest и полное совпадение TargetRef.
- Generic TransitionStep и ReconcileInterrupted не трактуют nil caller argument как обычный Run: они загружают durable snapshots, проверяют manifest и binding, берут rollout advisory lock до Run/Step locks, затем атомарно пишут outcome/StopCriteria и Step CAS. Rollout-aware методы используют тот же resolver и отвергают переданный binding, не совпадающий с durable binding.
- Phase 5 snapshots без binding сохраняют прежнюю canonical manifest encoding; это обеспечивает совместимость существующих Run.
- Валидация при чтении: единая `validateRunSnapshots` (manifest digest + для каждого Step `validateDurableRolloutBinding`: Run scope/revision, Step binding, PlanDigest, committed Plan, Action, TargetRef и immutable TargetSnapshot) вызывается из всех путей загрузки: `GetRun`, `GetStep`, `ListRuns`, `ListSteps`, `ResolveCreateRunIdempotency`, `ClaimStep`, а также budget-читателей (`validateDurableAttemptIdentity` и `durableBudgetRunOwner`). Публичные чтения идут в одном REPEATABLE READ read-only snapshot. Частичный или противоречивый binding возвращает ошибку, а не объект; обычный Phase 5 Run (нет binding ни у Run, ни у Step) проходит после проверки manifest. Намеренно не валидируются `TransitionRun`, `CancelRun`, `RenewStepLease`, `UpdateOutcomeSummary`: они не отдают snapshot вызывающему, а оператор должен иметь возможность отменить повреждённый Run.
- D0 не вводит Lane D dispatch orchestration. Пока вызывающий слой не передаёт DispatchFacts, ControlsProof и DispatchAuditTrust в тот же tx с GuardDispatchTx, rollout-bound Step переход в executing отвергается. Это fail-closed, а не разрешение на dispatch.

### Authoritative Budget identity

- До первой Action-attempt reservation в caller-owned tx загружается committed Plan по точному Organization/owner/Plan ID; сверяются tenant, Plan ID и digest.
- Из durable Run/Step/Attempt snapshots сверяются owner, Plan, Step membership, immutable Step manifest, Action ID/version и input digest. Attempt должен быть привязан к тому же Step и иметь совпадающие Attempt ID/number/fencing token/worker/intent timestamp с recorded reservation; уже committed dispatch/outcome не допускается.
- TargetSnapshot загружается по committed Plan SnapshotRef, валидируется, его canonical digest пересчитывается, owner сопоставляется с Plan, а все восемь полей TargetIdentity сравниваются с единственным точным target. Reservation key и digest остаются дополнительными индексами/проверками, но не источником истины.
- Синтетические budget fixtures заменены на committed Plan + immutable TargetSnapshot + durable Run/Step/Attempt.

### Organization Revision Fence inventory
### Go writer mapping to the common fence

| Plan/security fact | Go writer | Fence mechanism |
|---|---|---|
| Target groups | internal/pgstore/target.go | FOR UPDATE Organization fence before group mutation; snapshot publication uses FOR SHARE and snapshots are immutable. |
| Autonomy policy/profile/binding heads | internal/pgstore/autonomy.go | FOR UPDATE Organization fence before head CAS/write; immutable revision rows follow the head. |
| Cluster ownership | internal/pgstore/clusters.go | FOR UPDATE Organization fence before cluster create/update/delete. |
| Users | internal/pgstore/users.go | FOR UPDATE Organization fence before user/security-role writes. |
| Teams, memberships, group mappings | internal/pgstore/directory.go | FOR UPDATE Organization fence before team and membership/mapping mutations. |
| Helm repositories | internal/pgstore/helm.go | FOR UPDATE through lockTeamOrganizationFence before repository writes. |
| Cluster credentials and Argo tokens | internal/pgstore/credentials.go | FOR UPDATE Organization fence before credential/token writes; raw SQL is independently fenced by BEFORE triggers. |
| Technical identities and identity credential bindings | internal/pgstore/identity.go | FOR UPDATE Organization fence in the same transaction before writes. |
| Authorization grants and delegations | internal/pgstore/authorization.go | FOR UPDATE Organization fence in the same transaction before writes. |
| Principal credentials | internal/pgstore/principal_credentials.go | Go writes rely on the table's BEFORE trigger, which resolves cluster/team/org and advances the fence in the same transaction; direct SQL uses the same trigger. |
| Credential re-key/reconciliation | internal/pgstore/maintenance.go | FOR UPDATE Organization fence before re-encryption/re-key updates; underlying table triggers remain a second line of defense. |
| Trigger Source | internal/pgstore/trigger.go | PutSource takes FOR UPDATE; processing-context validation takes FOR SHARE. Proposal 0033 adds the raw-SQL trigger. |


- Revision vector непосредственно содержит target-group, action-catalog, autonomy-policy/profile/binding, identity, credential-binding, credential, grant и delegation. Остальные Plan evaluation facts (Organization/Team/User/Membership/Group mapping/Cluster ownership) защищены общей Organization fence, которую Plan commit блокирует FOR UPDATE.
- BEFORE-trigger writers (INSERT/UPDATE/DELETE): memberships, group_mappings, helm_repositories (`kubron_fence_team_owned_row_change`); argo_tokens, principal_credentials (`kubron_fence_cluster_owned_row_change`); cluster_credentials (`kubron_fence_row_change`, BEFORE). AFTER-trigger writers (INSERT/UPDATE/DELETE): target_groups, autonomy_heads, clusters, users, teams, technical_identities, identity_credential_bindings, authorization_grants, authorization_delegations, trigger_sources (proposal 0033); Organization имеет отдельные AFTER INSERT / BEFORE DELETE lifecycle triggers.
- trigger_sources имеет revision-fence trigger в существующем proposal migration-proposals/0033_trigger_ingress.up.sql; source mutation дополнительно берёт fence update в Go, а финальная ValidateProcessingContextTx держит fence share и Source/principal/inbox locks до Plan commit.
- Cascade deletes: Organization/Team/Cluster parent triggers advance fence; child triggers, которые уже не могут разрешить owner после удаления родителя, пропускают только эти cascade DELETE paths. INSERT/UPDATE с неизвестным owner fail closed.
- Maintenance/reconciliation re-encryption меняет те же cluster/Argo/principal credential rows и наследует их DB triggers. TargetSnapshot publication берёт fence FOR SHARE; сами snapshots immutable, UPDATE/DELETE запрещены. Вставка нового snapshot не меняет уже committed Plan, который адресует immutable SnapshotRef+digest.
- Critical Audit intent/outcome rows append-only и immutable; Action catalog — code/catalog version; внешнее Kubernetes RBAC/provider state не является PostgreSQL fact и требует bounded-age preflight перед dispatch.
- PostgreSQL concurrency tests используют независимые connections. Для каждого сценария матрицы (`revision_fence_coverage_*_test.go`, 38 writers: 15 INSERT, 15 DELETE, 3 cascade, 5 maintenance/raw-SQL, плюс существующая UPDATE-матрица) проверяется: (1) writer-first: реальный `CommitPlan` ждёт fence-row, удерживаемую writer (атрибуция через `pg_blocking_pids` + tuple lock на `organization_revision_fences`), после commit writer получает `ErrConflict`, plan не записан; (2) plan-first: `CommitPlan` припаркован после взятия fence (row lock на critical intent у третьего connection), writer ждёт этот fence и не может вклиниться между проверкой revision и commit, затем fence растёт; (3) fence-missing: writer падает с 23514, `CommitPlan` отказывает, fence row не пересоздаётся. Дополнительно: fence row, занятая другим tx, → `CommitPlan` по таймауту и writer по `lock_timeout` не продолжают (fail-closed); Organization cascade delete (secondary Organization, стенд — тот же `FOR UPDATE` statement, что берёт CommitPlan), Organization insert (создаёт независимую fence, вектор чужих Plan не меняет), реальный `Store.Rekey` (ждёт fence, после — Plan конфликтует; без fence — отказ).
- Не меняют Plan-vector и потому вне матрицы: INSERT организации (см. выше), `organization_revision_fences` (сама fence), TargetSnapshot INSERT (immutable, адресуется SnapshotRef+digest), Critical Audit/inbox receipts (append-only, не Plan-vector), код/каталог Action.
- **Пробел G-1 закрыт миграцией 0032.** Fence строилась на row-level triggers, а `TRUNCATE` их не вызывает, поэтому TRUNCATE fenced-таблицы убирал Plan-vector факты без движения fence. Теперь на каждой fenced-таблице стоит `BEFORE TRUNCATE ... FOR EACH STATEMENT` trigger `kubron_fence_truncate()`: он в той же транзакции увеличивает fence всех Organization (Plan, построенный до TRUNCATE, получает conflict) и при отсутствующей fence row падает с 23514. `TRUNCATE organization_revision_fences` отклоняется (иначе revisions начали бы с 1). Сериализация с Plan commit: TRUNCATE требует ACCESS EXCLUSIVE, а валидация `CommitPlan` держит ACCESS SHARE до commit, поэтому в plan-first TRUNCATE ждёт Plan commit либо на table lock, либо на fence; встречный порядок блокировок даёт deadlock, который PostgreSQL разрешает отменой одной из сторон (fail-closed). Тесты: `TestOrganizationRevisionFenceTruncateMatrix` (15 таблиц × writer-first/plan-first/fence-missing), `...TruncateInventory`, `...TruncateOfFenceTableIsRejected`. Остаточный риск вне модели угроз: привилегированный DDL владельца (`ALTER TABLE ... DISABLE TRIGGER`, `session_replication_role=replica`) отключает любые triggers, включая row-level.

## Последствия

- Lane D обязан использовать rollout-aware Step transition/reconciliation APIs для каждого Run, созданного из rollout-bound Plan, и `ReserveInTransactionAtDatabaseTime` для budget reservation.
- Lane D обязан вызвать `ReadDatabaseTimeTx` после advisory locks, revision fence, budget locks и Run/Step/Attempt locks, затем выполнить последнюю TimeWindow/StopCriteria проверку непосредственно перед fenced CAS/evidence write.
- Trigger-to-Plan orchestration пока не существует в текущем runtime; Lane D должен вызвать `ValidateProcessingContext` непосредственно перед Plan creation.
- Перед принятием ADR обязательны PostgreSQL integration tests на независимых connections, concurrency/deadlock tests и полная CI validation.
