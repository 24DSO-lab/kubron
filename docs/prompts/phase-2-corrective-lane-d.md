# Phase 2 — Corrective Integration & Security (Developer D)

## Назначение

Устранить блокирующие замечания финального review Phase 2 в актуальном `refactor`. Это корректирующая интеграционная задача, а не новая архитектурная фаза. Реализация должна привести уже интегрированные Target/Autonomy foundations в соответствие с принятыми ADR и обеспечить рабочее read-only preview.

Постоянный контракт находится только в ADR. Этот prompt временный и после завершения задачи, review и зелёного CI должен быть удалён.

## Обязательные ADR

- ADR-0037 — Authorization and Delegation.
- ADR-0038 — Critical Audit protocol.
- ADR-0045 — Plan Commit revalidation boundary (не реализовывать Plan Commit).
- ADR-0053 — Trusted Target Catalog and Ownership Resolution.
- ADR-0054 — Target Group Aggregate and Revision Lifecycle.
- ADR-0055 — Consistent Target Resolution and Immutable Snapshots.
- ADR-0056 — Deterministic Autonomy Policy Evaluation.
- ADR-0057 — Autonomy Profile Versioning and Binding.
- ADR-0058 — Phase 2 Scope and Exit Gates.

Также соблюдать применимые ADR-0035/0036 и ADR-0041/0042. Все ADR находятся в `docs/adr/`.

ADR-0053…0058 приняты. Не менять их семантику и не создавать параллельную спецификацию. Если реализация требует изменения принятого контракта, остановиться, описать точное противоречие и предложить изменение соответствующего ADR отдельно.

## Исходные замечания review

На проверенном `refactor` были обнаружены следующие проблемы:

1. В `internal/store/critical_audit.go` метод `criticalWriter.finish` игнорирует ошибку `AppendOutcome` через `_ = ...`. В результате mutation может выглядеть успешной, хотя durable outcome не подтверждён.
2. Есть audited repositories для Autonomy, но не обнаружен обязательный service/access layer, который проверяет actor authorization перед Policy/Profile/Binding mutations. CAS и OwnerScope сами по себе не являются authorization.
3. `internal/app/target_reader.go` содержит `newTargetClusterReader`, который не используется. Target reader/service не подключён к App composition root. Это также вызывает подтверждённую ошибку golangci-lint.
4. В CI run `46813818090` golangci-lint упал из-за unused `newTargetClusterReader`; остальные перечисленные в review основные CI suites прошли. После исправлений требуется новый полный CI.

Сначала самостоятельно перепроверь эти места на актуальном HEAD своей ветки: не предполагай, что исходный код остался неизменным. Если проблема уже устранена другим коммитом, не дублируй исправление — докажи это тестом/кодом и переходи к оставшимся пунктам.

## File ownership / allowlist

Разрешено изменять только необходимые файлы в следующих областях:

- `internal/store/**` — Critical Audit implementation и File-backed adapters, если это необходимо для исправления протокола;
- `internal/pgstore/**` — только если для корректного outcome/retry semantics требуется исправление PostgreSQL adapter;
- `internal/autonomy/**` — только service/access layer и связанные тесты; не менять доменный контракт без доказанной необходимости;
- `internal/app/**` — Target Service/reader wiring и минимально необходимые composition changes;
- platform composition roots/adapters, если они находятся вне `internal/app/**`, но только те конкретные файлы, которые необходимы для Desktop/Web wiring;
- соответствующие unit, integration, contract и security tests;
- `docs/prompts/phase-2-corrective-lane-d.md` — только этот временный prompt; он будет удалён после завершения.

Не изменять:
- `internal/target/**` и публичные интерфейсы Target;
- существующие публичные интерфейсы `internal/autonomy/**`, если это не требуется для исправления и не согласовано с ADR;
- migrations и persisted wire formats без доказанной необходимости;
- ADR и другие постоянные документы;
- UI/transport/API endpoints, если они не нужны для уже предусмотренного read-only preview;
- unrelated packages, cleanup и рефакторинг.

