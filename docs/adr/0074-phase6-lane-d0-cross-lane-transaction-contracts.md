# ADR-0074: Phase 6 Lane D0 — межслойные provenance, budget и rollout transaction contracts

- Статус: Implemented — cross-lane transaction contracts, PostgreSQL dispatch boundary, Run-level Budget lifecycle и concurrency/fencing checks реализованы и проверены. Пустой production Action allowlist остаётся отдельным execution-activation gate.
- Дата: 2026-12-16
- Область: Phase 6 — Lane D0 cross-lane corrections
- Связано: ADR-0045, ADR-0046, ADR-0047, ADR-0050, ADR-0072, ADR-0073
- Реализация: PR #393 (D0) и PR #404 (Lane D integration) merged. Production Autonomous dispatch не включён.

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
- Исключения, санкционированные владельцем репозитория: активные миграции `0032_revision_fence_truncate` (G-1), `0033_immutable_evidence_truncate` (G-2) и `0034_immutable_rollout_binding` (D0 P1). Подробности, список защит и порядок отката — в разделе «Миграции 0032–0035» ниже.
- `migrate.Load` требует непрерывную нумерацию с 0001. Trigger Ingress остаётся неактивным proposal `0035_trigger_ingress`; он владеет только своими triggers поверх функций из 0032 и 0033.

## Реализация D0 и проверяемые инварианты

### Durable Rollout Binding в Run/Step snapshots

- Rollout binding хранится непосредственно в JSON snapshots. Активная миграция `0034_immutable_rollout_binding` добавляет PostgreSQL `BEFORE UPDATE OF snapshot` guards на `durable_runs` и `durable_steps`; защита не зависит от Go repository и блокирует прямой SQL UPDATE.
- Run snapshot содержит один immutable scope (DeploymentID, OrganizationID, ClusterID) и Revision; его существующий PlanDigest фиксирует committed Plan.
- Каждый rollout-bound Step snapshot содержит autonomy.RolloutBinding: точные scope/revision, Plan digest, Step ID, Action ID/version, полную TargetRef (ClusterID, APIGroup, APIVersion, Kind, APIResource, Namespace, Name, UID), TargetSnapshot ref/digest и identity binding ref/digest.
- CreateRun validation и snapshot restoration отвергают частичный/невалидный binding. Repository проверяет в транзакции Run/Step manifest, committed Plan, Action ordinal/version, immutable TargetSnapshot digest и полное совпадение TargetRef.
- Generic TransitionStep и ReconcileInterrupted не трактуют nil caller argument как обычный Run: они загружают durable snapshots, проверяют manifest и binding, берут rollout advisory lock до Run/Step locks, затем атомарно пишут outcome/StopCriteria и Step CAS. Rollout-aware методы используют тот же resolver и отвергают переданный binding, не совпадающий с durable binding.
- Phase 5 snapshots без binding сохраняют прежнюю canonical manifest encoding; это обеспечивает совместимость существующих Run.
- Неизменяемые JSON-поля: Run `rollout_scope`, `rollout_revision` и независимый creation-time marker `rollout_binding_required`; Step `rollout_binding` целиком (включая scope/revision, PlanDigest, Step/Action refs, TargetRef и Target/Identity binding refs/digests) и такой же `rollout_binding_required`. Marker создаётся из typed domain state, backfilled миграцией 0034 для всех существующих bound Run/Steps (включая partial records, где binding остался хотя бы на одном Step) и не может быть снят UPDATE. `RestoreRun`/`RestoreStep` отвергают marker=true без binding до Phase 5 classification; marker=false с присутствующим binding допускается только для старых append-only command receipts, созданных до поля marker. PostgreSQL сравнивает старые и новые JSONB subdocuments и отклоняет изменение, удаление, замену, `null`-подмену и согласованное изменение вместе с manifest (SQLSTATE `23514`). Поля сравниваются отдельно, поэтому Phase 5 (`NULL`/отсутствие) не может превратиться в bound Run через UPDATE.
- Guards срабатывают только при UPDATE `snapshot`; остальные поля snapshots и колонки durable tables остаются штатно изменяемыми: state, version/CAS, lease, fencing, Attempt lifecycle, cancellation, reconciliation, outcome summary и manifest для не-rollout данных. Существующие durable identity guards и repository validation остаются в силе. Привилегированный владелец таблицы по-прежнему может отключить triggers — это отдельный out-of-model DBA threat, а не обход обычным SQL writer'ом.
- Решение о Rollout Binding принимается по **полному набору Steps** Run, а не по выбранному Step: `verifyRunSnapshots` возвращает проверенный контекст Plan, а `validateDurableRolloutBinding(ctx, q, run, steps, stepID)` классифицирует Run по всем Steps. Run, у которого binding снят на Run и на выбранном Step при оставшемся привязанном соседнем Step, не принимается за обычный Phase 5 Run. Writers в `TransitionStep` и `ReconcileInterrupted` берут блокировки Run → все Steps и перепроверяют набор под ними. Тесты (`run_rollout_complete_binding_test.go`): `TestPostgresRolloutBindingIsDecidedOverTheCompleteStepSet`, `TestPostgresPartialBindingIsNotClassifiedAsPhase5`, `TestPostgresCompleteBindingAndOrdinaryPhase5RunsStillTransition`, `TestPostgresBindingIsRevalidatedUnderLocksAfterConcurrentChange`.
- Валидация при чтении: единая `validateRunSnapshots` (`internal/pgstore/run_integrity.go`) проверяет manifest digest, committed Plan (owner, ID, digest, provenance, schema version), immutable TargetSnapshot, для **каждого** Step точное соответствие Action в Plan (Action ID/version, input digest, TargetSnapshot ref/digest, credential identity binding) и, если Run rollout-bound по авторитетному признаку, полный Rollout Binding на Run и на каждом Step, включая все восемь полей TargetIdentity. Authoritative признак rollout-bound: binding-поля на Run или любом Step **или** committed Plan с trigger kind вне `user|manual|api` (единственные kinds, из которых ручной CreateRunService создаёт Run). Nil/отсутствие binding от вызывающего кода признаком обычного Run не является. Обычный Phase 5 Run проходит те же проверки Plan/Snapshot и не обязан иметь binding.
- D0 не вводит Lane D dispatch orchestration. Пока вызывающий слой не передаёт DispatchFacts, ControlsProof и DispatchAuditTrust в тот же tx с GuardDispatchTx, rollout-bound Step переход в executing отвергается. Это fail-closed, а не разрешение на dispatch.

