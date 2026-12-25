# 13 — Goal Verification, Dependencies и Postconditions

## Предпосылки и обязательные контракты

Начинать после принятия ADR-0051 и стабилизации Goal/Proposal/Plan contract в Task 12. ADR-0051 принят; Task 12 реализован и слит в `refactor`. Перед изменениями изучить фактическую реализацию Task 12 на текущем HEAD, существующие Run/Step state machine, Action execution, durable evidence, rollout binding, budget и reconciliation API. Не полагаться только на этот prompt: код и принятые ADR являются источником истины.

ADR-0074 на момент подготовки Task 13 имеет статус `In Progress`. Не менять его статус и не трактовать незавершённые положения как принятые. Использовать только уже реализованные и проверенные API/инварианты. Если нужная часть ADR-0074 ещё не реализована, не создавать параллельную реализацию и не обходить ограничение: завершить независимую безопасную часть Task 13, зафиксировать конкретную зависимость и оставить соответствующую возможность fail-closed.

## Цель

Реализовать проверяемый lifecycle достижения Goal: определить точные постусловия, проверить структуру и достижимость плана до исполнения, подтвердить фактический результат независимым свежим чтением Kubernetes после исполнения и сохранить доказательства, достаточные для аудита и безопасного восстановления после рестарта.

Goal может перейти в успешное terminal state только при наличии полного, актуального и проверенного набора доказательств для всех обязательных postconditions. Ни текст Planner/AI, ни намерение Action, ни состояние Parent/Run, ни успешный dispatch сами по себе не доказывают достижение Goal.

## Обязательные требования

### 1. Typed postconditions и точная область проверки

1. Определить типизированную модель postconditions, связанную с Goal, committed Plan, конкретными Actions и immutable Target Snapshots.
2. Каждое postcondition должно однозначно задавать:
   - проверяемый объект и полный target identity (Cluster, API group, API version, Kind, API resource, Namespace, Name, UID);
   - ожидаемое условие/значение в рамках ограниченного поддерживаемого набора проверок;
   - источник и тип evidence;
   - допустимый возраст evidence и требования к свежести;
   - связь с конкретной версией Goal/Plan/Action и порядком зависимостей.
3. Проверка должна обнаруживать удаление и пересоздание объекта с тем же именем, смену UID, изменение scope и неоднозначное разрешение Target. Не подменять точную идентичность совпадением имени.
4. Не вводить универсальный evaluator произвольных выражений, скриптов, CEL/шаблонов без отдельного принятого контракта. Не исполнять произвольный код или инструкции из Goal, Planner/AI, Kubernetes annotations/labels или других внешних данных.
5. Если postcondition нельзя выразить безопасно поддерживаемым typed способом, Goal/Plan не допускается к исполнению; причина должна быть явной и аудируемой.

### 2. Проверки до commit и до исполнения

1. Проверять dependency graph: отсутствующие зависимости, циклы, недопустимые ссылки, порядок Actions и невозможные зависимости должны отклоняться до commit.
2. Проверять конфликты Actions над одним или связанными Targets, включая несовместимые изменения одного поля/ресурса и конфликты между зависимыми/параллельными ветвями.
3. Проверять достижимость цели на основании актуального read-only состояния Kubernetes и типизированных preconditions. Не считать цель достижимой только потому, что Planner сформировал последовательность Actions.
4. Разделять проверки при планировании и непосредственно перед исполнением. Перед исполнением повторно валидировать точные Targets/UID, необходимые зависимости, версии и preconditions; изменения после planning/commit должны приводить к пересмотру/отказу, а не к применению устаревшего плана.
5. Не изменять committed Plan или immutable Goal/Proposal для автоматического «исправления» устаревших фактов. Требовать штатного нового planning/approval flow.
6. Все проверки должны быть fail-closed при missing, stale, ambiguous, malformed или unverifiable evidence.

### 3. Проверка после исполнения

