# Autonomous production readiness

## Current verdict — Web Scale enabled; Desktop parity still in progress

The Web production Plan-bound runtime now registers exactly one mutating Action: kubernetes.deployment.scale@1. PR #456 enabled the ScaleRegistry only after the trusted execution identity, credential-bound Kubernetes client provider and immutable Target Snapshot resolver are composed. Medium risk is unchanged. No other mutating Action is allowlisted.

The production server composes signed trigger ingress and Inbox processing only when PostgreSQL is present, the explicit Organization-to-ServicePrincipal processor mapping is configured, and the complete server dispatch evidence composition is available. Both ingress and worker use the same pgstore Store TriggerBackend. Otherwise ingress/processing remains disabled and fail-closed.

The ingress endpoint authenticates and durably accepts a receipt. The worker claims a receipt with PostgreSQL lease fencing, reloads authoritative processing context and delegates to the receipt processor. The processor creates a new committed Plan and Run through the existing pipeline; it does not dispatch an Action directly.

## Required Web deployment configuration

The operator must provide the following values through the deployment's protected environment/Helm configuration. IDs must refer to real provisioned records and must not be copied from examples:

- KUBRON_DEPLOYMENT_ID — stable identifier for this Kubron deployment.
- KUBRON_DEPLOYMENT_AUDIT_ORGANIZATION_ID — exact PostgreSQL Organization ID used for deployment audit ownership.
- KUBRON_PHASE6_PROCESSOR_PRINCIPALS — explicit OrganizationID=ServicePrincipalID mapping for the trusted processor principal.

The processor ServicePrincipal must exist and have the exact required authorization, credential bindings and grants/delegations. Missing, mismatched or unavailable configuration disables ingress/processing; it must not fall back to an interactive user or a fabricated identity. This repository change does not prove that a real production cluster has been configured or rolled out.

## Desktop standalone status

Desktop already has a process-scoped Run Engine and File persistence graph. It does not yet have the complete local Autonomous production composition: its registry is still empty and its runtime parts do not supply the File-backed Phase 6 atomic dispatch boundary, dispatch trust, Budget lifecycle and Autonomous evidence. File-backed LocalPermissionGrant and trusted local receipt/handoff are also incomplete.

Therefore Desktop Autonomous mutation remains fail-closed. This is an implementation gap, not a product restriction: Desktop-only must eventually provide the same supported Autonomous functionality without requiring Kubron Server or a system daemon. See ADR-0039 and ADR-0072.

## Safety invariants

- Trigger is provenance, not permission; it cannot select Action, credentials, principal, tenant or target scope.
- Every run uses a new immutable Plan and the existing Run Engine.
- SecurityGate, independent Kubernetes RBAC, action-specific preflight, approvals, budget, time window, Kill Switch, rollout guardrails and Critical Audit remain mandatory.
- Unknown external outcome requires fresh observation and reconciliation. Never blind-retry.
- Web Scale activation does not imply a real deployment rollout; operator configuration and target-cluster rollout are separate acceptance steps.
- DCO policy is unchanged.