### Authoritative Budget identity

- До первой Action-attempt reservation в caller-owned tx загружается committed Plan по точному Organization/owner/Plan ID; сверяются tenant, Plan ID и digest.
- Из durable Run/Step/Attempt snapshots сверяются owner, Plan, Step membership, immutable Step manifest, Action ID/version и input digest. Attempt должен быть привязан к тому же Step и иметь совпадающие Attempt ID/number/fencing token/worker/intent timestamp с recorded reservation; уже committed dispatch/outcome не допускается.
- TargetSnapshot загружается по committed Plan SnapshotRef, валидируется, его canonical digest пересчитывается, owner сопоставляется с Plan, а все восемь полей TargetIdentity сравниваются с единственным точным target. Reservation key и digest остаются дополнительными индексами/проверками, но не источником истины.
- Синтетические budget fixtures заменены на committed Plan + immutable TargetSnapshot + durable Run/Step/Attempt.

### Run/Step read, replay и mutation paths (завершение D0)

Исходная формулировка этого ADR утверждала, что `validateRunSnapshots` вызывается из всех путей загрузки. Это было неверно: command-receipt replay возвращал сохранённый snapshot без проверки, `CreateRun`-replay проверял только manifest в read-committed tx, `ListSteps`/`ListRuns` валидировали и читали в разных snapshot, `GetAttempt` не проверял родительский Run. Исправлено:

