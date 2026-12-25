# ADR-0051: Goal-based Operations и границы AI/Intelligence

- Статус: Proposed
- Дата: 2026-12-25
- Связано: ADR-0024, ADR-0025, ADR-0031…0034, ADR-0039…0048, ADR-0052…0057, ADR-0062, ADR-0068, ADR-0071…0074; Kubron Platform Architecture Roadmap

## Контекст

Goal-based Operations — декларативный способ попросить Kubron привести ограниченный набор ресурсов к проверяемому желаемому состоянию. Это слой намерения и координации над существующей Operations Platform, а не новый исполнительный механизм.

Архитектурные контракты Action Catalog (ADR-0043), immutable Plan и Approval (ADR-0044/0045), Durable Run/Step (ADR-0046), verification/recovery/cancellation (ADR-0047), Parent/Child orchestration (ADR-0048), Target resolution и policy (ADR-0041/0042/0053…0057/0062/0068/0071) определяют границы, которые Goal не вправе ослаблять. Catalog membership не является разрешением на исполнение; Phase 5 завершена с пустым production write allowlist. Принятие этого ADR само по себе не регистрирует Action, не включает adapter/allowlist и не разрешает мутации.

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

### 2. Жёсткие системные лимиты

Следующие значения — hard ceilings первой версии контракта, а не рекомендуемые цели. Backend проверяет их до сохранения proposal, при Plan Commit и при запуске orchestration. Action/Operation/policy могут задавать только более строгие пределы. Пользователь и AI не могут повышать значения.

| Измерение | Жёсткий максимум на один Goal |
|---|---:|
| Organization scope | 1 Organization |
| Teams | 3 Teams, каждая с отдельно проверенным ownership/delegation |
| Clusters | 3 clusters |
| Immutable targets | 20 targets суммарно |
| Parent/Child Runs | 1 Parent Run и не более 3 cluster-scoped Child Runs; не более 1 Child Run на cluster в одной wave |
| Operations | 8 Operation invocations |
| Actions | 20 Action invocations |
| Steps | 40 Steps суммарно во всех Plans/Child Runs |
| Decomposition depth | 3 уровня ниже корневого Goal (root depth = 0) |
| Concurrent Child Runs | 2 |
| Concurrent Steps | не более 4 суммарно, дополнительно ограничено Run Engine |
| Planner compute/wall time | 30 секунд на один planning attempt |
| Goal wall-clock deadline | 15 минут от начала первого Run; не продлевается автоматически |
| Cost budget | 100 catalog-defined cost units суммарно; неизвестная стоимость запрещает mutating proposal |

Cost unit — безразмерная, положительная целочисленная оценка, объявляемая immutable Operation/Action definition для одного invocation и суммируемая backend без округления вниз. Это не деньги и не runtime permission. Catalog revision фиксирует значение; отсутствие значения, overflow или невозможность достоверного суммирования запрещают mutating proposal. Реальный runtime/ресурсный budget Action (timeout, API calls, объём данных и т. п.) остаётся отдельным и не может быть увеличен Goal.
| Per-Action deadline | не выше Action definition; Goal не может увеличить его |
| Retries | только по Action-specific retry contract ADR-0047; Goal не задаёт retry и не увеличивает число Attempts |

Лимиты считаются после нормализации и дедупликации, но до любых side effects. Счётчики не сбрасываются при перепланировании, retry, создании новой wave или повторном запросе. Повторный запрос с тем же idempotency key возвращает исходный результат; новый Goal — отдельное намерение и не может использоваться для обхода budget/rate limits. Если backend не может достоверно учесть расход, создание/продолжение mutating execution блокируется.

**Blast radius** ограничен одновременно всеми измерениями таблицы, Action-specific risk metadata, Target Group/ownership/delegation, policy, approval requirements и exact production allowlist. Ни одно числовое значение не является самостоятельным разрешением на мутацию. Действие, превышающее хотя бы один лимит, отклоняется целиком до dispatch; автоматическое усечение targets/actions запрещено, так как оно меняет смысл Goal.

### 3. Goal lifecycle и неизменяемость

Нормативные состояния Goal:

