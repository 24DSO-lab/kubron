# Autonomous production readiness

## Current verdict — Web and Desktop Scale paths implemented; operational acceptance remains

The reviewed production mutating Action allowlist is limited to `kubernetes.deployment.scale@1`. Medium risk is unchanged. No other mutating Action is enabled automatically.

The Web/PostgreSQL runtime uses the explicit Organization-to-ServicePrincipal processor mapping and PostgreSQL Trigger/receipt stores. The standalone Desktop runtime uses the process-scoped Run Engine and the File-backed Phase 3 graph. Desktop Trigger processing is opt-in through `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID`; it does not require Kubron Server or a system daemon.

## Desktop processor configuration

The configured ID must resolve to a real, active ServicePrincipal owned by the local Organization `local`, without a Team owner. At worker composition, Desktop verifies the identity revision and its successful Critical Audit outcome. Missing, malformed, unknown, inactive or unaudited identity disables worker composition; there is no fallback to the interactive user or a fabricated identity.

The processor ServicePrincipal needs a cluster-scoped Grant for the reserved Trigger processing operation/action. The Trigger Source execution principal is separate: it needs the Action-specific Grant, the required credential binding and a short-lived cluster-scoped local `operate` LocalPermissionGrant. The latter is a Kubron-local permission and is not Kubernetes RBAC. The current Autonomous Scale approval contract also requires one reviewer approval distinct from the initiating processor; the processor cannot self-approve its Plan. The production Scale path independently checks Kubernetes Authorization API and typed Scale preflight.

The Wails App exposes audited methods to create/revoke the processor principal, processing Grant and local permission grant. There is not yet a dedicated Desktop Settings screen or in-app processor health panel. The user-facing setup and diagnostics are documented in [Desktop installation and first launch](../docs-site/guide/desktop.md). Changing the environment variable requires a full Desktop restart; grants and identity state are revalidated at operation boundaries.

## Runtime and recovery model

Desktop's Trigger worker performs only the receipt → Autonomous Plan → Run handoff. It has no Runner or Kubernetes mutation capability. The existing process-scoped Run Engine owns execution. The worker, Plan/Run repositories, Target, Identity, Authorization, Budget, controls, Critical Audit and shared revision coordinator are composed over the Desktop File data root.

The receipt is durably accepted with signed source provenance, digest and deduplication. The worker claims it with a lease/fencing epoch, verifies the source and processor, then uses stable idempotency keys to create or read back one Plan and Run. Only after the exact durable handoff is verified does it complete the receipt. An ambiguous handoff leaves the receipt reclaimable; it must not create a second Plan/Run.

The crash/reopen integration test injects a worker failure after durable Plan and Run creation and before receipt completion, closes and reopens the File-backed graph, then verifies that the same Plan, Run and Step are reused and that one Runner invocation occurs after recovery. This is a simulated failure boundary, not a literal OS process kill and not a test of a crash after the external Kubernetes request. Unknown external outcomes are handled by the Run Engine's reconciliation/Unknown path and are never permission for blind retry.

## Required Desktop operator configuration

- Create a real Organization-owned processor ServicePrincipal using the audited Desktop identity method.
- Issue the processor's exact processing Grant for the local Organization and intended cluster, with an explicit expiry.
- Configure `KUBRON_DESKTOP_TRIGGER_PROCESSOR_PRINCIPAL_ID` in the environment inherited by Kubron, then restart the app.
- Ensure the separate Trigger Source execution principal has its exact Action Grant, active credential binding and short-lived local `operate` LocalPermissionGrant.
- Keep Kubernetes RBAC independently configured for the identity used by the Scale client. Kubron's local `operate` permission does not replace Kubernetes Authorization API.
- Verify startup logs and run a controlled positive/negative acceptance against a non-production cluster. Revoke each grant using its audited CAS API when no longer needed.

The current Desktop application has no dedicated Settings workflow for processor provisioning or status. Do not edit File-backed identity or authorization records manually. If an operator cannot call the documented audited Wails methods through an approved administration workflow, provisioning is not yet self-service and must be completed by an authorized operator.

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