| Путь | Гарантия сейчас | Тест |
| --- | --- | --- |
| `GetRun`, `GetStep` | REPEATABLE READ read-only; Run+Steps+Plan+Snapshot+Binding валидируются и возвращаются из одного snapshot | `TestPostgresListStepsAndListRunsValidateEveryReturnedRow` |
| `ListSteps` | один RR read-only tx; страница режется из проверенного набора Steps (не отдельным запросом); отсутствующий/чужой Run → `ErrNotFound` (раньше пустая страница) | `...ValidateEveryReturnedRow`, `...PagesFromOneValidatedSet`, `TestPostgresReadersReturnOnlyRowsOfTheValidatedSnapshot` |
| `ListRuns` | кандидаты и их валидация в одном RR tx; возвращаются проверенные объекты, а не кандидаты предыдущего чтения | те же |
| `ResolveCreateRunIdempotency` | lookup по ключу + валидация + Run/Steps receipt в одном RR tx | `TestPostgresCreateRunReplayRevalidatesCompleteAuthority` |
| `CreateRun` replay | при конфликте ключа write-tx откатывается, existing Run разрешается через RR snapshot с полной валидацией и сверкой Plan ID/digest запроса; свежесозданный Run валидируется до commit | `...RevalidatesCompleteAuthority`, `...DoesNotCrossTenantsOrChangedRequests`, `...Concurrent` |
| `GetAttempt` | RR tx: родительский Run валидируется, Step принадлежит Run, колонки Attempt сверяются со snapshot и счётчиком Step | `TestPostgresCommandReplayPathsRevalidateRollout/renew-lease-and-get-attempt` |
| `ClaimStep` replay | stored Step не источник истины: под `FOR UPDATE` Run→Steps полная валидация, receipt сверяется с текущим Step; изменившийся Step → `ErrVersionConflict`; возвращается текущий durable Step; новая reservation/claim не создаётся | `TestPostgresClaimStepReplayRevalidatesCurrentState` |
| `RenewLease` replay | как выше; возвращается текущая lease при том же worker/fencing token, иначе `ErrLeaseLost` | `...CommandReplayPathsRevalidateRollout` |
| `TransitionStep`, `RecordStepIntent`, `ReconcileInterrupted` replay | полная валидация под row locks; для rollout-bound Step/Run — точное равенство version/state/attempt/lease, иначе `ErrVersionConflict`; для обычного — тот же Step и монотонная версия | `TestPostgresCommandReplayPathsRevalidateRollout`, `TestPostgresReconcileInterruptedReplayRejectsDamagedRolloutBinding` |
| `TransitionRun`, `RequestCancel`, `UpdateOutcomeSummary` replay и fresh | полная валидация Run перед записью и при replay (раньше fresh/replay проверяли только manifest или ничего) | `TestPostgresCommandReplayPathsRevalidateRollout/transition-run-and-cancel`, `TestPostgresUpdateOutcomeSummaryReplayRejectsDamagedRolloutBinding` |
| `RecordStepIntent`, `RenewLease` fresh | добавлена полная валидация Run до записи | `TestPostgresRolloutBindingRequiredByPlanProvenance` |
| Budget `validateDurableAttemptIdentity` | вместо только manifest — полная `validateRunSnapshots` до первой reservation | `TestPostgresBudgetReservationRejectsDamagedRolloutBinding` |
| `ListWork` | возвращает только `(owner, run_id)` как подсказку планировщику, без данных Run/Step и без права на действие; любой Claim/Read идёт через проверенные пути выше | инвентарь, отдельного теста нет |

Транзакционная гарантия: публичные read-пути — `REPEATABLE READ, READ ONLY`; mutation/replay внутри caller-owned или собственного READ COMMITTED tx фиксируют состояние row locks `Run → все Steps FOR UPDATE` (канонический порядок), Plan/TargetSnapshot immutable. Replay receipt не является ни доказательством текущей авторизации, ни разрешением на `Runner.Invoke`.

Явные ограничения:

