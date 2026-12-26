# ADR-0072: Доверенные события и происхождение Autonomous Runs

- Статус: Implemented (2026-12-26; trusted Trigger/Receipt infrastructure; production ingress remains explicitly configured and fail-closed)
- Принятие: 2026-12-14; архитектор утвердил семантический контракт Phase 6 в рамках PR #388. Конкретные transport/storage/package choices остаются за соответствующими implementation lanes и не могут ослаблять гарантии ADR.
- Дата: 2026-12-14
- Область: Phase 6 — Policy-based Autonomy
- Связано: ADR-0035, ADR-0037, ADR-0042, ADR-0044, ADR-0045, ADR-0046, ADR-0047, ADR-0052, ADR-0056, ADR-0057, ADR-0062, ADR-0068, ADR-0071

## Контекст

Phase 5 разрешает Restricted Assisted Writes только после явного аутентифицированного запроса пользователя. ADR-0044 прямо запрещает превращать policy evaluation, schedule, timer, periodic worker, event или AI recommendation в основание для создания/авторизации Phase 5 Run.

Phase 6 вводит ограниченное Autonomous execution, поэтому требуется отдельная модель инициирования. Нельзя просто удалить проверку явного пользовательского запроса или превратить входящее событие в capability. Источник события должен быть аутентифицирован, его полномочия должны быть ограничены, а каждое действие должно пройти обычные Plan, Policy, authorization и Run проверки.

## Решение

### 1. Граница Phase 6

1. В первой версии Phase 6 Autonomous Run может инициироваться только доверенным серверным событием от заранее зарегистрированного источника.
2. В Phase 6 не входят пользовательские расписания, периодические задачи, Desktop-local triggers, произвольные API-запросы как триггер исполнения и AI-рекомендации.
3. Trigger является только сигналом начать обработку события и неизменяемой provenance. Сам по себе он не является разрешением на Action, Grant, Delegation, Approval, credential или Kubernetes operation.
4. Trigger не может выбирать произвольный Action, передавать credentials, задавать Execution Identity, менять tenant, расширять target scope или обходить Policy.
5. Событие не вызывает Kubernetes API и не dispatch-ит Action напрямую. Обязателен путь через новый Draft Plan, Commit и существующий Durable Run Engine.

### 2. Доверенный источник

1. Источник должен быть явно зарегистрирован и включён в серверный allowlist. Неизвестные и отключённые источники отклоняются.
2. Аутентификация источника выполняется доверенным серверным transport/authentication boundary. Конкретный механизм (например, mTLS или подписанный envelope) выбирается реализацией, но должен обеспечивать проверяемую идентичность источника, целостность сообщения и защиту от подмены.
3. Аутентифицированный источник сопоставляется с существующим ServicePrincipal в пределах Organization. Нельзя создавать скрытую system identity, наследовать права создателя источника или использовать ambient Organization Admin.
4. ServicePrincipal источника не становится автоматически Execution Identity. Разрешение на запуск, выбор Action и доступ к target проверяются независимо по существующим Grant/Delegation, ownership и Kubernetes RBAC контрактам.
5. Удаление, отключение или отзыв источника запрещает обработку новых событий. Уже созданные Plans/Runs проходят обычную повторную проверку актуальных полномочий перед каждым side effect.

### 3. Семантический контракт события

Это семантический контракт, а не обязательный публичный Go/RPC DTO. Реализация должна использовать закрытые типизированные поля и проверяемую canonical encoding.

~~~go
type AutonomousTrigger struct {
    TriggerID       string
    SourceID        string
    SourceType      string
    OrganizationID  string
    EventType       string
    EventVersion    string
    ObservedAt      time.Time
    TargetReference TargetReference
    CorrelationID   string
    PayloadDigest   Digest
}
~~~

Запрещено включать в trigger:
- произвольный Action ID/version или Action payload;
- credentials, kubeconfig, tokens или секреты;
- Kubron Grant, Delegation, Approval или Execution Identity;
- произвольный target selector, список дополнительных targets или scope override;
- команды, скрипты или произвольные Kubernetes API requests.

