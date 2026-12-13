# Phase 5 — Lane F: Integrated Acceptance and Independent Security Validation

## Цель

Провести финальную независимую проверку Phase 5 на актуальном `refactor` после интеграции Lane A, B, C, D0, D1, D2 и D3. Это не новая функциональная lane и не разрешение включать Kubernetes write Action.

Задача — доказать, что все части работают как единая система Web/Desktop, найти межкомпонентные дефекты, собрать проверяемые acceptance evidence и дать однозначный вердикт: готов ли кандидат `kubernetes.deployment.scale@1` к отдельному решению о production allowlist.

**Production allowlist обязан остаться пустым на протяжении всей этой задачи.**

## Базовые PR и архитектурные контракты

Проверить фактически интегрированный код, а не доверять описаниям PR:

- Lane A — PR #369: Action Catalog contract.
- Lane B — PR #372: typed Kubernetes Scale adapter.
- Lane C — PR #370: shared Engine / SecurityGate / Plan-bound RBAC contract.
- Lane D0 — PR #383: Organization-owned execution authorization / ADR-0071.
- Lane D1 — PR #373: Plan-bound identity, credentials and RBAC reviewer.
- Lane D2 — PR #384: Web runtime integration.
- Lane D3 — PR #382: Desktop runtime integration.

Основные ADR: 0043, 0044, 0045, 0046, 0047, 0052, 0063, 0064, 0066, 0067, 0068, 0071. Если текущий код или ADR расходится с этим списком, зафиксировать конкретное расхождение.

## 1. Git и scope

1. Начать с актуального `refactor`; записать точный HEAD SHA.
2. Убедиться, что перечисленные PR действительно находятся в истории `refactor`, и определить фактические merge commits.
3. Проверить, что рабочее дерево/ветка не содержат незавершённых Phase 5 изменений, не вошедших в PR.
4. Создать отдельную ветку от актуального `refactor`, PR направить в `refactor`; не выполнять merge самостоятельно.
5. Не делать массовый рефакторинг и не менять Phase 4 persistence, Run/Step state machine, leases/fencing, Critical Audit semantics или recovery protocol.

## 2. Production allowlist — абсолютный запрет на включение

Проверить по фактическому production composition:

- `production.Production().Len() == 0`;
- `kubernetes.deployment.scale@1` отсутствует в production allowlist;
- ни Web, ни Desktop production constructor не подменяет пустой registry;
- test registry seam доступен только из тестов и не может быть активирован production configuration;
- нет другого пути к `UpdateScale`/Scale API в обход общего Engine, SecurityGate, Plan-bound provider и typed adapter;
- нет активного fallback на interactive Kubernetes connection, user kubeconfig, default ServiceAccount или другой credential source.

Добавить/усилить архитектурные тесты, если существующие проверки не доказывают эти свойства. Не добавлять Action в registry и не создавать feature flag для его включения.

## 3. Сквозная проверка общей цепочки

Проследить фактический runtime path отдельно для Web и Desktop:

Authenticated user request → committed Plan + exact digest → Approval → trusted Assisted Run provenance → durable Run/Step → Worker → shared SecurityGate → Plan-bound identity and credential → Plan-bound Kubernetes RBAC reviewer → ActionPreflight → typed Scale adapter → independent fresh-read verification → Critical Audit outcome → final Step/Run state.

Для каждого перехода указать конкретные production constructors, интерфейсы и файлы. Убедиться, что Web и Desktop используют один и тот же Engine, SecurityGate, production registry и typed adapter semantics; runtime-specific code поставляет только доверенные факты и owner/identity resolution.

## 4. Identity, ownership, grants и delegation

Проверить, что на обоих runtime независимо и без подмены разрешаются:

- Plan Owner / tenant;
- authenticated initiating user;
- Execution Principal и его реальный owner;
- CredentialBinding owner, exact binding reference/revision и credential version;
- Kubernetes Cluster Owner;
- execution authority, подтверждённая соответствующим Grant или Delegation.

Обязательные свойства:

