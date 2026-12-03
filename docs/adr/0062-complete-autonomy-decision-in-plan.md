# ADR-0062: Полный снимок Autonomy Decision в immutable Plan

- Статус: In Progress (2026-12-03)
- Дата: 2026-12-03
- Область: Phase 3 — Trusted Plan Facts
- Связано: ADR-0042, ADR-0044, ADR-0045, ADR-0056, ADR-0057

## Контекст

Существующий `Plan.PolicyDecision` сохраняет только одну Policy, один Profile и один Binding и требует обязательную Policy-ссылку. Это не позволяет без потери данных записать результат детерминированного Evaluator, который учитывает несколько уровней иерархии, и штатный безопасный результат при отсутствии применимой Policy.

## Решение

1. Новые Plan используют версионированное представление `PolicyDecision` (version 1): полный отсортируемый набор `(Ref, Revision)` для каждой применённой Policy, Profile и Binding; фактические `Allowed`, `MutatingAllowed`, `EffectiveConstraints`, `UnknownInputs`, mode, risk и reason codes из Evaluator сохраняются целиком.
2. Отсутствие применимой Policy представляется явно: `NoApplicablePolicy=true`, пустые списки ссылок, `Decision=Observe`, `Risk=0` и reason code `no_applicable_policy`. Такой результат никогда не разрешает автономное выполнение.
3. Для version 1 отсутствие Policy и отсутствие ссылок не эквивалентны друг другу: флаг отсутствия и reason code обязательны. Для обычного решения требуется хотя бы одна Policy revision.
4. Canonical representation сортирует ссылки по Ref и Revision, нормализует списки EffectiveConstraints и explain fields; одинаковый результат Evaluator даёт одинаковый Plan digest независимо от порядка, возвращённого хранилищем.
5. Version 0 сохраняет прежние одиночные поля только для чтения существующих Plan и проверки их прежнего canonical digest. Version 0 не может представлять новый сценарий отсутствия Policy или несколько агрегатов. Новые Plan должны использовать version 1.
6. Нельзя синтезировать ID или revision. Любой неизвестный формат, смешение полей разных версий или неполный результат оценки приводит к отказу.
7. Политики остаются ограничениями, а не источником Grants, Delegations или credentials. Нижестоящий уровень не может расширять вышестоящие разрешения; итоговое решение фиксирует все использованные ревизии для аудита и последующей проверки.

## Отклонённые альтернативы

- Фиктивная Policy для заполнения обязательного одиночного поля: скрывает отсутствие факта и создаёт ложную provenance.
- Хранение только самой строгой/последней Policy: теряет explainability и revisions, необходимые для проверки Plan.
- Перевод старых Plan в новую модель с выдуманными ссылками: меняет смысл и digest сохранённых документов.
- Неявное прочтение version 0 как version 1: допускает неоднозначную интерпретацию persisted state.

## Последствия

- Plan validation и canonicalization должны проверять и нормализовать versioned reference lists.
- Resolver обязан переносить фактические Policy/Profile/Binding revisions из результата Autonomy Evaluator.
- Persistence продолжает читать старые Plan по исходным полям version 0; неизвестные/повреждённые состояния остаются fail-closed.
- ADR-0044 и ADR-0056 остаются историческими нормативными решениями; это ADR уточняет формат immutable Plan для полной explainability.
