# Task: Complete Phase 3 Lane C — Atomic Persistence & Revision Fence

Repository: https://github.com/24DSO-lab/kubron  
Working branch: feat/phase-3-atomic-persistence  
Base branch: refactor

## 1. Mission

Implement the Phase 3 persistence and revision-consistency foundation.

The primary goal is to ensure that:
- CommitPlan cannot commit against stale security-relevant facts.
- All relevant File-backed mutations and CommitPlan reads share one per-store revision coordinator.
- File persistence can recover deterministically after process crashes during multi-file mutations.
- Plan persistence and idempotency records are committed atomically.
- Approval persistence enforces the exact contract established by PR #332.
- Ambiguous or unrecoverable persistence outcomes fail closed.
- Existing File storage formats remain backward-compatible.

This assignment is deliberately split into two stages:

**STAGE A — File persistence, coordinator, durable journal, recovery, Plan/Approval persistence, tests.**

**STAGE B — PostgreSQL implementation, only after a separate review and explicit approval. Do not start Stage B in this task.**

Do not merge the branch.

## 2. Authoritative contracts

Follow these ADRs and existing merged code:

- ADR-0043 — Typed Action Catalog and Risk Model.
- ADR-0044 — Immutable Plans and Approval Binding.
- ADR-0045 — Atomic Plan Commit and Revision Consistency.
- ADR-0053 through ADR-0058 — Phase 2 Target and Autonomy contracts.
- Existing Phase 3 implementation from Lane A and Lane B.
- PR #331 — trusted Plan facts and Approval lifecycle hardening.
- PR #332 — PolicyDecision and atomic Approval revocation contract.

Do not modify ADRs or redefine domain contracts in this task.

If implementation appears to require a domain or ADR change, stop and report the exact conflict instead of changing the contract.

## 3. Strict scope and file allowlist

The currently approved implementation scope is:

- `internal/store/filetarget/**`
- `internal/store/autonomyrepo/**`
- `internal/identity/**`
- `internal/authorization/**`
- the existing or newly selected File Plan/CommitRepository package
- `internal/revisioncoord/**` (new package is permitted)
- narrowly required File composition and dependency-injection files
- narrowly required tests for the above components

You may inspect other packages to understand dependencies and production composition. Inspection does not authorize modifying them.

Do not modify:
- `internal/pgstore/**`
- PostgreSQL migrations or PostgreSQL production composition
- `internal/target/**` domain semantics
- `internal/autonomy/**` domain semantics
- `internal/plan/**` domain contracts or business semantics
- `internal/catalog/**` domain contracts
- existing ADRs
- unrelated application, frontend, Kubernetes, or infrastructure code

If an essential implementation change falls outside this allowlist, stop and report:
1. the exact file(s);
2. why the change is necessary;
3. the smallest proposed scope expansion.

Do not silently expand scope.

## 4. Stage A — File Revision Coordinator

Implement one shared package, preferably:

`internal/revisioncoord`

The coordinator must be a single shared object per File store instance.

It must be injected into all relevant File-backed components:
- File Target backend;
- File Autonomy repositories;
- File Identity persistence;
- File Authorization / Grants / Delegation persistence;
- File Plan / CommitRepository.

Do not create independent coordinators per repository.

### 4.1 Coordinator contract

Provide a context-aware exclusive operation, for example:

`Coordinator.WithExclusive(ctx, fn)`

The exact API is yours, provided its guarantees are equivalent.

The coordinator must:
- serialize all security-relevant File mutations;
- serialize CommitPlan's relevant reads against those mutations;
- remain held through durable-write confirmation;
- cover the entire logical multi-file operation;
- be shared by all participating backends in the same store;
- be acquired before any repository-local mutex.

Required lock order:

1. shared Revision Coordinator;
2. repository-local mutex;
3. durable persistence operation.

All participating components must use the same order.

Avoid deadlocks and nested coordinator acquisition.

