# ADR-0064: Явная модель локальной user identity в Plan

- Статус: Implemented (2026-12-26)
- Дата: 2026-12-04
- Область: Phase 3 — Trusted Plan Facts; Phase 5 Lane D3 — Desktop technical execution identity
- Связано: ADR-0035, ADR-0036, ADR-0037, ADR-0043, ADR-0062, ADR-0063

## Контекст

Desktop/File работает в локальной single-user области. Локальный пользователь Kubron не является техническим TeamPrincipal или ServicePrincipal, а его cluster credentials хранятся в legacy user-scoped credential records. Текущий `plan.IdentityBinding` требовал одновременно технический principal и технический CredentialBinding, поэтому корректно представить локальную сессию без фиктивных ссылок было невозможно.

Подмена локального пользователя техническим principal запрещена: это выдумало бы техническую identity, revision binding и authority, которых в локальной области нет.

Phase 5 Lane D3 требует для Kubernetes mutating Action двух независимых identity: человека, который создал Plan и инициировал Assisted Run, и технического principal, от имени которого выполняется Kubernetes-запрос. Исходная Desktop реализация поддерживала только local-user identity и не могла пройти общий D1 Plan-bound resolver. Сведение двух ролей в одну identity либо использование пользовательских credentials вместо технических нарушило бы границу авторизации.

## Решение

1. `IdentityBinding` остаётся явным tagged union с вариантами `technical` и `local-user`.
2. Существующий wire format технического binding сохраняется: пустой `kind` интерпретируется как прежний технический вариант. Поля `kind` и `local_user_id` опускаются в старых JSON, чтобы сохранить исторические digest.
3. Вариант `local-user` содержит только `LocalUserID`, точный `ClusterID` и положительный `CredentialVersion`. Он запрещает любые технические principal/binding поля.
4. Resolver получает локального пользователя из текущей серверной auth session, проверяет его enabled/password-change state и каждый требуемый Action permission по доверенным Action Catalog facts. Для каждого target cluster он должен найти ровно одну пригодную user-scoped credential metadata запись и сохранить её точную версию.
5. Локальный пользователь не получает Kubron Grant или Delegation через этот вариант. Technical Team/Service principals продолжают использовать исходный технический путь без ослабления проверок.
6. Если локальная auth session, user-scoped credential или точная версия недоступны/неоднозначны, resolution завершается fail-closed.
7. Для Desktop Plan, разрешающего Phase 5 Kubernetes Scale, `Provenance.Initiator` является единственным источником initiator identity: это authenticated local user, прошедший локальную Action authorization. `Payload.Identities` содержит отдельную technical execution identity (ровно один binding для точного ClusterID): `PrincipalRef`, `PrincipalRevision`, `CredentialBindingRef`, `CredentialBindingRevision` и положительный `CredentialVersion`. Эти поля не взаимозаменяемы; ни initiator, ни его credentials не выводятся из execution principal.
8. Для этой операции Desktop trusted facts resolver принимает от клиента только непрозрачный `PrincipalRef` как untrusted selector: URL-safe Base64 без padding от `kind + NUL + immutable principal ID`. Он сам разрешает principal, активный CredentialBinding, owner/tenant, cluster ownership, точные revisions и credential metadata из доверенных хранилищ. Selector не является утверждением о владельце, статусе, revision, binding, credential version или праве доступа. Отсутствие явного selector, неоднозначность или любой неуспешный grant/delegation/ownership check приводит к fail-closed; автоматический выбор первого principal/binding запрещён.
9. Наличие principal и CredentialBinding не является разрешением. До commit проверяются существующие grants и delegation с точным scope и сроком действия, а также существующая локальная Action permission. Не вводится параллельная permission system и не обходятся `PermClusterManage` или application RBAC.
10. При execution initiator и execution identity проверяются независимо. Initiator проверяется по persisted provenance, активности local user и актуальному RBAC digest. Execution identity проверяется по точным principal/binding revisions, cluster, owner/tenant, grants/delegation и credential version. Все security-relevant revisions входят в RevisionVector; неизвестные, отсутствующие или нулевые revisions запрещают выполнение.
11. Desktop использует общие D1 `planidentity.Resolver`, `PlanBoundKubernetesRBACReviewer`, `PlanBoundK8sClientGetter` и version-aware credential provider. В D1 reviewer и Lane B adapter передаются идентичные Plan-bound execution identity и credential version. Desktop не реализует параллельные resolver, reviewer или Kubernetes client provider.
12. Technical credential path использует существующие issuance/revocation/audit contracts. Если необходимые identity или Critical Audit dependencies недоступны, technical credential path недоступен; fallback на legacy user-scoped credentials запрещён.
13. Desktop production execution allowlist остаётся пустым: `production.Production().Len() == 0`. Scale не регистрируется и не активируется в обычном Desktop Runtime этой работой.

## Отклонённые альтернативы

- Создание фиктивных Team/Service principals и CredentialBindings для локального пользователя.
- Запись локального пользователя как ServicePrincipal без соответствующей технической identity и Team delegation.
- Использование одного лишь `LocalUserID` без точной версии cluster credential.
- Автоматическое разрешение действий локальному пользователю без проверки Action Catalog permissions.
- Использование initiator credentials как Kubernetes execution credentials либо вывод initiator из технического principal.
- Доверие principal/binding/revision/version, переданных UI, без повторного разрешения по trusted stores.
- Автоматический выбор первого доступного principal или CredentialBinding.
- Desktop-specific fork D1 resolver/reviewer/client provider или новая система grants/permissions.
- Регистрация Scale в production allowlist в рамках D3.

## Последствия

- Wire contract позволяет честно представлять локальную user identity, не смешивая её с технической identity.
- Старые technical Plan JSON и их canonical representation остаются совместимыми; существующие local-user Plans продолжают читаться.
- Для D3 используются существующие поля provenance и technical `IdentityBinding`; семантика tagged union не меняется. Если реализация обнаружит необходимость общего wire-contract изменения, оно должно быть отдельно обосновано, versioned и мигрировано backward-compatible без изменения historical canonical digests.
- Resolver и RevisionValidator обязаны отдельно проверять initiator auth/RBAC, technical principal/binding, grants/delegation и точную credential version.
- D1 остаётся единственным источником Plan-bound Kubernetes identity и version-aware connection enforcement.
- Этот ADR не включает Kubernetes execution adapters в production allowlist и не расширяет разрешённые mutating execution paths.


## Статус реализации (2026-12-26)

Tagged union `IdentityBinding` с вариантами `technical` и `local-user`, точная user-scoped credential version и fail-closed resolver реализованы. Phase 5 Lane D3 добавил независимые initiator и technical execution identities, opaque principal selector и общий Plan-bound resolver/client path; отдельная техническая identity не выводится из пользователя и его credentials. Реализация принята в PR #382 и интегрированной Phase 5 приёмке PR #385; полный CI на проверенном HEAD PR #385 прошёл. Пустой Desktop production execution allowlist — намеренная граница ADR-0052, а не незавершённость identity model.
