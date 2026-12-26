# ADR-0079: Desktop writes for Organization-owned Autonomy configuration

- Статус: Implemented (2026-12-26; Organization-owned Autonomy writes through service, revision CAS and Critical Audit)
- Дата: 2026-12-24
- Область: Desktop remote configuration, Web API, Autonomy domain and Critical Audit
- Связано: ADR-0038, ADR-0053, ADR-0056, ADR-0057, ADR-0059, ADR-0075

## Контекст

Desktop needs to create, update and deactivate supported Organization-owned Policy, Profile and Binding aggregates. The existing domain service already owns authorization, validation, lifecycle and revision CAS; Critical Audit already records intent/outcome. A separate Desktop repository, permission model or audit ledger would create a second source of truth.

## Решение

1. Desktop writes use the authenticated `POST /api/autonomy/configuration` command route. The server derives the Organization owner and actor from the authenticated session; client-supplied owner, actor, provenance, lifecycle and revision are never authoritative.
2. The route accepts only `create`, `update` and `deactivate` for Policy, Profile and Binding. Every request is checked by the existing Web tenant-admin boundary and again by `autonomy.Service` owner authorization. Team-owned aggregates and Source trust, Execution Identity, credentials and server-owned security controls are out of scope.
3. Updates and deactivations require `expectedRevision`; the domain service and repository enforce CAS. A stale write returns conflict and never overwrites newer state.
4. Desktop persists a random command key in the OS vault before sending a mutation. It reuses that key only for the exact same pending command and blocks a different command for the same resource until the pending command is resolved.
5. The server derives stable audit event/mutation IDs and aggregate IDs from the idempotency key. The HTTP boundary hashes the complete normalized command DTO (operation, resource, ID, expected revision, scope, constraints and profile reference) and passes that digest through the domain call context; the Critical Audit writer stores it in `RequestDigest` instead of hashing a derived aggregate. Before invoking `autonomy.Service`, every replay compares the durable intent's EventID, MutationID, RequestDigest, actor, Organization, action, resource type/ID and expected revision. A successful outcome must also carry the expected resulting resource revision. A repeated create additionally recognizes only an identical aggregate; update/deactivate replay is accepted only when the domain service confirms the current revision, desired state, actor and original command timestamp. Key reuse with a different payload conflicts.
6. A durable intent without a proven outcome is ambiguous. The server returns unknown/accepted without executing the mutation again; Desktop retains the pending key and does not rotate it. A confirmed conflict requires refresh and explicit reapplication as a new command.
7. DTOs expose only editable domain values and confirmed resource revision. Credentials, repository records and mutation actor identifiers remain private.

## Рассмотренные альтернативы

- Direct repository access from HTTP handlers: rejected because it bypasses domain authorization, validation and lifecycle rules.
- Optimistic Desktop persistence or a local configuration copy: rejected because the server is the sole source of truth.
- Retrying with a new key after timeout: rejected because it can duplicate a committed mutation.
- Generic mutation endpoints for trust, identity or credentials: rejected because those have separate security contracts and are not ordinary Autonomy configuration.

## Последствия и критерии проверки

- All mutations remain behind the existing `autonomy.Service`, revision CAS and Critical Audit intent/outcome.
- Server-side authorization is mandatory even when Desktop hides or disables editing.
- Tests cover same-key replay, changed-payload key reuse, stale revisions, authorization denial without state change, audit failure, and Desktop pending-key retention across unknown outcomes.
- UI refreshes after success and conflict; a conflict is never silently rebased.
- This ADR does not enable Production mutating Actions or change `RequiredLocalPermissions: operate`.