A backend without a coordinator must not silently permit CommitPlan. Missing coordinator or incomplete dependency wiring must fail closed.

### 4.2 Covered operations

Inventory and protect all existing File operations that can change facts used by CommitPlan, including where applicable:

- Target Group create/update/deactivate;
- Target Snapshot publication;
- Policy create/update/deactivate;
- Profile and Binding create/update/deactivate;
- Identity and Technical Principal changes;
- CredentialBinding changes;
- Grants and Delegation changes;
- Plan commit and idempotency persistence;
- Approval append/revocation persistence.

Do not assume that a read-only-looking repository method is irrelevant. Determine whether its data participates in trusted Plan facts.

CommitPlan must read all relevant File-backed facts while holding the same shared coordinator.

Do not read a security-relevant File fact outside the coordinator and then use that value to authorize a commit.

Document the exact inventory in the PR description and test coverage.

## 5. Stage A — Durable File journal

A mutex alone is not sufficient.

A process crash between writes to multiple files can leave the store in a partially updated state. Therefore, a durable journal/recovery protocol is required before implementing multi-file atomic operations.

### 5.1 First deliverable: journal design

Before writing the journal implementation, submit a concise design for review containing:

1. Journal state machine.
2. Operation lifecycle and state transitions.
3. Exact durable write sequence.
4. How old and new file states are represented.
5. How atomic replacement is performed.
6. How fsync/durable confirmation is achieved.
7. How directory metadata is made durable where required.
8. How recovery determines whether to complete or roll back an operation.
9. How recovery is idempotent.
10. How journal corruption or ambiguous state is handled.
11. How concurrent readers/writers are blocked during recovery.
12. How existing JSON formats are preserved.
13. Crash points and corresponding recovery expectations.

Do not implement the journal until this design is ready for review.

### 5.2 Journal implementation requirements

After the design is reviewed and approved:

- Persist journal intent before modifying affected data files.
- Ensure journal intent is durably written before proceeding.
- Record enough information to identify the operation and all affected files and their expected old/new states.
- Use checksums or equivalent integrity verification.
- Make file replacement and recovery deterministic.
- Ensure directory metadata durability where required by the chosen replacement protocol.
- Make recovery idempotent.
- Do not expose a partially recovered store to CommitPlan.
- Complete recovery before accepting relevant reads or mutations.
- If journal state is corrupt, incomplete in an ambiguous way, or cannot be reconciled, fail closed.
- Never silently discard an unresolved journal.
- Preserve existing JSON data formats and compatibility.
- Do not claim multi-process safety. This task guarantees coordination only within one running File store process.

The journal must cover the complete logical operation, not merely individual file writes.

Do not merge the Plan journal with the existing Critical Audit journal. They have different responsibilities and recovery semantics.

### 5.3 Required crash tests

Test process interruption at every durable boundary, including:

- before journal intent is durable;
- after journal intent is durable;
- after each affected file is written/replaced;
- after all data files are written but before terminal journal state;
- after terminal journal state is durable;
- during recovery itself.

For each crash point, verify:

- restart/reopen behavior;
- recovery result;
- data consistency across all affected files;
- idempotent repeated recovery;
- no partially committed Plan visible;
- no false successful CommitPlan response;
- fail-closed behavior on corrupted or ambiguous journal state.

Use subprocess/restart tests or an equivalent realistic mechanism. A test that only returns an injected error without simulating restart is not sufficient for crash-recovery claims.

## 6. Plan persistence and CommitPlan

Implement or complete the File Plan persistence path within the approved scope.

The following must be one atomic logical durable operation:

- immutable Plan persistence;
- tenant-scoped idempotency record persistence;
- any required local revision/fence state.

All of these must be protected by the shared coordinator and the approved durable journal/recovery protocol.

### 6.1 Idempotency

Use the established contract:

- idempotency key is tenant-scoped;
- same key + same canonical request digest returns the original Plan;
- same key + different digest returns a conflict;
- the idempotency record identifies the original Plan and original Critical Audit event/mutation reference.

A retry must never create a second Plan for the same successful idempotency operation.

### 6.2 CommitPlan read consistency

While holding the shared coordinator:

- read every required File-backed security fact;
- verify the expected revision vector;
- verify the Target Snapshot and other trusted facts;
- verify policy/identity/authorization facts required by the resolver;
- verify catalog/action version constraints;
- verify expiry using the injected clock at commit time;
- persist Plan and idempotency atomically.

If any required source is missing, cannot be read consistently, or is not protected by the coordinator, fail closed.

Do not use timestamps or TTL as a substitute for revision consistency.

## 7. Approval persistence — mandatory PR #332 contract

Implement the persistence-level contract from PR #332 in File storage.

Service-level validation alone is insufficient.

The durable append operation must enforce, at the same serialization boundary as the append:

1. Idempotency.
2. Correct owner/tenant scope.
3. Exact Plan ID and Plan digest binding.
4. Append-only event semantics.
5. Oldest-first durable listing order.
6. For DecisionRevoke:
   - the referenced event must already exist;
   - it must be an earlier event;
   - it must belong to the same owner/tenant stream;
   - it must refer to the same Plan ID and digest;
   - it must be a DecisionApprove event;
   - it must not already be revoked;
   - it must not be expired;
   - the check and append must be atomic.

Invalid transitions must return the established ErrApproval (or the exact existing contract error) and append nothing.

Do not rely only on validateApprovalRevocation or another service precheck. That check is early validation, not a concurrency boundary.

Add tests for:
- valid approval;
- valid revocation;
- revoking an unknown event;
- revoking an event from another owner;
- revoking an event from another Plan;
- revoking an event with a different digest;
- revoking a non-approval event;
- double revocation;
- revocation after expiry;
- duplicate idempotency key with same request;
- duplicate idempotency key with different request;
- append ordering;
- concurrent revoke attempts;
- restart/reopen persistence.

## 8. Critical Audit protocol

Preserve the existing Critical Audit protocol and its separate journal.

Required lifecycle:

1. Durable Critical Audit Intent before CommitPlan.
2. Atomic Plan + idempotency persistence.
3. Durable Critical Audit Outcome after the commit attempt.

If the audit outcome cannot be confirmed:
- return `audit.ErrOutcomeUnknown`;
- do not report the Plan as successful;
- do not blindly repeat the commit;
- retain enough durable information for reconciliation.

A retry with the same idempotency key and digest must:
- locate the original Plan/idempotency record if committed;
- locate the original Audit event/reference;
- reconcile the original outcome;
- never create a new Intent or a second Plan for the same operation;
- return ErrOutcomeUnknown until the original outcome is confirmed.

Do not replace, merge, or weaken the existing Critical Audit journal.

Add restart/recovery tests for uncertain outcomes and repeated retries.

## 9. Missing sources and fail-closed behavior

The architecture report established that some security-relevant sources are not currently available as PostgreSQL adapters and are File-backed:

- Technical Principal / Identity;
- CredentialBinding;
- Grants;
- Delegation.

For this task, implement and coordinate the File-backed sources only.

Do not pretend that PostgreSQL can safely commit against these sources. Do not read File facts outside a PostgreSQL transaction and claim that they are covered by a PostgreSQL fence.

Any CommitPlan path that requires a source which is absent, unavailable, or not consistently protected must fail closed.

Do not weaken the trusted facts resolver to make commits succeed.

## 10. cluster_credentials classification

The PostgreSQL `cluster_credentials` store is not automatically equivalent to `identity.CredentialBinding`.

Do not conflate these concepts.

For this task:
- do not modify PostgreSQL credential storage;
- retain all known cluster_credentials writers in the dependency inventory;
- classify each writer as affecting either:
  (a) CommitPlan eligibility/security facts, or
  (b) future execution-time applicability only;