- Для обычного (manual-trigger) Run восемь полей TargetIdentity не хранятся на Step; проверяются целостность и digest TargetSnapshot и привязка Step↔Plan, а не сопоставление идентичности. Полная восьмиполевая проверка выполняется для rollout-bound Steps.
- Run, у которого binding удалён и manifest пересчитан, неотличим от обычного, если его committed Plan имеет manual trigger kind. Для Plan с иным trigger kind (все будущие autonomous Plans) отказ гарантируется (`TestPostgresRolloutBindingRequiredByPlanProvenance`).
- Записи в `committed_plans`/`target_snapshots` защищены триггерами неизменяемости; привилегированный писатель, отключающий триггеры, обнаруживается только по несоответствию digest при чтении (fail-closed), но не предотвращается (см. «Явные ограничения защит БД»).
- Синтетические Plan в тестах `internal/app` и `domainrepo` теперь коммитятся через test-only `internal/testsupport/planseed`; этот пакет не должен импортироваться продакшен-кодом.


### Organization Revision Fence inventory

### Полнота Organization Revision Fence и TRUNCATE (завершение D0)

- Домены Plan revision vector → fenced источники: target-group → `target_groups`; autonomy-policy/profile/binding → `autonomy_heads` (immutable `autonomy_revisions` следуют за head); identity → `technical_identities`; credential-binding → `identity_credential_bindings`; credential → `cluster_credentials`/`principal_credentials`; grant/delegation → `authorization_*`; Organization/Team/User/Membership/Group mapping/Cluster ownership → `organizations`, `teams`, `users`, `memberships`, `group_mappings`, `clusters`; `trigger_sources` (proposal 0035). `validatePlanRevisionVector` читает только эти таблицы и immutable `target_snapshots`/`autonomy_revisions`.
- Полнота выводится из БД, а не из списка в тесте: `TestOrganizationRevisionFenceTruncateCoversEveryRowFencedTable` требует BEFORE TRUNCATE fence trigger на каждой таблице с row-level fence trigger и запрещает «лишние» TRUNCATE-триггеры. Матрица writer-first/plan-first/fence-missing для TRUNCATE расширена на `trigger_sources`.
- `CommitPlan` берёт fence `FOR UPDATE` (строже share-side: сериализует и параллельные commit одной Organization), writers — `FOR UPDATE`; share-side `LockOrganizationRevisionFenceTx(..., RevisionFenceShare)` остаётся контрактом финальной execution boundary Lane D. Расхождение с формулировкой «Plan Commit берёт share-lock» зафиксировано; выбрано более строгое существующее поведение, контракт не менялся.
- Migration 0032: загружается штатным `Migrations()`. Её down удаляет только собственные объекты (15 триггеров `*_revision_fence_truncate`, `organization_revision_fences_no_truncate` и обе функции). Триггер `trigger_sources_revision_fence_truncate` принадлежит proposal 0035, поэтому down proposal 0035 выполняется до down 0033 и 0032; нарушение порядка PostgreSQL отвергает при `DROP FUNCTION`. Тесты: `TestMigrationOwnershipOf0032And0033AndTriggerIngressProposal`, `TestEmbeddedMigrationsAreValid`.
- **Пробел G-2 закрыт миграцией 0033** (`TRUNCATE` обходил row-level triggers неизменяемых таблиц, а у части evidence-таблиц защиты не было вовсе). Описание, перечень защит и ограничения — в разделе «Миграции 0032, 0033, 0034» ниже.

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
| Trigger Source | internal/pgstore/trigger.go | PutSource takes FOR UPDATE; processing-context validation takes FOR SHARE. Proposal 0034 adds the raw-SQL trigger. |


