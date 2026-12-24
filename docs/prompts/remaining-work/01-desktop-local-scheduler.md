# 01 — Desktop Local Scheduler

Implement local schedules in Kubron Desktop, following ADR-0049.

## Contract

The scheduler runs inside the Desktop process, requires no Web Server, and must not install a daemon, Windows Service, systemd service or macOS background service. Minimize, inactive UI and OS screen lock must not stop it. Closing the app, logout, shutdown, reboot or crash ends execution. Durable state must survive; next launch reconciles unfinished occurrences. Unknown external side effects must never be blindly retried. Desktop-local schedules are distinct from Web/server schedules.

## Implementation

1. Inspect ADR-0049 and existing schedule, Run Engine, Desktop, persistence and audit code.
2. Persist Schedule and occurrence state durably in the supported local store.
3. Schedule ownership is Organization or Team, not creator; creator is audit provenance only.
4. Enforce owner scope, permissions and explicit cluster Execution Identity assignment.
5. Implement IANA timezone and UTC storage with ADR-0049 DST semantics.
6. Generate stable occurrence keys and prevent duplicate Run creation.
7. Execute through existing Plan → Run → Step and Run Engine; do not implement a second executor.
8. Apply missed-occurrence behavior from ADR-0049: Observe may coalesce; Assisted/Autonomous default to Skip; catch-up requires explicit opt-in and bounded policy.
9. On startup reconcile occurrences against durable Runs/Steps and process state.
10. Handle credential/identity revocation, expired leases, process crash and ambiguous dispatch without unsafe retry.
11. Keep local schedules independent of Web availability.

## Acceptance

Test Desktop without Web Server; minimize/lock/unlock; close/reopen; process crash; sleep/hibernation; DST forward/back; duplicate ticks/delivery; identity revocation; crash before and after dispatch; Unknown outcome; idempotent occurrence-to-Run mapping. Demonstrate that no daemon/service was introduced.

Deliver implementation, tests and PR with platform-specific verification clearly stated.
