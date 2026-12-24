# 13 — Goal Verification, Dependencies and Postconditions

Start only after ADR-0051 is accepted and #12 provides a stable Goal/Plan contract.

1. Define verifiable postconditions tied to exact Targets and evidence.
2. Goal success cannot be inferred from Planner/AI text or Parent state alone.
3. Validate Action dependencies, ordering and conflicts before commit.
4. Verify reachability before execution.
5. After Actions, read current Kubernetes state and verify postconditions.
6. Unknown is not success; partial completion remains explicit.
7. Never perform compensating mutations unless explicitly defined by Action contract and independently authorized/verified.
8. Preserve evidence and rationale for every verification decision.
9. Re-run safe verification after process restart/reconciliation.
10. Stale or missing evidence fails closed.

Test satisfied/unsatisfied postconditions, stale evidence, missing target, partial success, Unknown Action, conflicting dependencies, external state changes between planning/execution and restart verification.

Deliver verified Goal completion pipeline with no false-success path.
