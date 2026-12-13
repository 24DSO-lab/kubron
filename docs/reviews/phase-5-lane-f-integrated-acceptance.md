# Phase 5 Lane F — Integrated Acceptance and Independent Security Review

**Verdict: BLOCKED.** This report records a code-level review of the integrated `refactor` candidate. It does not approve `kubernetes.deployment.scale@1`, does not change the production allowlist, and does not declare Phase 5 Implemented.

## Reviewed revisions and integration

- `refactor` base HEAD: `29eb523a2c4dc6b0563556b90f420e0e0803da67`.
- Lane F test commit reviewed: `bf30bc38284804157330fbd3d1edae8e3d9bd3bb`.
- The only commit after the D3 merge on `refactor` was the docs-only Lane F prompt commit. Comparing D3 merge `74342c4e16f4060408d4fc428ce08b2655230122` to `refactor` shows exactly one added file: `docs/prompts/phase-5/lane-f-integrated-acceptance-security-validation.md`.
- All seven required PRs are merged into `refactor`:
  - #369 — `bf018c7180eeebc99e2b3856ec67ef6698387708`
  - #372 — `cbddc151ccdc88e56fadb51429abb36252323cc0`
  - #370 — `20e78c89783188aae7a9bf22155ee17a2b9e6af9`
  - #383 — `bb6db31869f4253a1bcaf8ea28ee6ec9caea0aab`
  - #373 — `d6dc2e6ebab74df2c499245b9eb90190fcff2e49`
  - #384 — `f04bd22f4b54306ad9bb8702c8f098433449ac12`
  - #382 — `74342c4e16f4060408d4fc428ce08b2655230122`

## Critical blocker: legacy Scale mutation bypasses the Run Engine

The integrated candidate still exposes direct Scale mutation methods outside the Phase 5 Engine:

1. `internal/app/app_workloads.go` — `App.ScaleDeployment`, `App.ScaleReplicaSet` and `App.ScaleStatefulSet` check only `auth.PermOperate`, then call `a.k8sMgr.Scale...`.
2. `internal/k8s/deployments.go` — `Manager.ScaleDeployment` obtains `GetActiveConnection()`, performs `GetScale`, changes replicas and calls `UpdateScale`.
3. `internal/k8s/replicasets.go` and `internal/k8s/workloads.go` contain the same direct active-connection pattern for ReplicaSets and StatefulSets.
4. `internal/server/methods.go` includes `ScaleDeployment`, `ScaleReplicaSet` and `ScaleStatefulSet` in the Web-exposed method allowlist; they are not in `deniedMethods`.
5. `frontend/src/resources/actions.ts` selects one of these methods and calls it directly from the scale UI.

This is not merely a theoretical alternative: it is an application-reachable mutation path using the active/interactive Kubernetes connection. It bypasses committed Plan digest, Approval, Assisted provenance, Plan-bound identity/credential resolution, the shared SecurityGate, plan-bound RBAC review, ActionPreflight and the Engine's Critical Audit dispatch boundary. Local `PermOperate` authorization is not equivalent to the Phase 5 security contract.

**Affected acceptance criteria:** §2, §3, §5, §6, §8 and §13 of the Lane F prompt. The fact that `production.Production().Len() == 0` does not neutralize this separate path.

**Required corrective scope (separate production PR; not implemented here):** owners of the existing workload scaling UI/API must either route all Deployment scaling through the Plan/Approval/Run Engine flow, or explicitly disable/retire the direct scaling methods in both Desktop and Web. ReplicaSet and StatefulSet legacy mutation methods must be considered separately and must not become hidden write paths. Add regression tests proving the exposed app/server methods cannot issue direct `UpdateScale` calls or use the active connection for the Phase 5 Scale action. Coordinate with Lane B (typed adapter), Lane C (Engine/SecurityGate), and the Web/Desktop runtime owners (D2/D3). This requires an explicit production behavior decision and is intentionally outside Lane F's allowed test/docs-only scope.

## Web/Desktop integration gap