- Plan.Owner не используется как Principal Owner, Binding Owner или Cluster Owner.
- Organization-owned Cluster + ServicePrincipal требует явный scoped Organization Grant.
- Team-owned Cluster + ServicePrincipal требует Grant и Team Delegation.
- TeamPrincipal остаётся в пределах своей Team.
- Organization Admin / членство / создатель Plan не дают неявного доступа к Team resources.
- Отзыв или изменение Grant/Delegation, Principal, Binding или Cluster ownership до dispatch блокирует выполнение.
- Web и Desktop применяют одинаковую authorization matrix.

Проверить, что все эти security facts участвуют в требуемых revision/fence/commit/execution revalidation механизмах и не обходятся через устаревший Plan.

## 5. Approval и Assisted provenance

Для каждого runtime проверить:

- Run создаётся только по явному аутентифицированному запросу пользователя;
- provenance привязан к точным Run, tenant, actor, committed Plan ID и digest;
- frontend/UI boolean не является доказательством Assisted intent;
- Approval привязан к точным Plan ID/digest, Action ID/version, target snapshot, execution identity/credential binding и требуемому risk context;
- approver separation/quorum, expiry и revocation действительно проверяются;
- изменение любого значимого факта после Approval и до dispatch приводит к отказу;
- worker опирается на сохранённые доверенные provenance/facts, а не на живую HTTP/UI session.

## 6. Kubernetes RBAC и Plan-bound credentials

Убедиться, что reviewer и typed adapter используют один и тот же exact Plan-bound identity tuple:

- ClusterID;
- PrincipalRef;
- PrincipalRevision;
- CredentialBindingRef;
- CredentialBindingRevision;
- CredentialVersion.

Проверить точный набор SelfSubjectAccessReview permissions:

- `apps/deployments`: `get`;
- `apps/deployments/scale`: `get`, `update`;
- `autoscaling/horizontalpodautoscalers`: `get`, `list`.

Любой deny, missing, duplicate, extra, malformed, timeout, unavailable или ambiguous result должен блокировать dispatch. Нельзя использовать `kubectl auth can-i`, Role YAML heuristics или interactive user credentials вместо проверки фактической execution identity.

## 7. Action-specific Scale contract

Проверить реализацию и тесты `kubernetes.deployment.scale@1`:

- точный API Group/Version/Resource и subresource `deployments/scale`;
- target identity включает ClusterID + Group + Version + Kind + Resource + Namespace + Name + UID;
- ResourceVersion используется как отдельное concurrency precondition;
- input schema strict, unknown fields rejected, int/range/overflow/cross-field limits validated;
- expectedReplicas проверяется по свежему состоянию;
- изменение ограничено одним Deployment и одним namespace, пределы replicas/delta соблюдаются;
- HPA target проверяется непосредственно перед dispatch; HPA exclusion — только dispatch precondition, не lock;
- после mutation выполняется независимый fresh GET и проверяются тот же UID и точное spec.replicas;
- успех не означает rollout completion, Pod readiness или постоянство значения после HPA/controller reconciliation;
- нет generic patch/update/apply, retry middleware, automatic retry после ambiguous dispatch или automatic rollback.

Проверить все существенные ошибки: stale UID/RV, delete/recreate, HPA появление/изменение, API error, timeout, lost response, credential revocation, process interruption, read-back failure и conflicting postcondition.

## 8. Audit и Phase 4 invariants

Проверить по реальному Engine path:

1. durable Step/Attempt intent;
2. подтверждённый Critical Audit intent;
3. финальный SecurityGate revalidation;
4. lease/fencing/cancellation boundary;
5. только затем вызов typed adapter;
6. independent verification;
7. Critical Audit outcome;
8. только после подтверждённого outcome — окончательный Step/Run state.

Failure/unknown Audit intent не должен приводить к вызову adapter. Ambiguous dispatch/outcome не должен превращаться в success и не должен автоматически повторять mutation. Не менять существующую модель unknown/reconciliation.

## 9. Требуемые интеграционные и negative tests

Провести инвентаризацию уже существующих тестов и добавить только недостающие сквозные проверки. Не дублировать тесты ради количества.

