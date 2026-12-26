# ADR-0043: Typed Action Catalog, risk model и Goal/AI boundary

- Статус: Implemented для catalog contracts; Goal orchestration развивается отдельно
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0043, 0051, 0065, 0066

## Каталог

Kubron исполняет только версионируемые typed Operations и Actions. Action — минимальная единица с точными inputs, target requirements, authorization, risk, preconditions, side effects, verification и recovery contract.

Каждая Operation/Action имеет стабильный ID и immutable Version. Изменение семантики, inputs, target resource, permissions, risk, side effect, retry или verification требует новой версии. Catalog definitions и canonical digest поставляются доверенным backend/runtime; frontend не может объявлять собственные Actions.

Action contract включает:
- typed input schema и строгую validation;
- точные Kubernetes API resources и target constraints (Resource не выводится из Kind);
- required Kubron permissions/grants и cluster capabilities;
- risk/impact/blast-radius classification;
- preconditions, expected postconditions и approval requirements;
- idempotency/retry/recovery/compensation semantics;
- verification, timeout, budget и audit requirements.

Произвольные shell commands, kubectl, scripts, generic API payloads и AI-generated code не являются Actions и не могут использоваться как обход каталога. Любая production mutating Action требует отдельного reviewed allowlist entry и action-specific evidence. Наличие Action в Catalog не означает разрешение на исполнение.

## Goal и AI

Goal — декларация результата, scope, constraints, budget и success criteria. Goal Planner может предложить только ссылки на существующие Operation/Action IDs+versions и typed inputs. Proposal не является Plan и не исполняется.

AI/Intelligence может помогать собирать evidence, объяснять, предлагать Goals/Actions/inputs и декомпозировать их в Proposal. AI не может назначать credentials, principal, grants, delegation, approval, tenant scope, снижать risk, менять policy или выполнять side effects. Все окончательные facts и permissions устанавливают trusted backend domains.

## Текущий production catalog

- incident.open@1 — planning-only; не имеет execution adapter.
- kubernetes.deployment.scale@1 — typed mutating Action, Medium risk. Production adapter/allowlist включён только в Web Plan-bound runtime (PR #456). Desktop production registry остаётся пустым до полного parity completion по ADR-0072.
- Никакие другие mutating Actions не включены автоматически.
