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

## 5. Не закрыто (честный остаток)

1. **Commit-путь Autonomous Plan через PostgreSQL** (Draft→Commit с trusted facts и `ValidateProcessingContextTx` под Lane A/C locks) не реализован. Поэтому нет PostgreSQL-интеграционного теста `AutonomousRunService → pgstore.CreateRun`; есть юнит-тесты сервиса и валидации на уровне репозиторного контракта.
2. **Budget в пути Engine:** Engine не создаёт Action-attempt reservation до boundary и не делает settlement/HeldUnknown после результата. Boundary потребляет уже существующий reservation; `Dispatch Trust Resolver` должен его предоставить (реализует server composition, Lane E).
3. **Реальные реализации** `AutonomousProcessingVerifier`, `AutonomousEvidenceSource`, `DispatchTrustResolver` принадлежат composition/Lane A/E; в Lane D есть только порты и fail-closed проверки.
4. **Crash-recovery сквозной тест** (kill между boundary и Invoke на реальной БД через Engine) не написан; логика покрыта раздельно (boundary — PostgreSQL, Engine — фейки).
5. **Deadlock-регрессии** помимо lock timeout отдельно не исследовались; порядок блокировок следует D0.
6. **CI evidence для exact candidate SHA** не собрано: тесты запускались локально (Go 1.27.5, PostgreSQL 16); полный прогон `./...` и `-race` не выполнялся.
