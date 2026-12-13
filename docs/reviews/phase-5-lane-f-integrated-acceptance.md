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

## Remediated blocker: legacy Scale API now fails closed

The initially identified direct Scale path has been closed in this Lane F PR without enabling production execution:

1. `App.ScaleDeployment`, `App.ScaleReplicaSet` and `App.ScaleStatefulSet` retain their bindings for compatibility, but after normal local authorization they return `k8s.ErrDirectScaleDisabled`; they no longer call the Kubernetes manager.
2. `Manager.ScaleDeployment`, `Manager.ScaleReplicaSet` and `Manager.ScaleStatefulSet` now return the same sentinel immediately. They no longer resolve `GetActiveConnection()`, call `GetScale` or call `UpdateScale`.
3. Web RPC removes all three methods from `allowedMethods` and explicitly classifies them in `deniedMethods`.
4. The frontend scale entry point fails closed with a localized explanation that scaling is unavailable until an approved Run Engine plan is supported.
5. Regression tests cover the three manager methods without an active connection and assert all three Web RPC methods are denied.

This intentionally disables the legacy interactive scaling feature rather than silently routing it through an incomplete execution path. The Phase 5 typed adapter remains test-only; the production allowlist is still empty. A future production enablement must be separately reviewed and must use the shared Engine contract.

## Web/Desktop integration parity

- Desktop positive and negative integration coverage remains in `internal/app/run_runtime_desktop_d3_integration_test.go`.
- Web now has a positive PostgreSQL-backed end-to-end composition test: `TestWebRunRuntimeD3ProductionCompositionDispatchesTypedAdapterOnce` in `internal/app/web_run_identity_test.go`.
- The Web test creates and commits the Plan through a real authenticated Web session, adds approval from a distinct human Web session, creates the Run through the Web session API, and waits for the PostgreSQL-backed Web Worker to finish it.
- It composes the production Web identity, credential, resolver, RBAC reviewer, Security Gate and Worker path. Only the typed Adapter registry, Kubernetes API server and Plan connection manager are isolated test seams; no production registry injection was added.
- Assertions verify the human initiator is distinct from the technical execution principal; the committed Plan's identity tuple (ClusterID, PrincipalRef/revision, CredentialBindingRef/revision and CredentialVersion) is used by both the Plan-bound RBAC Reviewer and typed Adapter; all five SelfSubjectAccessReview permissions are allowed; Reviewer revalidation occurs at both boundaries; Critical Audit intent is confirmed before dispatch; ActionPreflight and typed Adapter each run exactly once; exactly one Kubernetes Scale update occurs; and the Run reaches `RunSucceeded`.
- The test also asserts that the production execution allowlist remains empty.

**Remaining Web-specific negative coverage:** this positive test does not itself exercise revoked-credential, owner-mismatch or RBAC-denied dispatch cases. Those boundaries remain covered by the existing resolver/reviewer/Security Gate contract tests and Desktop negative integration test; a dedicated Web negative integration matrix can be added before any production action enablement. Production registry injection remains forbidden.

**CI status for the Web test:** the first CI run caught and fixed a compile-time PrincipalRef/string comparison in the test. The corrected commit is `f71ec64e7cd66ad38a5bbed108318200c7fbc497`; its CI rerun is pending at the time of this report update.

## Production allowlist and test seam review

Code inspection confirms that the current Web constructors call `production.Production()`; Desktop `NewDesktopRunRuntime` defaults to `production.Production()`; and `App.startRunRuntime` only passes its unexported test options when invoked from same-package tests. `Production()` returns an empty registry, and existing tests assert that it excludes `kubernetes.deployment.scale@1`.

Lane F added a narrow architecture-test improvement in `internal/run/engine/production/registry_test.go`: the AST guard now rejects production call sites for `production.ScaleRegistry` as well as `NewRegistry` and `Entry`. This is a test-only change; it does not change the registry or any runtime behavior. The exported `ScaleRegistry` constructor remains a future enablement API, so its call-site guard must remain in place.

## Existing evidence inventory

### Tests found in the integrated source

- Exact five SelfSubjectAccessReview permissions and fail-closed outcomes: `internal/run/engine/phase5_contracts_test.go`; `internal/planidentity/reviewer_test.go` (`TestRBACReviewerUsesAllFiveExactSSARAttributes`, denied/incomplete/timeout cases).
- Independent Plan/Principal/Cluster/Binding ownership and grant/delegation revisions: `internal/planidentity/resolver_test.go`, `trusted_test.go`, `reviewer_test.go`.
- Scale UID, ResourceVersion, HPA and fresh-read behavior: `internal/k8s/scale/scale_adapter_test.go`.
- Shared Engine failure boundaries: `internal/run/engine/engine_test.go`, `phase5_contracts_test.go`, `securitygate/gate_test.go`, `internal/run/adr_compliance_test.go`.
- Web and Desktop runtime composition: `internal/app/run_runtime_test.go`, `web_run_identity_test.go`, `run_runtime_desktop_d3_integration_test.go`.

