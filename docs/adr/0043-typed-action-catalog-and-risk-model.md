# ADR-0043: Typed Operation/Action Catalog и модель риска

- Статус: Implemented (2026-12-26)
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

## Phase 5 architecture freeze — Restricted Assisted Writes (2026-12-10)

This section freezes the catalog contract for Phase 5. It does not register an Action, create an adapter, or enable the production execution allowlist.

### 1. Mutating Action eligibility

1. A mutating Action is executable only when all of the following are true: its exact immutable Action ID/version is present in the committed Plan's catalog revision; its complete typed definition passes catalog validation; a production adapter for that exact ID/version is explicitly registered; the exact ID/version is explicitly present in the production allowlist; and ADR-0044, ADR-0046, ADR-0047 and ADR-0052 gates are satisfied. Catalog membership is not execution permission.
2. Phase 5 is Assisted-only. Every Run follows an explicit user request. Autonomous execution, policy-triggered execution, schedules and periodic triggers are prohibited, even if a Plan contains policy/profile revision references.
3. The Action definition must bind the exact Kubernetes API Group, Version and Resource, allowed Kind, scope, target cardinality and immutable target identity. Kind-to-resource pluralization, name-only targets, selectors evaluated during execution and dynamic target expansion are prohibited.
4. The typed input schema must reject unknown fields, wrong JSON types, fractional integers, overflow, out-of-range values, ambiguous encodings and invalid cross-field combinations. Defaults, if any, are normalized before Plan digest calculation; a safety-critical expected-current value must not be silently defaulted.
5. The definition separately identifies Kubron actor permission, exact technical grant/delegation, Kubernetes RBAC verbs, cluster capability requirements and execution identity. None substitutes for the others.
6. Risk, blast-radius limits, budgets, approval requirements, action-specific preconditions, expected postconditions, retry classification, verification and recovery are immutable catalog metadata. The caller/UI cannot lower risk, widen scope or choose a weaker verification path.
7. Every mutation is one typed API operation with bounded scope. Generic patch/update/delete, arbitrary manifests, arbitrary command execution and dynamically loaded executable definitions are not catalog Actions.

### 2. Infrastructure inventory and first allowlist decision

The Phase 4 production Action allowlist remains empty. No currently existing Kubernetes write method qualifies as a Phase 5 production adapter on the existing production execution interfaces:

- `internal/opsplatform.Reader` is read-only. Its `Get`/`List` surface is not a write contract.
- `internal/opsplatform` allowlisting describes read operations and does not provide a plan-bound writer.
- Existing `internal/k8s.Manager` methods such as `ScaleDeployment`, `RestartDeployment`, `RollbackDeployment`, `ApplyYAML`, `Delete`, `EvictPod` and `DrainNode` use the interactive Manager/active-connection path and are not adapters bound to the committed Plan's immutable Target Snapshot, Execution Identity, credential binding, SecurityGate, Critical Audit and Engine verification lifecycle.
- The Phase 4 Engine and production registry deliberately fail closed for mutating Actions.

Therefore the first production write allowlist for this architecture freeze is **empty**. This is a deliberate decision, not an implementation omission. No Action definition or production registration is added by this ADR.

### 3. Single implementation candidate for a later allowlist review

The only candidate recommended for a focused implementation spike is `kubernetes.deployment.scale@1`. It is **not approved for the Phase 5 production allowlist** by this ADR and must remain non-executable until a dedicated adapter and all action-specific gates are implemented and independently reviewed.

| Contract field | Candidate contract |
|---|---|
| Stable Action ID / Version | `kubernetes.deployment.scale` / `1` |
| Kubernetes API | Group `apps`, Version `v1`, Resource `deployments`; mutation subresource `deployments/scale` |
| Allowed Kind / scope | `Deployment`; one exact namespace-scoped object; exactly one target |
| Kubron permission | Existing `operate` permission (the current permission model describes scale as an operate action); exact technical Operation/Action grant and any required delegation remain separately mandatory |
| Kubernetes RBAC | `get` on `deployments`; `get` and `update` on `deployments/scale`; `get`/`list` on `horizontalpodautoscalers` in the same namespace if the HPA exclusion precondition is used |
| Risk / blast radius | Medium candidate risk; one Deployment, one namespace, one scale mutation; no multi-target or cross-cluster use |
| Approval | Mandatory; one approval decision at minimum; proposer and approver must be distinct; expiry and revocation are checked again before dispatch |
| Retry class | `retry-after-reconciliation`; no automatic retry after a possibly dispatched request |
| Verification | Independent fresh GET of the exact Deployment; verify unchanged UID and `spec.replicas == requested replicas`; API success is not sufficient |
| Recovery | Unknown after ambiguous dispatch; fresh reconciliation only; no automatic compensation |

