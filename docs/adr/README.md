# Architecture Decision Records

**Единый нормативный набор архитектурных решений Kubron.** В каталоге оставлены только решения уровня продукта и устойчивые доменные контракты. Исторические phase/lane документы, промежуточные реализации и дублирующие ADR объединены; их отдельные формулировки больше не являются нормативными. Полная история изменений сохранена в Git.

## Правила

- ADR описывает текущее принятое решение, границы, запреты и фактическое состояние реализации — не журнал разработки.
- Временные prompts, lane handoffs, audit reports и implementation notes не становятся ADR.
- Статусы: Proposed, Accepted, In Progress, Implemented, Rejected, Superseded.
- Implemented означает, что реализация проверена; зелёный CI не доказывает ручную acceptance или production rollout.
- Desktop и Web обязаны иметь одинаковую функциональную семантику, кроме команд. Desktop standalone не требует Kubron Server и не запускает системный daemon.
- DCO policy остаётся без изменений.

## Действующие ADR

| ADR | Нормативное решение | Статус |
|---|---|---|
| [0021](0021-release-and-deployment-security.md) | Release, deployment, HA и operational security | Implemented |
| [0023](0023-kubernetes-integrations-and-application-capabilities.md) | Kubernetes integrations и прикладные возможности | Implemented |
| [0024](0024-intelligence-and-lifecycle-domains.md) | Intelligence и Lifecycle domains | Implemented |
| [0035](0035-identity-and-security-boundaries.md) | Identity, tenancy, credentials и security boundaries | Implemented* |
| [0039](0039-platform-architecture-and-domain-boundaries.md) | Единая архитектура и Desktop/Web parity | In Progress |
| [0040](0040-targets-and-resource-scope.md) | Target catalog, ownership и immutable scope | Implemented |
| [0042](0042-autonomy-policy-and-profiles.md) | Policy, Profiles и restrictive evaluation | Implemented |
| [0043](0043-typed-actions-and-goal-planning.md) | Typed Action Catalog, risk и AI boundary | Implemented** |
| [0044](0044-immutable-plans-and-atomic-commit.md) | Immutable Plans, approvals и atomic commit | Implemented |
| [0046](0046-durable-run-execution-and-recovery.md) | Durable Run Engine, schedules и recovery | Implemented* |
| [0072](0072-autonomous-execution-and-desktop-parity.md) | Trusted triggers, Autonomous guardrails и Desktop parity | In Progress |
| [0075](0075-desktop-server-transport.md) | Optional native Desktop-to-Server transport | Implemented |

\* Указанные ограничения Desktop/File и Autonomous parity перечислены в самом ADR.  
\*\* Goal-based orchestration развивается поверх уже принятого typed catalog; это не разрешение на arbitrary AI execution.

## Сводка реализации

- **Desktop/Web foundation:** общий Core и Desktop File/Web PostgreSQL adapters существуют.
- **Desktop Run Engine:** существует и работает в процессе приложения; не является daemon.
- **Web Autonomous Scale:** kubernetes.deployment.scale@1 включён в Web Plan-bound production runtime (PR #456).
- **Desktop Autonomous Scale:** не включён. Не хватает File-backed LocalPermissionGrant, trusted local trigger/receipt handoff, controls/evidence и atomic dispatch boundary. Это открытая работа по ADR-0072, не продуктовый запрет.
- **Production deployment:** CI/kind tests не доказывают раскатку в реальный кластер или корректность operator-supplied deployment configuration.
- **Manual acceptance:** выполняется владельцем продукта отдельно от CI.

## Карта объединения исторических ADR

| Исторические ADR | Текущий нормативный ADR |
|---|---|
| 0001–0003, 0007, 0009–0010, 0013–0014, 0026, 0059, 0061, 0070 | 0039 |
| 0004, 0006, 0008, 0011–0012, 0018–0020, 0035–0038, 0060, 0063–0064, 0071, 0077, 0080 | 0035 |
| 0005, 0015, 0017, 0023, 0028–0030 | 0023 |
| 0024–0025, 0027, 0031–0034 | 0024 |
| 0040–0041, 0053–0055, 0066–0067 | 0040 |
| 0042, 0056–0057, 0062, 0068 | 0042 |
| 0043, 0051, 0065 | 0043 |
| 0044–0045 | 0044 |
| 0046–0050 | 0046 |
| 0052, 0058, 0072–0074, 0076, 0081 | 0072 |
| 0075, 0079 | 0075 |
| 0016, 0021–0022, 0069, 0078 | 0021 |

## Удалённые номера

Удалённые ADR IDs считаются историческими идентификаторами, не переиспользуются. Их решения сведены в таблицу выше; подробные исходные версии доступны в Git history до consolidation commit.