- Revision vector непосредственно содержит target-group, action-catalog, autonomy-policy/profile/binding, identity, credential-binding, credential, grant и delegation. Остальные Plan evaluation facts (Organization/Team/User/Membership/Group mapping/Cluster ownership) защищены общей Organization fence, которую Plan commit блокирует FOR UPDATE.
- BEFORE-trigger writers (INSERT/UPDATE/DELETE): memberships, group_mappings, helm_repositories (`kubron_fence_team_owned_row_change`); argo_tokens, principal_credentials (`kubron_fence_cluster_owned_row_change`); cluster_credentials (`kubron_fence_row_change`, BEFORE). AFTER-trigger writers (INSERT/UPDATE/DELETE): target_groups, autonomy_heads, clusters, users, teams, technical_identities, identity_credential_bindings, authorization_grants, authorization_delegations, trigger_sources (proposal 0035); Organization имеет отдельные AFTER INSERT / BEFORE DELETE lifecycle triggers.
- trigger_sources имеет revision-fence trigger в неактивном proposal `migration-proposals/0035_trigger_ingress.up.sql`; source mutation дополнительно берёт fence update в Go, а финальная ValidateProcessingContextTx держит fence share и Source/principal/inbox locks до Plan commit.
- Cascade deletes: Organization/Team/Cluster parent triggers advance fence; child triggers, которые уже не могут разрешить owner после удаления родителя, пропускают только эти cascade DELETE paths. INSERT/UPDATE с неизвестным owner fail closed.
- Maintenance/reconciliation re-encryption меняет те же cluster/Argo/principal credential rows и наследует их DB triggers. TargetSnapshot publication берёт fence FOR SHARE; сами snapshots immutable, UPDATE/DELETE запрещены. Вставка нового snapshot не меняет уже committed Plan, который адресует immutable SnapshotRef+digest.
- Critical Audit intent/outcome rows append-only и immutable; Action catalog — code/catalog version; внешнее Kubernetes RBAC/provider state не является PostgreSQL fact и требует bounded-age preflight перед dispatch.
- PostgreSQL concurrency tests используют независимые connections. Для каждого сценария матрицы (`revision_fence_coverage_*_test.go`, 38 writers: 15 INSERT, 15 DELETE, 3 cascade, 5 maintenance/raw-SQL, плюс существующая UPDATE-матрица) проверяется: (1) writer-first: реальный `CommitPlan` ждёт fence-row, удерживаемую writer (атрибуция через `pg_blocking_pids` + tuple lock на `organization_revision_fences`), после commit writer получает `ErrConflict`, plan не записан; (2) plan-first: `CommitPlan` припаркован после взятия fence (row lock на critical intent у третьего connection), writer ждёт этот fence и не может вклиниться между проверкой revision и commit, затем fence растёт; (3) fence-missing: writer падает с 23514, `CommitPlan` отказывает, fence row не пересоздаётся. Дополнительно: fence row, занятая другим tx, → `CommitPlan` по таймауту и writer по `lock_timeout` не продолжают (fail-closed); Organization cascade delete (secondary Organization, стенд — тот же `FOR UPDATE` statement, что берёт CommitPlan), Organization insert (создаёт независимую fence, вектор чужих Plan не меняет), реальный `Store.Rekey` (ждёт fence, после — Plan конфликтует; без fence — отказ).
- Не меняют Plan-vector и потому вне матрицы: INSERT организации (см. выше), `organization_revision_fences` (сама fence), TargetSnapshot INSERT (immutable, адресуется SnapshotRef+digest), Critical Audit/inbox receipts (append-only, не Plan-vector), код/каталог Action.
- **Пробел G-1 закрыт миграцией 0032.** Fence строилась на row-level triggers, а `TRUNCATE` их не вызывает, поэтому TRUNCATE fenced-таблицы убирал Plan-vector факты без движения fence. Теперь на каждой fenced-таблице стоит `BEFORE TRUNCATE ... FOR EACH STATEMENT` trigger `kubron_fence_truncate()`: он в той же транзакции увеличивает fence всех Organization (Plan, построенный до TRUNCATE, получает conflict) и при отсутствующей fence row падает с 23514. `TRUNCATE organization_revision_fences` отклоняется (иначе revisions начали бы с 1). Сериализация с Plan commit: TRUNCATE требует ACCESS EXCLUSIVE, а валидация `CommitPlan` держит ACCESS SHARE до commit, поэтому в plan-first TRUNCATE ждёт Plan commit либо на table lock, либо на fence; встречный порядок блокировок даёт deadlock, который PostgreSQL разрешает отменой одной из сторон (fail-closed). Тесты: `TestOrganizationRevisionFenceTruncateMatrix` (15 таблиц × writer-first/plan-first/fence-missing), `...TruncateInventory`, `...TruncateOfFenceTableIsRejected`. Остаточный риск вне модели угроз: привилегированный DDL владельца (`ALTER TABLE ... DISABLE TRIGGER`, `session_replication_role=replica`) отключает любые triggers, включая row-level.

