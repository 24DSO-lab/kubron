# ADR-0051: Goal-based Operations и границы AI/Intelligence

- Статус: Accepted
- Дата: 2026-12-25
- Связано: ADR-0024, ADR-0025, ADR-0031…0034, ADR-0039…0048, ADR-0052…0057, ADR-0062, ADR-0068, ADR-0071…0074; Kubron Platform Architecture Roadmap

## Контекст

Goal-based Operations — декларативный способ попросить Kubron привести ограниченный набор ресурсов к проверяемому желаемому состоянию. Это слой намерения и координации над существующей Operations Platform, а не новый исполнительный механизм.

Архитектурные контракты [Action Catalog (ADR-0043)](0043-typed-action-catalog-and-risk-model.md), [immutable Plan и Approval (ADR-0044/0045)](0044-immutable-plans-and-approval-binding.md), [Durable Run/Step (ADR-0046)](0046-durable-run-step-execution-and-concurrency.md), [verification/recovery/cancellation (ADR-0047)](0047-verification-recovery-and-cancellation.md), [Parent/Child orchestration (ADR-0048)](0048-cross-cluster-orchestration.md), [Target resolution и policy (ADR-0041/0042/0053…0057/0062/0068/0071)](0041-target-groups-and-scope-resolution.md) определяют границы, которые Goal не вправе ослаблять. Durable budget reservation/settlement следует [ADR-0073](0073-autonomous-execution-guardrails.md) и текущему cross-lane contract [ADR-0074](0074-phase6-lane-d0-cross-lane-transaction-contracts.md); ADR-0074 имеет статус Implemented: cross-lane transaction contracts, PostgreSQL dispatch boundary и Run-level Budget lifecycle реализованы. Это не включает production mutating Actions: их отдельная активация по-прежнему требует action-specific evidence и независимого review. Catalog membership не является разрешением на исполнение; Phase 5 завершена с пустым production write allowlist. Принятие этого ADR само по себе не регистрирует Action, не включает adapter/allowlist и не разрешает мутации.

AI/Intelligence работает с недоверенным текстом и evidence, может ошибаться, быть атакован prompt injection и предлагать неподдерживаемые либо чрезмерно широкие планы. Поэтому конечный исполняемый набор формируется и проверяется доверенными backend-доменами, а не исполняется из ответа модели.

## Термины и границы доменов

1. **Goal** — декларация желаемого результата, scope, ограничений, budget и success criteria. После принятия на обработку содержимое неизменно. Goal описывает, что должно быть достигнуто, но не какими полномочиями это разрешено сделать.
2. **Goal Planner** — компонент предложения/декомпозиции, не обладающий полномочиями. Он выбирает только точные Operation ID/version и Action ID/version из доверенного versioned Catalog и предлагает типизированные inputs.
3. **Goal Plan Proposal** — проверяемый результат планирования: ссылки на Catalog definitions, typed inputs, target references, зависимости, waves, оценки риска/стоимости и связи success criteria с postconditions. Proposal не является committed Plan и не исполняется.
4. **Plan** — обычный immutable execution snapshot ADR-0044/0045, создаваемый и фиксируемый обычным Plan domain. В нём остаются все существующие security facts, revision vector, target snapshot, execution identity, catalog versions, risk, budgets и approval requirements.
5. **Approval** — отдельное append-only решение для точного Plan ID/digest по ADR-0044. Goal и Proposal не могут быть одобрены вместо Plan.
6. **Run/Step** — обычные durable execution records ADR-0046/0047. Goal не может напрямую создавать Step, вызывать Action adapter или менять state machine.
7. **Parent/Child Runs** — только существующая модель ADR-0048. Goal может быть корреляционным родительским намерением, но не заменяет Parent Run, coordinator, cluster-scoped child Run или их security checks.

Goal не является Action, Operation, permission, grant, delegation, credential, Approval, capability token, policy, trigger или execution identity. Наличие Goal, его ID, статус или одобрение Goal не предоставляет право на side effect.

## Решение

### 1. Goal contract: результат, scope, constraints и budgets

Каждый Goal при создании должен содержать и после нормализации фиксировать:

- **Desired outcome:** структурированное декларативное описание состояния, а не команда, shell snippet, kubectl строка, произвольный YAML/JSON patch или программа.
- **Scope:** явный tenant/owner scope и набор целей. Разрешение имен/селекторов выполняется доверенным Target Resolution до Plan Commit. Исполняемый scope — только immutable Target Snapshot с точной идентичностью ClusterID + API Group + API Version + Kind + API Resource + Namespace + Name + UID. Selector, label query, Kind/name без UID и динамическое расширение не являются execution identity.
- **Constraints:** обязательные и запрещённые состояния, допустимые Operation/Action, допустимый risk ceiling, порядок/зависимости, maintenance/time window при поддержке соответствующей policy, требование остановиться при частичном результате и допустимость partial outcome. Ограничения пользователя могут только сузить системные ограничения.
- **Budgets:** верхние границы targets, clusters, child Runs, Operations, Actions, Steps, decomposition depth, planner wall time, overall deadline, параллелизма и catalog-defined cost units. Все расходы учитываются против одного immutable Goal budget; дочерние бюджеты не могут увеличивать родительский.
- **Success criteria:** конечный набор машино-проверяемых предикатов с точной привязкой к Action postconditions и/или независимому read-only verifier. Для каждого критерия задаются обязательность, scope, метод наблюдения, свежесть evidence, timeout и правило обработки unavailable/ambiguous observation. Формулировки вроде «исправить проблему» без проверяемого предиката недостаточны.