1. После завершения соответствующих Actions выполнять новое независимое read-only чтение актуального Kubernetes state через существующий observer/reader и проверять postconditions по точной идентичности Target.
2. Не использовать Action response, desired state, optimistic cache, ранее сохранённый planning snapshot или статус Run как доказательство фактического результата.
3. Evidence должно содержать как минимум: Goal ID и revision, Plan ID и digest, Action/Step/Attempt refs, полный Target identity и UID, тип/результат postcondition, источник чтения, время получения, идентификатор/версию проверяющего механизма и digest проверенных данных. Секреты и чувствительные payloads не сохранять.
4. Проверка должна различать как минимум: подтверждено, не выполнено, неизвестно/не удалось проверить, устарело, конфликт/изменение Target, частично достигнуто. Не сводить эти исходы к bool.
5. Goal Success разрешён только когда все обязательные postconditions подтверждены свежими evidence и нет незакрытых обязательных Actions/Steps, неизвестных исходов или активных конфликтов.
6. Failed, Unknown, timed-out, skipped, cancelled и частично выполненные Actions не могут считаться успешными только на основании остальных успешных Actions.
7. Частичное достижение должно оставаться отдельным явным результатом. Не маркировать его как Success и не терять подтверждённые частичные результаты.
8. Не запускать compensating mutations автоматически. Компенсация допустима только если она явно представлена отдельным typed Action в утверждённом Plan, имеет собственные preconditions, authorization, budget и независимую проверку. В рамках Task 13 не добавлять автоматическую генерацию rollback/compensation.

### 4. Durable evidence и идемпотентность

1. Использовать существующие durable persistence, append-only evidence/audit и transaction boundaries. Не создавать второй ledger, второй Run Engine, отдельную Step state machine или параллельный механизм budget/dispatch.
2. Результат verification должен быть durable, связан с конкретными версиями Goal/Plan/Target/Action и защищён от подмены/replay. Не перезаписывать историческое evidence; новые проверки создают новые записи/версии.
3. Повторный запрос с тем же idempotency key и тем же содержимым должен возвращать исходный результат; тот же ключ с отличающимся содержимым должен давать conflict.
4. Согласованно фиксировать evidence и переход Goal state: нельзя получить Success без committed evidence, и нельзя сохранить Success при откате/неуспехе записи обязательного evidence.
5. Не использовать фиктивные IDs, revisions, timestamps, synthetic success или локальные разрешения вместо независимых доказательств.
6. Любой неизвестный исход транзакции должен разрешаться чтением durable state и штатной идемпотентностью. Не повторять внешние Actions вслепую.

### 5. Restart и reconciliation

1. После рестарта/recovery повторно загружать durable Goal/Plan/Run/Step и связанные evidence, валидировать целостность и происхождение, затем выполнять только безопасную read-only verification.
2. Повторная проверка не должна создавать новый Action, Run, Attempt, dispatch или mutation.
3. Не восстанавливать успех из памяти процесса, логов, текстовых сообщений или непроверенных command receipts.
4. При stale/missing evidence, потерянном Target, смене UID, неполной истории, неизвестном исходе Action или повреждённой durable записи — fail-closed с явным unresolved state и причиной.
5. Reconciliation должна быть идемпотентной и безопасной при конкурентных workers/retries; использовать существующие leases/fencing/transaction APIs, если они реализованы. Не изобретать собственные locks или lease protocol.
6. Не снимать stop latch, не обходить kill switch и не ослаблять security/budget gates в ходе verification/reconciliation. Read-only verification не должна зависеть от разрешения на новый dispatch.

### 6. Безопасность и границы

- Никаких Kubernetes mutations из verifier, observer или reconciliation.
- Никаких новых Action, динамических plugins, shell/kubectl/API passthrough, arbitrary manifests/patches или генерации кода.
- Никакого расширения ownership, grants, delegation, identity, policy, approvals, scope или production write allowlist.
- Не ослаблять RBAC/Authorization API evidence, SecurityGate, budget, fencing, audit, immutable snapshots, revision fences или fail-closed поведение.
- Не трактовать локальное `operate` как доказательство Kubernetes RBAC.
- Не обходить Assisted/Autonomous execution identity и provenance.
- Не включать production Autonomous execution и не активировать Trigger Ingress.
- Не создавать второй Run Engine, Parent coordinator, scheduler, dispatch boundary, budget ledger или reconciliation framework, если эквивалент уже существует.
- Не менять статус ADR-0074 или других ADR. Не менять миграционный chain без доказанной необходимости и явного соответствия действующим миграционным правилам.

## Тесты — обязательная матрица

Добавить unit, repository/PostgreSQL integration и concurrency/restart tests там, где это соответствует существующим архитектурным слоям:

