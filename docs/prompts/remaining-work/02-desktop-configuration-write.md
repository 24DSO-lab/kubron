# 02 — Desktop Autonomy Configuration Write

Implement protected Desktop mutation of the Organization-owned Autonomy configuration supported by the existing domain model.

1. Audit `internal/autonomy`, authorization, audit, desktop remote APIs and Web handlers before design.
2. Add create/update/deactivate operations only for Policy, Profile and Binding types whose existing domain services support them.
3. Route mutations through existing domain services, never direct repository calls from handlers.
4. Use revision/CAS semantics; stale writes return conflict and never overwrite newer state.
5. Every mutation has retry-safe idempotency and Critical Audit intent/outcome.
6. Authorize on the server for every operation and enforce owner scope; UI state is not authorization.
7. Do not expose generic endpoints for Source trust, Execution Identity, credentials or server-owned security controls.
8. DTOs must not expose credentials, tokens, internal repository structs or unnecessary actor identifiers.
9. Do not create a local configuration copy or alternate source of truth.
10. Define safe behavior for lost connection before/after commit and ambiguous responses.
11. Add Desktop editing UI with current revision, explicit save confirmation, conflict handling and refresh after success.
12. Hide/disable unavailable capabilities, but retain server-side enforcement.

Tests: authorization matrix, stale revision, idempotent retry, audit failure, network loss around commit, cross-Organization access, prohibited entity mutation, and proof that unauthorized writes leave state unchanged.

Do not include Team-owned configuration in this assignment; that is #03. Deliver API, UI, tests and PR.
