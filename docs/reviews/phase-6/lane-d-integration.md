# Phase 6 Lane D — Plan/Run/SecurityGate integration (статус и контракты)

Документ фиксирует то, что реально реализовано в ветке `refactor` для Lane D, точные изменения
публичных интерфейсов, последовательность транзакции dispatch boundary с картой доказательств и
state machine replay/ambiguous outcome. Нереализованное перечислено отдельно в разделе «Не закрыто».
Ничего здесь не заявляет exactly-once внешнего выполнения: гарантия — at-least-once доставка
триггера, durable idempotency и fail-closed dispatch recovery.

## 1. Публичные изменения интерфейсов и совместимость

| Область | Изменение | Совместимость |
|---|---|---|
| `internal/plan` | `Payload.Autonomous *AutonomousProvenance` (`json:"autonomous,omitempty"`), `TriggerKindAutonomous`, `AutonomousProvenanceVersion = 1` | Поле отсутствует в canonical encoding любого не-Autonomous Plan; legacy digest закреплён golden-тестом `TestLegacyPlanDigestIsByteForByteUnchanged` (значение вычислено до изменения структуры). Kind `autonomous` ⇔ блок присутствует. |
| `internal/run` | `AtomicDispatchBoundaryRepository`, `DispatchBoundaryCommand/Result/Evidence`, `ErrDispatchDenied` | Новый порт; существующие порты не менялись. |
| `internal/run` | `AutonomousRunService`, `AutonomousRunCommand`, `AutonomousProcessingVerifier`, `AutonomousRunBinding`; `CreateRunRequest.Autonomous` | Ручной `CreateRun` по-прежнему отклоняет `autonomous`; `CreateRunRequest.Validate` связывает пути: autonomous Plan валиден только вместе с binding и наоборот. |
| `internal/run` | `buildRunManifest` — общая фабрика Run/Step | Поведение ручного `CreateRun` не изменилось (тесты зелёные). |
| `internal/pgstore` | `DispatchBoundaryRepository`, `Store.DispatchBoundaryRepository(cfg)`, `PlanRepository.ValidateForExecutionTx` | `TransitionStep` делегирует общему helper `applyLockedStepTransitionTx` и по-прежнему отклоняет dispatch rollout-bound Step. |
| `internal/pgstore` | `ValidateForExecution[Tx]` не выполняет проверку local-user initiator для Autonomous Plan | Для остальных Plan поведение прежнее. Без этого каждый Autonomous Plan отклонялся бы (Initiator — processor, не пользователь). |
| `internal/run/engine` | `Dependencies.Atomic`, `Dependencies.Trust` (задаются только вместе), `AtomicDispatcher`, `DispatchTrustResolver` | Без пары Engine ведёт себя как в Phase 5. Autonomous Plan без пары блокируется до boundary. |
| `internal/run/engine/domainrepo` | `Config.Boundary`, `Repository.CommitDispatch` | Опционально. |
| `securitygate` | `Config.Autonomous`, `Config.MaxEvidenceAge`, `AutonomousEvidenceSource` | Plan другого trigger kind не обращается к source. Autonomous Plan без source блокируется. |
| `internal/run` | `DispatchBoundaryCommand.Validate` связывает каждый `BudgetKey` с точными tenant, Run owner, Plan ID+digest, Run, Step, Attempt, Action и digest полного восьмиполевого Target; нарушение — `ErrDispatchDenied` до любого обращения к БД | Ранее ключ чужого Attempt/Action/Target/Plan мог быть списан boundary. Теперь отклоняется. |
| `internal/plan` | `AutonomousService`, `AutonomousFactsResolver`, `AutonomousCommitRepository`, `TrustedPlanFacts.Autonomous`; `Service.commitDraft` — единая реализация Commit для интерактивного и Autonomous путей | Интерактивный `CommitDraft` не изменил поведения; `TrustedPlanFacts.apply` теперь всегда перезаписывает `Payload.Autonomous` (клиент не может передать Autonomous-блок). |
| `internal/pgstore` | `PlanRepository.CommitAutonomousPlan`; `CommitPlan` отклоняет Autonomous Plan (`ErrInvalid`) | Единственный путь сохранения Autonomous Plan проверяет processing context в той же транзакции. |
| `internal/pgstore` | `BudgetRepositories.ReserveAtDatabaseTime/SettleAtDatabaseTime/RunReservationKeys` | Обёртки над существующим Lane B reserve/settle на часах PostgreSQL; новых таблиц и миграций нет. Сравнение `IntentAt` Attempt в `validateDurableAttemptIdentity` выполняется с точностью до микросекунды (точность PostgreSQL). |
| `internal/run/engine` | `BudgetLifecycle`, `AttemptBudgetRequest/Settlement`, `ErrBudgetExhausted`, `Dependencies.Budget` | Опционально. Autonomous Plan без `Budget` блокируется до boundary. |
| `internal/run/engine/domainrepo` | `AttemptBudget` (адаптер к Lane B), `AttemptChargeResolver`, `Config.RunTerminal`; `AdvanceRun` освобождает Run-level ёмкость у terminal Run и выводит Run из `unknown` через аудируемый recovery-переход | Опционально; без `RunTerminal` поведение прежнее. |

