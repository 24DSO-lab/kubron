# 11 — Goal-based Operations Architecture (ADR-0051)

ADR-0051 is Proposed. Prepare the final architecture contract; do not start Goal runtime implementation.

1. Audit Action Catalog, Plan, Approval, Run, verification/recovery and Parent/Child orchestration.
2. Define Goal lifecycle, desired outcome, scope, constraints, budgets and success criteria.
3. Goal is not an Action, permission or Approval.
4. Planner may select only registered, versioned Operations/Actions with typed inputs.
5. Unsupported goals must produce an explicit refusal or read-only recommendation, not an approximate mutation.
6. AI/Intelligence cannot issue grants, alter ownership/policy, approve, run arbitrary shell/kubectl/code or treat its own hypothesis as evidence.
7. Define hard bounds for target/action/step count, decomposition depth, time, cost and blast radius.
8. Goal success requires verified postconditions.
9. Define interaction with Parent/Child Runs and permitted Observe/Assisted/Autonomous modes.
10. No privileged Goal execution path or bypass of ordinary Plan/Approval/authorization gates.

Deliver ADR-0051 with lifecycle, threat model, failure semantics, limits and testable acceptance criteria. Do not mark it Accepted; implementation starts only after formal acceptance.
