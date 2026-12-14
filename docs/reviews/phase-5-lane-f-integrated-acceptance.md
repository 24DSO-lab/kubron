# Phase 5 Lane F — Integrated Acceptance and Independent Security Review

**Verdict: ACCEPTED — Phase 5 is Implemented.** Restricted Assisted Write infrastructure for `kubernetes.deployment.scale@1` is complete and verified end to end on the Web runtime, with Web/Desktop parity on the shared security and execution contracts.

**This verdict does not enable production Scale.** `production.Production().Len() == 0`; no Scale Action is in the production allowlist, there is no feature flag that enables it, and the legacy direct Scale entry points remain blocked. Autonomous execution is Phase 6 and is not started.

This report supersedes the earlier BLOCKED revisions of this file (summarised in «Superseded history» at the end).

## Reviewed revision

| Item | Value |
|---|---|
| PR | #385, branch `lane-f-integrated-acceptance` |
| Base | `refactor` at `29eb523a2c4dc6b0563556b90f420e0e0803da67` |
| Reviewed code HEAD | `b7b70d8b257e719cd94d380825c65561593f889f` |
| Independent verification | Code fixes at this HEAD were reported accepted by the repository owner's independent verification (2026-12-14). No separate review document exists in the repository; this report is the written record. |

Status vocabulary used below: **Verified** — implemented, covered by the named tests and by CI on the reviewed HEAD; **Implemented** — implemented and tested, with a residual limitation stated in the row; **Not Applicable**; **Blocked**.

## A. Web Plan-Bound Assisted Write path

The complete Web execution path exists and is exercised by one positive test, `TestWebF1PlanBoundAssistedScaleRunsThroughSharedEngine` (`internal/app/web_run_scale_f1_integration_test.go`, real PostgreSQL), plus the negative matrix in section D.

| Stage | Where |
|---|---|
| Web Plan resolver | `internal/plan/web_facts.go` (`WebTrustedPlanFactsResolver`) |
| Exact Phase 5 Action eligibility | `internal/plan/action_contract.go` (`Phase5AssistedWriteEligible`, `ActionClassAllowedInPlan`) — exact Operation+Action `kubernetes.deployment.scale@1`, single-Action Plan, explicit principal selector (Assisted intent) |
| Target Snapshot-bound identity | Target Identity comes only from the validated Snapshot; Scale inputs are exactly `expectedReplicas` and `replicas` (`ValidateActionInputContract`) |
| PostgreSQL CommitPlan validation | `internal/pgstore/plan.go` — `validatePlanRevisionVector` → trusted `PlanActionValidator` (`plan.ValidateCommitAction`) |
| PostgreSQL ValidateForExecution | same validator and revision vector, plus `validatePlanInitiatorAccess` |
| Local `operate` | Catalog `RequiredLocalPermissions == ["operate"]`; checked at Plan time and re-checked at execution from durable state |
| Technical Grant and Delegation | `authorization` evaluator; revisions bound in the Plan and re-validated |
| Assisted Policy | `desktopEvaluateAutonomy` (shared by both runtimes); gate `assistedMutationPolicyAllows` |
| Approval | exact Plan/digest binding, quorum, separation of duties, append-only revocation |
| Trusted Assisted provenance | explicit authenticated user request for one committed Plan |
| Durable Run, Web Worker, shared SecurityGate | shared Engine; Phase 4 state machine, leases and fencing unchanged |
| Plan-bound Execution Identity | `internal/planidentity`; same Principal, CredentialBinding and CredentialVersion for the Reviewer and the Adapter |
| Kubernetes RBAC Reviewer | five SelfSubjectAccessReview permissions (ADR-0043); any deny, timeout, unavailable or incomplete result blocks dispatch |
| ActionPreflight, typed Scale Adapter | `internal/k8s/scale` |
| Independent post-mutation verification | fresh read; mutation response alone is never success |
| Critical Audit outcome | intent durably confirmed before dispatch; ambiguous outcome stays Unknown |

## B. Web/Desktop parity

Web and Desktop have **different runtime composition roots**. They share the security and execution contracts below; this report does not claim identical composition.