Production Action allowlist не менялся и остаётся пустым.

## 2. Последовательность `CommitDispatchBoundary` (одна транзакция)

```
BEGIN (lock_timeout, statement_timeout ограничены)
 1  GuardDispatchTx                 Global→Org→Cluster→Action→Rollout advisory locks; Kill Switch, Rollout, StopCriteria latch, DispatchAuditTrust
 2  Organization fence FOR SHARE    LockOrganizationRevisionFenceTx(RevisionFenceShare) + чтение revision
 3  committed Plan + digest         ValidateForExecutionTx: revision vector, (initiator access для интерактивных), TargetSnapshot
 4  Budget consume                  ConsumeAttemptInTransaction (ровно один fresh consume; replay внутри fresh boundary = deny)
 5  Run → Steps → Attempt FOR UPDATE  authoritative перечитывание: scope, Plan ID/digest, state, cancel, version, action/cluster,
                                      Attempt identity/number/worker/fencing, lease owner/token/revision, intent audit event, target binding
 6  clock_timestamp()               только после всех decision-locks
 7  Time Window                     legacy UTC-окна и IANA rule sets (Lane B EvaluateTimeWindow); Autonomous без decision — deny
 8  Step CAS + Attempt boundary     applyLockedStepTransitionTx (lease по DB clock, cancel, CAS, rollout outcome)
 9  receipt + evidence              durable_run_commands(kind=dispatch_boundary), evidence без секретов
COMMIT → Fresh. Ошибка/потеря ответа на COMMIT → ErrOutcomeUnknown (никогда Fresh).
```

Карта доказательств (`internal/pgstore/run_dispatch_boundary*_test.go`, реальный PostgreSQL 16, независимые соединения):

| Свойство | Тест |
|---|---|
| fresh, затем replay/readback не разрешают Runner; конфликт ключа | `TestDispatchBoundaryFreshCommitThenReplayNeverAuthorizesRunner` |
| 6 параллельных одинаковых команд → ровно один Fresh | `TestDispatchBoundaryConcurrentIdenticalCommandsYieldExactlyOneFresh` |
| rollback и отсутствие receipt при: Kill Switch, stale ControlsProof, чужой digest/UID/версия Action, fencing, версия Step, intent audit, cancel | `TestDispatchBoundaryDeniesAndRollsBackEverything` |
| policy/revision writer vs dispatch (ожидание, затем stale deny) | `TestDispatchBoundaryWaitsForRevisionWriterThenDeniesStaleFact` |
| lock timeout fail-closed, ничего не застряло, повтор успешен | `TestDispatchBoundaryLockTimeoutFailsClosedAndLeavesNoState` |
| Rollout outcome writer сериализуется с dispatch; StopCriteria | `TestDispatchBoundarySerializesWithRolloutOutcomeWriter`, `TestDispatchBoundaryDeniedByTrippedStopCriteria` |
| Kill Switch vs dispatch, согласованность обоих порядков | `TestDispatchBoundaryKillSwitchRaceIsConsistent` |
| Budget: consume в той же tx, откат при позднем отказе, consumed ≠ fresh | `TestDispatchBoundaryConsumesBudgetInTheSameTransaction`, `...LaterFailureRollsBackBudgetConsume`, `...AlreadyConsumedReservationIsDeniedNotReplayed` |
| Time Window на конечном DB-instant, fail-closed | `TestBoundaryTimeWindowEvaluatedAtTheFinalInstant`, `TestBoundaryTimeWindowFailsClosedOnMissingFacts` |
| Rollout-bound dispatch через generic `TransitionStep` по-прежнему отклоняется | `TestDispatchBoundaryLegacyTransitionStillRefusesRolloutBoundDispatch` |

## 3. Replay / ambiguous outcome state machine

