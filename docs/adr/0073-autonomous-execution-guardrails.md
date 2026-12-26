# ADR-0073: Ограничители Autonomous Execution — бюджеты, время, Kill Switch и rollout

- Статус: Implemented (2026-12-26; durable Budget/Time Window/Kill Switch/Rollout infrastructure; first Web production Action `kubernetes.deployment.scale@1` enabled under the explicit canary exception below)
- Принятие: 2026-12-14; архитектор утвердил guardrails Phase 6 в рамках PR #388. Конкретные migration/runtime choices остаются за соответствующими implementation lanes и не могут ослаблять гарантии ADR.
- Дата: 2026-12-14
- Область: Phase 6 — Policy-based Autonomy
- Связано: ADR-0038, ADR-0042, ADR-0045, ADR-0046, ADR-0047, ADR-0050, ADR-0052, ADR-0056, ADR-0057, ADR-0062, ADR-0068, ADR-0072

## Контекст

ADR-0042 и ADR-0056 уже определяют декларативные Policy/Profile constraints и детерминированную restrictive evaluation. ADR-0046/0047 определяют durable Run/Step lifecycle, leases, fencing, Critical Audit, verification и reconciliation. Phase 6 не должна создавать параллельный execution engine или считать policy decision достаточным для side effect.

Для ограниченного Autonomous execution нужны enforcement-механизмы, которые действуют в Web HA, переживают рестарт worker и остаются проверяемыми непосредственно перед каждым side effect.

## Решение

### 1. Независимые gates

Autonomous dispatch разрешён только при одновременном выполнении всех условий:

1. Валидный trigger и source provenance по ADR-0072.
2. Новый committed immutable Plan с точным digest и полным revision vector.
3. Явное per-Action Autonomous decision для точных Action ID/version и target; отсутствие Policy или неизвестный факт означает Observe/deny.
4. Действующие Kubron Grants/Delegations, tenant ownership, Execution Identity и Kubernetes RBAC.
5. Action version включён в отдельный reviewed production execution allowlist и имеет low-risk classification либо является единственным явно одобренным medium-risk исключением `kubernetes.deployment.scale@1` по решению ниже; в обоих случаях обязательны bounded target contract, preconditions, verification и recovery contract.
6. Все approval requirements выполнены; Autonomous не отменяет обязательные approvals.
7. Бюджет атомарно зарезервирован, временное окно открыто, Kill Switch не активирован.
8. Перед dispatch SecurityGate повторно подтверждает все security-critical facts, revisions, target UID, lease/fencing и ограничения.
9. Critical Audit intent успешно и однозначно зафиксирован до side effect.

Ни один gate не заменяет другой. Неизвестный результат любого обязательного gate означает запрет dispatch.

### 2. Durable budget ledger

1. Budget enforcement должен быть durable и tenant-scoped; память отдельного worker не является источником истины.
2. Поддерживаемые измерения Phase 6:
   - число Run за окно;
   - число Action dispatch/attempts за окно;
   - число одновременно активных Runs;
   - число уникальных затрагиваемых targets/objects;
   - максимальный blast radius для конкретной Action и scope;
   - частота запусков и минимальный интервал между ними.
3. Каждый лимит имеет owner scope, измерение, значение, окно/период, timezone при календарных окнах, revision и provenance. Неизвестный или неподдерживаемый тип лимита не игнорируется: он блокирует Autonomous.
4. Резервирование выполняется атомарно до dispatch и связано с Organization/owner scope, Plan ID+digest, Run ID, Step ID, Attempt ID и точной Action version.
5. Повторная обработка той же команды/Attempt не списывает резерв повторно. Для разных Attempts применяются правила конкретного budget dimension.
6. Concurrent limit резервируется до постановки Run в исполняемое состояние и освобождается только после durable settlement в терминальное состояние, допустимое правилами budget.
7. Run/action/target counters фиксируются durable и не уменьшаются при retry или replay, если соответствующая метрика считает попытки/запуски.
8. Неизвестный внешний outcome не возвращает бюджет автоматически. Резерв/учёт остаётся удержанным до reconciliation по ADR-0047.
9. Ошибка, timeout или неоднозначный результат budget storage — отказ до dispatch. Нельзя продолжать на последнем известном лимите.
10. Организационные/кластерные/Action ограничения объединяются наиболее строгим образом; нижний scope может только уменьшить доступный бюджет.

