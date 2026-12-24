# 10 — Parent/Child Outcomes and Web/Desktop Observation

Implement secure observation of orchestration.

1. Display Parent Run, child Runs, cluster scope, waves and Step progress.
2. Represent success, failure, blocked, cancelled, partial success and Unknown distinctly.
3. Never hide per-cluster failure behind aggregate success.
4. Provide safe links to Plan, Approval, Run and audit evidence.
5. Authorize every child resource independently; Parent visibility does not grant child visibility.
6. Prevent cross-Team data leaks in details, counts, filters, cursors and metadata.
7. Bound response sizes and paginate.
8. Server is authoritative for aggregate state; UI must not invent it.
9. Support both Web and Desktop and localize new user-facing messages.
10. Explain Unknown and required reconciliation clearly.

Test mixed owner scopes, partial success, Unknown, cross-Team access, inaccessible child, pagination, stale UI state and network loss.

Deliver secure observation APIs and Web/Desktop UI.