| Ситуация | Результат репозитория | Engine | Runner |
|---|---|---|---|
| Boundary закоммичена этим вызовом | `Fresh` | продолжает | вызывается один раз |
| Тот же command key уже закоммичен (повтор, потерянный ответ) | `Replay` (readback по ключу) | Step удерживается как Unknown | не вызывается |
| Тот же ключ, другое содержимое | `ErrIdempotencyConflict` | блок/ошибка | не вызывается |
| Определённый отказ (контроль, stale fact, lease, cancel, timeout блокировки) | `ErrDispatchDenied` / `ErrRunNotDispatchable` / `ErrVersionConflict` / `ErrLeaseLost`, tx откатана | `ErrBlocked` → Step blocked (undispatched) / `ErrCancelled` / `ErrFenced`/`ErrConflict` | не вызывается |
| Исход COMMIT не установлен | `ErrOutcomeUnknown` после readback по тому же ключу | если Step в Executing — Unknown; иначе `ErrUnknown` без повторного ключа | не вызывается |
| Crash после commit до Invoke | Step в Executing с dispatch marker | существующий recovery/reconciliation (ADR-0047) | не вызывается вслепую |

Engine-уровень: `internal/run/engine/engine_atomic_test.go`, маппинг ошибок: `domainrepo/atomic_dispatch_test.go`.

## 4. Покрытие revision fence

Boundary берёт тот же Organization fence `FOR SHARE`, что и `CommitPlan`, поэтому все источники
Plan revision vector, защищённые матрицей D0 (`revision_fence_coverage_*_test.go`, ADR-0074), защищены и здесь
по построению. На уровне boundary независимо проверен источник «Policy head» (writer-first с ожиданием и stale deny).
Отдельные boundary-тесты для каждого остального источника не добавлены.

## 5. Autonomous Plan: Draft → Commit

`AutonomousService.CreateAutonomousPlan` (`internal/plan/autonomous_service.go`) — тонкая надстройка над существующим
Draft/Commit: тот же Draft-репозиторий, нормализация каталога, `Payload.Validate`, digest/canonicalization, approval binding,
revision vector, expiry, idempotency и Critical Audit (`Service.commitDraft`).

- Факты — только из серверного `AutonomousFactsResolver` (владелец реализации — Lane A/E); вход резолвера — проверенный
  `trigger.ProcessingContext` и principal процессора из composition. Сервис дополнительно сверяет, что факты дословно повторяют
  контекст (Source, SourceRevision, MappingDigest, receipt, fencing epoch, trigger, tenant, processor, initiator).
- Один trigger — один Plan: Draft ID и idempotency key выводятся из tenant-scoped receipt ID. Повторная доставка возвращает
  исходный Plan без повторного резолва фактов; устаревший Draft обновляется через CAS `UpdateDraft`.
- `PlanRepository.CommitAutonomousPlan` в одной транзакции с вставкой Plan под Organization fence вызывает
  `TriggerBackend.ValidateProcessingContextTx` и `bindPlanToProcessing`. Общий `CommitPlan` Autonomous Plan не принимает.
- Lane C advisory locks при создании Plan не берутся: Kill Switch/Rollout/StopCriteria/Time Window обеспечиваются на dispatch boundary
  (создание Plan не является dispatch). Порядок блокировок `fence → source` совпадает с `PutSource`.

Тесты (`autonomous_plan_commit_test.go`, PostgreSQL): fresh, replay (без повторного резолва, один Plan), idempotency conflict,
generic-commit отказ, stale SourceRevision/MappingDigest, stale fencing epoch (lease takeover), 9 вариантов фактов, не
повторяющих контекст (source revision, mapping, receipt, epoch, trigger, processor, initiator, tenant, source org),
чужой tenant и чужой Target.

## 6. Budget lifecycle в Engine

Engine зависит от порта `BudgetLifecycle`; ledger остаётся Lane B. Порядок: `ReserveAttempt` (после durable Attempt, до boundary) →
boundary потребляет только возвращённые ключи → settlement.

| Событие | Действие | Состояние Budget |
|---|---|---|
| Резервирование отказано / исчерпано / ключ чужого Attempt | Step blocked до boundary | Release (`PreDispatchBlocked`) без списания |
| Определённый отказ boundary (`ErrBlocked`, `ErrCancelled`) | Step blocked/cancelled | Release без списания |
| `ErrFenced` / `ErrConflict` | потеря lease | не трогается (остаётся Reserved, повтор по тому же Attempt) |
| Fresh boundary | Runner вызывается | Action-attempt = Consumed (в той же tx) |
| Ambiguous outcome / Replay / потерянный ack | Step Unknown | Consumed остаётся; Run-level held → `HeldUnknown`; ничего не освобождается |
| Verified outcome (успех или определённый отказ) | finalize | Consumed не возвращается |
| Reliable reconciliation | `ReconciledDispatched` | `HeldUnknown → Consumed` |
| Run стал terminal (`AdvanceRun`) | `RunTerminal` | Run-level ёмкость → Released |