| Shared contract | Evidence |
|---|---|
| Exact Action eligibility, canonical inputs, Target Snapshot | Both resolvers call `ActionClassAllowedInPlan`, `Phase5AssistedWriteEligible` and `ValidateActionInputContract`. `TestWebAndDesktopAgreeOnScaleEligibility` runs 18 identical fixtures through both and requires the same accept/reject decision (exact Scale; wrong Action ID, Action version and Operation version; other mutating Action with Scale-identical facts; missing ResourceVersion; wrong UID; wrong API group; wrong Kind/Resource; target keys in inputs; invalid replicas; no Assisted selector). |
| Assisted Policy | `TestWebAndDesktopAgreeOnAssistedPolicyDecision` (no policy = Observe, Assisted, Observe ceiling, policy/profile/binding revision carried into the revision vector) and `TestWebAndDesktopReportAutonomousPolicyIdentically`. |
| Owner/tenant, Grants and Delegations | Same `authorization` evaluator and `target` ownership resolution; Web cases in the F1 matrix, Desktop in `TestDesktopTrustedPlanFactsResolverRequiresExactUserCredential` and `run_runtime_desktop_d3_integration_test.go`. |
| Approval, SecurityGate, ActionPreflight, Audit, verification | One Engine, SecurityGate and registry for both runtimes (Phase 4 contract tests, `securitygate` tests, Scale adapter tests). |
| Plan-bound identity, CredentialBinding and CredentialVersion, Kubernetes RBAC | `internal/planidentity` and `ValidatePlanBoundKubernetesRBACReview` are used by both; runtime-specific identity sources are validated independently. |

Parity defects found and fixed in this PR: Desktop used an inline Scale check (Action ID/version only, no exact Operation, no shared input contract), and Web accepted a mutating Scale without the explicit Assisted selector. Both now use the shared contract.

Limitation: the parity tests compare resolver decisions on identical fixtures; execution-time outcomes are shared by construction (one Engine/Gate) and are exercised end to end on Web (F1) and Desktop (D3) separately, not by one combined fixture.

## C. Authorization model

The five layers are independent; none substitutes for another.

1. **Kubron local user** — the existing `operate` permission only.
2. **Technical Principal** — exact Grant for Operation + Action, active Principal at the current PrincipalRevision, correct target scope.
3. **Team ServicePrincipal** — Grant plus Team Delegation.
4. **Organization ServicePrincipal** — explicit, scoped Organization Grant (ADR-0071).
5. **Kubernetes** — five RBAC checks through the Plan-bound Execution Identity.

No new global Kubron permissions were added; `internal/auth` is unchanged. `write` and `clusters.manage` are neither required for nor sufficient for Scale. Pinned by `TestScaleRequiresExactlyExistingOperatePermission` (Scale requires exactly `operate`; operator holds `operate` without `write`/`clusters.manage`; `scale`, `cluster.scale`, `cluster.write` do not exist) and `TestWebScalePlanAllowedByExistingOperateOnly`, `TestWebScalePlanDeniedWithoutOperate`, `TestWebScalePlanDoesNotRequireWriteOrClusterManage`.

Organization Grant coverage is at the evaluator and PostgreSQL layers: `TestEvaluator_ServicePrincipalOrganizationGrantIsExplicitAndClusterBound`, `TestPostgresPlanCommitAllowsOrganizationGrantForOrganizationOwnedCluster`, `TestPostgresPlanCommitRejectsOrganizationGrantChangedAfterDraft`, `TestPostgresPlanExecutionRejectsRevokedOrganizationGrant`. The F1 end-to-end ServicePrincipal scenario runs on a Team-owned cluster (Grant + Team Delegation); an Organization-owned cluster is not run through the Worker end to end.

## D. Negative scenarios

`TestWebF1RuntimeBoundariesNeverMutateKubernetes` drives each case through the real Web runtime after a Plan has been committed and approved, and asserts for every case: **typed Adapter dispatches == 0**, **Kubernetes update calls == 0**, and **no dispatch before Audit confirmation**. `TestWebF1InvalidPlansAreRejectedBeforeAnyRun` rejects the Plan before any Run exists, so no dispatch is possible.