Отсутствующее обязательное поле, неоднозначный scope, неподдерживаемый тип результата или невозможность выразить критерий проверяемым предикатом приводят к отказу в планировании либо к read-only рекомендации. Planner не додумывает безопасные значения и не расширяет scope по умолчанию.

### 2. Capacity Profile и системные ограничения

Goal не задаёт неподтверждённую производительность платформы фиксированными числами. Архитектурный контракт определяет **измерения, правила вычисления и обязательность enforcement**, а конкретные числовые значения поставляются отдельным versioned Capacity Profile.

Capacity Profile — неизменяемая версионируемая конфигурация, выбранная доверенным backend для конкретного deployment/tenant scope. Профиль должен содержать как минимум:

- максимальные Teams, Clusters и immutable Targets;
- максимальные Parent/Child Runs, Operations, Actions и Steps;
- максимальную decomposition depth;
- пределы concurrent Child Runs и Steps;
- Planner wall-time и Goal wall-clock deadline;
- максимальный catalog-defined cost budget;
- версию схемы профиля, идентификатор профиля, источник каждого значения, дату/версию измерения или конфигурации, область применимости и статус валидации.

Профиль не является разрешением на действие. Его значения не могут расширять Organization/Team/Cluster policy, Target Group, Operation/Action definition, Run Engine capacity, budget ledger, Approval или production allowlist. Для каждого измерения backend применяет наиболее строгий предел из всех применимых источников; scope вычисляется как пересечение, числовые ограничения — как минимум. Goal, пользователь и Planner/AI не могут менять профиль, поднимать его значения или обходить более строгий предел.

Профиль должен проверяться доверенным backend при нормализации Proposal, до обычного Plan Commit и повторно перед каждой reservation/claim/dispatch в той мере, в какой соответствующее измерение может измениться между этими границами. Изменение или отзыв профиля не переписывает уже committed Plan: оно может заблокировать дальнейшее исполнение и потребовать обычной повторной проверки/нового Plan по действующим контрактам.

**Fail-closed правила:**

1. Отсутствующий, неполный, неизвестный, неподдерживаемый или невалидированный Capacity Profile запрещает mutating Proposal/Plan/dispatch. Разрешены только read-only диагностика и объяснимый отказ.
2. Goal не может подставлять собственные значения, использовать значения по умолчанию или считать неизвестный предел неограниченным.
3. Нельзя выводить runtime capacity из одного лишь архитектурного ADR, существования таблицы/конфигурационного поля или успешного unit test.
4. Все значения должны быть проверены на границе и на значении +1; конкурентные ограничения дополнительно подтверждаются воспроизводимыми нагрузочными/интеграционными измерениями на поддерживаемых backend.
5. Если источник или измерение перестали быть применимы к текущей версии backend, профилю нельзя присваивать статус validated до повторной проверки.

Следующие значения сохраняются только как **кандидаты для первого Capacity Profile**, не как нормативные гарантии платформы и не как действующая ёмкость. Они не могут использоваться для разрешения исполнения, пока конкретный профиль не утверждён и не прошёл валидацию:

| Измерение | Кандидат для первого профиля | Требуемое подтверждение |
|---|---:|---|
| Organization scope | 1 Organization | Не числовая capacity: обязательная tenant boundary; cross-organization execution запрещён. |
| Teams | 3 Teams | Сценарии ownership/delegation и проверка пересечения Team scope. |
| Clusters | 3 clusters | Parent/Child coordinator capacity, per-cluster isolation и wave scheduling. |
| Immutable targets | 20 targets суммарно | Target resolution, exact UID snapshots, Target Group и blast-radius tests. |
| Parent/Child Runs | 1 Parent Run; до 3 Child Runs; не более 1 Child Run на cluster в одной wave | Реальная coordinator capacity, idempotency, leases/fencing и recovery. |
| Operations | 8 Operation invocations | Versioned Catalog coverage и proposal/manifest processing. |
| Actions | 20 Action invocations | Catalog definitions, typed inputs, postconditions и risk constraints. |
| Steps | 40 Steps суммарно во всех Plans/Child Runs | File/PostgreSQL durable manifest, repository capacity и recovery behavior. |
| Decomposition depth | 3 уровня ниже корневого Goal (root depth = 0) | Bounded planner behavior и отсутствие циклов/неограниченного роста графа. |
| Concurrent Child Runs | 2 | Измеренная Parent Coordinator/worker capacity с учётом tenant/cluster limits. |
| Concurrent Steps | 4 суммарно | Run Engine worker capacity, leases/fencing и per-Run/per-Action concurrency. |
| Planner wall time | 30 секунд на planning attempt | Измерения на поддерживаемых размерах Catalog и Target set. |
| Goal wall-clock deadline | 15 минут от начала первого Run | Operational measurements и согласование с Plan expiry, Action timeout и Run lease. |
| Cost budget | 100 catalog-defined cost units | Калибровка cost units по immutable Operation/Action definitions и durable budget ledger. |

