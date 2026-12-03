# ADR-0045: Atomic Plan Commit и согласованность Revision

- Статус: In Progress
- Дата: 2026-11-28
- Связано: ADR-0035, ADR-0037, ADR-0038, ADR-0040…0044; ADR-0035…0038

## Контекст

Authorization Evaluate и последующий Plan Commit разделены во времени. Между ними могут измениться Delegation, Grants, Principal/Identity state, ownership, Target Group, Action Catalog или Autonomy Policy. Простое повторное чтение каждого источника перед записью Plan не устраняет TOCTOU: факт может измениться сразу после чтения и до commit.

Lane C фиксирует наблюдавшуюся DelegationRevision в GrantDecision, но сам по себе этот механизм не закрывает race до Plan Commit. Аналогичные версии нужны для других изменяемых security-relevant facts.

## Решение

1. Вводится единая семантическая операция `CommitPlan`. Её успешная запись является linearization point, в котором immutable Plan и весь его revision vector принимаются как согласованное решение.
2. Revision vector включает все применимые изменяемые факты, как минимум:
   - Principal/Identity и CredentialBinding revisions;
   - Grant и Delegation revisions;
   - trusted Ownership revision;
   - Target Group revision и Target Snapshot binding;
   - Action Catalog revision и конкретные Operation/Action versions;
   - Autonomy Policy/Profile revisions;
   - остальные action-specific authorization/precondition versions.
3. Revision должен исходить от владельца соответствующего домена. Его нельзя вычислять на клиенте, копировать из устаревшего cache или подменять временем чтения.
4. Каждый домен, владеющий mutable security-relevant fact, обязан предоставить проверяемый механизм version validation, который может участвовать в commit protocol. Обычная последовательность «прочитать текущую версию → затем независимо сохранить Plan» не считается атомарной.
5. Backend обязан обеспечить один из двух доказуемых вариантов:
   - все участвующие revision guards и immutable Plan фиксируются/проверяются в одной атомарной consistency boundary (например, одной транзакции PostgreSQL или сериализованной durable операции File Store); либо
   - используется эквивалентный domain-owned fencing/reservation protocol, при котором конкурентная мутация не может пройти незамеченной относительно commit point.
6. Мутация исходного доменного факта обязана атомарно обновлять его revision guard. Если источник не может участвовать в выбранном consistency protocol, Plan Commit для зависящего от него защищённого действия завершается отказом. Нельзя объявлять глобальную атомарность, если фактически есть только последовательные независимые проверки.
7. CommitPlan выполняет tenant-scoped validation и CAS по ожидаемому revision vector. Любое несовпадение, отсутствие версии, ambiguity или недоступность источника приводит к отказу без сохранения исполнимого Plan.
8. Для Desktop допустима сериализованная single-process реализация с durable journal/atomic replacement; она не обещает multi-process coordination. Для Web/PostgreSQL требуется транзакционная/условная фиксация, пригодная для HA и конкурентных реплик.
9. CommitPlan не создаёт распределённую транзакцию с Kubernetes API и не обещает, что внешние факты останутся неизменными после commit. Перед каждым side effect Run Engine повторно проверяет текущие authorization, policy, identity, delegation и target preconditions согласно ADR-0046/0047.
10. Ошибка проверки не должна приводить к частично сохранённому исполнимому Plan. Сохранённый Plan либо полностью committed с revision vector, либо отсутствует/имеет неисполняемый rejected outcome.

## Альтернативы

- Доверять результату Evaluate без проверки на Commit.
- Повторно читать все данные последовательно и считать это атомарностью.
- Использовать один TTL cache или timestamp вместо domain revisions.
- Разрешить commit при недоступности одного источника.
- Заявить распределённую транзакцию между PostgreSQL/File Store и Kubernetes API.

Все варианты отклонены как неспособные доказать отсутствие TOCTOU или создающие ложную гарантию атомарности.

## Последствия