Минимально доказать для Web и Desktop:

- успешный test-only end-to-end execution path через production composition, используя только test registry seam;
- одна и та же identity/credential version для RBAC и typed adapter;
- exact Approval/provenance validation;
- grant/delegation revoke и owner mismatch блокируют dispatch;
- RBAC denied/unavailable/incomplete блокирует dispatch;
- Target Snapshot/UID/RV mismatch блокирует dispatch;
- HPA precondition блокирует dispatch;
- Critical Audit intent failure/unknown блокирует adapter;
- post-mutation fresh-read mismatch не становится success;
- ambiguous dispatch не приводит к повторной mutation;
- production registry остаётся пустым в обоих runtime.

Где один runtime имеет тест, а другой нет — добавить эквивалентный тест либо обосновать, почему проверка действительно общая и runtime не может её обойти.

## 10. CI и evidence

Запустить и зафиксировать результаты обязательных repository checks на одном и том же candidate HEAD:

- Go build, vet, unit и race tests;
- Windows build/tests в пределах поддерживаемого workflow;
- PostgreSQL 16 integration с обязательным no-skip guard;
- frontend tests/typecheck/build;
- Web/Desktop E2E;
- Credential integration;
- Firefox/CSP E2E;
- CodeQL и dependency/security scans;
- все required verified-tree / release gates.

Не объявлять workflow успешным, если он skipped, не запущен или относится к другому HEAD. В отчёте привести run IDs/ссылки и exact commit SHA.

## 11. ADR и временные prompts

После фактического подтверждения:

- обновить ADR-0071 с In Progress на Implemented только если все его критерии реально выполнены на интегрированном `refactor`;
- обновить Phase 5 status/evidence в ADR-0052, перечислить принятые lane commits/PRs и точные тестовые evidence;
- не объявлять Phase 5 Implemented только потому, что все lanes merged;
- оставить Phase 5 production allowlist пустым до отдельного решения;
- после принятия lane и фиксации evidence удалить завершённые временные prompts Phase 5 из `docs/prompts/phase-5/`, сохранив только prompts для реально оставшейся работы. Не удалять документы до того, как их содержимое/результаты отражены в ADR.

## 12. Если найдены дефекты

Не исправлять крупные проблемы незаметно в рамках Lane F.

Для каждого blocker:
- точный файл/функция и сценарий;
- почему это нарушает ADR;
- воспроизводящий тест;
- минимальный corrective PR scope;
- какие lane owners должны исправить.

Допускаются только небольшие тестовые/документационные исправления в пределах Lane F. Любое production behavior change, новый permission contract, новая identity semantics или изменение Phase 4 требует отдельного согласованного задания и PR.

## 13. Запрещено

- включать Scale в production allowlist;
- добавлять другие write Actions;
- Autonomous execution, schedules, policy-triggered Runs;
- generic Kubernetes writer, shell/kubectl/scripts, dynamic plugins;
- automatic retry после ambiguous dispatch;
- automatic rollback/compensation;
- Desktop daemon;
- ослаблять Approval, grant/delegation, RBAC, audit или target checks ради прохождения тестов;
- менять Phase 4 persistence/state machine/leases/fencing/audit/recovery без отдельного доказанного дефекта и review.

## 14. Формат итогового отчёта

Отчёт должен содержать:

1. base/head SHA и список интегрированных PR/merge commits;
2. verdict отдельно по Web, Desktop и общему Engine;
3. таблицу всех 14 Phase 5 exit criteria: Accepted / Blocked / Not Applicable с evidence;
4. ссылки на ключевые production code paths и тесты;
5. полный CI evidence по exact HEAD;
6. все residual limitations;
7. подтверждение `production.Production().Len() == 0`;
8. чёткий вывод: готов ли Scale к отдельному allowlist decision или какие конкретно corrective PR необходимы.

**Не включать Scale в allowlist и не выполнять merge.** Если все gates пройдены, остановиться после независимого заключения и дождаться отдельного решения владельца репозитория.
