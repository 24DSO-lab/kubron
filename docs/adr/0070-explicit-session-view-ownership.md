# ADR-0070: Explicit ownership of dependencies in web session views

- Status: Implemented (2026-12-26)
- Date: 2026-12-12
- Scope: Core (`internal/app`) — creation of the per-session `App` view
- Related: ADR-0016, ADR-0020

## Context

`NewSessionView` built a session view with `v := *root` and then overwrote selected fields. Every field that was not overwritten was inherited by accident, including pointers to state that belongs to one owner: the Desktop SSO state (mutable, mutex-guarded), the Desktop Run Engine, the File data-root lock and the plan context cancel function. A view that ended its session would call the root's `planCancel`. Adding a field to `App` silently put it into every view.

## Decision

1. The fields of `App` are split by owner and the split is visible in the code:
   - `processDeps` (embedded, `app_deps.go`) — process-level dependencies that are immutable after start-up or thread-safe by design (stores, audit, broker, limiters, replica settings). A view gets a snapshot of this group only.
   - root-only fields (`fileProcessLock`, `fileOwnershipErr`, `runRuntime`) — a view never receives them.
   - view-owned fields (cluster manager, port-forward manager, user session, sign-in state, lifetime context, Target, Autonomy, Web Plan, Desktop SSO state) — created for each view.
2. `OpenSessionView(root, source) (*App, error)` builds the view from an explicit literal and returns an error for a missing root, a root without a cluster manager or a stopped core, creating nothing in those cases. `NewSessionView` stays as a wrapper that returns `nil` on error, so existing callers and tests keep working.
3. The server shell treats a missing view as a refusal: `Login`/`SetupAdmin` over RPC answer `503 unavailable` instead of running on the shared instance.
4. `TestAppFieldOwnershipIsExplicit` fails for any `App` or `processDeps` field that is not classified, so a new field needs an explicit ownership decision.

Embedding keeps all existing field accesses (`a.store`, `a.audit`, …) and composite literals in tests unchanged.

## Rejected

- A separate `SessionScope` type that replaces `*App` for sessions: RPC and Wails dispatch by reflection over `*App` methods, so this would be a rewrite of the call surface.
- A generic dependency-injection container: no second consumer, more indirection.
- Changing `NewSessionView` to return an error: about twenty test call sites and two shell call sites for no gain over the wrapper.

## Consequences

- A view no longer shares Desktop SSO state, Run Engine, file-root lock or the plan context with the root or other views.
- `processDeps` is copied once per view at creation; setters called on the root after a view exists are not visible to it (unchanged from `v := *root`).