- provide evidence for the classification;
- if the relationship to CredentialBinding cannot be established, report the unresolved dependency and fail closed for affected scopes.

The inventory must include the known operations:
`Put`, `Delete`, `DeleteIfVersion`, `Revoke`, `MigrateLegacyOIDC`, `RekeyCredentials`, `dropOwnerCredentials`, `dropRemovedUsersCredentials`.

This is an analysis deliverable only. No PostgreSQL code changes are authorized in this task.

## 11. Production composition and dependency graph

The architecture review found that the current production composition does not yet wire:

- Plan Service;
- TrustedPlanFactsResolver;
- the complete Phase 3 CommitPlan path.

This is a mandatory Phase 3 integration deliverable, but it is not permission to start broad application or PostgreSQL changes in this task.

For Stage A:
- inspect Desktop/File composition;
- ensure the File components that are in scope receive the same coordinator instance;
- show the exact dependency graph;
- identify what remains unwired;
- identify the smallest required future integration change.

Do not claim Phase 3 production integration is complete while Plan Service or TrustedPlanFactsResolver remains unwired.

Do not silently expand the file allowlist to wire unrelated application or PostgreSQL dependencies. If the minimal File composition change requires an out-of-scope file, report it for approval.

## 12. PostgreSQL — explicitly blocked

Do not implement PostgreSQL fencing in this task.

Do not modify:
- `internal/pgstore/**`
- PostgreSQL migrations;
- PostgreSQL production composition;
- PostgreSQL identity/grant/delegation adapters;
- cluster_credentials writers.

The proposed PostgreSQL design is accepted as the direction for a separate implementation review, not yet approved for coding.

The future PostgreSQL protocol must follow these constraints:

### 12.1 Fence API

A shared transaction API such as:

`WithOrganizationFence(ctx, orgIDs, mode, fn)`

must pass one common pgx.Tx through the entire operation.

No Pool access, nested independent transaction, or separate connection inside the fenced callback.

### 12.2 Writer protocol

- Acquire affected Organization fence rows with `FOR UPDATE`.
- Lock all required Organization IDs in deterministic ascending order.
- Perform all relevant reads/writes through the same pgx.Tx.
- Increment each affected Organization revision exactly once per successful transaction.
- Commit the mutation and revision increment in the same transaction.

### 12.3 CommitPlan protocol

- Use `READ COMMITTED` unless a different isolation level is proven correct under the chosen locking protocol.
- Acquire all relevant fence rows with `FOR SHARE`.
- Acquire locks before reading security facts.
- Read every required security fact through the same pgx.Tx.
- Validate the complete revision vector.
- Persist Plan and idempotency in the same transaction.
- A missing fence row must fail closed.
- Fence rows must be created with the Organization lifecycle. Commit/read must never silently create missing fence rows.

All writer paths affecting covered facts must participate. No bypassing Pool-based writes are permitted.

### 12.4 Why PostgreSQL remains blocked

Before implementation, the complete production dependency graph and writer inventory must be reviewed.

The current production composition does not yet wire Plan Service or TrustedPlanFactsResolver. Identity/Grants/Delegation/CredentialBinding also lack PostgreSQL adapters.

A PostgreSQL fence cannot claim coverage of sources it does not own or serialize.

Do not start this work without a separate explicit authorization.

## 13. Explicit non-goals

Do not implement any of the following:

- PostgreSQL fence or migrations;
- PostgreSQL identity/grant/delegation adapters;
- new domain interfaces or domain semantics;
- ADR changes;
- Run/Step execution engine;
- scheduler, worker, lease, or background reconciler;
- Kubernetes mutations or execution adapters;
- autonomous execution;
- shell, kubectl, scripts, or arbitrary executable code;
- plugin runtime or dynamic Action loading;
- Desktop daemon or always-running background service;
- multi-process File coordination;
- unrelated UI/frontend changes;
- broad production composition refactor.

