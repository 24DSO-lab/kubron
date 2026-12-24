# 11 — Архитектура Goal-based Operations (ADR-0051)

ADR-0051 имеет статус Proposed. Подготовить окончательный архитектурный контракт; не начинать реализацию Goal runtime.

1. Изучить Action Catalog, Plan, Approval, Run, verification/recovery и Parent/Child orchestration.
2. Определить Goal lifecycle, желаемый результат, scope, constraints, budgets и success criteria.
3. Goal не является Action, permission или Approval.
4. Planner может выбирать только зарегистрированные, версионируемые Operations/Actions с типизированными входными данными.
5. Неподдерживаемые цели должны приводить к явному отказу или read-only рекомендации, а не к приблизительной мутации.
6. AI/Intelligence не может выдавать grants, менять ownership/policy, подтверждать approval, выполнять произвольные shell/kubectl/code или считать собственную гипотезу доказательством.
7. Определить жёсткие лимиты на количество targets/actions/steps, глубину decomposition, время, стоимость и blast radius.
8. Успех Goal требует проверенных postconditions.
9. Определить взаимодействие с Parent/Child Runs и допустимые режимы Observe/Assisted/Autonomous.
10. Не создавать привилегированный путь исполнения Goal или обход обычных Plan/Approval/authorization gates.

Результат: ADR-0051 с lifecycle, threat model, семантикой отказов, лимитами и проверяемыми acceptance criteria. Не менять статус на Accepted самостоятельно; реализация начинается только после формального принятия ADR.
