# ADR-0042: Autonomy Policy, Profiles и restrictive evaluation

- Статус: Implemented
- Дата актуализации: 2026-12-26
- Объединяет: ADR-0042, 0056, 0057, 0062, 0067, 0068

## Режимы

- **Observe** — сбор evidence, анализ и планирование без side effects.
- **Assisted** — side effects только через явный разрешённый workflow и необходимые approvals.
- **Autonomous** — только заранее разрешённые typed Actions при соблюдении всех ограничений.
- Default — Observe. Нет Policy, неизвестен scope, неполон revision vector, недоступен policy store или evaluation не может дать детерминированный ответ — Observe/deny, не allow.

## Иерархия и композиция

- Policy scopes: Organization → Cluster → Namespace → Workload (точный UID) → Object → Action; дополнительно поддерживаются Target Groups, включая cross-cluster.
- Нижний scope может только ограничивать родительский. Effective Policy — пересечение применимых ограничений; дочерняя policy не повышает mode, не снижает risk, не снимает approval и не расширяет action/scope.
- Несколько Policy/Profile/Binding применяются детерминированно. Конфликт или неизвестный факт выбирает более ограничительный результат; отсутствие достоверного результата блокирует mutation.
- Profile — переиспользуемый versioned набор ограничений, не identity, grant, credential или permission. Binding — отдельное versioned назначение. Ни Profile, ни Binding не выдают доступ к target.
- Policy/Profile/Binding имеют owner scope, opaque ID, monotonic revision, CAS и audit provenance. Sharing не расширяет owner scope.
- Каждый Action оценивается независимо. Operation composition restrictive: deny любого Action запрещает Operation; mode/risk/approval/budget/time-window объединяются наиболее строгим образом.

## Полный decision snapshot

Immutable Plan хранит полный отсортированный набор Policy/Profile/Binding references + revisions, effective constraints, per-Action decisions, mode, risk, approvals, unknown inputs и reason codes. NoApplicablePolicy представляется явно и означает Observe. Нельзя синтезировать ID/revision или подменять отсутствующие факты.

## Enforcement

Policy — только один gate. Она не заменяет grants/delegation, Kubernetes RBAC, credentials, approvals, Action allowlist, budget, Kill Switch, rollout guardrails, fresh SecurityGate или atomic dispatch boundary. Policy changes после Plan commit обнаруживаются повторной проверкой и могут заблокировать дальнейшее исполнение.