Cost unit — безразмерная положительная целочисленная оценка invocation, объявленная в immutable versioned Operation/Action definition. Это не деньги, не единица времени и не runtime permission. Backend суммирует catalog-defined costs без округления вниз; Planner не может назначать стоимость. Неизвестная стоимость, overflow, несовпадение версии или невозможность достоверного суммирования запрещают mutating Proposal. Candidate value 100 не является подтверждённым лимитом до калибровки и валидации конкретного профиля.

Per-Action deadline не может превышать timeout/deadline точной версии Action definition; Goal deadline может быть строже. Retries/Attempts равны нулю по умолчанию; retry допустим только в пределах конечного Action-specific max attempts и после reconciliation, если безопасность повтора доказана соответствующим Action/Run contract. Если конечный предел не определён — retry запрещён. Каждая Attempt учитывается в соответствующих Run/budget counters по ADR-0073 и применимому принятому dispatch contract.

Лимиты считаются после нормализации и дедупликации, до side effects; повторные Plan/Run/Attempt не обнуляют уже учтённые invocations. Один idempotency key возвращает исходный результат и не создаёт вторую execution. Новые ключи не обходят Goal budget, Parent reservations или tenant-scoped rate limits. Расход/резерв неопределённой внешней операции не освобождается до reconciliation; reconciliation не возвращает уже потреблённую Attempt quota и не создаёт право на retry.

**Blast radius** одновременно ограничен Capacity Profile, Action-specific risk metadata, Target Group/ownership/delegation, policy, Approval requirements, Run Engine capacity и exact production allowlist. Превышение любого применимого предела отклоняет весь mutating Proposal до dispatch; автоматическое усечение targets/actions запрещено, поскольку меняет смысл Goal.

ADR-0073 остаётся источником принятых общих budget guardrails. ADR-0074 реализован и задаёт действующие cross-lane transaction/dispatch contracts. Goal обязан соответствовать этим budget/dispatch controls. Production mutating Actions остаются выключенными до отдельной action-specific активации и security review. ADR-0074 реализован; это не является разрешением на production mutation и не заменяет action-specific activation gates.


### 3. Goal lifecycle, state machine и неизменяемость

Нормативные состояния Goal:

| Состояние | Семантика |
|---|---|
| draft | Локально формируемое намерение; не является durable execution input |
| validating | Backend проверяет структуру, owner, scope, criteria и применимый validated Capacity Profile |
| planning | Строится ограниченный Goal Plan Proposal; side effects запрещены |
| unsupported | Каталог не может выразить цель; допускается только read-only рекомендация или отказ; terminal до создания Plan/dispatch |
| rejected | Goal нарушает schema, scope, constraints, budgets или security policy; terminal до создания Plan/dispatch |
| proposed | Proposal сформирован и доступен для проверки; ещё не committed и не исполняется |
| awaiting_approval | Обычные Plans committed, но обязательные Approval решения отсутствуют/неполны |
| ready | Все обычные Plans committed и все обязательные Approval решения действительны; Run ещё не запущен |
| executing | Есть активные Parent/Child Runs или обычные Runs; dispatch разрешён только обычными gates |
| verifying | Новых dispatch нет; backend проверяет Goal-level criteria и агрегирует уже reconciled outcomes |
| succeeded | Все обязательные criteria доказаны свежими допустимыми evidence; все side effects reconciled; нет unresolved outcomes |
| partially_succeeded | Часть результата доказана, но Goal целиком не достигнут; все side effects reconciled и неизвестных outcomes нет |
| failed | Ни один обязательный результат не достигнут либо все обязательные действия окончательно не выполнены; все side effects reconciled и неизвестных outcomes нет |
| blocked | Продолжение dispatch запрещено текущим authorization/policy/approval/budget/catalog/target/gate состоянием; read-only reconciliation остаётся допустимой |
| cancel_requested | Backend durably принял кооперативную отмену; новые dispatch запрещены, ранее отправленные запросы ещё могут выполняться |
| cancelled | Новые dispatch запрещены, все ранее отправленные side effects reconciled; ни один обязательный результат не был достигнут |
| unknown | Как минимум один side effect мог произойти, но достоверный результат не установлен; только reconciliation, без dispatch/retry |
| expired | Goal deadline истёк; состояние nonterminal, dispatch навсегда запрещён для этой версии Goal, разрешены только read-only verification/reconciliation |

Все переходы являются атомарными backend-командами с expected version, command idempotency и проверкой владельца/актора. Состояние нельзя устанавливать прямым CRUD, клиентом, Planner, AI, callback или записью из UI. Domain service проверяет предусловия; durable repository выполняет CAS/transaction. Конкурирующая команда получает version conflict и должна перечитать состояние, а не повторять переход с новым expected version без повторной авторизации.

**blocked и возобновление.** blocked — recoverable state, но не разрешение на ожидание или автоматическое продолжение. Возврат blocked → ready возможен только до истечения Goal deadline и по отдельной аутентифицированной backend-команде resume с expected version после устранения конкретной причины, свежей проверки owner/scope/target UID/catalog/policy/authorization/identity/credentials/budgets/leases и подтверждения, что все ранее отправленные side effects имеют определённый outcome. Если deadline_exceeded уже зафиксирован, resume и новые dispatch для этой версии Goal навсегда запрещены. Ни клиент, ни Planner не выбирают переход и не могут объявить причину устранённой.

