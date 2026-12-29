# ADR-0035: Identity, tenancy, credentials и security boundaries

- Статус: Implemented, с указанными ниже ограничениями Desktop parity
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0004, 0006, 0008, 0011, 0012, 0018…0020, 0035…0038, 0060, 0063, 0064, 0071, 0077, 0080

## Модель субъектов и владельцев

- Tenant hierarchy: Organization → Team → Cluster. Cluster имеет ровно одного канонического owner: Organization либо Team. Пустой TeamID означает Organization-owned cluster только там, где это подтверждено trusted owner record; он никогда не является wildcard.
- UserPrincipal, TeamPrincipal и ServicePrincipal — разные типы identity. User — интерактивный субъект; TeamPrincipal ограничен своей Team; ServicePrincipal принадлежит Organization и не получает доступа к Team-owned targets автоматически.
- Initiator/creator — provenance, не execution authority. Runtime owner также не является principal.
- Identity lifecycle: active/suspended/revoked; revoked terminal. Owner scope immutable. Grants, credential bindings, delegation и identity — независимые факты.
- Organization Admin управляет Organization-owned identities/grants; Team Admin — ресурсами своей Team. Organization role не подменяет Team membership и не даёт доступ к Team-owned data.

## Credentials и Kubernetes access

- Все stored-cluster credentials проходят единый Credential Broker/Provider/Store и ConfigFor. Нельзя строить stored-cluster rest.Config в обход этого пути.
- User, legacy Team-account, TeamPrincipal и ServicePrincipal credential subjects не смешиваются. Legacy Team credential record никогда не переинтерпретируется как TeamPrincipal.
- Credential binding явно связывает principal, cluster и credential version. Revoke/rotation не допускают fallback к прежней версии.
- Kubernetes credentials и Kubron authorization — независимые уровни. Успешный Kubron Grant не доказывает Kubernetes RBAC; локальное permission operate не является доказательством прав в кластере.
- Server не исполняет произвольный exec из пользовательского kubeconfig. Поддерживаемые auth providers/challenges реализуются типизированными provider adapters с безопасной TLS/SSRF boundary. Неизвестный provider или неполный challenge — отказ.

## Grants и delegation

- Technical principals получают только явные grants на точные Operation/Action, cluster/target scope и срок. Никаких наследуемых полномочий создателя, администратора или всей Organization.
- Organization-owned target требует явного Organization Grant. Team-owned target для ServicePrincipal требует одновременно точный Grant и delegation от owner Team этому ServicePrincipal. Organization Admin не выдаёт delegation от имени Team.
- TeamPrincipal ограничен своей Team. Sharing Target Group влияет только на видимость, не выдаёт grant, delegation, credentials или Kubernetes access.
- GrantDecision — только решение Kubron authorization; оно не заменяет ownership, Kubernetes RBAC, credential validity, Policy, Approval или action guardrails.
- LocalPermissionGrant — отдельное ограничение, не часть Action Grant. Реализованная PostgreSQL реализация обслуживает текущий Web Autonomous path. File/Desktop adapter ещё отсутствует; Desktop Autonomous actions, которым он нужен, остаются запрещены до реализации эквивалентной семантики.

## Audit и мутации

- Обычный audit logger остаётся best-effort для обычных событий. Security-sensitive mutations и внешние side effects требуют error-returning Critical Audit intent/outcome.
- Durable intent фиксируется до mutation. Ошибка intent запрещает mutation. Неизвестный outcome — unknown, не success; повтор side effect вслепую запрещён.
- Audit связывает событие с canonical request digest, mutation, owner, actor, expected revision и opaque resource references. Секреты и credentials в Plan/audit/logs/events не попадают.
- Web exposes a bounded read projection of immutable Critical Audit intents and outcomes. Every read is authorized against the exact Organization/Team Plan-read scope; the projection contains opaque identifiers, digests and safe reason codes only, reports missing outcomes as pending rather than success, and uses bounded keyset pagination with filters applied inside the owner-scoped query.
- Domain mutations используют revision/CAS и общий Revision Fence/Coordinator. Audit, revision update и mutation должны иметь согласованную атомарную границу backend.

## Authentication и HTTP boundary

- Web: server-side session, HttpOnly/Secure/SameSite cookie, CSRF и строгая проверка Origin. Proxy headers доверяются только через явную proxy trust boundary; Host allowlist и HTTP security headers применяются сервером.
- Desktop local sign-in и Desktop-to-Server API authentication — разные security contexts. Local identity не является bearer token для Kubron Server.
- OIDC Authorization Code + PKCE, точные issuer/audience/nonce/state проверки; server API принимает только токен предназначенной ему audience. Секреты хранятся через envelope encryption и OS credential vault там, где это требуется.
- User-facing reads проверяют активного пользователя и актуальную Team membership в точном owner scope. Technical grants/delegations не дают интерактивного права читать Runs или configuration.

## Текущее состояние

Identity, credential broker, grants/delegations, Critical Audit, Organization-owned execution authorization и PostgreSQL LocalPermissionGrant реализованы. Desktop File-backed LocalPermissionGrant parity — незакрытая часть Autonomous parity (ADR-0072). Никакое отсутствие File adapter не разрешает fallback к локальному operate, пользовательским credentials или фиктивной Team/Organization.

## Нормативный контракт LocalPermissionGrant

LocalPermissionGrant — отдельное, независимо выдаваемое разрешение для технического execution principal; оно не является Action Grant и не выводится из роли, credentials, delegation или Kubernetes RBAC.

- Первая версия: только Organization-owned ServicePrincipal, одно существующее permission operate и ровно один ClusterID. Wildcard на Team/Organization запрещён.
- Запись фиксирует PrincipalRevision, точный owner TeamID кластера (пусто только для подтверждённого Organization-owned cluster), state, actor/audit provenance и обязательный ExpiresAt не более чем через 90 дней.
- Допустимые transitions: create и terminal revoke. Продление — revoke + новая запись с новым ID/revision/audit; автоматического продления нет.
- Выдаёт Organization Admin для Organization-owned cluster или Team Admin точной owner Team для Team-owned cluster. Уполномоченный issuer может revoke; Organization Admin может revoke как сужающую операцию, но не выдавать разрешение вместо Team Admin.
- Для каждой требуемой permission/action проверяются активная identity и точная PrincipalRevision, Organization, owner cluster/Team, active state, expiry по authoritative DB time и успешный Critical Audit outcome.
- Каждая использованная запись входит в Plan revision vector. Отзыв/изменение ownership продвигает Organization Revision Fence; dispatch и revoke имеют линейную точку относительно одного fence.
- Эта семантика реализована в PostgreSQL/Web. Эквивалентный File/Desktop adapter ещё отсутствует; до него Desktop Autonomous dispatch fail-closed. Нельзя заменять его local operate, UserPrincipal или фиктивной Team.
