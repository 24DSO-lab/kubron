# Phase 4 — Lane B: File Persistence report

## Base and branch state

- Intended base: `refactor` at `dd54f7a5b997aedbdfb3753fa79a6f597bd06a2d`.
- GitHub `phase4/file-persistence` was present but identical to `refactor` at the time of inspection (zero ahead commits, zero changed files).
- The supplied source archive contains no `.git` directory. Changes in this report are therefore a working-tree deliverable, not a commit or a pushed branch update.

## Implemented in this working tree

- `Store` implements `run.RunRepository`, `run.StepRepository` and `run.RecoveryRepository`.
- File state is encoded as strict, versioned snapshots. `Run`, ordered `Step` manifest, idempotency receipt and append-only Attempt history are persisted together in one journaled state document.
- Every mutation is serialized by the injected shared `revisioncoord.Coordinator`; the adapter uses `internal/store/filejournal` for durable writes and recovery. No second transaction log or independent transaction framework was introduced.
- CreateRun is atomic across Run, all Steps and the tenant-scoped idempotency receipt. Identical requests replay the original receipt; digest conflicts are rejected.
- Tenant-scoped reads, deterministic Run/Step listing, command idempotency, claims, lease renewal, fencing, dispatch checks, outcome projection and reconciliation are implemented.
- Corrupt state, invalid cross-record references, incomplete journal recovery and ambiguous writes fail closed.
- `internal/store/fileprocesslock` adds non-blocking OS-backed exclusive data-root ownership. It uses `flock` on supported Unix platforms and `LockFileEx` on Windows; unsupported platforms fail closed. The lock is held until `Close`/process exit; the persistent lock file is deliberately not deleted.

## Tests and checks completed

Passed:

```text
go test -mod=vendor -race ./internal/run/... ./internal/revisioncoord ./internal/store/filejournal ./internal/store/fileprocesslock
go vet -mod=vendor ./internal/run/... ./internal/revisioncoord ./internal/store/filejournal ./internal/store/fileprocesslock
```

Cross-compilation passed for the lock package on Windows, Darwin and FreeBSD, and for the File repository on Windows.

Coverage added for atomic CreateRun/idempotency replay, tenant isolation, concurrent claims, stale-worker fencing, cancellation-vs-dispatch serialization, pre-dispatch restart recovery, post-dispatch `unknown`, reconciliation of unknown outcomes, corruption/fail-closed behavior, same-process and cross-process lock exclusion, process-exit lock release and symlink rejection.

The existing `filejournal` crash-injection test suite also passed as part of the race test command.

The broader `go test ./internal/...` run did not complete within the available five-minute execution window; it emitted results for the first two packages only. It is not reported as passing.

## Remaining integration/blocking work

1. **App startup lock integration is intentionally not included.** The final integration owner must acquire `fileprocesslock.Open(dataRoot)` before exposing any File Plan/Run/security repository and retain the returned lock until root App shutdown. All repositories must continue sharing the same `revisioncoord.Coordinator` instance.
2. **Durable `interrupted` state is blocked by the current frozen domain API.** `TransitionStepCommand.Validate` disallows `StepInterrupted`; `ReconcileCommand.Outcome` does not permit it; and `RestoreStep` rejects an interrupted Step carrying the post-dispatch marker, while ADR-0046 requires that marker to survive interruption. The adapter currently performs the interrupted classification as an intermediate domain transition inside the same journaled reconciliation operation, then durably stores `pending` (when no dispatch occurred) or `unknown` (when dispatch may have occurred). This preserves the final safety classification but does not make `interrupted` externally durable/observable. Resolving this requires a reviewed Lane A contract change; Lane B did not edit `internal/run/*.go`.
3. The full repository test suite remains unverified because the all-internal test command timed out. Run it in the project CI/development environment, including PostgreSQL 16 integration tests where applicable.

## Ownership check

Only `internal/run/filestore/**` and `internal/store/fileprocesslock/**` were changed. No root `internal/run/*.go`, `internal/run/engine/**`, `internal/pgstore/**`, `internal/app/**` or `internal/server/**` files were changed. No merge was performed.

## Status

The File adapter and process-lock mechanism are implemented with focused tests, but Lane B should not be considered fully complete or ready to merge until the durable-interrupted domain contract is resolved, App startup lock integration is completed by the integration owner, and the full CI test matrix passes.