| Состояние | Семантика |
|---|---|
| draft | Локально формируемое намерение; не является durable execution input |
| validating | Backend проверяет структуру, owner, scope, criteria и hard budgets |
| planning | Строится ограниченный Goal Plan Proposal; side effects запрещены |
| unsupported | Каталог не может выразить цель; допускается только read-only рекомендация или отказ |
| rejected | Goal нарушает schema, scope, constraints, budgets или security policy |
| proposed | Proposal сформирован и доступен для проверки; ещё не committed и не исполняется |
| awaiting_approval | Обычные Plans committed, но обязательные Approval решения отсутствуют/неполны |
| ready | Все обычные Plans committed и все обязательные Approval решения действительны; Run ещё не запущен |
| executing | Есть активные Parent/Child Runs или обычные Runs |
| verifying | Исполнение завершено/остановлено; проверяются все Goal-level success criteria |
| succeeded | Все обязательные criteria доказаны свежими допустимыми evidence; нет unresolved/unknown child outcomes |
| partially_succeeded | Доказана только часть результата либо часть scope terminally failed/blocked/cancelled; unknown outcomes отсутствуют |
| failed | Все обязательные действия/критерии окончательно не выполнены, нет unresolved outcome |
| blocked | Продолжение запрещено текущим authorization/policy/approval/budget/catalog/target состоянием |
| cancel_requested | Записан durable запрос кооперативной отмены |
| cancelled | Новые dispatch запрещены, in-flight outcomes reconciled, неизвестных side effects не осталось |
| unknown | Как минимум один side effect мог произойти, но его результат не установлен |
| expired | Deadline истёк до завершения; уже отправленные side effects всё равно требуют verification/reconciliation |

Допустимые переходы определяются backend state machine; клиент и Planner не могут устанавливать состояние напрямую. **unsupported** и **rejected** terminal для данной версии Goal. Исправление содержания, scope, budget или criteria создаёт новую версию/новый Goal и новый Proposal. После перехода из draft нормализованное содержимое Goal immutable; изменение security-relevant facts требует повторной проверки, нового обычного Plan и Approval.

**unknown** не является синонимом **failed**, **cancelled** или **partially_succeeded**. Goal не может стать **succeeded**, пока unresolved child/step outcomes или обязательные непроверенные criteria существуют. Истечение deadline и cancellation запрещают новые dispatch, но не превращают уже отправленный запрос в отменённый и не освобождают budget до reconciliation.

Допустимые переходы (все переходы — атомарные backend-команды с expected version; неуказанные переходы запрещены):

| From | To | Условие |
|---|---|---|
| draft | validating | authenticated submit; идемпотентный запрос |
| validating | planning | schema, owner, scope и budgets валидны |
| validating | unsupported / rejected | цель невыразима либо нарушает контракт |
| planning | proposed | proposal полностью типизирован, ограничен и прошёл проверку |
| planning | unsupported / rejected | нет подходящего Action либо нарушено ограничение |
| proposed | awaiting_approval | committed Plan требует Approval |
| proposed | ready | все Plans committed и Approval не требуется |
| awaiting_approval | ready | все точные Plan approvals действительны |
| awaiting_approval | blocked / expired | отказ, отзыв, истечение или security fact mismatch |
| ready | executing | явный разрешённый launch request либо допустимый trusted trigger |
| executing | verifying | новых dispatch не будет; все child outcomes определены |
| executing | blocked / cancel_requested / unknown / expired | соответствующее durable событие/условие |
| verifying | succeeded / partially_succeeded / failed | все внешние outcomes определены и criteria оценены |
| verifying | unknown | хотя бы один side effect остаётся неопределённым |
| blocked | ready | только после устранения причины, повторной проверки и создания новых Plan/Approval при изменении security facts |
| cancel_requested | cancelled / partially_succeeded / failed | все in-flight effects reconciled; агрегат соответствует доказанным результатам |
| cancel_requested | unknown | хотя бы один in-flight effect не разрешён |
| unknown | verifying | только после action-specific reconciliation всех unknown outcomes |
| любой нетерминальный state | expired | deadline достигнут; in-flight effects остаются на reconciliation |

**succeeded**, **partially_succeeded**, **failed**, **cancelled**, **expired**, **unsupported** и **rejected** — terminal для данной версии Goal. Повторный запуск после terminal outcome создаёт новый Goal и не сбрасывает аудит/расходы предыдущего.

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

### 9. Семантика отказов и остановки

| Условие | Обязательное поведение |
|---|---|
| Goal не выражается зарегистрированным Catalog | unsupported + объяснимый отказ или read-only рекомендация |
| Неоднозначный/неразрешимый target, ownership или tenant | отказ; никаких догадок и расширения scope |
| Неизвестная Operation/Action/version/schema | reject proposal |
| Input не проходит strict typed validation | reject proposal; не исправлять молча |
| Превышен любой hard budget/blast-radius limit | reject до dispatch; не обрезать список |
| Policy/authorization/grant/delegation/identity/credential/Approval отсутствуют, stale или недоступны | blocked/denied; fail closed |
| Production allowlist/adapter отсутствует | Step blocked обычным Engine до adapter invocation |
| Planner timeout или cost неизвестен | proposal не принимается; mutating execution запрещён |
| Dependency gate не выполнен или child outcome unknown | следующие зависимые waves не запускаются |
| Timeout/lost response/crash после возможного dispatch | unknown + action-specific reconciliation; не blind retry |
| Verification не доказала postcondition | criterion unresolved; Goal не succeeded |
| Cancellation/deadline | остановить новые dispatch; уже отправленное reconciled |
| Partial completion | partially_succeeded только после разрешения всех unknown outcomes |
| Prompt injection или попытка privilege/scope escalation | считать недоверенными данными, продолжить только при валидном исходном контракте; иначе отказ |