Phase 3 remains planning and approval only. It does not execute Kubernetes operations.

## 14. Required tests and quality gates

At minimum:

### Coordinator
- all relevant backends share one coordinator instance;
- relevant mutations serialize against CommitPlan;
- CommitPlan reads are protected by the coordinator;
- lock ordering is consistent;
- context cancellation works;
- missing coordinator fails closed;
- no deadlock under concurrent operations.

### File journal
- every crash boundary;
- restart/reopen recovery;
- idempotent recovery;
- corruption and unknown-state fail closed;
- backward compatibility with existing JSON stores.

### Plan and idempotency
- same key/same digest;
- same key/different digest;
- atomic Plan + idempotency persistence;
- no partial Plan after crash;
- revision mismatch rejects commit;
- missing required source rejects commit.

### Approval
- all PR #332 atomicity and transition rules;
- concurrent revoke attempts;
- duplicate requests;
- oldest-first append order;
- restart/reopen.

### Critical Audit
- Intent before commit;
- Outcome after commit;
- unknown outcome returns audit.ErrOutcomeUnknown;
- retry reconciles original operation;
- no duplicate Intent/Plan;
- restart/reopen.

Run the relevant repository checks:
- gofmt;
- go test ./...;
- go test -race ./...;
- go vet ./...;
- golangci-lint;
- relevant File integration and restart tests;
- existing CI-required frontend/build checks if affected.

Do not report a check as passed if it was skipped. Report skipped jobs explicitly.

## 15. Required deliverables

Submit a PR against `refactor` containing only the approved Stage A scope.

The PR description must include:

1. Summary of implementation.
2. Exact files changed and why.
3. Coordinator dependency graph showing the single shared instance.
4. Inventory of all covered File mutations and CommitPlan reads.
5. Journal state machine and durable write sequence.
6. Crash-recovery matrix showing every crash point and expected result.
7. Proof that existing JSON formats remain compatible.
8. Plan/idempotency atomicity explanation.
9. Approval persistence contract and test coverage.
10. Critical Audit recovery behavior.
11. cluster_credentials writer classification and unresolved dependencies.
12. Production composition status and remaining integration work.
13. Tests executed, with passed/failed/skipped status.
14. Known limitations and any uncovered source.

Also provide a concise report of:
- what is implemented;
- what remains blocked;
- any discovered contract conflict;
- any required scope expansion.

## 16. Stop conditions

Stop and report instead of guessing if:

- the journal cannot guarantee deterministic crash recovery;
- a security-relevant File writer cannot be brought under the coordinator;
- a CommitPlan read bypasses the coordinator;
- Plan and idempotency cannot be made atomic;
- Approval revoke cannot be enforced atomically at persistence level;
- Critical Audit retry cannot reconcile the original operation;
- an essential change requires files outside the allowlist;
- a required security source is unavailable or cannot be revision-protected.

Do not weaken a contract to make tests pass.

Do not claim completion based only on unit tests if restart/crash behavior has not been verified.

## 17. Execution order

Follow this order:

1. Inspect current branch and merged base. Do not rewrite unrelated work.
2. Produce the File journal state machine and durable write sequence.
3. Submit the design for review before implementing the journal.
4. Inventory File repositories, relevant writers/readers, and composition.
5. Implement the shared per-store Revision Coordinator.
6. Wire all in-scope File backends to that exact instance.
7. Implement the reviewed durable journal and recovery.
8. Implement Plan + idempotency atomic persistence.
9. Implement PR #332 Approval persistence semantics.
10. Verify Critical Audit recovery and idempotent retries.
11. Add concurrency, restart, and crash-boundary tests.
12. Run quality gates.
13. Submit the Stage A PR and complete evidence report.
14. Wait for review before any PostgreSQL implementation.

Do not merge the PR.