- Нужен отдельный implementation design с конкретным протоколом revision guards для File и PostgreSQL.
- До доказательства linearizability Plan Commit нельзя считать готовым для mutating operations.
- Contract tests должны моделировать конкурентные изменения каждого revision source между Evaluate и Commit.
- Отзыв/изменение после Commit всё равно блокирует последующие side effects через revalidation; immutable Plan не является бессрочным разрешением.

## Конкретный протокол Revision Fence для Phase 3

### Общая семантика

1. Revision vector остаётся точным описанием версий конкретных объектов. Дополнительно вводится **Organization Revision Fence** — монотонная версия области согласованности, охватывающая все mutable security-relevant facts соответствующей Organization. Для Desktop/File используется отдельный локальный fence с областью `local`.
2. Fence намеренно coarse-grained в первой реализации: любое изменение Target Group/ownership, Policy/Profile/Binding, Principal/Identity/CredentialBinding, Grant/Delegation или другого факта, влияющего на authorization/effective policy/target scope, увеличивает соответствующий fence. Это может чаще отклонять конкурентный Commit, но не допускает незамеченного изменения. Более мелкое разбиение — отдельная оптимизация, не часть Phase 3.
3. Fence revision включается в revision vector и canonical Plan digest. Отсутствие fence, невозможность доказать покрытие источника или неизвестная версия обязательного факта означает отказ Commit (fail closed).
4. Fence — механизм сериализации изменений, а не замена предметным revisions. Plan по-прежнему фиксирует ID и revision каждого конкретного источника, чтобы объяснять, какие именно решения были приняты.

### PostgreSQL / Web

5. Для каждой Organization существует строка fence в общей БД. Любая транзакция, изменяющая охватываемый факт, обязана обновить fence в той же транзакции, что и сам факт. Нельзя обновить доменную запись, а fence — отдельным запросом/транзакцией.
6. CommitPlan выполняется в одной транзакции PostgreSQL: блокирует fence строку в режиме, несовместимом с изменением fence; читает и проверяет все источники и ожидаемые revisions; проверяет Target Snapshot и актуальные policy/authorization facts; затем записывает immutable Plan и уникальную idempotency запись. Проверка и запись имеют один linearization point.
7. Все writer paths должны участвовать в протоколе. Предпочтителен DB-enforced механизм (например, триггеры/общий transaction helper), если он гарантирует обновление fence для каждого insert/update/deactivate и не допускает обхода. Для каждой охватываемой таблицы/домена должен быть тест, доказывающий, что изменение меняет fence в той же транзакции.
8. Конкурентный writer и CommitPlan сериализуются на fence. Если writer завершился до получения fence CommitPlan, commit видит новую revision и отклоняет устаревший vector. Если CommitPlan получил fence первым, writer не может завершить изменение до commit; Plan фиксирует согласованное состояние до этой мутации.
9. CommitPlan не полагается на последовательное чтение без блокировки, на timestamps, TTL cache или последующую повторную проверку как на доказательство атомарности. Использование только независимых row locks без fence, покрывающего отсутствующие/новые записи (phantom changes), недостаточно.

### Desktop / File

10. File implementation использует один shared per-store Revision Coordinator, общий для всех экземпляров Target, Autonomy, identity/grant/delegation и Plan services в рамках процесса. Все охватываемые мутации получают его эксклюзивную блокировку до изменения доменного файла и удерживают её до подтверждённой durable записи.
11. CommitPlan получает ту же эксклюзивную блокировку, сверяет весь revision vector/fence, атомарно и durable записывает Plan вместе с idempotency record, и только после этого освобождает блокировку. Все участвующие backend'ы обязаны быть созданы с одним coordinator; отдельные локальные mutex'ы доменов не заменяют его.
12. File гарантия ограничена одним процессом Desktop, как и остальные File backend guarantees. Multi-process coordination или Desktop daemon не вводятся. Если сервис не может доказать, что все writer paths используют общий coordinator, CommitPlan возвращает unavailable и не создаёт committed Plan.

### Idempotency, audit и неизвестный исход

