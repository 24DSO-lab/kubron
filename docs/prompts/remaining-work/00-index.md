# Kubron — unified remaining-work prompts

Base branch: `refactor`. These assignments are one dependency-ordered backlog, not phase-specific work.

## Mandatory rules for every assignment

- Work in a dedicated branch from the latest `refactor`; never commit directly to `refactor`, rewrite history, or force-push.
- Inspect current code, ADRs, migrations, tests and production composition before editing. Treat current repository state as source of truth.
- Preserve fail-closed behavior. Missing, stale, unavailable or ambiguous evidence must deny or require reconciliation, never grant permission.
- Reuse existing Run Engine, Plan, Authorization, Budget, Critical Audit, Kill Switch, revision-fence and persistence mechanisms. Do not create parallel engines, ledgers, journals or authorization systems.
- Never treat Kubron local permissions as Kubernetes RBAC, Action Grant as a substitute for another permission, or initiator rights as Execution Identity.
- Do not enable production mutating Actions or bypass `RequiredLocalPermissions: operate`. Do not change Proposed ADRs to Accepted.
- Add migrations only when demonstrably necessary; prove upgrade compatibility with retained data.
- Add appropriate unit, contract, PostgreSQL concurrency/recovery, security and E2E tests. Do not weaken CI.
- Make ordinary engineering decisions independently. Stop only for a genuine unresolved security or architecture-contract conflict; document the exact conflict and safe options.
- DCO remains unchanged. Do not rewrite another developer's sign-off.
- PR must state exact base/head SHA, behavior, tests, migration impact, limitations and any unverified claims.

## Execution order and dependencies

1. #01 Desktop Local Scheduler; #02 Desktop Configuration Write; #03 Team Ownership and Visibility may proceed in parallel only with separated ownership of overlapping files/contracts.
2. #04 Autonomous Local Permission Contract is security-sensitive. #05 Trigger Production Activation may validate ingress/worker and fail-closed behavior in parallel, but positive mutating execution remains blocked until #04 has an accepted contract and implementation.
3. #06 Parent/Child domain contract → #07 per-cluster Plan/Identity → #08 waves/concurrency → #09 lifecycle/recovery → #10 aggregate observation.
4. #11 Goal architecture decision must be accepted before #12 Planner or #13 Verification implementation.
5. #14 integrated acceptance runs after its applicable prerequisites.

Do not hand all assignments to independent developers simultaneously. Start with #01–#03 and one separately reviewed security owner for #04.

## Explicit non-goals

- No daemon or OS service for Desktop scheduling.
- No second Run Engine or privileged Goal execution path.
- No automatic rollback of successful clusters after partial cross-cluster failure.
- No production mutating Action enablement as part of these assignments.
- OS Vault is considered accepted on Windows, macOS and Linux; do not reopen without a reproducible defect.
