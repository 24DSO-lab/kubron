# 09 — Parent Lifecycle, Cancellation and Failure Policy

Implement durable Parent Run lifecycle and recovery.

1. Define explicit aggregate lifecycle states and legal transitions.
2. Cancellation prevents new child Runs and new Steps from being started.
3. Cancellation does not claim to undo or cancel an already-sent Kubernetes request.
4. Reconcile active and Unknown children; never blindly retry external side effects.
5. Do not automatically roll back successful clusters when another cluster fails.
6. Preserve partial success as an explicit observable outcome.
7. Failure policy is immutable manifest data.
8. Stop creation of subsequent waves after applicable cancellation/failure gates.
9. Recover Parent state after process crash and lease takeover.
10. Parent cannot be terminal success while any child remains unfinished or Unknown.
11. Preserve audit and provenance links throughout lifecycle.

Test cancellation before/during/between child runs, mixed success/failure, Unknown, coordinator crash, restart reconciliation, repeated cancellation and terminal-state safety.

Deliver lifecycle implementation and failure/recovery tests.