13. Каждый CommitPlan требует непредсказуемый или устойчивый idempotency key в tenant scope и canonical request digest. Уникальность пары tenant + key обеспечивается самим Plan backend.
14. Idempotency record хранит tenant scope, key, canonical request digest, Plan ID и ссылку на исходный Critical Audit Event/Mutation. Повтор с тем же key и тем же digest находит тот же committed Plan; повтор с тем же key, но другим digest возвращает conflict. Повтор никогда не создаёт второй Plan и не повторяет commit mutation.
15. Critical Audit intent записывается durable до CommitPlan. Plan, revision fence check и idempotency record фиксируются атомарно. После commit записывается durable outcome. Если outcome не подтверждён, вызывающий получает `audit.ErrOutcomeUnknown`. Повтор по тому же idempotency key не выполняет commit повторно: он находит исходный Plan и обязан завершить/подтвердить outcome именно исходного Audit Event. Пока outcome не подтверждён, вызывающий снова получает `audit.ErrOutcomeUnknown`, а не Plan как успешный результат. Автоматический повтор commit без такой сверки запрещён.
16. Ошибка до commit не оставляет committed Plan. Неизвестный результат commit не интерпретируется как отказ или успех: запрос разрешается по idempotency key. Plan Commit не вызывает Kubernetes API и не выполняет Action.

### Ограничения Phase 3

17. В Phase 3 разрешены только источники revisions, для которых доказано участие в Fence. Любой неподключённый обязательный источник блокирует commit; нельзя временно исключить Principal/Identity/Grant/Delegation из vector ради упрощения.
18. Успешный Commit фиксирует согласованное решение на момент commit, но не даёт бессрочного права на исполнение. Phase 4 и последующие фазы обязаны повторно проверять текущие authorization, policy, identity, delegation и action-specific target preconditions непосредственно перед side effects.
19. Acceptance tests обязаны моделировать writer-before-commit, commit-before-writer, конкурентное создание/удаление policy/binding (phantom), изменение Target Group, grant/delegation и identity, сбой до/после durable commit, потерю audit outcome, повтор с тем же/другим idempotency digest, а также File coordinator bypass.

## Статус реализации

**In Progress — File persistence foundation реализована; Phase 3 production integration и PostgreSQL Revision Fence остаются незавершёнными.**

### Реализовано и проверено

- File Revision Coordinator: единый coordinator на экземпляр File store, общий для участвующих Target, Autonomy, Identity, Authorization, CredentialBinding и Plan persistence компонентов.
- Durable File Journal с восстановлением после прерывания процесса, проверкой целостности и fail-closed поведением при неоднозначном/повреждённом состоянии.
- Атомарная durable запись Plan и tenant-scoped idempotency record.
- Approval persistence с атомарной проверкой переходов revoke согласно контракту ADR-0044 и последующим уточнениям Phase 3.
- Approval Critical Audit recovery: стабильные идентификаторы логической операции, поиск исходного Intent, отсутствие повторного Intent после сбоя до receipt, reconciliation исходного Outcome после durable receipt; неразрешимое состояние остаётся fail-closed через `audit.ErrOutcomeUnknown`.
- Windows runtime coverage для File Journal, Plan File Store и phase3file; интеграционные тесты сериализации реальных repository writers и CommitPlan read boundary.
- Проверки после merge PR #336: CI, Windows runtime tests и CodeQL завершились успешно.

### Осталось

- **Lane D:** production integration Plan Service и TrustedPlanFactsResolver в Web/Desktop composition, с доказательством полного dependency graph и fail-closed поведения для отсутствующих источников.
- **PostgreSQL:** Organization Revision Fence, транзакционная сериализация всех охватываемых writer paths, чтение trusted facts и атомарная запись Plan/idempotency в одной транзакции.
- Проверка полного Phase 3 production path после завершения интеграции; до этого нельзя считать Phase 3 или весь ADR полностью реализованными.

File implementation не даёт multi-process гарантий и не означает, что Web/PostgreSQL путь готов. Статус ADR станет Implemented только после завершения и проверки оставшихся частей.