Конкретная модель календарных окон, reset и retention ledger должна быть определена implementation design до миграций. Она не может допускать сброс счётчика, который обходит более строгий родительский лимит.

### 3. Временные окна

1. Временное ограничение задаётся явной IANA time zone и декларативным набором разрешённых локальных интервалов/дней.
2. Хранимые timestamps и факты исполнения — UTC instants; timezone используется только для вычисления календарных окон.
3. DST gap/fold обрабатывается детерминированно по зафиксированной версии правила: несуществующее локальное время не расширяет окно; повторяющийся локальный интервал трактуется консервативно как разрешённый только если обе интерпретации попадают в разрешённое окно. Реализация должна иметь тесты переходов DST.
4. Временное окно проверяется при обработке trigger, при Plan Commit/Run creation и непосредственно перед каждым side effect.
5. Если часы/источник времени, timezone database, timezone identifier или вычисление окна недоступны/неоднозначны, dispatch запрещён.
6. Проверка при создании Plan не заменяет проверку перед side effect. Длительный Run не получает бессрочное разрешение из-за того, что стартовал в разрешённом окне.

### 4. Kill Switch

1. Kill Switch — отдельный deny-only control. Он никогда не создаёт разрешение и не может ослабить Policy, Grant, Approval, RBAC или Action allowlist.
2. Обязательные scope: global, Organization, Cluster и exact Action ID+version. Несколько активных scope объединяются логическим OR: любой активный switch запрещает dispatch.
3. Изменение switch — versioned, auditable state transition с actor, timestamp, reason code и monotonic revision. Не допускается тихое удаление истории.
4. Перед каждым side effect SecurityGate читает актуальное authoritative состояние/ревизию switch. Проверка только при Plan creation, Run creation или Claim недостаточна.
5. Kill Switch storage outage, stale revision, конфликт или невозможность доказать актуальность означают deny.
6. Требуется определить и протестировать race semantics между включением Kill Switch и началом side effect. Enforcement должен иметь чёткую линейную точку принятия решения в рамках существующей fencing/dispatch boundary. Нельзя обещать остановку side effect, который уже прошёл эту точку и отправлен внешнему API.
7. Kill Switch не отменяет уже отправленный запрос и не превращает неизвестный outcome в отменённый. После срабатывания применяется обычная reconciliation/Unknown модель ADR-0047.

### 5. Staged rollout

1. **Observe-only:** Policy evaluator считает и сохраняет потенциальное решение/причины; Autonomous dispatch выключен. Метрики и audit не содержат секретов.
2. **Canary:** Autonomous разрешён только для явно перечисленных exact Targets и выбранных low-risk Action versions; единственное первоначальное исключение — явно одобренный `kubernetes.deployment.scale@1` с неизменной medium-risk classification, точным Deployment UID, минимальными budgets, короткими окнами и включённым Kill Switch.
3. **Controlled expansion:** расширение выполняется отдельной ревизией Policy/Profile и явным обновлением target allowlist/бюджетов. Каждый этап имеет измеримые критерии остановки и rollback только конфигурации, не автоматическую компенсацию Kubernetes side effects.
4. Первая версия не использует случайное процентное распределение targets. Canary targets перечисляются явно и разрешаются в immutable target identities.
5. Ни один этап rollout не меняет Action production allowlist автоматически. Action-specific gate остаётся отдельным обязательным решением.

### 6. Восстановление и аудит