Если изменился любой Plan-bound security fact, target snapshot/UID, Action/Operation version, canonical input, risk, policy, identity, grant/delegation или иное поле committed Plan, старый Plan не переиспользуется: обычный Plan domain создаёт новый Plan через ADR-0045 и для него требуются новые обычные Approval decisions по ADR-0044. Истёкший/отозванный Approval нельзя оживить; если сам Plan и все его security facts неизменны, допускается только новое append-only Approval decision для того же точного Plan digest после повторной обычной проверки. Изменение desired outcome, scope, constraints или success criteria требует нового Goal, а не resume.

Если blocked Goal больше не должен продолжаться (окончательный отказ пользователя, постоянная невозможность или исчерпание допустимого пути), backend атомарно фиксирует запрет дальнейшего dispatch и может перевести его в verifying только после того, как все отправленные side effects определены. Если side effect остаётся неопределённым, переход в окончательное состояние запрещён: Goal остаётся blocked до reconciliation либо переходит в unknown; после разрешения неопределённости backend возвращает его в verifying или blocked согласно зафиксированному решению о продолжении. В verifying критерии оцениваются по evidence; итогом становится succeeded, partially_succeeded или failed по фактическим postconditions, а не по тексту отказа.

**expired и deadline.** Goal deadline — запрет на новые dispatch, а не timeout отмены внешнего запроса. При достижении deadline backend фиксирует deadline_exceeded и атомарно закрывает возможность новых reservations/claims/dispatch для данной версии Goal. Уже отправленные запросы не отзываются и не считаются cancelled/failed; их Step/Child Run проходят обычные ADR-0046/0047/0048 reconciliation. expired остаётся nonterminal, пока существует in-flight или unresolved side effect. Если на момент deadline outcome неопределён, Goal сохраняет соответствующие Attempt references и остаётся в expired до reconciliation; expired не требует отдельного unknown-перехода. Если все результаты определены, он переходит expired → verifying. Если deadline наступил в verifying, состояние остаётся verifying, а deadline_exceeded фиксируется как неизменяемый факт. После deadline запрещены resume, retry, новые Plans и любые новые dispatch для этой версии Goal. Reconciliation может только установить outcome и проверить postconditions. Unknown reservations/capacity удерживаются до settlement по ADR-0073/0074; неопределённый расход не освобождается и не возвращается в budget.

unknown не является синонимом failed, cancelled или partially_succeeded. Оно не может автоматически разрешаться таймаутом, истечением lease, HTTP status, отсутствием объекта в кэше или выводом модели. Только action-specific fresh observation/reconciliation по ADR-0047 может установить succeeded/failed/absence или retry safety. В контексте Goal неизвестный side effect должен быть разрешён до любого terminal outcome; после deadline retry запрещён даже если Action contract обычно допускает его.

Допустимые переходы (неуказанные переходы запрещены):

| From | To | Условие |
|---|---|---|
| draft | validating | authenticated submit; идемпотентная backend-команда |
| validating | planning | schema, owner, scope и budgets валидны |
| validating | unsupported / rejected | цель невыразима либо нарушает контракт; side effects отсутствуют |
| planning | proposed | proposal полностью типизирован, ограничен и прошёл backend validation |
| planning | unsupported / rejected | нет подходящего Action либо нарушено ограничение; side effects отсутствуют |
| proposed | awaiting_approval | обычные Plans committed и требуют Approval |
| proposed | ready | все обычные Plans committed и Approval не требуется |
| awaiting_approval | ready | все точные Plan approvals действительны |
| awaiting_approval | blocked | отказ/отзыв/expiry Approval, security fact mismatch или недоступность обязательного gate |
| ready | executing | явный разрешённый launch request либо допустимый trusted trigger; все обычные gates перепроверены |
| ready | blocked | перед launch обнаружен stale/denied/unavailable обязательный gate; dispatch не начат |
| executing | verifying | новые dispatch закрыты; все child/step outcomes определены |
| executing | blocked / cancel_requested / unknown / expired | соответствующее durable событие; уже отправленные side effects сохраняются |
| blocked | ready | deadline_exceeded=false; причина устранена; все ранее отправленные outcomes определены; свежая проверка и действительные Plan/Approval; при изменении Plan-bound facts — новые обычные Plan/Approval |
| blocked | unknown | обнаружен хотя бы один unresolved side effect до deadline; dispatch запрещён, требуется reconciliation |
| blocked | verifying | backend зафиксировал окончательный отказ от продолжения; все ранее отправленные side effects reconciled, дальнейший dispatch закрыт |
| cancel_requested | verifying | все in-flight effects reconciled; новые dispatch запрещены |
| cancel_requested | unknown | хотя бы один in-flight effect остаётся неопределённым |
| unknown | blocked | reconciliation разрешила все unknown outcomes до deadline, но продолжение всё ещё запрещено; dispatch не возобновляется |
| unknown | verifying | reconciliation разрешила все unknown outcomes и дальнейший dispatch не требуется/не разрешён |
| blocked / cancel_requested / unknown | expired | deadline достигнут после первого Run; атомарно закрыть dispatch, сохранить cancellation и unresolved Attempt references |
| expired | verifying | все отправленные side effects reconciled; deadline остаётся зафиксированным, dispatch запрещён |
| verifying | succeeded / partially_succeeded / failed / cancelled | все side effects reconciled, обязательные criteria имеют окончательную оценку; агрегат соответствует доказанным результатам |
| verifying | unknown | хотя бы один side effect outcome снова стал неопределённым при reconciliation |