Различие consumed / settled / HeldUnknown сохранено; освобождение Run-level ёмкости возможно только у terminal Run (а он terminal
лишь когда нет Unknown Step). Повторные settlement/reconciliation идемпотентны (проверено на уровне количества transitions).
Для Action-attempt измерения Unknown остаётся Consumed (контракт Lane B); `HeldUnknown` применяется к удерживаемым измерениям.

## 7. TargetGroup и SecurityGate evidence

Новый механизм не добавлялся. Перед Autonomous dispatch `Gate.Revalidate` вызывает `Facts.ValidateExecutionFacts`
(Web: `PlanRepository.ValidateForExecution`). `target_group_execution_test.go` фиксирует deny при: смене revision группы,
деактивации, потере видимости группы owner'ом, удалении/подмене snapshot (UID, имя, кластер, owner, group revision),
подмене привязки target в Plan, чужом tenant/Team. Snapshot неизменяем на уровне БД (триггер) — тоже закреплено тестом.
Владельцы внешних resolver'ов: Lane A (Target/Source), Lane E (composition); Action-specific preconditions — Action catalog
(существующие тесты `securitygate/autonomous_test.go`).

## 8. Сквозной crash-recovery тест

`run_budget_e2e_test.go` (реальные Engine, `domainrepo`, `RunRepository`, `DispatchBoundaryRepository`, Budget ledger, Critical Audit;
подменены только Action adapter, SecurityGate-решение и resolver'ы Lane A/E):
commit boundary → `runtime.Goexit` до `Runner.Invoke` (0 вызовов) → 8 параллельных replay с независимого соединения (ни один Fresh) →
живой lease не перехватывается → ambiguous reconciliation: Step Unknown, слот `held_unknown`, Run не terminal →
reliable reconciliation: Step Succeeded, Run Succeeded, attempt Consumed, слот Released, Critical Audit outcome `succeeded`,
повторные `AdvanceRun` не меняют ledger. Второй тест: определённый отказ до dispatch → attempt Released, 0 списаний.

Тест нашёл три дефекта существующего кода, исправленных минимально: (1) `IntentAt` Attempt сравнивался с колонкой PostgreSQL
с точностью до наносекунд (Attempt настоящего Engine никогда не получал reservation); (2) Run-level ёмкость нельзя освободить из Engine —
Run становится terminal в `AdvanceRun`; (3) Run не выходил из `unknown` после разрешения Step — добавлен предусмотренный доменом
аудируемый recovery-переход `unknown → verifying` (только при определённых исходах всех Step).

## 9. Не закрыто (честный остаток)

1. **Реальные реализации** `AutonomousFactsResolver`, `AttemptChargeResolver`, `AutonomousProcessingVerifier`, `AutonomousEvidenceSource`,
   `DispatchTrustResolver` принадлежат Lane A/E; здесь только порты, проверки привязки и fail-closed поведение. Production Action
   allowlist по-прежнему пуст.
2. **Run-level reservation при создании Run** (concurrent-runs и т.п.) создаёт composition (Lane E) в транзакции создания Run; Engine
   лишь освобождает/удерживает уже существующие. В e2e слот создаётся тестом.
3. **e2e использует Assisted-фикстуру Plan** (seed `pgPlanFixture`) c rollout-binding: Autonomous controls boundary (Kill Switch, Rollout,
   StopCriteria, Time Window) покрыты существующими `TestDispatchBoundary*` и не дублируются. Связка Autonomous Plan → Run через PostgreSQL
   (`AutonomousRunService → CreateRun`) отдельным интеграционным тестом не покрыта.
4. **Миграции:** активные 0032–0034 не менялись; proposals (Budget ledger, controls, `0035_trigger_ingress`) не активировались и не
   перенумеровывались — тесты применяют их как и раньше. Интеграция миграций — Lane E.
5. **Deadlock-регрессии** помимо lock timeout отдельно не исследовались; порядок блокировок следует D0.
6. **Известная нестабильность (существует на base):** `TestContractCancelDispatchRaceIsLinear/postgres` иногда падает с
   `seed audit intent: critical record conflict` (воспроизведено на `f54487c` без изменений этой ветки, 1 из 6 запусков).
7. **CI evidence:** локально (Go 1.27.5, PostgreSQL 16) пройдены `go test` всех пакетов (кроме корневого Wails-пакета и `frontend`, которым нужны
   GTK/webkit и сборка фронтенда), все 289 тестов `pgstore` с `KUBRON_REQUIRE_POSTGRES=1`, `-race` для затронутых пакетов и подмножества `pgstore`.
   Полный `-race ./...` и CI-job'ы репозитория не запускались.