| Scenario | Test | Zero Adapter dispatch / Kubernetes mutation |
|---|---|---|
| Grant missing | F1 invalid Plans: `no technical Grant` | no Run created |
| Grant revoked | F1 boundaries: `grant revoked`, `ServicePrincipal Grant revoked` | asserted |
| Delegation missing | F1 invalid Plans: `ServicePrincipal without Team Delegation` | no Run created |
| Delegation revoked | F1 boundaries: `ServicePrincipal Team Delegation revoked` | asserted |
| `operate` missing | F1 invalid Plans: `local initiator lacks operate`; F1 boundaries: `local initiator loses operate`; `TestWebScalePlanDeniedWithoutOperate` | asserted / no Run |
| Principal inactive or stale | F1 boundaries: `principal inactive`, `principal revision changed`, `ServicePrincipal inactive`; F1 invalid Plans: `principal inactive` | asserted / no Run |
| CredentialBinding revoked | F1 boundaries and invalid Plans: `credential binding revoked` | asserted / no Run |
| CredentialVersion mismatch | F1 boundaries: `credential version mismatch` | asserted |
| RBAC denied / unavailable / incomplete | F1 boundaries: `RBAC denied`, `RBAC timeout or unavailable`, `RBAC incomplete`; `TestPlanBoundRBACReviewFailsClosed`; `TestPlanBoundRBACReviewRequiresEachOfFivePermissions` (each of the five denied or missing) | asserted |
| No Assisted Policy | F1 boundaries: `no applicable Assisted policy` | asserted |
| Autonomous instead of Assisted | `TestAssistedMutationPolicyRequiresExplicitPerActionDecision` (SecurityGate, unit level); parity test reports Autonomous identically in both runtimes | **gate unit test only; no F1 end-to-end case** |
| Policy/Binding revision changed | `TestPostgresPlanCommitValidatesCurrentAutonomyPolicyRevision`, `TestPostgresPlanCommitValidatesCurrentAutonomyProfileAndBindingRevisions`, `TestPostgresPlanValidateForExecutionIsReadOnlyAndDetectsStaleFacts` (policy revision at execution) | **persistence-level; no F1 end-to-end case; execution-time check of profile/binding revision has no dedicated test** |
| Approval missing | `TestCreateRunRequiresSatisfiedApproval` | Run is not created |
| Approval revoked / expired | F1 boundaries: `approval revoked`, `approval expired` | asserted |
| Target Snapshot / UID mismatch | F1 boundaries: `target UID mismatch`; `TestWebF1ClientSnapshotDigestIsReplacedByTrustedDigest`; Preflight and adapter UID/digest tests | asserted |
| Critical Audit intent unconfirmed | F1 boundaries: `critical audit intent not confirmed`; `TestEngineAuditIntentFailureBlocksDispatch`; `TestEngineNoDispatchWithoutDurableStepIntent` | asserted (`unconfirmedDispatch == 0`) |
| Live state drift | F1 boundaries: `ActionPreflight failed: live replicas differ`; `TestDispatchRejects*AfterPreflight` | asserted |
| Unverified result | `TestWebF1UnverifiedResultIsNotRetriedNorSuccessful` | not retried, not Success |

## E. Production allowlist (unchanged constraint, re-verified)

- `production.Production().Len() == 0`: `TestWebRunRuntimeUsesTheEmptyProductionAllowlistAndFailsClosedWithoutDependencies`, `TestProductionAllowlistStaysEmpty`, `TestProductionAllowlistRemainsEmptyAndExcludesScale`, `TestProductionRegistryIsEmptyAndFailsClosed`.
- Scale absent from the production allowlist: `TestNewWebPlanBoundRunRuntimeComposesProductionDependenciesAndKeepsScaleDisabled`, `TestProductionAllowlistBlocksKnownActionBeforeDispatchInWebRuntime`, `TestWebRunCreationPersistsKnownActionWithEmptyProductionAllowlist`.
- Test-only registry unreachable from production: `TestScaleRegistryIsReferencedOnlyByTests`, `TestNewRegistryIsNotUsedByProductionCode` and the AST guard in `allowlist_guard_test.go` reject production references to `production.ScaleRegistry`, `NewRegistry` and `Entry`; `TestRegistryHasNoMutators`. No production code calls `ScaleRegistry(`.
- No feature flag: a repository search for Scale enablement flags/environment switches in Go, workflow, YAML and JSON sources found none.
- Legacy direct Scale blocked: `internal/k8s/scale_legacy_test.go` (`ErrDirectScaleDisabled` for Deployment, ReplicaSet, StatefulSet), `TestLegacyScaleRPCMethodsAreDenied`, `TestEveryAppMethodIsClassified`; the frontend entry point fails closed.

