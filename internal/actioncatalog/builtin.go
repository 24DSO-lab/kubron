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

	// kubernetes.deployment.scale@1 — Phase 5 Lane A candidate
	expectedReplicas := Schema{
		Version: 1, Type: TypeInteger,
		Minimum: int64Ptr(1), Maximum: int64Ptr(10),
	}
	replicas := Schema{
		Version: 1, Type: TypeInteger,
		Minimum: int64Ptr(1), Maximum: int64Ptr(10),
	}
	scaleAction := ActionDefinition{
		ID: "kubernetes.deployment.scale", Version: 1,
		ContractVersion: SupportedActionContractVersion,
		Execution:       ExecutionMutating,
		Risk: Risk{
			Score:       40,
			Level:       "medium",
			Impact:      "workload",
			BlastRadius: "namespace",
			Destructive: false,
		},
		InputSchema: Schema{
			Version: 1, Type: TypeObject,
			Properties: map[string]Schema{
				"expectedReplicas": expectedReplicas,
				"replicas":         replicas,
			},
			Required: []string{"expectedReplicas", "replicas"},
		},
		CrossFieldRules: []CrossFieldRule{
			{
				Type:     CrossFieldRuleDelta,
				Fields:   [2]string{"expectedReplicas", "replicas"},
				MaxDelta: 3,
			},
		},
		Targets: &TargetConstraints{
			Scope:                  ResourceScopeObject,
			RequireUID:             true,
			RequireResourceVersion: true,
			AllowedKinds: []ResourceKind{
				{Group: "apps", Version: "v1", Kind: "Deployment", Resource: "deployments", Scope: ResourceScopeNamespace},
			},
		},
		Authorization: &AuthorizationRequirements{
			RequiredLocalPermissions: []string{"operate"},
		},
		Preconditions: []ContractRef{
			{ID: "deployment.ownership", Version: 1},
			{ID: "deployment.target-snapshot", Version: 1},
			{ID: "deployment.current-replicas", Version: 1},
			{ID: "deployment.not-deleting", Version: 1},
			{ID: "deployment.hpa-not-targeting", Version: 1},
			{ID: "deployment.delta-within-bound", Version: 1},
		},
		Postconditions: []ContractRef{
			{ID: "deployment.replicas-verified", Version: 1},
		},
		Approvals: &ApprovalRequirements{
			Quorum:                               1,
			RequireApproverDistinctFromInitiator: true,
		},
		// Autonomous execution has a separate, reviewed catalog contract: the
		// source, processor, exact target, Policy, Budget, Critical Audit and
		// dispatch evidence are all independently revalidated. Manual Plans keep
		// the one-human-approval floor above.
		AutonomousApprovals: &ApprovalRequirements{
			Quorum:                               1,
			RequireApproverDistinctFromInitiator: true,
		},
		Retry:               RetryAfterReconciliation,
		Idempotency:         &ContractRef{ID: "deployment.scale.idempotency", Version: 1},
		Verification:        &ContractRef{ID: "deployment.scale.verify", Version: 1},
		Recovery: &RecoveryContract{
			Class:          RecoveryManualReconciliation,
			Reconciliation: ContractRef{ID: "deployment.scale.reconcile", Version: 1},
		},
		Budget: &ExecutionBudget{TimeoutMillis: 30000, MaxTargets: 1, MaxRequests: 4},
		Audit: &AuditRequirements{
			Critical: true,
			Events:   []string{"action.intent", "action.outcome"},
		},
	}
	scaleOperation := OperationDefinition{
		ID: "kubernetes.deployment.scale", Version: 1,
		ActionRefs: []Ref{{ID: scaleAction.ID, Version: scaleAction.Version}},
	}

	return New(
		Definition{Action: &action},
		Definition{Operation: &operation},
		Definition{Action: &scaleAction},
		Definition{Operation: &scaleOperation},
	)
}

func uint32Ptr(v uint32) *uint32 { return &v }
func int64Ptr(v int64) *int64    { return &v }