- Desktop has the positive composition test `TestDesktopRunRuntimeD3ProductionCompositionDispatchesTypedAdapterOnce` and the negative test `TestDesktopRunRuntimeD3NegativeBoundariesNeverDispatch` in `internal/app/run_runtime_desktop_d3_integration_test.go`.
- Web has empty-allowlist and fail-closed coverage (`TestNewWebPlanBoundRunRuntimeComposesProductionDependenciesAndKeepsScaleDisabled`, `TestProductionAllowlistBlocksKnownActionBeforeDispatchInWebRuntime`) and generic Run runtime tests.
- No equivalent positive Web test was found that exercises `newWebPlanBoundRunRuntime` with the test-only registry seam and dispatches through the Plan-bound Web identity/credential/RBAC composition.

**Required test-only follow-up:** add a Web integration test using the real Web composition and isolated PostgreSQL test store, injecting only the test registry seam. Assert that the RBAC reviewer and typed adapter receive the exact same ClusterID, PrincipalRef/revision, CredentialBindingRef/revision and CredentialVersion; then cover Approval/provenance and revoke/owner-mismatch fail-closed cases. Do not expose a production registry injection option.

## Production allowlist and test seam review

Code inspection confirms that the current Web constructors call `production.Production()`; Desktop `NewDesktopRunRuntime` defaults to `production.Production()`; and `App.startRunRuntime` only passes its unexported test options when invoked from same-package tests. `Production()` returns an empty registry, and existing tests assert that it excludes `kubernetes.deployment.scale@1`.

Lane F added one narrow architecture-test improvement in `internal/run/engine/production/registry_test.go`: the AST guard now rejects production call sites for `production.ScaleRegistry` as well as `NewRegistry` and `Entry`. This is a test-only change; it does not change the registry or any runtime behavior. The exported `ScaleRegistry` constructor remains a future enablement API, so its call-site guard must remain in place.

## Existing evidence inventory

### Tests found in the integrated source

- Exact five SelfSubjectAccessReview permissions and fail-closed outcomes: `internal/run/engine/phase5_contracts_test.go`; `internal/planidentity/reviewer_test.go` (`TestRBACReviewerUsesAllFiveExactSSARAttributes`, denied/incomplete/timeout cases).
- Independent Plan/Principal/Cluster/Binding ownership and grant/delegation revisions: `internal/planidentity/resolver_test.go`, `trusted_test.go`, `reviewer_test.go`.
- Scale UID, ResourceVersion, HPA and fresh-read behavior: `internal/k8s/scale/scale_adapter_test.go`.
- Shared Engine failure boundaries: `internal/run/engine/engine_test.go`, `phase5_contracts_test.go`, `securitygate/gate_test.go`, `internal/run/adr_compliance_test.go`.
- Web and Desktop runtime composition: `internal/app/run_runtime_test.go`, `web_run_identity_test.go`, `run_runtime_desktop_d3_integration_test.go`.

These unit/contract tests are useful evidence, but they do not close the missing Web positive composition test or the legacy Scale bypass.

### CI evidence and limitations

The D3 PR head `8b7dcc1de211de3031cae3477f29f888f23acd85` and its merge commit `74342c4e16f4060408d4fc428ce08b2655230122` have the same Git tree `ef6404e6fa3b3e057b2426c6e2e0d7b6e5b5525b`. On that exact code tree:

