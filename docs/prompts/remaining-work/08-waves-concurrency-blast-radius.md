# 08 — Execution Waves, Dependencies and Blast Radius

Implement scheduling of child Runs from the immutable Parent manifest (#06).

1. Waves, dependencies and gate conditions are fixed before execution.
2. A later wave cannot start until its gate conditions are authoritatively satisfied.
3. Enforce maximum concurrent child Runs and blast-radius limits by cluster/Team/target scope.
4. Runtime cannot mutate the manifest; changed execution topology requires a new Parent Run.
5. Failed, blocked, cancelled and Unknown outcomes must be distinct; Unknown is never success.
6. Limits fail closed; never bypass a limit to make progress.
7. Preserve idempotency and fencing across multiple coordinator instances.

Test dependency failure, false/unknown gate, concurrency and blast-radius limits, coordinator crash between waves, competing coordinators and premature next-wave prevention.

Deliver coordinator implementation and PostgreSQL race/concurrency tests.