Отказ должен иметь стабильный machine-readable reason code и безопасные диагностические references. Клиент не принимает решения по тексту ошибки. Никакая ошибка Planner не должна переводить Goal в состояние, допускающее side effect.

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

## Проверяемые acceptance criteria для архитектурного принятия

ADR может быть переведён из Proposed в Accepted только после review и подтверждения всех пунктов:

1. **Domain separation:** на архитектурной схеме и в API contracts Goal, Proposal, Catalog, Plan, Approval, Run и Parent/Child Run имеют раздельные роли; Goal ID не принимается ни одним authorization/dispatch API как разрешение.
2. **Typed catalog only:** любой proposal содержит только зарегистрированные immutable Operation/Action ID/version; strict schema и canonical input validation обязательны; неизвестный Action/version и arbitrary payload всегда отклоняются.
3. **Immutable result/scope:** desired outcome, target snapshot, constraints, budgets и success criteria нормализованы и фиксируются; изменения требуют нового Goal/Proposal/Plan/Approval.
4. **Hard budgets:** все ceilings из §2 enforced backend-ом до commit и повторно перед dispatch; есть тесты ровно на границе и на превышение каждого лимита, включая nested/decomposed и cross-cluster aggregation.
5. **Blast radius:** target/cluster/team/risk/cost constraints пересекаются по наиболее строгому правилу; невозможно расширить scope через selector, child, retry, replan, duplicate request или parent delegation.
6. **No privileged path:** все mutating child Plans проходят обычные Plan Commit, revision consistency, Approval, actor permission, grants/delegations, ownership, identity, Kubernetes RBAC, policy, allowlist, Critical Audit и Engine SecurityGate.
7. **AI boundary:** threat-model tests подтверждают, что prompt injection из Goal, annotations, logs, evidence и tool output не выдаёт grants, не меняет policy/ownership/risk, не подтверждает Approval и не вызывает arbitrary execution.
8. **Unsupported goals:** неподдерживаемые, неоднозначные и неполные цели возвращают explicit unsupported/rejected outcome или read-only recommendation; не создаётся mutating proposal.
9. **Parent/Child isolation:** cross-cluster tests подтверждают отдельные Plans/Approvals/identities/credentials/delegations, parent fence/cancellation ordering, idempotent child reservations и per-child partial/unknown aggregation.
10. **Verification semantics:** для каждого обязательного criterion существует versioned verifier/postcondition mapping; stale/cache/model-generated evidence не может привести к succeeded.
11. **Failure/recovery:** failure-injection tests охватывают budget exhaustion, planner crash, ambiguous CreateRun, lost dispatch response, process restart, lease expiry, cancellation race, unavailable verifier и audit ambiguity; нет blind retry/automatic compensation.
12. **Mode enforcement:** Observe не dispatch-ит mutations; Assisted требует явного user request и обычных approvals; Autonomous требует всех отдельно принятых trigger/policy/budget/kill-switch/action gates и не может быть выбран AI.
13. **Empty allowlist preservation:** принятие ADR и наличие proposal не изменяют production allowlist; пока конкретный Action не прошёл отдельный action-specific review, production adapter invocation невозможен.
14. **Operational evidence:** audit, logs и user-visible outcome показывают goal/plan/run correlation, safe reason codes, per-target/per-child result и evidence references без credentials/secrets.
15. **No implementation by ADR acceptance:** до отдельного решения о начале реализации отсутствуют Goal runtime, Goal RPC, persistence, scheduler, adapters и production registrations.

Каждый acceptance criterion должен иметь ссылку на архитектурный review artifact или тестовый план; при будущей реализации — на точный commit и проверку. Документационное принятие само по себе не считается реализацией.

## Последствия

- Goal остаётся декларативным orchestration/intention layer над существующими typed Operations, Plan/Approval, Run Engine и Parent Coordinator.
- Требуются backend-owned validation/budget enforcement, versioned criterion-to-postcondition mapping, отдельная Goal state machine и threat-model/failure-injection tests до запуска реализации.
- Unsupported goals становятся нормальным ожидаемым исходом, а не поводом для генерации приблизительной мутации.
- Goal success становится доказуемым агрегатом verified postconditions, а не оценкой AI.
- Этот ADR остаётся Proposed до формального архитектурного review. Он не разрешает реализацию Goal runtime и не меняет статус других ADR.