1. Budget reservation, Kill Switch decision, trigger provenance и rollout revision должны быть доступны в безопасном audit trail и ссылках Plan/Run; секреты и сырые payloads не сохраняются.
2. Critical Audit intent остаётся обязательным до side effect. Неоднозначный audit result означает Unknown/blocked согласно ADR-0038/0047, а не dispatch.
3. После падения worker восстановление использует текущие lease/fencing, Plan и SecurityGate проверки. Нельзя доверять сохранённому положительному решению до повторной проверки.
4. Budget reservation не освобождается при неизвестном результате; Kill Switch может заблокировать дальнейшие Steps, но не переписывает результат уже dispatch-нутого Step.
5. Никакой общий retry, автоматическая компенсация или rollback не вводится. Retry/reconciliation остаются Action-specific по ADR-0047.

### 7. Web/Desktop boundary

В первой версии Phase 6 enforcement и Autonomous Run принадлежат серверному Web Runtime. Desktop не является budget authority, Kill Switch authority или execution worker для server-owned Autonomous Runs. Desktop-local execution остаётся вне Phase 6 первой версии; Desktop UI может управлять/наблюдать только через защищённые серверные API.

## Отклонённые альтернативы

- In-memory budgets или per-worker counters.
- Возврат бюджета при timeout/Unknown.
- Проверка Kill Switch только при создании Plan.
- Kill Switch, который разрешает обход иных security gates.
- Случайный процентный rollout без exact target list.
- Автоматическое включение Actions после завершения фазы.
- Отдельный автономный execution engine, обходящий ADR-0046/0047.

## Последствия

- Потребуется согласованный durable contract для budget reservation и settlement, включая atomicity с Run/Step lifecycle и Web HA.
- Потребуется authoritative versioned Kill Switch store и явная dispatch linearization boundary.
- Потребуются deterministic time-window tests, включая DST gap/fold.
- Конкретные SQL migrations, file persistence, indexes и retention не определяются этим ADR; их можно проектировать только после принятия semantic contract и выбора consistency boundary.
- Любая production Action требует собственного risk/verification/recovery review; Phase 6 не включает Actions автоматически.


### Phase 6 first production canary decision — 2026-12-26

The project owner explicitly approves `kubernetes.deployment.scale@1` as the first Web production Autonomous canary and authorizes its inclusion in the immutable production allowlist. This is a narrow exception to the low-risk-only default in §1.5 and §5.2; it does **not** reclassify the Action: the catalog risk remains Medium (score 40).

The exception is limited to the existing typed contract: exactly one namespace-scoped Deployment identified by the committed immutable Target Snapshot and UID; integer replica bounds 1–10; absolute delta at most 3; mandatory exact Plan approval with proposer/approver separation; exact technical Grant/Delegation and independent Kubernetes RBAC; Plan-bound execution identity and credential binding; fresh preflight; independent fresh-read verification; Critical Audit before dispatch; durable attempt budget, time window, Kill Switch and rollout/StopCriteria evidence; and no blind retry after an ambiguous outcome.

The HPA check retains the point-in-time semantics documented in ADR-0043: this Action does not promise persistent replica count, rollout completion or Pod readiness, and it never disables or modifies an HPA. The canary is Web-only. Autonomous dispatch remains denied unless the complete trigger, receipt, provenance, policy, budget, controls, RBAC and atomic dispatch evidence is present and fresh. No other Medium- or High-risk Action is approved by this exception.
 

## Desktop backend parity decision — 2026-12-26

ADR-0081 requires the full §1–§5 guardrail contract to apply to Desktop-local Autonomous execution as well as Web. The current PostgreSQL controls and budget implementations remain authoritative for Web. Desktop must implement the same domain interfaces over its existing File Revision Coordinator and durable File graph, including Kill Switch, rollout/StopCriteria, Time Window, all Budget dimensions, attempt consume/settlement and atomic dispatch ordering. The existing File Budget adapter is not production-ready merely because it persists reservations; it must be proven against the complete dispatch contract. Until the File controls and atomic boundary are implemented and tested, Desktop Autonomous dispatch remains denied. This addendum does not permit an in-memory fallback or a second ledger.
