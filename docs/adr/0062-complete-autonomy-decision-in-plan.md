# ADR-0062: Полный снимок Autonomy Decision в immutable Plan

- Статус: Implemented (2026-12-06)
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
8. Для операции с несколькими Actions сохраняется отдельный полный evaluator result для каждой точной пары Action ID/version. Операционный итог является ограничительной композицией результатов; оценка только первого Action запрещена. Canonicalization сортирует per-Action результаты по ID и version.
9. Каждый новый TargetSnapshot обязан содержать точное Kubernetes API Resource имя наряду с Group/Version/Kind. Resource нельзя выводить из Kind. Старые snapshots без Resource продолжают читаться для совместимости, но не допускаются к новой object-level authorization; новые resolution без Resource считаются incomplete.
10. IdentityBinding нового Plan фиксирует также версию credential record. Revision binding и версия зашифрованной credential-записи — разные доменные факты и не заменяют друг друга.
11. Discovery Policy/Profile/Binding должен быть полным owner-scoped снимком под общим Revision Coordinator. Отсутствие list capability, частичный результат или недоступность источника не эквивалентны пустому набору политик.
12. Desktop ownership читается через RevisionedClusterStore под тем же shared coordinator, что и Target, Autonomy, Identity, Authorization, Credentials и Plan. Cluster catalog writers обязаны использовать тот же адаптер; fence revision записывается в Plan revision vector. Незащищённый writer означает отказ зависимого Plan.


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


## Статус реализации

Решение реализовано для Desktop/File и Web/PostgreSQL. Новые Plans используют PolicyDecision v1 с полными отсортированными наборами Policy/Profile/Binding revisions, per-Action provenance и ограничительной композицией. Отсутствие применимой Policy представлено явно как `NoApplicablePolicy=true`, `Decision=Observe`, `Allowed=false` и `MutatingAllowed=false`: Observe сохраняет диагностическое решение, но не разрешает выполнение или автономное выполнение. Legacy v0 остаётся доступным только для чтения и проверки прежнего digest.

Проверки включают canonicalization/digest и совместимость v0, отсутствие/неполноту policy facts, сохранение per-Action решений, композицию Organization и Team Policy, а также production PostgreSQL Web lifecycle через реальную композицию App/session и PostgreSQL 16.

Дополнительная production integration regression на PostgreSQL 16 подтверждает точную авторизацию целевого кластера: Web-пользователь имеет только read на активном кластере A и `PermOperate` на целевом кластере B; реальный Target resolver сохраняет TargetSnapshot для B. CreatePlanDraft, UpdatePlanDraft и CommitPlanDraft успешно выполняются при активном A и после переключения активного кластера на несвязанный C. Переключение не даёт operate на C и не отнимает доступ к B. После отзыва `PermOperate` на B следующая защищённая операция Plan отклоняется.