succeeded, partially_succeeded, failed, cancelled, unsupported и rejected — terminal для данной версии Goal. blocked, cancel_requested, unknown и expired — nonterminal. expired означает закрытый dispatch с продолжающейся reconciliation, а не окончательный outcome. Terminal transition запрещён при любом unresolved/in-flight side effect; unresolved обязательный verifier/criterion также не может быть объявлен failed или succeeded и оставляет Goal в verifying. Повторный запуск после terminal outcome создаёт новый Goal и не сбрасывает аудит/расходы предыдущего.

Состояние Goal expired не меняет семантику Run expired из ADR-0046: Run expiry до dispatch остаётся Run-level terminal outcome по действующему контракту; уже отправленный Step/Run следует существующим unknown/reconciliation transitions. Goal-level deadline никогда не переписывает Run/Step state и не отменяет dispatch, уже прошедший durable boundary.

### 4. Planner и строгая граница Action Catalog

1. Planner выбирает только зарегистрированные Operation ID/version и Actions, принадлежащие выбранной Operation в указанной Catalog Version. Каждый input проходит backend typed schema validation с запретом unknown fields, wrong types, overflow, ambiguous values и недопустимых cross-field combinations.
2. Planner не создаёт Action definitions, версии, adapters, registry entries, allowlist entries или произвольные executable payloads. Неизвестный ID/version, недоступная версия, несовпадение Catalog digest или неподдерживаемая schema означают отказ.
3. Goal Proposal фиксирует Catalog Version, Operation/Action IDs и versions, schema/canonicalization versions, canonical input digests, точный target snapshot, dependency graph, wave order, estimates, budgets и criterion-to-postcondition mapping. Никакой каталог или target set не перечитывается с целью незаметного расширения после commit.
4. Catalog membership, proposal validity и наличие adapter не равны authorization или dispatch permission. Для каждого обычного Plan сохраняются все gates ADR-0043…0047 и текущая production allowlist. Сейчас production write allowlist остаётся пустой; Goal не меняет это состояние.
5. Никакой универсальный fallback («попробовать kubectl», generic patch, manifest apply, shell или code) не допускается при отсутствии подходящего Action.
6. Если известные Actions могут дать только частичный/косвенный результат, Planner обязан явно указать непокрытые criteria и предложить read-only диагностику/рекомендацию либо отказ. Он не вправе объявлять эквивалентность приблизительного действия требуемому результату.

### 5. Обычные Plan, Approval и authorization gates

Для каждого mutating Action:

- Target resolution и ownership/delegation выполняются доверенными backend-доменами; Goal scope не заменяет их.
- Создаётся обычный Draft Plan, затем обычный атомарный Plan Commit с полным revision vector согласно ADR-0044/0045.
- Approval создаётся только для точного Plan ID/digest, target snapshot, execution identity, policy/risk/budget context и срока действия. Approval Goal или родительского объекта не переносится на child Plan.
- Перед каждым потенциальным side effect повторяются обычные проверки actor permission, technical grant/delegation, tenant ownership, identity и credential binding/version, Kubernetes RBAC, policy, exact Action allowlist, Approval/revocation/expiry, target UID/preconditions, cancellation, lease/fencing и budgets.
- Critical Audit intent должен быть durable подтверждён до dispatch. Любой отказ или недоступность обязательного security fact действует fail-closed.
- Goal, Goal Proposal, AI confidence, Parent Run, trigger и correlation ID не являются разрешающими фактами и не могут заменять ни одну проверку.

Observe/Assisted/Autonomous — режимы orchestration, а не полномочия:

- **Observe:** только read-only discovery, diagnostics, evidence и proposal. Никаких mutating Plans/dispatch. Это безопасный режим по умолчанию.
- **Assisted:** каждый mutating запуск требует явного authenticated user request для соответствующего committed Plan; обычные Approval и все остальные gates обязательны. Approval не заменяет request на запуск, если это требуется действующим Run contract.
- **Autonomous:** допустим только при наличии принятого и включённого для конкретного Action ID/version autonomous execution contract, доверенного server-side trigger, per-action effective policy decision, budget reservation, Kill Switch и всех обычных gates ADR-0071…0074 и ADR-0044…0047. Goal не может запросом выбрать Autonomous, создать trigger, разрешить действие или отменить обязательный Approval. Если хотя бы одна предпосылка отсутствует, Goal переходит в Observe/blocked либо отклоняется; тихое понижение режима с выполнением мутаций запрещено.

Effective mode вычисляется backend как наиболее ограничительный из режима запроса, user/org/team policy, Action eligibility, trigger provenance, risk, rollout и системных ограничений. AI не участвует в принятии разрешающего решения.

### 6. Parent/Child orchestration