Не расширять allowlist молча. Если необходим файл вне allowlist, сначала сообщить путь, причину и минимальный план изменения.

## Задача 1. Critical Audit Outcome — fail closed

Исправить протокол завершения audited mutation согласно ADR-0038.

Требования:

1. Ошибка записи durable intent до mutation всегда запрещает mutation.
2. Ошибка записи/подтверждения outcome после mutation не может игнорироваться и не может превращаться в обычный success.
3. Если mutation могла произойти, но её outcome нельзя надёжно подтвердить, вернуть вызывающему коду `audit.ErrOutcomeUnknown` (или точный существующий эквивалент ADR-0038, если он уже определён в коде).
4. Pending intent должен сохраняться для reconciliation/recovery. Не удалять и не помечать его завершённым при неизвестном outcome.
5. Не выполнять автоматический повтор самой бизнес-mutation из-за ошибки outcome. Повторная запись/подтверждение audit outcome должна быть безопасной и идемпотентной в рамках существующего протокола.
6. Протянуть ошибку через все call sites до внешней границы use case. Никакой слой не должен проглатывать её или возвращать успешный результат.
7. Сохранить различие между:
   - отказом до mutation;
   - mutation, которая точно не состоялась;
   - mutation, которая могла состояться, но outcome неизвестен;
   - mutation с подтверждённым outcome.

Не маскировать неизвестный outcome как обычный storage error, conflict или success. Не добавлять небезопасную компенсацию/повтор mutation.

### Обязательные тесты

- intent append failure => mutation не вызывается;
- mutation success + outcome append failure => возвращается `audit.ErrOutcomeUnknown`;
- pending intent остаётся доступным для reconciliation;
- повторная обработка audit outcome не дублирует или не повреждает outcome;
- все audited mutation call sites передают unknown outcome вызывающему коду;
- аналогичная семантика для File и PostgreSQL, если оба adapter участвуют в протоколе.

## Задача 2. Autonomy actor authorization boundary

Добавить недостающий application/service access layer для мутаций Policy, Profile и Binding.

Требования:

1. Найти существующие authorization/principal/context abstractions по ADR-0035…0038 и использовать их. Не создавать параллельный механизм identity, roles, permissions или delegation.
2. Actor должен поступать из доверенного server-side operation context. Нельзя принимать actor, OrgID, TeamID или право доступа из клиентского payload как доказательство полномочий.
3. Перед каждой mutation проверять authorization для конкретного действия и OwnerScope. Cross-Team доступ требует существующей delegation/authorization по ADR-0037.
4. Authorization обязана выполняться до вызова audited repository и до записи audit intent. Отказ в authorization не должен менять данные.
5. Все mutation entry points должны проходить через этот service/access layer. Не оставлять публичный обходной путь, позволяющий вызвать audited repository и изменить Policy/Profile/Binding без actor authorization.
6. Не помещать authorization внутрь File/PostgreSQL persistence adapters. Repository отвечает за persistence, tenant scoping и CAS; authorization — за application/service boundary.
7. Сохранить ExpectedRevision/CAS, tombstones, tenant isolation и durable Critical Audit. Порядок должен соответствовать ADR-0037/0038.
8. Не считать Policy/Profile положительным grant, credential, Kubernetes RBAC или заменой delegation.
9. Если существующий authorization API не покрывает нужную операцию, не изобретать новый permission contract самостоятельно: остановиться и представить минимальный вариант изменения ADR/контракта.

### Обязательные тесты

- authorized actor может выполнить разрешённую mutation;
- unauthorized actor не может выполнить mutation;
- actor из другой Organization не может изменить чужой объект;
- Team scope проверяется через trusted ownership и существующую delegation;
- spoofed client-supplied actor/OrgID/TeamID не даёт полномочий;
- authorization failure не вызывает repository mutation и не создаёт ложный audit success;
- stale ExpectedRevision остаётся conflict даже для authorized actor;
- все Policy/Profile/Binding mutation entry points защищены, включая внутренние/publicly exported пути.

Проверь также Target Group mutation boundary по ADR-0058. Если аналогичный обход authorization существует, исправь его только в рамках текущих application/service seams и allowlist; если это требует изменения Target domain contract — остановись и сообщи.