Action candidates определяются только серверной конфигурацией для зарегистрированной пары Source + EventType + EventVersion и затем ограничиваются применимой Policy/Profile и Action Catalog. Такая конфигурация не заменяет authorization.

### 4. Target resolution

1. TargetReference — только подсказка для поиска, не доказательство ownership или Kubernetes object identity.
2. Backend разрешает Organization и Cluster через доверенные owner/catalog resolvers и проверяет tenancy.
3. Kubernetes target разрешается свежим доверенным read. Для object target используется точная identity: ClusterID + API Group + API Version + Kind + API Resource + Namespace + Name + UID; ResourceVersion остаётся отдельной action-specific precondition.
4. Событие не может расширять target set. Для первой версии допускается только один exact target на один Autonomous Plan. Multi-target и cross-cluster orchestration относятся к Phase 7.
5. Если target отсутствует, неоднозначен, изменил UID/owner/scope либо не может быть достоверно разрешён, Plan не создаётся или остаётся неисполняемым; никакого fallback на объект с тем же именем нет.

### 5. Дедупликация, replay и порядок событий

1. События могут доставляться как минимум один раз. Exactly-once delivery не обещается.
2. Deduplication key tenant-scoped: OrganizationID + SourceID + TriggerID. Для ключа хранится canonical PayloadDigest и durable processing receipt.
3. Повтор с тем же ключом и тем же digest возвращает исходный receipt/результат обработки и не создаёт новый Plan или Run.
4. Повтор с тем же ключом и другим digest — security conflict: отклонить, записать безопасный audit event и не менять исходную запись.
5. Deduplication reservation, обработка состояния и запись receipt должны быть атомарны в пределах выбранного durable backend. Для Web HA память worker не является источником истины.
6. Устаревшие события отклоняются по явно заданному source/event-specific maximum age. Отсутствующий, некорректный или недостоверный timestamp означает отказ.
7. Нельзя полагаться на порядок доставки. Out-of-order событие может инициировать только новую проверку актуального состояния; оно не может восстанавливать историческое состояние или переигрывать старую команду.
8. Неопределённый результат записи deduplication разрешается чтением по тому же ключу. Нельзя повторять обработку с новым TriggerID только потому, что ответ storage потерян.

### 6. Plan и Run provenance

1. После успешной аутентификации, deduplication и target resolution backend формирует новый Plan Draft. Нельзя исполнять Action из payload события.
2. Plan содержит неизменяемую ссылку на trigger provenance: SourceID/SourceType, TriggerID, EventType/EventVersion, ObservedAt, CorrelationID и PayloadDigest (или безопасный digest/reference).
3. Plan отдельно фиксирует фактического ServicePrincipal источника, tenant owner, target snapshot, точные Action ID/version, execution identity binding, все Policy/Profile/Binding revisions, authorization revision vector, risk, budgets, time constraints и полное per-Action решение.
4. Trigger source principal не подменяет Execution Identity. Execution Identity выбирается по существующей модели и должна иметь собственные действующие Grants/Delegations и Kubernetes RBAC.
5. Создание Autonomous Plan не является пользовательским approval и не создаёт Approval. Если Policy или Action требует approval, Run блокируется до выполнения существующего Approval workflow. Autonomous mode не отменяет обязательный approval (ADR-0042).
6. Commit immutable Plan, создание Run и их idempotency следуют ADR-0044/0045/0046. Run хранит точные Plan ID и digest. Новое событие не может переписать или повторно использовать изменённый Plan.

### 7. Fail-closed

Обработка завершается отказом/Observe без side effect, если:
- источник не аутентифицирован, не зарегистрирован или отозван;
- tenant, principal, target или ownership неизвестен/неоднозначен;
- событие старое, повреждено, имеет digest conflict или не проходит replay checks;
- Action mapping отсутствует, неоднозначен или указывает на неразрешённую версию;
- Policy/Profile/Binding отсутствует, недоступен, stale или не даёт явного Autonomous допуска;
- Grant/Delegation, Kubernetes RBAC, credential binding, approval, preconditions или revision fence не подтверждены;
- невозможно атомарно подтвердить deduplication/Plan/Run outcome.

Отказ не должен превращаться в автоматическое Assisted выполнение или в fallback на более широкую identity.