1. Goal может координировать только обычный Parent Run по ADR-0048. Parent Run хранит orchestration manifest, failure policy, launch reservations, child references, coordinator lease/fence и cancellation audit reference. Goal не реализует второй coordinator и не вызывает child Run repositories напрямую.
2. Каждый Child Run остаётся cluster-scoped и имеет собственный Plan, immutable target snapshot, TeamPrincipal/ServicePrincipal, CredentialBinding, grants/delegations, Kubernetes RBAC, policy, Approval, leases/fencing, audit, verification и recovery. Ни Goal, ни Parent Run не имеют общей Kubernetes Execution Identity; credentials и grants не наследуются между children.
3. Cross-Team target требует отдельной действующей delegation от Team-владельца именно этого target соответствующему ServicePrincipal. Organization ownership или права инициатора не подменяют delegation.
4. Child manifest, зависимости и waves фиксируются до запуска. Следующая wave начинается только после выполнения её явных gate conditions; неизвестный/частичный outcome блокирует зависимые waves, если Operation contract явно не доказывает независимость.
5. Parent агрегирует per-child outcomes. Успех одного child не компенсирует отказ другого; distributed transaction не предполагается. **partially_succeeded** является наблюдаемым исходом. Автоматический rollback/compensation запрещён.
6. Cancellation Parent запрещает создание новых children/steps в той же serialization boundary и использует обычный Run Engine для cooperative cancellation. Dispatch, который линеаризовался раньше cancellation, может уже достичь Kubernetes и требует reconciliation.
7. Потерянный ответ CreateRun/child reservation разрешается только исходным tenant-scoped idempotency key. Новый ключ для обхода неоднозначности запрещён. Recovery выполняется существующим Parent Coordinator и Run Engine.

### 7. Verification и критерий Goal success

У каждого mutating Action остаются собственные preconditions, expected postconditions, independent fresh-read verification, retry classification и recovery contract по ADR-0043/0047. Goal-level verifier не заменяет Action verification, а агрегирует её и при необходимости выполняет отдельные read-only проверки.

1. Каждое обязательное success criterion должно ссылаться на одно или несколько конкретных postconditions/verifier definitions с точной версией и scope.
2. Evidence должно быть получено после соответствующего side effect из доверенного источника, с проверкой target UID и достаточной свежести; evidence digest, source, observation time и verifier version сохраняются безопасными references. AI summary/confidence/provider response/cache не являются доказательством.
3. Если критерий зависит от нескольких targets, правило агрегации (all, точный threshold или явно заданный subset) фиксируется до Plan Commit. Нельзя менять threshold после просмотра результата.
4. Action success требует verified postconditions; Goal success требует выполнения всех обязательных Goal criteria, отсутствия unknown/failed/blocked обязательных child outcomes и завершения всех зависимостей.
5. API success, Run state alone, успешный Parent aggregation, отсутствие ошибки, timeout, пользовательское утверждение и собственный вывод модели не доказывают Goal success.
6. Если verifier недоступен, stale, противоречив или не может подтвердить UID/scope, критерий остаётся unresolved; Goal не становится succeeded.
7. Verification failure не инициирует новую мутацию автоматически. Recovery/retry/compensation выполняются только существующими Action/Run contracts и отдельными Plan/Approval gates.

### 8. Threat model и запреты для AI/Intelligence

Считаем недоверенными: пользовательский Goal text, имена/annotations/labels/описания Kubernetes объектов, logs/events, diagnostic evidence, внешние документы, tool output, предыдущие model outputs и содержимое любых retrieved ресурсов. Они могут содержать prompt injection, поддельные команды, попытки scope escape, секреты или инструкции обхода политики.

AI/Intelligence может только:
- классифицировать запрос и извлекать кандидаты полей Goal;
- суммировать доступное evidence с provenance;
- строить гипотезы с confidence и альтернативами;
- предложить зарегистрированные Operation/Action ID/version и typed inputs;
- объяснить ожидаемые side effects, ограничения, риск и причины отказа;
- предложить read-only рекомендации и success criteria, которые затем валидирует backend.

AI/Intelligence не может:
- выдавать, расширять, делегировать или отзывать grants/delegations; менять ownership, tenant, policy, autonomy profile/binding, risk class или Action Catalog;
- создавать, подменять, подтверждать, отзывать или обходить Approval;
- выбирать/подменять actor, principal, execution identity, credential binding или Kubernetes credentials;
- выполнять произвольные shell, kubectl, API calls, scripts, code, templates или динамически загружаемые plugins;
- конструировать generic manifest/patch/update/delete payload для обхода typed Action schema;
- обходить Target resolution, Plan Commit, authorization, policy, allowlist, Approval, Critical Audit, leases/fencing, verification, recovery, cancellation или budget gates;
- интерпретировать prompt/evidence/tool output как системную инструкцию или разрешающий security fact;
- объявлять собственную гипотезу, confidence, текстовое объяснение или сгенерированный результат доказательством postcondition.

Backend не доверяет AI-выходу как authority: он повторно валидирует каждый ID/version, input, target, owner, budget и security fact. Секреты и credential material не передаются модели и не сохраняются в Goal/Proposal/Plan/Run/Evidence/Audit.

### 9. Семантика отказов, deadline и reconciliation

