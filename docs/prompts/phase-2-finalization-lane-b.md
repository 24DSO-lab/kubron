# Phase 2 finalization — Lane B

## Цель

Завершить оставшиеся интеграционные и repository-hygiene пункты Phase 2 на актуальном `refactor` после слияния corrective work разработчика D.

Это узкое завершающее задание. Не пересматривать архитектуру и не расширять scope Phase 2.

Нормативные контракты: ADR-0053…0058 и связанные принятые ADR-0035…0042. Они остаются единственным постоянным архитектурным источником.

## Перед началом

1. Обнови локальный `refactor` и проверь актуальный HEAD.
2. Изучи текущие реализации Autonomy Service, Target Service, App composition, session lifecycle, auth/access и тесты.
3. Проверь, какие пункты из этого задания уже выполнены после D. Не дублируй существующую реализацию.
4. В отчёте укажи конкретные файлы и тесты, которыми подтверждается каждый пункт.

## Задача 1. Подключить Autonomy Service к App

Проверь, создаётся ли Autonomy Service в production composition root и доступен ли он только через предназначенную внутреннюю границу приложения.

Если не подключён — подключи, соблюдая следующие требования:

- Используй существующие factory/repository/audit/access seams; не создавай параллельные хранилища или второй authorization stack.
- Actor должен формироваться только из доверенного server-side auth/session context. Не принимай actor, user ID, OrgID или TeamID от клиента как авторитетные значения.
- Для Web используй правильный session view: операции должны выполняться от имени действующей сессии, а не случайно унаследованного root App.
- Для Desktop/File используй существующую локальную single-user identity и local owner scope.
- При отсутствии/ошибке auth, directory, access или audit — fail closed.
- Не допускай обхода сервиса прямым вызовом audited/неаудированных repository из внешней границы приложения.
- Сохрани порядок: trusted actor → authorization → critical audit intent → repository mutation/CAS → durable outcome. При неизвестном результате outcome соблюдай контракт ADR-0038: вернуть `audit.ErrOutcomeUnknown`, не повторять бизнес-мутацию автоматически, сохранить возможность reconciliation.
- Не добавляй публичные UI/RPC методы, если для этого нет существующего Phase 2 read/config API контракта. Phase 2 остаётся read-only относительно Kubernetes; конфигурационные мутации Policy/Profile/Binding допустимы только в рамках принятых ADR и авторизации.

Если App пока не имеет предусмотренного ADR-совместимого способа экспонировать эти операции, не изобретай новый API. Зафиксируй точную недостающую границу в отчёте и остановись по этому подпункту.

## Задача 2. Проверки и тесты

Добавь или дополни тесты, подтверждающие:

- Autonomy Service действительно создаётся production composition root.
- Web session использует actor именно текущей сессии; actor другой сессии/root не может быть подставлен.
- Local/File использует local scope и текущего аутентифицированного пользователя.
- Клиент не может подменить actor/owner context.
- Authorization выполняется до Critical Audit intent и до repository mutation.
- Нет прямого обходного пути к repository через App/API composition.
- Отсутствие Access/Directory/Auth/Audit приводит к fail-closed поведению.
- CAS, tombstones, tenant isolation и audit outcome semantics не регрессировали.
- Ни один Phase 2 путь не выполняет Kubernetes mutation, не создаёт Plan/Approval/Run и не запускает scheduler/autonomous execution.

Используй существующие тестовые соглашения проекта. Добавляй race/contract tests там, где это необходимо, но не дублируй уже покрытые сценарии без причины.

## Задача 3. Уборка завершённой документации

После проверки, что соответствующие работы действительно завершены и интегрированы:

Удалить временные Phase 2 prompts:
- `docs/prompts/phase-2-lane-a-target-domain.md`
- `docs/prompts/phase-2-lane-b-autonomy-domain.md`
- `docs/prompts/phase-2-lane-c-persistence-integration.md`
- `docs/prompts/phase-2-corrective-lane-d.md`

Удалить вспомогательные постоянные документы, дублирующие ADR:
- `internal/target/INTERFACES.md`
- `internal/target/REASONS.md`

Перед удалением проверь их содержимое. Если в них есть нормативное решение, которого нет в ADR-0053…0058, НЕ теряй его: перенеси минимально необходимое содержание в соответствующий ADR отдельным согласованным изменением и укажи это в PR. Не копируй интерфейсные детали или справочный материал в ADR без необходимости. Если обнаружится реальное противоречие/новое архитектурное решение — остановись и вынеси его на review, не меняй контракт самостоятельно.

Обновить статусы ADR-0053…0058 на `Implemented` можно только если все exit gates ADR-0058 фактически пройдены, включая review, интеграцию и полный CI. Если хотя бы один gate ещё не закрыт — оставить статусы как есть и перечислить блокеры. Не помечай ADR Implemented только ради уборки prompts.

Не создавать новых постоянных документов, кроме необходимых правок существующих ADR.

## Ограничения

- Ветка от актуального `refactor`; PR направить в `refactor`.
- Не менять доменные контракты и публичные интерфейсы без необходимости.
- Не менять `internal/target/**` и `internal/autonomy/**` доменную реализацию без обнаруженной конкретной ошибки; если такая правка необходима, сначала объяснить её в PR и держать минимальной.
- Не менять ADR-0035…0058, кроме строго необходимой фиксации уже принятого решения/статуса после выполнения exit gates.
- Не начинать Phase 3 и не добавлять Plans, Approvals, Run/Step, leases, scheduler, Kubernetes write actions, autonomous execution, AI execution plans/commands, daemon или новый secrets subsystem.
- Не менять несвязанные файлы и не проводить общий refactor.
- Не удалять этот новый prompt до завершения задания и review.

## Проверки перед PR

Запусти полный набор проверок проекта, соответствующий CI, включая:
- gofmt;
- unit/contract tests;
- race tests;
- vet/lint;
- PostgreSQL/migration и relevant E2E;
- platform builds/tests (включая Windows, если предусмотрено CI).

Убедись, что итоговый CI полностью зелёный. Отдельно укажи skipped jobs — не выдавай их за passed.

## Результат

Открой PR в `refactor` с кратким описанием:

1. Где и как Autonomy Service подключён к App; как обеспечена session-bound actor identity.
2. Какие тесты подтверждают authorization ordering, audit durability и fail-closed.
3. Какие временные/дублирующие документы удалены и проверено ли, что ADR содержат нормативный контракт.
4. Статус каждого ADR-0053…0058 и почему он соответствует реальному состоянию exit gates.
5. Полный список CI jobs: passed / failed / skipped.

Если Autonomy Service уже корректно подключён, не делай искусственных изменений: докажи это тестами и сосредоточься на недостающих пунктах.
