# 12 — Goal Planner and Typed Action Decomposition

Start only after ADR-0051 is accepted.

1. Implement Goal domain using existing Operation and Action Catalog.
2. Decompose Goal only into registered, versioned typed Actions.
3. Never generate arbitrary shell, scripts, kubectl commands or dynamically loaded Actions.
4. Validate exact Action version and typed input.
5. Bound decomposition depth, size, duration, budget and blast radius.
6. Check reachability with available Actions before creating a Plan.
7. Unsupported goals fail explicitly; do not approximate a mutation.
8. Evaluate target reachability, ownership, dependencies, conflicts and preconditions.
9. Create Plan through existing Plan service and preserve ordinary approval/authorization gates.
10. Record Goal, planner version, evidence, chosen Actions and decision rationale as provenance.
11. Treat planner output as untrusted input; internal origin is not authorization.

Test supported/unsupported goals, missing Actions, scope escape, limits, prompt injection in evidence, invalid typed input, unreachable targets, conflicting Actions and stale evidence.

Deliver bounded typed planner, provenance and safety tests.