### Миграции 0032–0035 и защиты неизменяемости (закрытие G-1, G-2 и D0 P1)

**Статусы.**

| Версия | Имя | Статус | Закрывает | Владеет объектами |
| --- | --- | --- | --- | --- |
| 0032 | `revision_fence_truncate` | активна | G-1 | revision-fence TRUNCATE functions/triggers |
| 0033 | `immutable_evidence_truncate` | активна | G-2 | immutable evidence append-only, durable identity guards и TRUNCATE guards |
| 0034 | `immutable_rollout_binding` | активна | D0 P1 | `kubron_durable_rollout_binding_guard()` и triggers `durable_runs_rollout_binding_immutable`, `durable_steps_rollout_binding_immutable` |
| 0035 | `trigger_ingress` | proposal, не загружается | — | Trigger Ingress schema/triggers; использует функции 0032/0033 |

**Фактический loader.** `pgstore.Migrations()` встраивает `migrations/*.sql`; `migrate.Load` требует непрерывную последовательность с 0001. Активны 0001..0034. Trigger Ingress `migration-proposals/0035_trigger_ingress.*.sql` остаётся неактивным; `migrationProposalsFS` используется тестами.

**G-1 (закрыт 0032).** Revision Fence строилась на row-level triggers, которые `TRUNCATE` не вызывает. Теперь на каждой fenced-таблице есть `BEFORE TRUNCATE ... FOR EACH STATEMENT` fence (описание — в разделе о полноте Organization Revision Fence выше). Тесты: `TestOrganizationRevisionFenceTruncateMatrix`, `...TruncateInventory`, `...TruncateOfFenceTableIsRejected`, `...TruncateCoversEveryRowFencedTable`.

**G-2 (закрыт 0033).** Immutable/durable evidence защищалась только row-level `BEFORE UPDATE/DELETE`, который `TRUNCATE` не вызывает, а часть таблиц не имела защиты вообще. Полный перечень защит после 0033 (SQLSTATE `23514` везде):

| Защита | Таблицы | Происхождение |
| --- | --- | --- |
| `BEFORE TRUNCATE` (`kubron_forbid_truncate_evidence`), 14 таблиц; срабатывает и при `TRUNCATE ... CASCADE` с родителя, поэтому `TRUNCATE organizations/teams/target_groups/autonomy_heads CASCADE` тоже отклоняется | `committed_plans`, `plan_approval_events`, `plan_approval_idempotency`, `plan_idempotency`, `target_snapshots`, `critical_intents`, `critical_outcomes`, `autonomy_revisions`, `audit_events`, `durable_runs`, `durable_steps`, `durable_attempts`, `durable_attempt_reservations`, `durable_run_commands` | 0033 |
| Append-only: `UPDATE` и `DELETE` отклоняются (`kubron_forbid_evidence_mutation`) | `autonomy_revisions`, `plan_idempotency`, `plan_approval_idempotency`, `durable_run_commands` | 0033 (раньше защиты не было) |
| Durable guard (`kubron_durable_guard`): identity-колонки заморожены; client `DELETE` отклоняется, строка исчезает только через referential CASCADE (`pg_trigger_depth() > 1`); CAS-writers изменяемых колонок (state, version, lease, snapshot) работают | `durable_runs`, `durable_steps`, `durable_attempts`, `durable_attempt_reservations` (у `recorded` reservation дополнительно заморожены `status` и `attempt_id`) | 0033 |
| Immutable `UPDATE/DELETE` | `critical_intents`, `critical_outcomes`, `committed_plans`, `plan_approval_events`, `target_snapshots` | существующие row-triggers 0019, 0020, 0021, 0023 |
| Revision Fence `BEFORE TRUNCATE` | 15 fenced-таблиц и `organization_revision_fences` | 0032 |
| `BEFORE TRUNCATE` для `trigger_sources` и `trigger_inbox` | Trigger Ingress proposal | 0035, только после его активации |