Candidate input schema (design proposal, not a registered catalog definition):

```json
{
  "type": "object",
  "properties": {
    "expectedReplicas": {
      "type": "integer",
      "minimum": 1,
      "maximum": 10
    },
    "replicas": {
      "type": "integer",
      "minimum": 1,
      "maximum": 10
    }
  },
  "required": ["expectedReplicas", "replicas"],
  "additionalProperties": false
}
```

Additional cross-field rules: absolute change is at most three replicas; target count is one; zero replicas and omitted expected value are rejected. The proposed numeric caps are initial conservative guardrails and must be validated by the action-specific security review before implementation.

Action-specific preconditions: exact ClusterID and tenant ownership; exact `apps/v1` `deployments` Resource and Deployment Kind; namespace/name/UID match the immutable Target Snapshot; fresh current object is not deleting; current replica count equals `expectedReplicas`; the change stays within the stated bound; no HorizontalPodAutoscaler targets this Deployment; and the observed resource version is still current at the write boundary. A fresh read and the actual write must use a concurrency-safe API contract. If the adapter cannot prove that a stale read or delete/recreate race cannot mutate a different UID, this candidate remains excluded.

Expected postcondition is only the desired replica count on the same Deployment UID. Pod readiness, rollout completion and application health are not implied and are not success criteria for this Action. Verification must use a new API read, not the Scale object returned by the mutation call.

#### HPA and controller concurrency semantics

The HPA exclusion is a dispatch precondition, not a durable lock on the Deployment's replica count. The adapter must perform a fresh check and deny dispatch when a HorizontalPodAutoscaler currently targets the Deployment. However, Kubernetes does not provide an atomic transaction spanning the Deployment scale subresource and the HPA resource: an HPA can be created or changed after the check, and a controller can subsequently reconcile the replica count. A Deployment resourceVersion precondition protects the Deployment write from a stale Deployment version; it does not serialize that write against HPA creation or updates.

Accordingly, the Action's postcondition and independent verification have point-in-time semantics: they establish that, at verification time, the same Deployment UID has the requested `spec.replicas`. They do not promise that this value remains stable after verification, prevent a later controller reconciliation, or guarantee a particular number of running/ready Pods. The Action must not claim persistent scaling or rollout completion. If product requirements demand a replica count that remains fixed despite HPA/controller activity, `kubernetes.deployment.scale@1` must remain excluded until a separate safe contract is designed; this Action must not attempt to disable, modify or bypass an HPA.

The candidate is narrowly scoped and has a measurable postcondition, which makes it preferable for a future first implementation. It is not safe to enable merely because client-go exposes `GetScale`/`UpdateScale`: the existing Manager method uses the active interactive connection, does not implement the Engine's immutable Plan-bound execution contract, and does not independently verify the postcondition.

### 4. Explicit exclusions

- Deployment restart is excluded: the existing path uses a patch against a name-scoped target and lacks the Phase 5 immutable UID-bound mutation/verification contract.
- Deployment rollback is excluded: revision selection, ownership and the actual resulting PodTemplate require a separate typed contract and blast-radius analysis.
- Pod eviction is excluded: Pod recreation, controller ownership, PodDisruptionBudget and disruption semantics need a dedicated contract.
- Generic YAML apply, generic patch/update/delete and arbitrary scripts are prohibited, not deferred allowlist candidates.

### 5. Registry invariant

The production registry and SecurityGate must both fail closed. An Action absent from the explicit allowlist, an unknown version, a catalog-known Action without an adapter, or an adapter whose contract does not match the Plan is denied before dispatch. Test-only registry constructors and adapters must not be reachable from production composition. No dynamic plugin loading or runtime registration path is introduced.


## Phase 6 production allowlist decision — 2026-12-26

The project owner approves `kubernetes.deployment.scale@1` as the first Web production execution Action and the first Autonomous canary, subject to the narrow exception and all enforcement gates recorded in ADR-0073. Its catalog classification remains **Medium** (score 40); the risk is not relabeled to Low. The Phase 5 freeze above remains historically accurate: it did not approve this Action for Phase 5. This Phase 6 decision authorizes only the existing exact typed contract and does not approve restart, rollback, eviction, generic apply/patch/delete, additional targets or other Actions.

Production registration is constructed only by the Web Plan-bound runtime after it has created the trusted Plan identity resolver, credential-bound client provider and immutable Target Snapshot resolver. Desktop and non-Plan-bound runtime compositions remain without mutating Actions. The existing HPA point-in-time limitation, exact UID verification, bounded replica inputs, approval, RBAC, Critical Audit, Unknown/no-blind-retry semantics and all ADR-0073 Phase 6 gates remain mandatory.
