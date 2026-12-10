# Phase 5 — Lane A: Built-in Action Catalog contract for Deployment Scale

## Назначение

Реализовать только trusted typed definition для первого Phase 5 candidate:

- Action: `kubernetes.deployment.scale@1`
- Operation: `kubernetes.deployment.scale@1` (одна Operation, содержащая ровно этот Action)
- Base: актуальный `refactor`, на момент выдачи задания HEAD `b7e784eeb457f87211073cc2806496c2a0af510b`.

Это catalog/domain задача. Она НЕ реализует Kubernetes mutation и НЕ разрешает Action к исполнению.

## Фактическая текущая структура

- `internal/actioncatalog/types.go`: typed definitions, Schema, TargetConstraints, AuthorizationRequirements, ApprovalRequirements, retry/recovery/audit contract.
- `internal/actioncatalog/builtin.go`: `NewBuiltinCatalog()`, сейчас содержит planning-only `incident.open@1`.
- `internal/actioncatalog/catalog.go`: immutable catalog, `ValidateInput`, catalog digest.
- `internal/run/engine/production/registry.go`: Phase 4 production registry намеренно пуст.
- `internal/run/engine/securitygate`: production SecurityGate; не менять в Lane A.

## Scope

Внести изменения только в:

- `internal/actioncatalog/builtin.go`
- `internal/actioncatalog/builtin_test.go`
- `internal/actioncatalog/catalog_test.go`
- дополнительные тестовые файлы внутри `internal/actioncatalog`, если действительно нужны.

Если для строгой typed validation потребуется небольшое изменение `types.go`, `normalize.go` или `catalog.go`, сначала обоснуй его в отчёте и держи изменение строго общим/минимальным. Не меняй другие домены и composition.

## Контракт Action

1. Execution class: `mutating`.
2. Exact Kubernetes target:
   - API Group `apps`, Version `v1`, Resource `deployments`;
   - Kind `Deployment`;
   - namespace-scoped, ровно один объект;
   - Target Snapshot identity обязана содержать UID и точный Resource;
   - требуются точные target identity и resourceVersion на execution boundary.
3. Typed input:
   - `expectedReplicas`: integer, required, 1..10;
   - `replicas`: integer, required, 1..10;
   - unknown fields запрещены;
   - fractional values, overflow, неверные JSON-типы, ноль/отрицательные/значения выше 10 запрещены;
   - абсолютная разница между `expectedReplicas` и `replicas` не более 3.
   - Cross-field rule должна проверяться доверенным catalog validation path при `ValidateInput`, а не оставляться только UI или Kubernetes adapter. Не вводи динамические validators/plugins; используй статический, компилируемый, точечно привязанный к exact Action ID/version механизм.
4. Risk: medium, single Deployment / single namespace / single mutation; destructive=false.
5. Kubron authorization: использовать существующее `operate` permission. Не вводить новое permission.
6. Technical Operation/Action grant и delegation остаются отдельными обязательными checks; catalog definition не выдает их.
7. Kubernetes RBAC metadata:
   - `get` deployments;
   - `get`, `update` deployments/scale;
   - `get`/`list` horizontalpodautoscalers в namespace, если используется HPA exclusion precondition.
   Если текущий catalog contract не умеет точно выразить RBAC verbs/subresource, не выдумывай несовместимое поле: зафиксируй ограничение в итоговом отчёте и предложи минимальный контрактный способ, не меняя permission model.
8. Approval: quorum 1, approver distinct from initiator; approval привязано к Plan/target/risk согласно ADR-0044. Expiry/revocation проверяются позднее execution gate.
9. Preconditions должны иметь стабильные ContractRef для:
   - exact tenant/cluster ownership и Target Snapshot identity;
   - Deployment UID/resourceVersion/current replicas == expectedReplicas;
   - объект не deleting;
   - HPA не target-ит Deployment на момент непосредственно перед dispatch;
   - изменение не более 3 реплик.
10. Postcondition: независимое свежее чтение того же Deployment UID подтверждает `spec.replicas == replicas`. Не обещать Pod readiness, rollout completion или persistent replica count.
11. Retry: `after-reconciliation`; никакого автоматического повторного mutation после ambiguous dispatch.
12. Recovery: manual/fresh reconciliation; без автоматической compensation.
13. Critical Audit обязателен; определить intent/outcome event metadata, согласованную с существующим типом AuditRequirements.
14. Budget: один target, bounded timeout и request budget; разумные конечные значения, без неограниченных значений.

## HPA semantics — обязательное соблюдение ADR-0043

HPA exclusion — только dispatch precondition, а не lock. Kubernetes не дает атомарной транзакции между HPA check и Deployment scale subresource. HPA может появиться/измениться после check; controller может изменить replicas после verification.

Поэтому verification подтверждает requested replicas только в момент независимого чтения. Action не гарантирует сохранение числа реплик после verification, число Ready Pods или rollout. Action не должен отключать, менять или обходить HPA. Если definition/metadata не может выразить эту семантику достаточно ясно, не скрывай проблему: добавь точный contract reference и тесты на него.

## Строгие запреты

- НЕ добавлять adapter, runner, registry entry или production allowlist entry.
- НЕ менять `internal/run`, `internal/plan`, `internal/opsplatform`, `internal/k8s`, Web/Desktop composition.
- НЕ добавлять generic Kubernetes patch/update/delete, arbitrary manifests, shell/kubectl/scripts.
- НЕ менять permissions/grants/delegation model.
- НЕ включать Action в production execution allowlist. После Lane A production registry должен остаться пустым.
- Не менять существующую семантику `incident.investigate@1` / `incident.open@1` и исторические catalog digests.

## Тесты и acceptance criteria

Обязательные тесты:

1. Builtin catalog содержит точную пару Operation/Action и immutable version.
2. Catalog digest детерминирован; повторная регистрация/изменение definition не допускаются.
3. Exact target contract: apps/v1 deployments, namespace scope, one target, UID/resourceVersion required.
4. Input normalization принимает только валидные целые значения; отклоняет unknown fields, wrong types, fractional, overflow, 0, отрицательные, >10.
5. Cross-field delta 0..3 проходит; delta >3 отклоняется через `Catalog.ValidateInput`.
6. Approval quorum/distinct initiator, Critical Audit, retry/recovery и pre/postcondition refs присутствуют и валидны.
7. HPA semantics представлены в доверенном immutable contract metadata, а не только в комментарии/UI.
8. Existing planning-only Action и его legacy/historical behavior не изменились.
9. Никакой production adapter/allowlist registration не появился.

Запусти как минимум:

```bash
go test ./internal/actioncatalog/...
```

Также запусти связанные plan/run tests, если изменялся общий catalog validation path.

## Git

- Создай отдельную ветку от актуального `refactor`, не коммить напрямую в `refactor`.
- PR base: `refactor`.
- Изменения только в перечисленном scope.
- Не мержить PR.

## Отчёт

В PR укажи:
- commit SHA и список файлов;
- точный Action/Operation contract;
- как и где выполняется cross-field validation;
- какие metadata поля уже поддержаны, а каких не хватает;
- тест-команды и результаты;
- подтверждение, что production allowlist остался пустым;
- оставшиеся блокеры для следующего lane.

Если какой-либо пункт нельзя реализовать без нарушения ADR или изменения чужого домена, остановись на этом конкретном пункте и объясни точный конфликт. Не делай permissive fallback и не ослабляй контракт.