These unit/contract tests are useful evidence. The legacy direct Scale bypass is now closed by fail-closed production methods and regression tests; full positive Web Run dispatch parity remains unproven.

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
| 2 | Production allowlist and no bypass | Accepted | Production registry remains empty; legacy app/manager Scale methods fail closed, Web RPC denies them, and frontend no longer invokes direct Scale RPC. |
| 3 | Shared Web/Desktop execution chain | **Blocked** | Desktop positive dispatch exists; Web now has Plan-bound dependency composition coverage, but not a positive dispatch through persisted Plan and Web identity. |
| 4 | Independent ownership, grants and delegation | **Blocked** | Domain resolver tests exist, but the complete cross-runtime execution matrix is not proven end-to-end in Web. |
| 5 | Approval and Assisted provenance | **Blocked** | Shared contracts/tests exist; no positive Plan-bound Web runtime test proves the complete trusted provenance/Approval chain. |
| 6 | Plan-bound credentials and Kubernetes RBAC | **Blocked** | Exact SSAR contract is tested; same-tuple Web execution evidence is incomplete. Legacy interactive bypass is closed. |
| 7 | Typed Scale contract | Accepted | Typed adapter and unit tests cover target identity, UID/RV, HPA, bounded replicas/delta, preflight and fresh read. This does not authorize production execution. |
| 8 | Audit and Phase 4 invariants | **Blocked** | Legacy audit bypass is closed; full Web dispatch/audit integration evidence and candidate CI are still required. |
| 9 | Required integration/negative tests | **Blocked** | Legacy bypass regression tests and Web composition test were added; full positive Web dispatch parity is still missing. |
| 10 | CI/evidence on candidate SHA | Accepted | All required workflows completed successfully on exact candidate SHA `151a3d0a328e8a142bbec75001a95d5a4b863242`; see final CI evidence below. |
| 11 | ADR status and temporary prompts | **Blocked** | ADR-0052 still says D0 In Progress; ADR-0071 is In Progress. Do not update either or delete prompts until blockers/evidence are resolved. |
| 12 | Defect handling | Accepted | Findings and remediation are documented. Legacy scaling was deliberately disabled fail-closed; no Phase 4 state machine or allowlist behavior was changed. |
| 13 | Prohibited scope | Accepted | Production allowlist remains empty; Phase 4 persistence/state machine/leases/fencing/recovery are unchanged. Legacy Scale is narrowed to fail-closed behavior. |
| 14 | Final verdict/report | Accepted | This report records the evidence and blockers; no merge or allowlist decision is made. |

## Final verdict

**Scale is NOT ready for production allowlist enablement.** The legacy active-connection bypass is now closed in this same PR. The remaining blocker is a full positive Web Plan-bound dispatch test (including exact Reviewer/Client identity tuple, Approval/provenance and audit ordering). CI evidence on the final candidate SHA is now complete and successful. The production allowlist must remain empty until those conditions are met.

`production.Production().Len() == 0` remains required and must remain true. No Scale Action has been added to the production allowlist. No PR was merged. ADR-0052/0071 were not changed and temporary Phase 5 prompts were not deleted because acceptance has not been reached.


## Remediation update — same PR #385

The fail-closed remediation above and its regression tests were committed to the existing `lane-f-integrated-acceptance` branch. No second PR or branch was created. Additional Web composition coverage now exercises `newWebPlanBoundRunRuntime` with its package-private test registry seam while production constructors remain bound to `production.Production()`.

The Web test proves the complete Plan-bound dependency composition can be assembled with an isolated test registry; it is not yet a full positive Web Run dispatch test using a persisted Plan, credential, target snapshot and Kubernetes API. Criterion 3/5/6/9 therefore remains blocked until that end-to-end parity test is added and passes. Criterion 10 remains pending until CI finishes on the latest PR HEAD.

Signed-off-by: Vadim <vmilyash@mts.ru>


## CI failure remediation — 2026-12-13

The first Lane F CI candidate exposed:
- unused `fmt` import after the fail-closed Scale implementation;
- missing Chinese `actions.scaleRequiresPlan` translation;
- missing English/Russian `backend.directKubernetesScalingIsDisabled` templates required by the backend error translator.

All three findings were corrected in this PR. The Go import was removed and all three locale JSON files were updated. Firefox E2E, govulncheck and restore-check failures on that candidate shared the Go compile error; frontend test suite itself passed (103 files / 1,113 tests), while the i18n consistency step failed on the missing locale entries.

The fixes are committed, but only checks rerun against the final candidate SHA count as validation. Previous failed/cancelled runs are not counted as acceptance evidence.

Signed-off-by: Vadim <vmilyash@mts.ru>


## Final candidate CI evidence — 2026-12-13

The latest PR HEAD at this review is `151a3d0a328e8a142bbec75001a95d5a4b863242`. All four required workflows completed successfully on this exact SHA:

- [CI run 49098757245](https://github.com/24DSO-lab/kubron/actions/runs/49098757245) — all 18 jobs passed, including DCO, Go race/build/vet/tests, PostgreSQL 16 migrations, frontend tests/type-check/build, govulncheck, dependency scans, Windows, golangci-lint, restore check, Web Playwright+kind, Web PostgreSQL/team E2E, HA two-replica E2E and verified-tree recording.
- [Firefox/CSP run 49098757297](https://github.com/24DSO-lab/kubron/actions/runs/49098757297) — both jobs passed, including Chromium+Firefox kind E2E.
- [Credential integration run 49098757316](https://github.com/24DSO-lab/kubron/actions/runs/49098757316) — both Keycloak and Keycloak+kind OIDC/RBAC jobs passed.
- [CodeQL run 49098757302](https://github.com/24DSO-lab/kubron/actions/runs/49098757302) — Go, JavaScript/TypeScript and Actions analyses passed.

This closes criterion 10 only. Green CI does not replace the missing positive Web Plan-bound dispatch integration test and does not change the overall **BLOCKED** verdict or authorize production Scale execution.

Signed-off-by: Vadim <vmilyash@mts.ru>