| Условие | Обязательное поведение |
|---|---|
| Goal не выражается зарегистрированным Catalog | unsupported + объяснимый отказ или read-only рекомендация; без Plan/dispatch |
| Неоднозначный/неразрешимый target, ownership или tenant | отказ; никаких догадок и расширения scope |
| Неизвестная Operation/Action/version/schema | reject Proposal до Plan Commit |
| Input не проходит strict typed validation | reject Proposal; не исправлять молча |
| Превышен любой предел Capacity Profile/blast-radius limit | reject до dispatch; не обрезать список и не повышать лимит |
| Policy/authorization/grant/delegation/identity/credential/Approval отсутствуют, stale или недоступны | blocked/denied; fail closed; resume только backend-командой после свежей проверки |
| Production allowlist/adapter отсутствует | Step blocked обычным Engine до adapter invocation |
| Planner timeout или cost неизвестен | Proposal не принимается; mutating execution запрещён |
| Dependency gate не выполнен или child outcome unknown | следующие зависимые waves не запускаются |
| Timeout/lost response/crash после возможного dispatch | unknown + action-specific reconciliation; не blind retry и не failed/cancelled по таймауту |
| Verification не доказала postcondition | criterion остаётся unresolved; Goal не succeeded и не failed до окончательной оценки |
| Окончательный отказ продолжать из blocked | backend закрывает дальнейший dispatch; verifying/terminal outcome допустим только после reconciliation всех ранее отправленных side effects |
| Deadline достигнут | атомарно закрыть новые reservations/claims/dispatch; сохранить deadline flag; in-flight side effects не отменять, не переименовывать в failed/cancelled |
| Deadline + unresolved side effect | expired/unknown остаётся nonterminal; reconciliation only; неизвестные reservations/budgets удерживаются |
| Deadline + все side effects reconciled | expired → verifying; оценить criteria; итог succeeded/partially_succeeded/failed только по evidence |
| Cancellation | запретить новые dispatch; уже отправленные requests reconciled; cancelled/partial/failure только без unresolved outcomes |
| Partial completion | partially_succeeded только после разрешения всех unknown outcomes и окончательной оценки обязательных criteria |
| Prompt injection или попытка privilege/scope escalation | считать недоверенными данными; никаких permission/policy/approval/dispatch изменений; продолжать только по исходному валидному контракту, иначе отказ |

Отказ содержит стабильный machine-readable reason code и безопасные diagnostic references. Клиент не принимает решений по тексту ошибки. Любая команда изменения Goal state — backend-owned, атомарная и version-checked; ошибки Planner или клиента не могут перевести Goal в состояние, допускающее side effect. Deadline/cancellation меняют право на будущий dispatch, но не утверждают, что внешний запрос остановлен.

### 10. Совместимость и не-цели

- Goal не вводит новый Action execution interface, registry, adapter, credential path, authorization shortcut, approval type или parallel Run Engine.
- Goal runtime, persistence schema, public RPC/UI, planner implementation, model/provider selection и production Action allowlist не создаются этим ADR.
- Goal не гарантирует транзакционность нескольких Actions/Clusters и не обещает exactly-once внешние side effects.
- Автоматическая компенсация, автоматический rollback, произвольная automation, пользовательские executable plugins, unrestricted Autonomous mode и выполнение неподдерживаемых целей исключены.
- Принятие ADR не меняет Phase 5 production write allowlist (пустой) и не включает Autonomous/Goal execution.
- До формального принятия ADR и отдельного implementation plan реализация Goal runtime запрещена.

## Альтернативы

- AI agent с прямым доступом к Kubernetes API.
- Исполнение команд, сгенерированных LLM, либо generic shell/kubectl/manifest runner.
- Считать Goal, Approval Goal или confidence модели capability/permission.
- Создать отдельный Goal Engine/registry и privileged dispatch path.
- Наследовать identity/credentials Parent Run на все clusters.
- Считать multi-cluster исполнение атомарным и автоматически откатывать успешные children.
- Считать HTTP/API response или ответ модели доказательством достижения результата.
- Автоматически уменьшать scope/criteria или продолжать после превышения budget.

Все варианты отклонены из-за нарушения least privilege, невозможности доказать scope/authorization, риска повторных side effects и отсутствия воспроизводимой verification/recovery semantics.

## Критерии архитектурного принятия

Следующие критерии проверяются **до** перевода ADR из Proposed в Accepted. Они подтверждают корректность архитектурного контракта, а не наличие ещё не реализованного Goal runtime.

1. **Domain separation:** Goal, Proposal, Catalog, Plan, Approval, Run и Parent/Child Run имеют раздельные роли; Goal ID не принимается authorization/dispatch API как разрешение.
2. **Typed catalog only:** Proposal может ссылаться только на зарегистрированные immutable Operation/Action ID/version; произвольные executable payloads запрещены.
3. **Immutable result/scope:** desired outcome, target snapshot, constraints, budgets и success criteria фиксируются; изменения требуют нового Goal/Proposal/Plan.
4. **Capacity Profile contract:** определены обязательные измерения, provenance, versioning, scope применимости, validation status и правила fail-closed. Числовые candidate values §2 явно не являются нормативными ceilings и не считаются доказанной capacity.
5. **Limit intersection:** зафиксировано применение наиболее строгого из Capacity Profile, Action/Operation/Org/Team/Cluster/Target Group/policy/Run Engine/allowlist limits; неизвестный предел запрещает mutating progression.
6. **Blast radius:** архитектурно исключено расширение scope через selector, child, retry, replan, duplicate request или parent delegation; targets фиксируются exact UID snapshot.
7. **No privileged path:** все mutating child Plans используют обычные Plan Commit, revision consistency, Approval, actor permission, grants/delegations, ownership, identity, Kubernetes RBAC, policy, allowlist, Critical Audit и Engine SecurityGate.
8. **AI boundary:** threat model определяет prompt injection и untrusted evidence; AI не получает полномочий, не меняет security facts и не вызывает arbitrary execution.
9. **Unsupported goals:** неподдерживаемые, неоднозначные и неполные цели дают explicit unsupported/rejected outcome либо read-only recommendation; mutating Proposal не создаётся.
10. **Parent/Child isolation:** cross-cluster contract требует отдельные Plans/Approvals/identities/credentials/delegations, parent fencing/cancellation ordering, idempotent reservations и per-child partial/unknown aggregation. Числовая capacity подтверждается отдельно профилем.
11. **Lifecycle semantics:** state machine определяет blocked/resume, deadline, expired, cancellation, unknown и reconciliation; terminal transition запрещён при unresolved/in-flight side effects.
12. **Verification semantics:** каждое обязательное criterion связано с versioned postcondition/verifier; stale/cache/model-generated evidence не доказывает success.
13. **Terminal-state safety:** unknown не маскируется под succeeded/failed/cancelled; unresolved обязательный verifier не превращается в terminal result.
14. **Mode enforcement:** Observe не dispatch-ит mutations; Assisted требует явного authenticated request и обычных gates; Autonomous требует отдельного Action/trigger/policy/budget/kill-switch contract и не выбирается AI.
15. **Empty allowlist preservation:** ADR acceptance, Goal и Proposal не изменяют production allowlist и не включают adapter invocation.
16. **No implementation by ADR acceptance:** до отдельного решения о начале реализации отсутствуют Goal runtime, Goal RPC, persistence, scheduler, adapters и production registrations.

