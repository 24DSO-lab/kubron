# ADR-0043: Typed Operation/Action Catalog и модель риска

- Статус: Accepted
- Дата: 2026-11-28
- Связано: ADR-0024…0027, ADR-0039…0042; Kubron Platform Architecture Roadmap; Executable Platform Architecture Specification

## Контекст

Operations Platform должна выполнять только понятные, проверяемые действия. Универсальная команда, произвольный kubectl или код, сгенерированный AI, не дают платформе надёжно определить scope, риск, preconditions, ожидаемый результат и способ восстановления. Для безопасного планирования требуется каталог версионируемых типизированных действий.

## Решение

1. Operation — версионируемый пользовательский/системный сценарий, который объединяет одно или несколько typed Actions. Action — минимальная единица, для которой определены входы, target requirements, authorization, risk, preconditions, side effect и verification.
2. Каждая Operation и Action имеет стабильный opaque ID и неизменяемую Version. Изменение семантики, входов, side effects, risk или verification создаёт новую версию. In-flight Plan продолжает ссылаться на точную версию.
3. Action definition содержит как минимум:
   - типизированную схему входов и валидацию;
   - допустимые Resource kinds и target constraints;
   - необходимые Kubron permissions/grants и cluster capabilities;
   - risk class и impact/blast-radius metadata;
   - preconditions и expected postconditions;
   - approval requirements;
   - idempotency/retry classification;
   - verification и recovery/compensation contract;
   - timeout, budget и audit requirements.
4. Risk classification принадлежит каталогу, а не инициатору или UI. Клиент не может понизить risk class или ослабить guardrails.
5. Execution adapter получает только валидированный typed input, immutable target references и проверенный execution context. Adapter не выбирает произвольный cluster, principal или credentials.
6. Первые реализуемые действия должны быть read-only либо не иметь внешних side effects. Mutating actions допускаются только после прохождения gates ADR-0044…0047 и отдельной проверки конкретного action contract.
7. Произвольный shell, произвольный kubectl, универсальный command runner, произвольные scripts и прямое исполнение AI-generated commands не являются Action Catalog entries и не допускаются как обход typed action model.
8. AI/Intelligence может предложить Operation или параметры typed Action и объяснить evidence, но не может самостоятельно присвоить права, изменить risk classification, принять approval или обойти policy/authorization.
9. Каталог предоставляет versioned read interface. Action catalog revision и конкретные Operation/Action versions фиксируются в Plan; изменение каталога не переписывает старые планы.

## Альтернативы

- Универсальный command execution API.
- Action schema, полностью определяемая frontend.
- Динамическая интерпретация произвольного кода/AI output.
- Изменение существующей Action definition без новой версии.

Варианты отклонены из-за невозможности обеспечить стабильные preconditions, воспроизводимый audit и безопасную проверку риска.

## Последствия

- Требуется отдельный Operation/Action domain и реестр typed definitions.
- Для каждой Action обязательны contract tests и документированные side-effect/retry/verification semantics.
- Версии каталога участвуют в Plan digest и Plan Commit.
- Добавление нового mutating Action требует отдельного security review и не следует автоматически из принятия этого ADR.


## Уточнение контракта для Phase 3

1. В Phase 3 каталог является доверенным встроенным каталогом Kubron. Его определения поставляются вместе с версией приложения/сервера; пользовательское CRUD-управление каталогом, загрузка исполняемых плагинов и динамическое изменение Action definitions не входят в Phase 3.
2. Catalog Version — digest канонического набора всех зарегистрированных Operation/Action definitions. Одинаковый набор определений обязан давать одинаковый digest независимо от порядка регистрации. Изменение определения создаёт новую версию Action и новый Catalog Version; старые версии остаются доступными для чтения, пока на них ссылаются Plans.
3. Каждая definition содержит версионированную input schema. Валидация отклоняет неизвестные поля, некорректные типы, выход за лимиты и неоднозначные значения. Значения по умолчанию нормализуются до вычисления digest. Канонизация входов имеет собственную версию алгоритма; digest вычисляется по каноническому представлению и использует SHA-256.
4. Phase 3 реализует только каталог, валидацию и построение/preview typed Operations. Каталог может описывать будущие mutating Actions, но их execution adapters отсутствуют и не регистрируются. Наличие Action definition никогда не означает, что действие разрешено к исполнению.
5. Для каждой Action явно указывается execution class: read-only, planning-only или mutating. В Phase 3 допускаются read-only и planning-only пути. Mutating Action не получает исполняемого adapter до Phase 5, отдельного action-specific security review и выполнения gates ADR-0044…0047.
6. Нельзя преобразовывать AI output, пользовательский текст, shell-команду, kubectl-команду или произвольный скрипт в executable Action. AI может предложить только ID/Version уже зарегистрированной Operation/Action и значения, прошедшие typed validation.
7. Plan сохраняет точные Operation/Action IDs и Versions, Catalog Version, schema versions, нормализованные inputs и digest. Обновление каталога не изменяет ранее созданные Plans.

## Последствия уточнения

- Phase 3 не создаёт пользовательский plugin runtime или универсальный command runner.
- Тесты каталога проверяют детерминизм digest, несовместимость версий, strict input validation, отказ неизвестных Action и невозможность получить execution adapter для mutating Action.
- Наличие каталога и preview не открывает Kubernetes write path.
