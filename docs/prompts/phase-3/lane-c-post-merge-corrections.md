# Task: Phase 3 Lane C post-merge corrections — Approval Audit recovery and File durability

Repository: https://github.com/24DSO-lab/kubron  
Base branch: `refactor`  
Suggested implementation branch: `fix/phase-3-file-audit-and-windows-durability`

## 1. Objective

Make a narrowly scoped corrective pass over the already merged Lane C implementation (PR #334).

This task addresses three review findings:

1. **Approval Critical Audit recovery:** a crash after the Critical Audit Intent is durable but before the Approval receipt is persisted must not cause a retry to create a second Intent for the same logical request.
2. **Windows File durability:** the current Windows CI job builds/vets but does not execute the File Journal and Plan File Store runtime/recovery tests. The durability guarantees must be tested on Windows, not inferred from compilation.
3. **Cross-repository coordinator behavior:** strengthen integration tests proving that real repository mutations and CommitPlan reads serialize through the same shared per-store Revision Coordinator.

Do not redesign Lane C. Preserve the merged architecture and contracts. Do not merge your branch.

## 2. Source of truth

Inspect the current `refactor` branch first. The relevant merged implementation is PR #334 (merge commit `ca9e2092505eec1efce041d420eacb414e494cd7`).

Follow:
- ADR-0043, ADR-0044, ADR-0045;
- ADR-0053 through ADR-0058;
- existing Phase 3 Lane A and Lane B contracts;
- PR #331 trusted Plan facts and Approval lifecycle hardening;
- PR #332 PolicyDecision validation and atomic Approval revocation contract;
- PR #334 File Revision Coordinator, File Journal, Plan persistence, and Critical Audit implementation.

Do not change ADRs or domain contracts. If a contract change appears necessary, stop and report the exact conflict.

## 3. Strict scope

Expected implementation scope:
- `internal/plan/**` — only the Approval Audit recovery path and its tests;
- `internal/store/filejournal/**` — only if Windows runtime behavior needs a narrowly scoped fix;
- `internal/store/phase3file/**` — only if integration test wiring needs adjustment;
- relevant File Target, Autonomy, Identity, Authorization, Credential, and Plan repository tests;
- narrowly required Windows CI workflow changes under `.github/workflows/**`.

You may inspect other code to understand the existing contracts. Inspection does not authorize unrelated changes.

Do not modify:
- PostgreSQL stores, migrations, or production composition;
- ADRs;
- Action Catalog or Plan/Approval domain semantics;
- unrelated application/frontend/Kubernetes code;
- Phase 4 execution functionality;
- the merged Lane C journal or coordinator architecture except for a demonstrated defect directly related to these findings.

If a required change falls outside the scope above, stop and report exact paths, rationale, and the smallest proposed scope expansion. Do not silently expand scope.

## 4. Finding A — Approval Critical Audit recovery

### 4.1 Failure scenario to fix

The current Approval append flow must be reviewed for this sequence:

1. Approval request arrives with an idempotency key.
2. Service creates Approval Event ID and Audit Event / Mutation IDs.
3. Critical Audit Intent is durably appended.
4. Process terminates before Approval receipt and idempotency record are durably persisted.
5. The same logical request is retried after restart.

The retry must not create a second Critical Audit Intent for the same logical operation.

A service-level idempotency check that only consults the Approval receipt is insufficient because the receipt may not yet exist at the crash point.

### 4.2 Required behavior

Implement recovery consistent with the existing Critical Audit protocol and the existing `CriticalIntentReader` capability.

At minimum:

- Derive stable, deterministic Audit Event ID and Mutation ID from the correctly scoped logical request identity (Owner/tenant + idempotency key). Use a collision-resistant, unambiguous canonical encoding; do not concatenate fields ambiguously.
- Bind the idempotency key to the canonical request digest. Reuse of the same key with a different digest must return the established conflict error and must not reuse or mutate the original operation.
- Before appending a new Critical Audit Intent, check whether the deterministic original Intent already exists.
- If the original Intent exists but no durable Approval receipt exists, do not append another Intent and do not blindly append a second Approval event.
- Reconcile the original operation only when the persisted state provides sufficient evidence to do so safely. If the outcome cannot be proven, return `audit.ErrOutcomeUnknown` and preserve the original identifiers for later reconciliation.
- If the Approval receipt already exists, a retry must return/reconcile that original operation and finish or confirm the original Audit Outcome. It must not create another Intent, Approval event, or idempotency record.
- Keep the Critical Audit journal separate from the Plan File Journal.
- Preserve the existing Approval append-only and PR #332 persistence-level revocation guarantees.

Do not invent a new audit status or weaken `audit.ErrOutcomeUnknown` semantics.

### 4.3 Required tests

Add tests that exercise actual durable/reopen boundaries, preferably subprocess-based or using the repository's established crash-injection mechanism.

Mandatory cases:

1. Normal Approval append: one Intent, one Approval receipt, one Outcome.
2. Crash after Intent is durable and before Approval append; reopen; retry same key/digest:
   - no second Intent;
   - no duplicate Approval;
   - original operation is reconciled if safely possible;
   - otherwise `audit.ErrOutcomeUnknown`.
3. Crash after Approval receipt is durable and before Outcome; reopen; retry:
   - original Approval receipt is returned/reconciled;
   - original Intent is reused;
   - original Outcome is completed/confirmed;
   - no new Intent or Approval event.
4. Same idempotency key with a different canonical digest:
   - conflict;
   - no new Intent;
   - original operation remains unchanged.
5. Concurrent retries with same key/digest:
   - at most one logical Intent and one Approval receipt;
   - all callers receive consistent result or `audit.ErrOutcomeUnknown`.
6. Unknown/ambiguous audit state:
   - fail closed;
   - no blind retry or new Intent.

Tests must verify durable journal contents/IDs or use the relevant readers to prove no duplicate Intent was created. Merely asserting the returned error is insufficient.

## 5. Finding B — Windows File durability

### 5.1 Current gap

The Windows CI job currently compiles/vets but does not execute the File Journal and Plan File Store runtime/recovery tests. A successful Windows build does not prove that the selected directory synchronization, file replacement, and recovery protocol works at runtime.

### 5.2 Required investigation

Inspect the current Windows implementation, including `internal/store/filejournal/syncdir_windows.go`, and establish with executable tests whether the implementation actually provides the durability guarantees claimed by the File Journal protocol on supported Windows environments.

Do not assume that a directory handle can be flushed successfully or that POSIX replacement semantics apply on Windows.

### 5.3 Required behavior and tests

- Add Windows CI execution for the relevant File Journal, Plan File Store, and phase3file tests. Avoid running unrelated or flaky suites if a focused package-level job is sufficient.
- Execute real file creation, replacement, journal state transition, reopen, and recovery tests on Windows.
- Test failure behavior for unsupported or failed synchronization/replacement operations.
- Verify that an error is surfaced and the store fails closed; do not silently downgrade durability.
- Verify repeated recovery is idempotent.
- Verify existing JSON files remain readable and retain their established format.
- Keep Unix behavior unchanged unless a cross-platform defect is demonstrated.

If the current Windows APIs cannot support the required durability guarantee, do not claim that they can. Propose a Windows-compatible implementation or a clearly defined fail-closed platform limitation, with evidence and tests. Do not silently weaken the durability contract.

A Windows CI build-only result must not be reported as Windows runtime validation.

## 6. Finding C — Cross-repository coordinator integration tests

PR #334 verifies that the composed repositories share one Coordinator instance. Add behavioral tests proving that the actual repository operations use it correctly.

Use the real phase3file composition and the existing repository APIs wherever practical.

Mandatory ordering scenarios:

### Scenario 1 — mutation acquires the coordinator first
- Start a security-relevant mutation (Target, Autonomy, Identity, Authorization, or CredentialBinding).
- Pause it while it holds the shared coordinator.
- Start the CommitPlan trusted-facts read/commit path.
- Verify CommitPlan cannot pass the protected read boundary until the mutation finishes.
- Verify the resulting revision/facts are consistent and stale input cannot commit.

### Scenario 2 — CommitPlan acquires the coordinator first
- Start the CommitPlan read/commit path.
- Pause it while it holds the shared coordinator.
- Start a relevant mutation.
- Verify the mutation cannot complete its protected durable write until CommitPlan releases the coordinator.
- Verify no mixed pre-/post-mutation fact set can be committed.

Cover the repository families that actually contribute to the File-backed trusted facts:
- Target;
- Autonomy;
- Identity / Technical Principal / CredentialBinding;
- Authorization / Grants / Delegation.

Do not create fake repository operations merely to satisfy test names. If a family has no applicable production writer or no current composition path, identify that exact gap.

Also test:
- context cancellation while waiting for the coordinator;
- lock ordering (coordinator before repository-local mutex);
- no nested-acquisition deadlock;
- no in-scope writer bypasses the shared coordinator;
- missing/incomplete coordinator wiring fails closed.

Use deterministic synchronization primitives in tests, not timing-based sleeps.

## 7. Non-goals

Do not implement:
- PostgreSQL Revision Fence or migrations;
- PostgreSQL identity/grant/delegation adapters;
- production Plan Service / TrustedPlanFactsResolver wiring (that is a separate integration task);
- Lane D;
- Run/Step engine, scheduler, workers, leases, Kubernetes mutations, or autonomous execution;
- Desktop daemon or multi-process File coordination;
- new domain interfaces, permissions, or ADRs;
- broad refactoring of the File Journal or Revision Coordinator.

Phase 3 remains planning and approval only.

## 8. Acceptance criteria

The task is complete only when all of the following are true:

### Approval Audit
- Retry after crash between Intent and Approval receipt never creates a second Intent.
- Retry after receipt but before Outcome reconciles the original operation.
- Same key/different digest conflicts without side effects.
- Concurrent retries cannot create duplicates.
- Ambiguous outcomes fail closed with `audit.ErrOutcomeUnknown`.

### Windows
- CI executes relevant runtime tests on Windows.
- Journal write/replace/reopen/recovery behavior is verified on Windows.
- Unsupported or failed durability primitives cause an explicit fail-closed error.
- No build-only claim is presented as runtime proof.

### Coordinator
- Cross-repository ordering tests prove the coordinator serializes actual mutations and CommitPlan reads.
- No relevant in-scope writer or trusted-facts reader bypasses the coordinator.
- Tests use deterministic synchronization and pass under race detection.

### Quality gates
Run and report:
- gofmt;
- targeted package tests;
- `go test ./...`;
- `go test -race ./...`;
- `go vet ./...`;
- golangci-lint;
- relevant Windows runtime tests in Windows CI;
- all CI-required checks.

For every check, report passed / failed / skipped. Never label skipped checks as passed.

## 9. Required PR deliverables

Open a PR against `refactor`. Do not merge it.

The PR description must include:

1. Root cause and exact fix for Approval Audit recovery.
2. Crash/reopen test matrix, including the Intent-before-receipt boundary.
3. Evidence that retries do not create duplicate Audit Intents or Approval events.
4. Windows APIs/semantics used and why they satisfy the durability contract, or the exact fail-closed limitation.
5. Windows CI jobs and actual runtime test results.
6. Cross-repository coordinator ordering matrix.
7. Exact files changed and rationale.
8. Test commands and passed/failed/skipped status.
9. Any remaining limitations or out-of-scope dependencies.

Do not modify ADR status or delete the Lane C prompt as part of this corrective task. That cleanup happens only after the corrective work is reviewed and accepted.

## 10. Stop conditions

Stop and report instead of guessing if:

- the original Audit Intent cannot be identified deterministically;
- safe reconciliation cannot be distinguished from an operation that never committed;
- the existing Audit API cannot expose enough information to reconcile;
- Windows cannot provide the required durability guarantee with the current API;
- a coordinator test reveals an in-scope bypass requiring broad or out-of-scope changes;
- a domain/ADR change appears necessary.

Do not solve these cases by weakening idempotency, append-only audit, atomic Approval revocation, or fail-closed semantics.

## 11. Execution order

1. Inspect current `refactor` and the merged Lane C code; do not rewrite it.
2. Reproduce and document the Approval crash window.
3. Implement deterministic original-operation identity and Intent lookup/reconciliation.
4. Add durable crash/reopen tests for both Approval crash boundaries.
5. Investigate Windows durability primitives and add Windows runtime CI.
6. Add deterministic cross-repository coordinator ordering tests.
7. Run all quality gates and report skipped checks accurately.
8. Submit one narrowly scoped PR against `refactor`.
9. Wait for review. Do not merge.
