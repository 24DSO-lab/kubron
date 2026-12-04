// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

// NewBuiltinCatalog returns the trusted Phase 3 catalog shipped with Kubron.
//
// The initial catalog is deliberately narrow: it describes the existing read-only
// workload investigation entry point. It does not expose a Kubernetes mutation or
// an execution adapter. The Action remains planning-only until a separately reviewed
// execution contract is implemented.
func NewBuiltinCatalog() (*Catalog, error) {
	kind := Schema{
		Version: 1, Type: TypeString,
		Enum: []string{"Pod", "Deployment", "ReplicaSet"},
	}
	namespace := Schema{
		Version: 1, Type: TypeString,
		MinLength: uint32Ptr(1), MaxLength: uint32Ptr(63),
	}
	name := Schema{
		Version: 1, Type: TypeString,
		MinLength: uint32Ptr(1), MaxLength: uint32Ptr(253),
	}
	disableLogs := Schema{
		Version: 1, Type: TypeBoolean, HasDefault: true, Default: true,
	}
	action := ActionDefinition{
		ID: "incident.open", Version: 1,
		ContractVersion: SupportedActionContractVersion,
		Execution:       ExecutionPlanning,
		Risk: Risk{
			Score: 5, Level: "low", Impact: "diagnostic", BlastRadius: "single-object",
		},
		InputSchema: Schema{
			Version: 1, Type: TypeObject,
			Properties: map[string]Schema{
				"kind": kind, "namespace": namespace, "name": name, "disableLogs": disableLogs,
			},
			Required: []string{"kind", "namespace", "name"},
		},
		Targets: &TargetConstraints{
			Scope: ResourceScopeObject, RequireUID: true,
			AllowedKinds: []ResourceKind{
				{Group: "", Version: "v1", Kind: "Pod", Resource: "pods", Scope: ResourceScopeNamespace},
				{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Scope: ResourceScopeNamespace},
				{Group: "apps", Version: "v1", Kind: "ReplicaSet", Resource: "replicasets", Scope: ResourceScopeNamespace},
			},
		},
		Authorization: &AuthorizationRequirements{
			RequiredLocalPermissions: []string{"read"},
		},
		Budget: &ExecutionBudget{TimeoutMillis: 120000, MaxTargets: 1, MaxRequests: 32},
		Audit:  &AuditRequirements{Events: []string{"incident.open"}},
	}
	operation := OperationDefinition{
		ID: "incident.investigate", Version: 1,
		ActionRefs: []Ref{{ID: action.ID, Version: action.Version}},
	}
	return New(
		Definition{Action: &action},
		Definition{Operation: &operation},
	)
}

func uint32Ptr(v uint32) *uint32 { return &v }