### 8. Runtime boundary первой версии

1. Первая версия Autonomous trigger ingestion, Plan creation и Autonomous Run execution принадлежит серверному Web Runtime.
2. Desktop может управлять поддерживаемыми Policy/Profile/trigger configurations и наблюдать за server-owned Runs в пределах обычной авторизации.
3. Desktop-local clusters, доступные только через работающий процесс Desktop, не входят в первую версию серверной Autonomous Execution. Для них требуется отдельная архитектура локальных triggers/runtime в будущей фазе.
4. Запрещено вводить Desktop daemon или требовать постоянно работающий Desktop process для server-owned Runs.

## Отклонённые альтернативы

- Прямой Trigger → Kubernetes dispatch.
- Считать входящее событие разрешением или capability.
- Использовать инициатора события как Execution Identity без независимой проверки.
- Позволять event payload выбирать произвольный Action или target set.
- Дедупликация только в памяти worker.
- Считать доставку событий exactly-once.
- Включить расписания и Desktop-local triggers в первый релиз Phase 6.

## Последствия

- Нужен durable tenant-scoped trigger inbox/deduplication contract и доверенный source registry.
- Нужен явный server-side mapping Source/EventType/EventVersion → допустимые Action candidates, не заменяющий Policy и authorization.
- Autonomous Plan provenance должна быть совместима с immutable Plan canonicalization и per-Action autonomy provenance.
- Phase 6 не меняет Assisted semantics Phase 5: ручной и автономный launch paths остаются разными, явно маркированными и независимо проверяемыми.
- Конкретные transport, storage schema и package layout остаются предметом implementation design после принятия ADR; они не должны ослаблять перечисленные guarantees.

## Implementation clarification — Source execution identity (2026-12-23)

The architect approved a narrowly scoped clarification to §§2 and 6 for v1:

1. The Organization-owned Source ServicePrincipal remains the Source trust identity used to authenticate the event and perform the fresh Target read. It is also the execution identity for the single Action selected by that Source's server-owned static Action Mapping.
2. This does not grant execution authority by ownership or by event authentication. The Source ServicePrincipal must independently resolve as active in the same Organization and pass the ordinary exact Operation/Action/Target Kubron Grant and all existing authorization constraints.
3. Its active CredentialBinding, exact credential version and successful Critical Audit outcomes are mandatory. No processor-principal, initiating-user, ambient session or kubeconfig credential fallback is allowed.
4. A separate server-configured Organization-owned Processor ServicePrincipal is used only for receipt processing and Plan/Run handoff, with the reserved `phase6.autonomous/receipt.process` permission. It must not be the Source execution identity.
5. The Plan's technical `IdentityBinding` and Autonomous provenance pin the Source principal revision, CredentialBinding revision and credential version. The immutable Plan cannot be rebound when Source configuration changes; live revocation/security checks still run at dispatch.
6. No execution-principal selector is added to Action Mapping. One Source Mapping still resolves to exactly one Action and the Source principal. Trigger payload cannot select or change either.
7. If an existing execution constraint has no ServicePrincipal-aware authorization path, it remains fail-closed. An Action Grant does not silently replace a separate interactive local-permission check.
8. The strengthened cross-check between Source principal provenance and the exact Plan IdentityBinding is encoded in Autonomous provenance schema version 3. A Plan using the earlier version is not accepted under this clarified execution-identity contract.

This clarification supersedes the earlier blanket statement in §2.4 and §6.4 that the Source principal cannot be the Execution Identity. It does not change the independent Processor role or any dispatch-time gate.


## Desktop parity decision — 2026-12-26

ADR-0081 supersedes §1.1–1.2 and §8 only to the extent those clauses exclude Desktop-local trusted triggers and Desktop-local Autonomous execution. The server-side trigger authentication, receipt semantics, Plan provenance, deduplication, replay protection, Action mapping restrictions and fail-closed requirements in this ADR remain mandatory for Web. Desktop implements the same semantic contract using its local trusted source boundary and durable File graph; it does not forward local events to a Kubron Server and does not create a second Run Engine. Desktop-local event sources remain restricted to registered, typed sources and cannot use arbitrary scripts, commands, credentials or Action selection.
