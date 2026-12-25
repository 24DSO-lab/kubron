# Trigger production readiness evidence

## Verdict: fail-closed ready; mutating execution remains disabled

The production server composes the signed ingress and Inbox worker only when PostgreSQL is present, an explicit Organization-to-ServicePrincipal configuration can build the autonomous processor, and dispatch evidence composition is complete. Both ingress and worker use the same `pgstore.Store.TriggerBackend()` instance. Otherwise the server logs that trigger ingress and Inbox processing are disabled because trusted autonomous processing dependencies are incomplete.

The ingress endpoint only authenticates and durably accepts a receipt. The worker claims a receipt with PostgreSQL lease fencing, reloads authoritative processing context, and delegates to the receipt processor. The processor calls the Autonomous Plan/Run services. The worker does not receive a Runner or Action adapter. Plan persistence performs a transaction-bound check of the current Source, ServicePrincipal, mapping, receipt snapshot, lease and fencing epoch while holding the relevant PostgreSQL locks.

Production Action allowlist remains empty. The integrated acceptance test `TestPostgresAutonomousReceiptRejectsRequiredLocalOperate` exercises the production receipt-to-Plan path with the current permission contract and checks that the `operate` denial leaves no Plan, Draft or Run and rejects the receipt. Task #04 produced Proposed ADR-0077; positive mutating execution remains unavailable pending separate adoption of ADR-0077 and implementation of the `LocalPermissionGrant` mechanism.

## Test evidence for this checkout

Ran against the user-provided local PostgreSQL service. `KUBRON_TEST_DATABASE_URL` was set for the test process and is omitted here so credentials are not stored in the repository:

```text
go test ./internal/pgstore ./internal/webphase6 \
  -run '^(TestPostgresTrigger.*|TestPostgresAutonomousReceiptProcessorCreatesAndReplaysDurablePlanRunHandoff|TestPostgresAutonomousReceiptRejectsRequiredLocalOperate|TestRepositoryCommitAutonomousPlan.*|TestRepositoryReplay.*)$' \
  -count=1
```

Both packages passed with PostgreSQL-backed tests enabled: `internal/pgstore` in 26.866s and `internal/webphase6` in 16.675s. The selected tests cover:

- identical duplicate receipt and conflicting digest, including concurrent insert idempotency;
- disabled/revoked Source and changed/revoked Source ServicePrincipal after acceptance;
- lease expiry, takeover, fencing epoch advance and stale worker rejection;
- transaction-bound Plan provenance, current receipt fencing and same-context replay;
- durable receipt-to-Plan/Run replay with stable idempotency;
- `RequiredLocalPermissions: operate` rejection, with no persisted Plan, Draft or Run.

The first run exposed a test fixture issue: the fake Kubernetes connection still used the default desktop `PlanForPrincipalVersion` builder, which looked for a user-local cluster file. The PostgreSQL acceptance fixture now injects the existing `BuildPlan` test seam; the production composition was not changed. The isolated denial test passed after this correction, followed by the complete selected integration set above.

Also ran the focused production allowlist and Web dispatch checks:

```text
go test ./internal/run/engine/production ./internal/app -run 'TestProductionAllowlistStaysEmpty|TestProductionAllowlistRemainsEmptyAndExcludesScale|TestBuiltinCatalogHasNoCurrentlyAdmissibleAutonomousAction|TestProductionAllowlistBlocksKnownActionBeforeDispatchInWebRuntime' -count=1
```

Both packages passed; this verifies the allowlist remains empty and the known mutating action is blocked before dispatch in the selected runtime test.

## Source of evidence

- `cmd/kubron-server/main.go`: production composition and activation gate.
- `internal/server/trigger_ingress.go` and `internal/server/server.go`: bounded event-only HTTP endpoint and conditional route registration.
- `internal/trigger/worker.go` and `internal/webphase6/jobs.go`: receipt lease/fencing and separation of short scanner lock from processing.
- `internal/pgstore/trigger.go`: PostgreSQL authority, provenance checks, idempotency and lease transitions.
- `internal/pgstore/autonomous_run_receipt.go`: transaction-bound validation during Plan commit.
- `internal/pgstore/run_budget_e2e_test.go` and `internal/webphase6/autonomous_permission_postgres_test.go`: PostgreSQL handoff and permission-denial integration cases.

No schema migration was added. Existing migration `0035_trigger_ingress` remains active and its rollback refuses to remove provisioned sources or receipts.
