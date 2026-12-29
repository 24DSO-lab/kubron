# Autonomous production readiness

## Current verdict — Web and Desktop Scale paths implemented; operational acceptance remains

The reviewed production mutating Action allowlist is limited to `kubernetes.deployment.scale@1`. Medium risk is unchanged. No other mutating Action is enabled automatically.

The Web/PostgreSQL runtime uses the explicit Organization-to-ServicePrincipal processor mapping and PostgreSQL Trigger/receipt stores. The standalone Desktop runtime uses the process-scoped Run Engine and the File-backed Phase 3 graph. Desktop Trigger processing is opt-in through the Processor selection saved in the native Desktop **Technical identities** screen; the `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` environment variable is an optional deployment override. It does not require Kubron Server or a system daemon.

## Desktop processor configuration

The configured ID must resolve to a real, active ServicePrincipal owned by the local Organization `local`, without a Team owner. At worker composition, Desktop verifies the identity revision and its successful Critical Audit outcome. Missing, malformed, unknown, inactive or unaudited identity disables worker composition; there is no fallback to the interactive user or a fabricated identity.

The processor ServicePrincipal needs a cluster-scoped Grant for the reserved Trigger processing operation/action. The Trigger Source execution principal is separate: it needs the Action-specific Grant, the required credential binding and a short-lived cluster-scoped local `operate` LocalPermissionGrant. The latter is a Kubron-local permission and is not Kubernetes RBAC. The current Autonomous Scale approval contract also requires one reviewer approval distinct from the initiating processor; the processor cannot self-approve its Plan. The production Scale path independently checks Kubernetes Authorization API and typed Scale preflight.

The native Desktop **Technical identities** screen now includes a dedicated Autonomous Processor panel. It creates and revokes the reserved local Organization ServicePrincipal and its exact, expiring, single-cluster processing Grant through the audited application services. It displays the configured and active identity, worker state/reason, grant state/expiry/revision and restart requirement. The panel and all Processor provisioning Wails methods are absent from Web RPC. Source execution identity, Action Grant, credential binding and local `operate` LocalPermissionGrant remain a separate section and are rejected for the Processor principal.

The normal administrator workflow is entirely in the shipped Desktop UI: create Processor identity, create its processing Grant, save the Processor selection, then fully restart Desktop. `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` is an optional deployment override only; it is not required for normal provisioning. If present, it takes precedence over the UI-saved selection and is surfaced as a configured/active mismatch. The detailed steps and diagnostics are in [Desktop installation and first launch](../docs-site/guide/desktop.md).

## Runtime and recovery model

Desktop's Trigger worker performs only the receipt → Autonomous Plan → Run handoff. It has no Runner or Kubernetes mutation capability. The existing process-scoped Run Engine owns execution. The worker, Plan/Run repositories, Target, Identity, Authorization, Budget, controls, Critical Audit and shared revision coordinator are composed over the Desktop File data root.

The receipt is durably accepted with signed source provenance, digest and deduplication. The worker claims it with a lease/fencing epoch, verifies the source and processor, then uses stable idempotency keys to create or read back one Plan and Run. Only after the exact durable handoff is verified does it complete the receipt. An ambiguous handoff leaves the receipt reclaimable; it must not create a second Plan/Run.

The crash/reopen integration test injects a worker failure after durable Plan and Run creation and before receipt completion, closes and reopens the File-backed graph, then verifies that the same Plan, Run and Step are reused and that one Runner invocation occurs after recovery. This is a simulated failure boundary, not a literal OS process kill and not a test of a crash after the external Kubernetes request. Unknown external outcomes are handled by the Run Engine's reconciliation/Unknown path and are never permission for blind retry.

## Required Desktop operator configuration

- In Desktop **Technical identities → Desktop Autonomous Processor**, create a real Organization-owned Processor ServicePrincipal.
- Create its exact Trigger processing Grant for the intended local cluster, with an explicit future expiry.
- Save the Processor selection in the panel and fully restart Desktop; leave the environment override unset for the normal UI workflow.
- Ensure the separate Trigger Source execution principal has its exact Action Grant, active credential binding and short-lived local `operate` LocalPermissionGrant.
- Keep Kubernetes RBAC independently configured for the identity used by the Scale client. Kubron's local `operate` permission does not replace Kubernetes Authorization API.
- Verify the worker status and diagnostic reason in the Desktop panel, then run a controlled positive/negative acceptance against a non-production cluster. Revoke each grant from the same UI using its audited revision-CAS operation when no longer needed.

Processor provisioning is now self-service in the shipped Desktop UI. Do not edit File-backed identity or authorization records manually, and do not call the administrative methods through Web RPC, HTTP/curl or DevTools. Every create/revoke operation remains server-authorized and audited; stale revisions and insufficient permissions fail closed.

## Safety invariants

- Trigger is provenance, not permission; it cannot select Action, credentials, principal, tenant or target scope.
- Every run uses the existing Plan/Run/Step/Attempt/Budget/Receipt pipeline and the single process-scoped Desktop Run Engine.
- Trigger Worker never invokes Runner or Kubernetes mutation APIs.
- The atomic dispatch boundary, SecurityGate, independent Kubernetes RBAC, typed action preflight, approvals, budget, time window, Kill Switch, rollout guardrails and Critical Audit remain mandatory.
- Missing, stale, unavailable, incomplete or mismatched evidence fails closed.
- Unknown external outcome requires fresh observation and reconciliation. Never blind-retry.
- Locking/minimizing the OS session does not stop a live Desktop process; closing the app stops its worker and durable receipts are recovered after lease expiry on a later launch.
- A green CI run proves the checks executed by those workflows, not a real operator configuration or manual Windows Desktop acceptance.
- DCO policy is unchanged.