- CI run [49081032728](https://github.com/24DSO-lab/kubron/actions/runs/49081032728) — all listed jobs passed, including Go build/vet/tests, race, Windows, PostgreSQL 16 migrations/integration, frontend, Web E2E, HA E2E and verified-tree recording.
- Firefox/CSP run [49081032723](https://github.com/24DSO-lab/kubron/actions/runs/49081032723) — passed.
- Credential integration run [49081032734](https://github.com/24DSO-lab/kubron/actions/runs/49081032734) — both Keycloak and Keycloak+kind jobs passed.
- CodeQL run [49081032786](https://github.com/24DSO-lab/kubron/actions/runs/49081032786) — JavaScript/TypeScript, Actions and Go analyses passed.

The current `refactor` HEAD `29eb523a2c4dc6b0563556b90f420e0e0803da67` is a later docs-only tree. Its CI run [49096193913](https://github.com/24DSO-lab/kubron/actions/runs/49096193913) passed the workflow but skipped Go, race, Windows, PostgreSQL, frontend, Web E2E and other code jobs because the diff was documentation-only. Firefox run [49096193880](https://github.com/24DSO-lab/kubron/actions/runs/49096193880) also skipped the E2E job. These are not evidence that those checks ran on that exact SHA.

Lane F PR #385 runs on candidate commit `bf30bc38284804157330fbd3d1edae8e3d9bd3bb`:
- [CI run 49097053244](https://github.com/24DSO-lab/kubron/actions/runs/49097053244)
- [Firefox/CSP run 49097053279](https://github.com/24DSO-lab/kubron/actions/runs/49097053279)
- [CodeQL run 49097053201](https://github.com/24DSO-lab/kubron/actions/runs/49097053201)

At report creation these runs were still in progress. The Credential integration workflow did not trigger for this PR because its path filter excludes `internal/run/engine/production/**`; the previous successful run above is on the D3 tree, not the Lane F candidate SHA. Do not treat pending or skipped jobs as successful evidence.

## 14-criterion acceptance matrix

| # | Criterion | Status | Evidence / reason |
|---:|---|---|---|
| 1 | Git scope and integration | Accepted | Base SHA recorded; all seven PRs merged; only the Lane F prompt followed #382 before this branch. |
| 2 | Production allowlist and no bypass | **Blocked** | Registry constructors are empty in Web/Desktop, but legacy app/server Scale methods call active-connection `UpdateScale` outside the Engine. |
| 3 | Shared Web/Desktop execution chain | **Blocked** | Desktop positive composition test exists; equivalent Plan-bound Web positive test is missing. |
| 4 | Independent ownership, grants and delegation | **Blocked** | Domain resolver tests exist, but the complete cross-runtime execution matrix is not proven end-to-end in Web. |
| 5 | Approval and Assisted provenance | **Blocked** | Shared contracts/tests exist; no positive Plan-bound Web runtime test proves the complete trusted provenance/Approval chain. |
| 6 | Plan-bound credentials and Kubernetes RBAC | **Blocked** | Exact SSAR contract is tested; same-tuple Web execution evidence is incomplete and legacy active-credential Scale path bypasses it. |
| 7 | Typed Scale contract | Accepted | Typed adapter and unit tests cover target identity, UID/RV, HPA, bounded replicas/delta, preflight and fresh read. This does not authorize production execution. |
| 8 | Audit and Phase 4 invariants | **Blocked** | Shared Engine tests and prior green CI exist, but legacy Scale mutation bypasses the Engine audit boundary. |
| 9 | Required integration/negative tests | **Blocked** | Desktop integration and shared negative tests exist; Web positive composition parity and legacy bypass regression tests are missing. |
| 10 | CI/evidence on candidate SHA | **Blocked** | Prior D3 tree is green; current refactor code jobs were skipped; Lane F PR checks were pending and Credential integration did not trigger. |
| 11 | ADR status and temporary prompts | **Blocked** | ADR-0052 still says D0 In Progress; ADR-0071 is In Progress. Do not update either or delete prompts until blockers/evidence are resolved. |
| 12 | Defect handling | Accepted | Findings are documented with concrete files, impact and separate corrective scope; no production behavior was changed. |
| 13 | Prohibited scope | **Blocked** | No allowlist enablement or Phase 4 changes were made, but existing interactive Scale paths violate the no-bypass requirement. |
| 14 | Final verdict/report | Accepted | This report records the evidence and blockers; no merge or allowlist decision is made. |

## Final verdict

**Scale is NOT ready for a separate production allowlist decision.** The most immediate blocker is the already reachable legacy Scale API using the active Kubernetes connection. Before any allowlist decision, a separate production PR must close that path and prove both Web and Desktop use only the shared Engine contract. The Web positive Plan-bound integration test and exact candidate CI evidence must also be completed.

`production.Production().Len() == 0` remains required and must remain true. No Scale Action has been added to the production allowlist. No PR was merged. ADR-0052/0071 were not changed and temporary Phase 5 prompts were not deleted because acceptance has not been reached.
