// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

// NewDesktopCatalog returns the deliberately small, planning-only catalog shipped by
// the Desktop application. It describes review of an already-resolved target snapshot;
// it does not expose a Kubernetes mutation or execution adapter.
//
// New operational Actions must be added here only together with their exact input schema,
// target constraints, Kubron permissions, capability requirements, risk contract,
// approvals, audit events and tests. Unknown Actions remain unavailable.
func NewDesktopCatalog() (*Catalog, error) {
	return New(
		Definition{Action: &ActionDefinition{
			ID: "plan.review-target-snapshot", Version: 1,
			Execution: ExecutionPlanning,
			Risk: Risk{
				Score: 0, Level: "low", Impact: "read-only", BlastRadius: "selected-targets",
			},
			InputSchema:     Schema{Version: SupportedSchemaVersion, Type: TypeObject},
			ContractVersion: SupportedActionContractVersion,
			Targets:         &TargetConstraints{Scope: ResourceScopeCluster},
			Authorization: &AuthorizationRequirements{
				RequiredLocalPermissions: []string{"read"},
			},
			Budget: &ExecutionBudget{TimeoutMillis: 5000, MaxTargets: 256, MaxRequests: 1},
			Audit:           &AuditRequirements{Events: []string{"plan-review"}},
		}},
		Definition{Operation: &OperationDefinition{
			ID: "plan.review-targets", Version: 1,
			ActionRefs: []Ref{{ID: "plan.review-target-snapshot", Version: 1}},
		}},
	)
}
