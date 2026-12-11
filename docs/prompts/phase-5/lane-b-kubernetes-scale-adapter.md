# Phase 5 — Lane B: typed Kubernetes Deployment Scale Adapter

## Задача

Реализовать узкий production-кандидат adapter для единственного Phase 5 Action:

- Action ID/version: `kubernetes.deployment.scale@1`
- Kubernetes API: Group `apps`, Version `v1`, Resource `deployments`
- Mutation endpoint: `deployments/scale`
- Kind: `Deployment`
- Scope: ровно один объект в одном namespace одного cluster.

Основа: актуальный `refactor`, в котором уже слит Lane A (PR #369, merge commit `bf018c7180eeebc99e2b3856ec67ef6698387708`). PR создавать в `refactor`. Работать в отдельной ветке, не коммитить непосредственно в `refactor`, не мержить самостоятельно.

Прочитать и соблюдать ADR-0043, ADR-0044, ADR-0046, ADR-0047, ADR-0052, ADR-0066 и ADR-0067. В частности, Phase 5 architecture freeze в ADR-0043/0052 является обязательным контрактом. До начала реализации изучить существующие Engine adapter interfaces, Kubernetes clients, target snapshot/resolver и Phase 4 recovery/verification flow. Не дублировать существующие механизмы.

## Контракт Action из Lane A

Использовать существующую catalog definition без изменения её семантики:

- input: обязательные целые `expectedReplicas` и `replicas`;
- оба значения в диапазоне 1..10;
- неизвестные поля запрещены;
- абсолютное изменение не более 3;
- один точный Deployment target;
- обязательны immutable target identity и UID; ResourceVersion — отдельное concurrency precondition;
- Kubron permission `operate` не является Kubernetes RBAC;
- Approval обязателен, quorum не менее 1, proposer и approver различны;
- Critical Audit обязателен;
- postcondition: независимый fresh read подтверждает тот же UID и `spec.replicas == replicas`;
- retry только после reconciliation; никакого автоматического повторения при неоднозначном dispatch;
- recovery — reconciliation/manual, без автоматической компенсации.

Если текущая реализация Lane A расходится с этим описанием, не переписывать каталог в рамках Lane B: зафиксировать конкретное расхождение и остановиться на нём.

## Зона ответственности и владение файлами

Lane B владеет только:
- `internal/k8s/**` — только узкая реализация, необходимая для этого Action, без изменения существующих interactive Manager semantics;
- новым специализированным пакетом adapter для Deployment Scale, если это нужно по текущей архитектуре;
- тестами этого adapter и Kubernetes mutation/verification поведения.

Lane B НЕ владеет и не изменяет:
- `internal/actioncatalog/**`;
- `internal/run/engine/**`, включая `securitygate/**` и `production/**`;
- Web/Desktop composition, authorization, identity, credential, Plan и Approval services;
- Phase 4 persistence, lease/fencing, state machine, Critical Audit contract;
- ADR и общие execution interfaces.

Использовать существующий typed Engine adapter contract. Lane C владеет всеми изменениями `internal/run/engine/**`, включая возможный узкий read-only ActionPreflight contract. Если Lane C публикует такой интерфейс, реализовать его в своей adapter зоне и согласовать точную сигнатуру с интегратором; не редактировать `internal/run/engine/**` самостоятельно. Если нужного интерфейса ещё нет, не блокировать параллельную работу и не придумывать локальный fork: продолжить независимую часть adapter, затем подключить опубликованный контракт Lane C. Не вводить новый общий writer или generic mutation interface.

## Требования к реализации

### 1. Точная привязка target

Adapter получает только валидированный typed input, immutable Plan-bound target reference и доверенный execution context, предоставленный существующим Engine.

До любого Kubernetes вызова проверить и использовать точную identity:
`ClusterID + API Group + API Version + Kind + API Resource + Namespace + Name + UID`.

Требования:
- Group строго `apps`, Version строго `v1`, Kind строго `Deployment`, Resource строго `deployments`;
- target должен быть namespace-scoped;
- Namespace, Name, UID и ClusterID обязательны;
- UID должен совпасть с UID объекта, полученного из Kubernetes;
- ResourceVersion использовать только как concurrency token, не вместо UID;
- запрещены name-only target, Kind-to-resource pluralization, selector lookup во время исполнения, повторное разрешение/расширение Target Group;
- не выбирать cluster, principal или credentials внутри adapter;
- не использовать ambient active connection или интерактивный `k8s.Manager` как execution identity.

### 2. Preconditions непосредственно перед mutation

Непосредственно перед записью получить свежие данные через доверенный Kubernetes client, созданный для Plan-bound Execution Identity.

Проверить:
1. Deployment существует в точном namespace/name.
2. UID совпадает с immutable Target Snapshot.
3. Объект не находится в процессе удаления.
4. Текущее число replicas равно `expectedReplicas`.
5. Разница между текущим и требуемым значением не превышает catalog limit.
6. Нет HPA, который управляет этим Deployment: проверить HorizontalPodAutoscalers в том же namespace и точное сочетание targetRef API version/kind/name (`apps/v1`, `Deployment`, точное имя). Не использовать labels или эвристики.
7. Использовать актуальный ResourceVersion для optimistic concurrency; конфликт ResourceVersion означает отказ текущей попытки и reconciliation, не автоматический retry.

Проверка HPA — dispatch precondition, а не блокировка и не гарантия отсутствия HPA на всё время операции. Между проверкой и записью возможна гонка; не заявлять атомарную защиту от создания/изменения HPA. Соблюдать точную формулировку ADR-0043: fresh verification доказывает только состояние replicas в момент чтения, не постоянное удержание значения, завершение rollout или готовность Pods.

### 3. Только typed scale mutation

- Использовать Kubernetes typed client и только `deployments/scale` GET/UPDATE (или эквивалентный строго типизированный API).
- Не делать полный Deployment Update, generic patch, JSON merge patch, server-side apply или произвольный manifest apply.
- Не добавлять универсальный метод вроде `UpdateResource`, `PatchObject`, `ApplyYAML` или произвольный writer.
- Mutation должна включать актуальный ResourceVersion для optimistic concurrency.
- Не выполнять скрытые повторы на уровне adapter, client wrapper или transport.
- Не расширять операцию на restart/rollback/evict/delete/другие ресурсы.

### 4. Независимая verification

После вызова mutation выполнить отдельный новый Kubernetes GET точного Deployment:
- не использовать mutation response;
- не использовать cache, pre-mutation object или прежнее наблюдение;
- повторно проверить точную identity и UID;
- подтвердить `spec.replicas == replicas`.

Если объект отсутствует, UID изменился, read недоступен/неоднозначен или replicas не совпадают — не возвращать успех. Возвращать результат в форме, совместимой с текущим Engine verification/reconciliation contract. Не придумывать собственную state machine и не финализировать Run/Step самостоятельно.

API success response — только evidence adapter, не доказательство успешного Step.

### 5. Неоднозначный dispatch и ошибки

- Ошибка до отправки запроса может быть классифицирована как definitive pre-dispatch failure только при наличии доказательства, что запрос не отправлялся.
- Timeout, connection reset, context cancellation после возможной отправки, потеря ответа, decode failure после dispatch и crash — потенциально unknown outcome.
- Никогда не повторять mutation автоматически.
- Не превращать unknown в failed/succeeded по таймеру или по одному HTTP status.
- Adapter предоставляет только action-specific evidence/reconciliation hooks, которые предусмотрены существующим контрактом. Не меняет Engine recovery semantics.
- Не выполнять rollback и не пытаться автоматически вернуть прежнее значение.

### 6. HPA и ограничения гарантии

HPA exclusion проверяется перед dispatch. Это не lock и не обещание, что значение replicas останется неизменным после verification. Не добавлять механизмы, которые скрывают или отключают HPA. Не изменять HPA и не управлять контроллерами.

### 7. Secrets и execution identity

- Credentials разрешаются только существующим доверенным runtime boundary.
- Adapter не принимает credential bytes из Plan, Run, Step, frontend payload или Action input.
- Не писать credentials, tokens, kubeconfig или sensitive response data в logs/errors/evidence.
- Не делать fallback на пользовательскую интерактивную сессию, default kubeconfig или другую credential binding.

## Тесты (обязательны)

Добавить unit/contract tests и, где существующая инфраструктура позволяет, integration tests с Kubernetes API fake/envtest либо текущим проектным test harness.

Покрыть минимум:
- точные Group/Version/Kind/Resource и namespace;
- отказ при пустом/неверном ClusterID, Namespace, Name, UID;
- UID mismatch и delete/recreate с тем же именем;
- deleting Deployment;
- `expectedReplicas` mismatch;
- replicas bounds и delta boundary (включая delta > 3);
- HPA targetRef совпадает — отказ; HPA другого namespace/name/kind/apiVersion — не блокирует;
- ResourceVersion conflict — без автоматического retry;
- mutation выполняется только через `deployments/scale`;
- независимый GET после mutation;
- mutation response не используется как verification;
- verification mismatch, wrong UID, NotFound и read error не дают success;
- timeout/connection loss после возможного dispatch не вызывает вторую mutation;
- отсутствие credentials/неверная binding не вызывает fallback;
- adapter не вызывает interactive Manager и не использует ambient active connection;
- никакого generic write API не появилось.

Проверить вызовы клиента: при отказе любой precondition число mutation calls строго равно нулю.

## Команды проверки

Запустить:
- `go test ./internal/k8s/...`;
- тесты нового adapter package;
- релевантные `go test ./internal/run/engine/...` только для подтверждения совместимости (не менять Engine);
- `go vet` для затронутых пакетов;
- доступные race/integration tests для adapter.

Если тест требует PostgreSQL или cluster integration, не подменять его fake-тестом и не заявлять прохождение; указать, что именно запускалось и что осталось.

## Строгие запреты

- Не добавлять Action в production allowlist.
- Не регистрировать adapter в production composition.
- Не включать mutating dispatch в Web или Desktop.
- Не менять SecurityGate, production registry или Engine.
- Не ослаблять Audit-before-dispatch, fencing, leases, cancellation, recovery, unknown semantics.
- Не добавлять автоматические retries, rollback, schedules, Autonomous Mode, cross-cluster, daemon.
- Не использовать shell, kubectl subprocess, scripts, dynamic plugins или generic Kubernetes writer.
- Не менять Action ID/version/schema/digest и не менять исторические catalog digests.
- Не менять ADR-0043 и другие ADR.

## Git / PR

1. Создать отдельную ветку от актуального `refactor` после Lane A merge.
2. Перед началом зафиксировать SHA базового `refactor`.
3. PR base строго `refactor`.
4. Не включать в PR чужие изменения и не мержить самостоятельно.
5. Если Lane C публикует изменения Engine contract во время работы, rebase на актуальный refactor и использовать только опубликованный контракт; не копировать и не форкать интерфейс локально.

## Критерии приёмки

- Реализован только `kubernetes.deployment.scale@1` adapter.
- Все preconditions проверяются перед mutation, а concurrency защищена ResourceVersion.
- Единственный write endpoint — typed `deployments/scale`.
- Verification — независимый fresh GET exact Deployment UID.
- Unknown outcome и retry semantics соответствуют ADR-0046/0047.
- Ни один production allowlist/dispatch path не активирован.
- Все применимые тесты проходят; отсутствующие integration checks явно перечислены.
- Изменения не затрагивают Lane C и Phase 4 contracts.

## Отчёт разработчика

В PR description указать:
1. Base SHA и итоговый commit SHA.
2. Полный список изменённых файлов и объяснение каждого.
3. Как именно adapter получает Plan-bound client/identity, без fallback.
4. Как проверяются UID, ResourceVersion, expectedReplicas и HPA.
5. Как выполняются scale mutation и независимая verification.
6. Как классифицируются pre-dispatch, ambiguous dispatch и verification failure.
7. Тесты/команды и фактические результаты.
8. Подтверждение: нет production registration/allowlist enablement, нет Web/Desktop wiring, нет generic writer.
9. Открытые ограничения и конкретные integration handoff notes для Lane C.