`audit_events` получает от 0033 только защиту от `TRUNCATE`; row-level защиты `UPDATE/DELETE` этой миграцией не вводятся. Остальные таблицы схемы (кэши, сессии, настройки, rate counters и т. п.) явно классифицированы в тесте как не требующие TRUNCATE-защиты; новая таблица без защиты и без классификации роняет `TestImmutableEvidenceTruncateInventoryFromCatalog`.

**Rollback-порядок: proposal 0035 → active 0034 → 0033 → 0032.** Down proposal 0035 удаляет собственные Trigger Ingress triggers/tables; down 0034 удаляет только два immutable Rollout Binding triggers и свою функцию; down 0033 и 0032 удаляют только свои объекты. Нарушение порядка PostgreSQL отвергает при `DROP FUNCTION` (есть зависимые триггеры), а down выполняется атомарно, поэтому частичного состояния не остаётся. После down 0033 14 таблиц снова доступны для `TRUNCATE`, а `autonomy_revisions`, `plan_idempotency`, `plan_approval_idempotency`, `durable_*` теряют row-guards; повторный up восстанавливает защиту полностью. Тесты: `TestMigrationOwnershipOf0032And0033AndTriggerIngressProposal`, `TestMigration0033DownThenUpRestoresProtection`, `TestMigration0034DownThenUpRestoresRolloutBindingProtection`.

**Тесты G-2.** `TestImmutableEvidenceTruncateIsRejectedOnEveryEvidenceTable` (TRUNCATE, `CASCADE`, `RESTART IDENTITY CASCADE`, родительские таблицы; строки сохраняются), `TestImmutableEvidenceRowGuards` (append-only, freeze identity, CAS-writers не сломаны, cascade-only DELETE), `TestImmutableEvidenceTruncateInventoryFromCatalog` (инвентарь из каталога PostgreSQL). Тесты, которые эмулируют привилегированного writer'а (forged receipt в `TestPostgresClaimStepReplayRevalidatesCurrentState`, подмена `durable_steps`, `autonomy_revisions`, `durable_attempts`), отключают триггеры через `withUserTriggersDisabled`.

**D0 P1 immutable Rollout Binding (0034).** `BEFORE UPDATE OF snapshot` на `durable_runs` сравнивает JSONB `rollout_scope` и `rollout_revision`; на `durable_steps` — весь `rollout_binding`. Никакой UPDATE snapshot не запрещён целиком: PostgreSQL отклоняет только изменение этих provenance subdocuments (включая удаление/подмену), позволяя state/CAS/lease/fencing/cancellation/Attempt/reconciliation/outcome transitions. `TestPostgresDurableRolloutBindingIsImmutableAgainstDirectSQL` проверяет Run scope-only, revision-only, удаление, Step изменение/удаление, согласованную замену всех Steps, другую существующую revision, попытку manifest reseal и fail-closed read при сохранённом creation marker после контролируемого повреждения. `TestPostgresDurableRolloutBindingGuardAllowsStateMachineUpdates` подтверждает Run/Step state, lease/fencing и cancellation. Up/down покрывается `TestMigration0034DownThenUpRestoresRolloutBindingProtection`. Тестовые fixture corruption helpers явно отключают user triggers; production/raw SQL callers не имеют такого обхода без DBA-level privileges.

**Явные ограничения защит БД.**