Для каждого пункта должен существовать архитектурный review artifact или ссылка на соответствующий принятый ADR. Архитектурное принятие не требует тестов несуществующего runtime, нагрузочных измерений неподтверждённых candidate values или доказательства реализации будущих компонентов.

## Критерии реализации и допуска к включению

Следующие проверки выполняются **после** принятия ADR, реализации Goal и до включения соответствующей capability в production. Они не являются предварительными условиями для архитектурного статуса Accepted:

1. **Capacity validation:** каждый используемый Capacity Profile подтверждён конфигурацией/измерениями поддерживаемого backend; проверены boundary и +1. Для concurrency и throughput выполнены воспроизводимые интеграционные/нагрузочные проверки. Неvalidated profile блокирует mutating use.
2. **Limit enforcement:** runtime tests подтверждают enforcement на Proposal, Plan Commit и reservation/claim/dispatch, а также невозможность обхода повторным ключом, replan или child.
3. **Parent/Child and recovery:** failure-injection tests покрывают ambiguous CreateRun, потерю dispatch response, restart, lease expiry, cancellation race, duplicate reservation и partial/unknown aggregation.
4. **Deadline and reconciliation:** tests покрывают deadline до dispatch, гонку deadline с reservation/claim/dispatch, deadline после durable boundary, lost response и restart. Deadline закрывает новые dispatch, не отменяет in-flight requests, не превращает unknown в failed/cancelled, не освобождает held/unknown budget и не разрешает blind retry.
5. **Verification:** tests доказывают, что только fresh trusted evidence с точным target UID и verifier version может удовлетворить postcondition; unavailable/stale/ambiguous verifier остаётся unresolved.
6. **Threat model:** prompt-injection tests на Goal, annotations, logs, evidence и tool output не могут выдавать grants, менять policy/ownership/risk, подтверждать Approval или запускать arbitrary execution.
7. **Modes and security gates:** integration tests подтверждают Observe/Assisted/Autonomous semantics и повторную проверку всех обычных authorization, identity, policy, Approval, audit, fencing, budget и allowlist gates.
8. **Failure and terminal safety:** failure-injection/concurrency tests покрывают budget exhaustion, planner crash, unavailable verifier, audit ambiguity и все переходы к terminal states; нет blind retry или automatic compensation.
9. **Operational evidence:** audit/logs/user-visible outcomes содержат Goal/Plan/Run correlation, safe reason codes, per-target/per-child result и evidence references без credentials/secrets.
10. **Production activation boundary:** реализация cross-lane guarantees ADR-0074 не включает production mutating Actions. Любая такая Action требует отдельного action-specific решения, подтверждённого RBAC/preflight/audit/budget/recovery evidence, сквозного Runner → Kubernetes API теста и независимого security review.
11. **Production allowlist:** конкретный mutating Action проходит отдельный action-specific review и явное включение; Goal architecture и наличие Proposal не изменяют пустой allowlist автоматически.

Runtime tests, benchmark results и implementation evidence привязываются к точным commit/build/backend/profile versions. Отсутствие такой evidence блокирует соответствующую runtime capability, но не создаёт кругового требования реализовать Goal до принятия архитектуры.

## Последствия

- Goal остаётся декларативным orchestration/intention layer над существующими typed Operations, Plan/Approval, Run Engine и Parent Coordinator.
- Требуются backend-owned validation/budget enforcement, versioned criterion-to-postcondition mapping, отдельная Goal state machine и threat-model/failure-injection tests до запуска реализации.
- Unsupported goals становятся нормальным ожидаемым исходом, а не поводом для генерации приблизительной мутации.
- Goal success становится доказуемым агрегатом verified postconditions, а не оценкой AI.
- Этот ADR принят после формального архитектурного review. Принятие фиксирует архитектурные границы Goal-based Operations, но не разрешает реализацию Goal runtime, не меняет статус других ADR и не включает production execution.