## Задача 3. Target Reader и App composition

Подключить существующий Target reader/service к реальным App composition roots.

Требования:

1. Использовать существующий `newTargetClusterReader(a)` и предусмотренные Target service interfaces. Не создавать второй cluster catalog или альтернативный reader.
2. Подключить Target Service в Desktop и Web composition paths, где доступен соответствующий store/runtime.
3. Сохранить различия платформ:
   - Web/PostgreSQL использует trusted Organization/Team ownership resolution;
   - Desktop/File использует local Organization scope `local`; Team ownership без trusted Directory остаётся запрещённым.
4. Для Kubernetes reads использовать существующие Broker/Provider/`PlanFor`/`ConfigFor` seams. Не создавать rest.Config/kube clients в Target domain и не читать kubeconfig напрямую.
5. Сохранить subject-aware credential resolution и существующие access checks.
6. Reader должен обеспечивать только read-only resolution/preview. Не добавлять Kubernetes mutations, Plans, Approvals, Run/Step, leases или scheduler.
7. Не добавлять новые endpoints/UI, если существующий App API не предусматривает их. Цель — корректное wiring уже предусмотренной capability, а не расширение продукта.
8. Удалить lint failure корректным использованием wiring, а не подавлением linter, `//nolint`, удалением нужного reader или искусственным вызовом ради обхода проверки.

### Обязательные тесты

- Target Service создаётся в Desktop composition и использует File store/local owner scope;
- Target Service создаётся в Web composition и использует PostgreSQL/trusted tenant context;
- reader использует Broker/PlanFor/ConfigFor;
- отсутствующий/недоступный cluster или credential приводит к безопасному preview failure;
- Team ownership в local mode fail closed;
- wiring не создаёт Kubernetes write path;
- тесты App lifecycle/initialization не допускают nil или незапущенный Target service там, где он обязателен.

## Задача 4. Regression, security и CI

После исправлений:

1. Добавить/обновить integration tests на реальные composition paths, а не только unit tests конструкторов.
2. Прогнать unit, integration, race, vet, lint и все релевантные PostgreSQL/File/Desktop/Web suites.
3. Проверить cross-tenant isolation, ownership spoofing, authorization bypass, audit unknown outcome и revision races.
4. Проверить, что не появились Kubernetes write paths, Plans/Approvals/Run/Step, leases, scheduler, daemon или AI execution.
5. Проверить, что ошибки и logs не раскрывают чужие tenant metadata, credentials или secrets.
6. Убедиться, что нет новых migrations/wire format changes без необходимости и объяснения.
7. В PR привести фактические команды/CI checks и их результаты. Не заявлять CI green до завершения всех обязательных jobs.

## Definition of Done

- Critical Audit outcome errors никогда не игнорируются; unknown outcome корректно возвращается и pending intent сохраняется.
- Policy/Profile/Binding mutations проходят через trusted actor authorization и Critical Audit.
- Target Service wired в необходимые Desktop и Web App composition roots.
- Ошибка golangci-lint устранена без suppression.
- Security, integration, concurrency и regression tests покрывают исправленные сценарии.
- File/Desktop и Web/PostgreSQL сохраняют согласованные domain invariants.
- Полный CI зелёный.
- Нет Kubernetes write path и функций за пределами Phase 2.
- Нет изменений вне allowlist.
- ADR-0053…0058 остаются Accepted до отдельного финального Phase 2 review.

## PR и отчёт

Создай PR в `refactor`. В описании укажи:

1. каждое из трёх замечаний review и конкретное исправление;
2. как обеспечены audit unknown outcome и recovery;
3. где проходит actor authorization boundary и как исключён bypass;
4. где и как Target Service подключён в Desktop/Web;
5. тесты и полный CI status;
6. любые оставшиеся ограничения или замечания.

Не переводить ADR в `Implemented` самостоятельно. Не удалять этот prompt до review и подтверждения зелёного CI. После завершения задачи prompt будет удалён, а статусы ADR обновлены отдельным завершающим действием.
