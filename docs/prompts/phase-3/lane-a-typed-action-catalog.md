# Phase 3 — Developer A: Typed Action Catalog

## Goal

Implement the trusted, built-in Typed Action Catalog required by ADR-0043. This lane owns the catalog domain and typed input normalization/validation. It does not own Plans, Approvals, persistence, application wiring, or execution.

## Read first

- ADR-0043 (including its Phase 3 clarification).
- ADR-0044 and ADR-0045 for the Plan payload and commit boundary.
- ADR-0052 for Phase 3 scope and exit gates.
- Existing domain conventions, errors, validation, canonicalization, and test patterns in the current `refactor` branch.

Treat accepted ADRs as normative. If repository implementation details conflict with them, report the conflict; do not silently weaken the ADR.

## In scope

1. Inspect the repository and implement a domain package for the built-in catalog, following established package naming/layout conventions.
2. Model immutable Operation/Action definitions with explicit stable IDs, versions, execution class (`read-only`, `planning-only`, `mutating`), risk metadata, and versioned typed input schemas.
3. Ship definitions as trusted application code. There is no user CRUD, plugin loader, dynamic executable extension, or runtime catalog mutation in Phase 3.
4. Compute Catalog Version deterministically from the canonical complete set of registered definitions. Registration order must not affect the digest. Use SHA-256 and explicitly version the canonicalization algorithm.
5. Normalize defaults before computing canonical input/digest. Reject unknown fields, wrong types, ambiguous values, and values outside declared bounds. Do not silently coerce unsafe input.
6. Preserve old definition versions for reading Plans that refer to them; do not mutate old definitions in place.
7. Expose read-only lookup/validation APIs sufficient for the Plan domain to resolve exact Action ID + Version and store normalized inputs, schema version, and Catalog Version.
8. Ensure a definition being present does not imply it can execute. No execution adapter or command runner should be added.
9. Add unit, property/table-driven, and contract tests for deterministic digest, registration-order independence, version changes, strict validation, default normalization, unknown Action rejection, and inability to obtain an execution adapter for mutating Actions.

## Hard boundaries

- No Kubernetes API calls, writes, or side effects.
- No Run/Step engine, scheduler, leases, retries, or background workers.
- No shell, kubectl, scripts, arbitrary command execution, or user-supplied executable code.
- AI/user text may never be compiled into executable actions. Any suggested Action must resolve to a registered ID + Version and pass typed validation.
- Do not implement Plan/Approval storage or CommitPlan.
- Do not edit ADRs or create permanent architecture documents.

## File ownership / collision avoidance

Own only the new catalog domain package and its tests, plus the smallest necessary additions to existing shared test fixtures if approved first. Do not edit `internal/store`, `internal/pgstore`, `internal/filestore`, `internal/app`, transport handlers, frontend, or ADR files. If an existing shared package must change, stop and report the exact reason before touching it.

## Interface coordination

Publish the exported Go API, core types, and error semantics in your PR description. Coordinate the smallest stable read-only interface with Developer B; do not import B's Plan package or create a circular dependency. Developer B consumes this lane; the catalog must not depend on Plan.

## Required tests and quality gates

- Stable digest for equivalent definitions regardless of registration order.
- Any semantic definition/schema/version change changes the appropriate digest/version.
- Defaults are normalized before canonical digest.
- Unknown fields, malformed values, unsupported schema versions, and out-of-range values fail closed.
- Exact historical Action versions remain resolvable.
- Mutating definitions have no execution adapter.
- Run relevant Go tests, race tests where applicable, `go vet`, and repository formatting/lint commands for touched packages.

## Completion report

Report:
1. Files changed and public API.
2. Catalog version/canonicalization design.
3. Validation and risk semantics.
4. Tests/commands and exact results.
5. Any unresolved contract issue.
6. PR link and head SHA.

Do not merge. Do not delete this prompt; it is removed only after the entire Phase 3 implementation is accepted and ADR statuses are updated.