- Owner таблиц (и суперпользователь) может выполнить `ALTER TABLE ... DISABLE TRIGGER` или `session_replication_role = replica`; это отключает любые triggers, включая fence и evidence-guards. Модель угроз этого не покрывает; такое вмешательство обнаруживается при чтении по digest/snapshot-проверкам (fail-closed), но не предотвращается.
- Cascade-удаление `durable_*` при удалении team сохранено намеренно: guard разрешает DELETE, пришедший из referential action, и отклоняет только client DELETE.
- UPDATE колонки `snapshot` в `durable_*` разрешён для CAS-writers; migration 0034 дополнительно замораживает только Run `rollout_scope`/`rollout_revision` и Step `rollout_binding`. Остальные snapshot поля по-прежнему проверяются при чтении: manifest digest, committed Plan, immutable TargetSnapshot и полный Rollout Binding (`validateRunSnapshots`).
- Таблицы Lane C (`autonomy_kill_switches`, `autonomy_rollouts`, `autonomy_rollout_step_outcomes`, `autonomy_rollout_stop_state` и др.) остаются в неактивном proposal `proposals/lane_c_autonomy_controls.proposal.*` и под G-2 не попадают; то же относится к proposal ledger Lane B. TRUNCATE-защита этих таблиц должна быть рассмотрена при их активации (Lane E).

## Последствия

- Lane D обязан использовать rollout-aware Step transition/reconciliation APIs для каждого Run, созданного из rollout-bound Plan, и `ReserveInTransactionAtDatabaseTime` для budget reservation.
- Lane D обязан вызвать `ReadDatabaseTimeTx` после advisory locks, revision fence, budget locks и Run/Step/Attempt locks, затем выполнить последнюю TimeWindow/StopCriteria проверку непосредственно перед fenced CAS/evidence write.
- Trigger-to-Plan orchestration пока не существует в текущем runtime; Lane D должен вызвать `ValidateProcessingContext` непосредственно перед Plan creation.
- Перед принятием ADR обязательны PostgreSQL integration tests на независимых connections, concurrency/deadlock tests и полная CI validation.


## Актуальный статус реализации (2026-12-26)

**Статус: Implemented.** Проверка актуального `refactor` после PR #437 подтвердила:

- Миграции `0032–0042` активны в непрерывной embedded migration chain; `0035_trigger_ingress`, `0036_budget_ledger`, `0037_autonomy_controls` и `0042_local_permission_grants` больше не являются неактивными proposals.
- `TriggerBackend.ValidateProcessingContextTx` повторно проверяет Source, mapping, principals, Critical Audit, receipt snapshot и lease в транзакции Plan commit. `validateAutonomousRunReceiptTx` в транзакции Run creation повторно вычисляет `trigger.ReceiptDigest` из authoritative PostgreSQL receipt.
- `RunRepository.CreateRun` валидирует committed Plan/Target/receipt/processor facts и резервирует Run-level Budget в той же транзакции, что Run и Steps.
- `CommitDispatchBoundary` выполняет controls guard, Organization fence, committed Plan validation, Budget consume, Run→Steps→Attempt locks, финальную DB-time проверку, Step/Attempt CAS и durable evidence в одной транзакции.
- Lock/concurrency regression coverage включает конкурентный одинаковый dispatch (ровно один Fresh), revision writer serialization, rollout outcome writer serialization, Kill Switch race и fail-closed lock timeout.
- PR #437 добавил положительный PostgreSQL путь LocalPermissionGrant от Receipt через Plan/Run до `CommitDispatchBoundary`. Полный CI PR #437, PostgreSQL 16 migration suite, Go race, frontend, HA и web/PostgreSQL E2E завершились успешно.

ADR-0074 фиксирует именно межслойные transaction contracts. Он не утверждает, что production Kubernetes mutation включена: `production.Production()` намеренно возвращает пустой Action allowlist. Положительный integration test подтверждает `AuthorizesRunner` на boundary, но не реальный вызов production Runner или Kubernetes API mutation. Это отдельный activation/acceptance gate, а не незакрытая реализация D0.

Подробная сверка прежних Lane D gaps приведена в `docs/reviews/phase-6/lane-d-integration.md` §9 (актуальное дополнение).