## F. CI evidence for HEAD `b7b70d8b257e719cd94d380825c65561593f889f`

All four workflows completed with conclusion `success` on this exact SHA (confirmed through the GitHub API, event `pull_request`):

| Workflow | Run |
|---|---|
| CI | [49233769487](https://github.com/24DSO-lab/kubron/actions/runs/49233769487) |
| E2E (Firefox, CSP) | [49233769525](https://github.com/24DSO-lab/kubron/actions/runs/49233769525) |
| Credential integration (Keycloak) | [49233769460](https://github.com/24DSO-lab/kubron/actions/runs/49233769460) |
| CodeQL | [49233769726](https://github.com/24DSO-lab/kubron/actions/runs/49233769726) |

Supplementary (not a substitute for CI): the new and changed packages (`plan`, `pgstore`, `run/...`, `auth`, and the `internal/app` F1/production tests) were also run locally against PostgreSQL 16 with no skips.

The documentation-only commit that records this report changes no code. CI for the final PR HEAD is recorded in the PR description; results of the code SHA above are not carried over to a code change.

## G. ADR-0052 Phase 5 acceptance matrix

| # | Criterion | Implementation | Tests | CI | Status |
|---:|---|---|---|---|---|
| 1 | Action contract/schema | `internal/actioncatalog`; `plan/action_contract.go` | `TestPhase5EligibilityIsExactAllowlistNotExecutionClass`, `TestScaleInputsDoNotCarryTargetIdentity`, `TestCommitActionRejectsInvalidScaleFacts`, `TestNormalizeOperationEnforcesCrossFieldDelta`, `TestCommitActionRejectsEveryNonExactMutatingAction`; catalog tests | CI 49233769487 | Verified |
| 2 | Authorization and tenant isolation | Web resolver, `pgstore` `validatePlanInitiatorAccess`, evaluator | section D rows; `TestScaleRequiresExactlyExistingOperatePermission`; `TestWebScale*`; `TestPostgresPlanApprovalIdempotencyAndTenantIsolation`; F1 `Plan author belongs to another Team` | CI 49233769487 | Verified |
| 3 | Approval binding/revocation | Plan Approval events, SecurityGate | `TestCreateRunRequiresSatisfiedApproval`, `TestGateRequiresApprovalBoundToTheExactPlan`, `TestApprovalRejectsWrongPlanDigest`, `TestApprovalQuorumAndSeparationOfDuties`; F1 `approval revoked`, `approval expired` | CI 49233769487 | Verified |
| 4 | Exact target, UID, preconditions | Target Snapshot, ActionPreflight, adapter | `TestPreflightBlocks*`, `TestDispatchRejectsUIDChangedAfterPreflight`, `TestDispatchRejectsResourceVersionChangedAfterPreflight`, `TestDispatchRejectsDeleteRecreateRace`; F1 `target UID mismatch`; parity cases for wrong API group and Kind/Resource | CI 49233769487 | Verified |
| 5 | Audit-before-dispatch | Engine ordering, Critical Audit | `TestEngineAuditIntentFailureBlocksDispatch`, `TestEngineNoDispatchWithoutDurableStepIntent`, `TestEngineRevalidatesAllowlistAfterAuditIntentBeforeDispatch`; F1 `critical audit intent not confirmed`; Phase 4 ambiguous read-back tests | CI 49233769487 | Verified |
| 6 | Mutation failure injection | Scale adapter, Engine | `TestScaleAdapterDispatchNotFound`, `TestScaleAdapterConnectionError`, `TestScaleAdapterDispatchPreconditionsNotDispatched`, `TestEngineAmbiguousDispatchBecomesUnknown`; F1 credential revoked / version mismatch before dispatch | CI 49233769487 | Implemented — no Scale-specific tests for timeout or connection reset distinct from `ConnectionError`, for a lost response after the request was sent, or for credential revocation *during* dispatch; those rely on the shared Engine Unknown model |
| 7 | Independent postcondition verification | Scale adapter fresh read | `TestScaleAdapterVerifyFreshSuccess`, `TestScaleAdapterVerifyFreshUIDMismatch`, `TestScaleAdapterVerifyFreshReplicasMismatch`, `TestScaleAdapterReconcileFreshSuccess`, `TestWebF1UnverifiedResultIsNotRetriedNorSuccessful` | CI 49233769487 | Verified |
| 8 | Unknown outcome and recovery | Phase 4 Engine, lease/fencing | `TestEngineAmbiguousDispatchBecomesUnknown`, `TestStaleWorkerCannotContinueAfterDispatchBoundary`, `TestRunWorkerRecoveryTransactionRollback`, `TestPendingRecoveryRequiresExpiredLeaseAndRetryDueTime` | CI 49233769487 | Verified for the shared Phase 4 contract; no Scale-specific crash/restart test |
| 9 | Retry safety | Engine retry classification | `TestRetryClassificationRequiresProof`, `TestUnknownStepCanRetryOnlyAfterExplicitEvidenceAndAudit`, `TestWebF1UnverifiedResultIsNotRetriedNorSuccessful` | CI 49233769487 | Implemented — no Scale-specific proof-of-non-application tests for same/different UID |
| 10 | Compensation isolation | No compensating Action exists; exact-version allowlist | `TestRegisteredActionIsRoutedOnlyByExactVersion`, `TestProductionAllowlistRemainsEmptyAndExcludesScale` | CI 49233769487 | Not Applicable — Phase 5 defines no compensating Action; the catalog and Run types carry compensation metadata only |
| 11 | Web/Desktop parity | shared contracts, section B | `TestWebAndDesktopAgreeOnScaleEligibility`, `TestWebAndDesktopAgreeOnAssistedPolicyDecision`, `TestWebAndDesktopReportAutonomousPolicyIdentically`; Desktop D3 integration | CI 49233769487 | Verified (composition roots differ by design) |
| 12 | Production allowlist enforcement | empty `Production()` registry | section E | CI 49233769487 | Verified |
| 13 | Independent security review | — | independent verification of `b7b70d8` reported accepted by the repository owner | — | Verified (no separate review artifact) |
| 14 | Full CI | all required workflows | section F | 49233769487, 49233769525, 49233769460, 49233769726 | Verified |

## H. Residual limitations (non-blocking, recorded for Phase 6 planning)

- Criteria 6, 8, 9: Scale-specific transport-level failure injection, crash/restart and retry-proof tests are not separate; they rely on the shared Phase 4 Engine contract.
- Autonomous and policy/profile/binding revision changes are proven at the SecurityGate and PostgreSQL layers, not as F1 end-to-end cases.
- Organization-owned cluster execution through the Worker is not an F1 end-to-end case (covered at evaluator and PostgreSQL layers).
- Parity is proven on identical resolver fixtures; execution outcomes are exercised separately for Web and Desktop.

## Superseded history

Earlier revisions of this report (BLOCKED) recorded: the legacy direct Scale bypass (`App.Scale*`, `Manager.Scale*`, Web RPC) and its fail-closed remediation, which remains in force; the then-missing Web Plan resolver and `CommitPlan` support for Scale (closed by the Web integration in this PR); intermediate CI results on earlier candidate SHAs (`bf30bc3`, `151a3d0`), which are not evidence for the HEAD above; and the CI/i18n remediation of the first candidate (unused import, missing locale strings), which is fixed.

Signed-off-by: Vadim <vmilyash@mts.ru>