1. Все postconditions выполнены → Goal Success только после durable evidence commit.
2. Хотя бы одно postcondition не выполнено → Success запрещён.
3. Unknown/timeout/read failure → Unknown/unresolved, никогда не Success.
4. Partial success → отдельный partial outcome с сохранением подтверждённых результатов.
5. Target отсутствует, UID изменился, объект пересоздан с тем же именем, target неоднозначен или cluster/scope изменился → fail-closed.
6. Stale/missing/malformed evidence и недопустимый evidence source → fail-closed.
7. Изменение Kubernetes state между planning, commit, pre-execution и post-execution обнаруживается корректно.
8. Dependency cycle, missing dependency, invalid order и Action conflicts отклоняются до commit/исполнения.
9. Недостижимая цель и неподдерживаемое postcondition не проходят preflight.
10. Action response/Planner text/Run success без независимого свежего read не создают Goal Success.
11. Повтор verification/reconciliation после рестарта не создаёт Action/Run/Attempt/dispatch/mutation.
12. Idempotent replay возвращает исходный результат; payload mismatch конфликтует.
13. Конкурентные verification/reconciliation не создают противоречивых terminal states и не обходят fencing.
14. Повреждение durable evidence, Plan binding или Target Snapshot приводит к fail-closed.
15. Невозможность атомарно сохранить evidence и Goal transition не оставляет ложный Success.
16. Verifier и reconciliation не вызывают Kubernetes mutation APIs; production write allowlist остаётся неизменным.

Тесты должны использовать реальные typed contracts и валидные durable fixtures. Не подменять проверки mock-ами так, чтобы исчезали транзакционные, identity, freshness или concurrency гарантии.

## Порядок реализации

1. Провести короткий preflight текущего `refactor`: Task 12 Goal/Plan types и services, Goal persistence, observer, Run/Step state machine, durable evidence, существующие reconciliation, ADR-0051 и ADR-0074. Зафиксировать, какие нужные механизмы уже есть и какие отсутствуют.
2. Составить таблицу соответствия: требование Task 13 → существующий API/компонент → требуемое изменение → тест. Не дублировать уже реализованные механизмы.
3. Реализовать typed postcondition model и безопасный evaluator поверх read-only Kubernetes observations.
4. Реализовать dependency/conflict/reachability validation в существующем planning/preflight path.
5. Подключить verification к существующим durable lifecycle APIs так, чтобы Goal state и evidence были согласованы транзакционно.
6. Реализовать restart-safe read-only reconciliation поверх существующих leases/fencing/persistence.
7. Добавить тестовую матрицу, выполнить полный набор Go tests, PostgreSQL integration/concurrency tests и CI.
8. Провести финальный diff/scope audit: убедиться, что нет mutation path, второго engine/ledger/lock protocol, permissive fallback или изменения allowlist/ADR status.

Если обнаружена незавершённая зависимость от ADR-0074 или другого компонента, не останавливать всю задачу и не просить владельца выбирать архитектуру. Завершить все независимые безопасные части, оставить заблокированный путь fail-closed и записать точный недостающий контракт/реализацию, затронутые API и тест, который должен стать зелёным после закрытия зависимости. Не выдавать Task 13 за полностью завершённый, если обязательный end-to-end путь остаётся недоступен.

## Definition of Done

- Typed postconditions привязаны к immutable Goal/Plan/Target/Action identity.
- Dependency, conflict и reachability checks работают до commit/исполнения.
- Goal Success возможен только после независимой свежей Kubernetes verification всех обязательных postconditions и durable evidence commit.
- Unknown, stale, partial, missing или ambiguous evidence никогда не приводит к Success.
- Restart/reconciliation безопасна, идемпотентна и не повторяет Actions.
- Нет Kubernetes mutation из verifier/reconciliation и нет новых обходных execution/security paths.
- Нет дублирования Run Engine, budget ledger, dispatch или lease/fencing механизмов.
- Production Autonomous execution и write allowlist не включены/не расширены.
- Все применимые тесты и CI зелёные; PostgreSQL/concurrency guarantees подтверждены интеграционными тестами.
- PR/отчёт содержит изменённые компоненты, API, тесты, CI, известные runtime dependencies и точный перечень намеренно не реализованных из-за отсутствующих контрактов частей.
