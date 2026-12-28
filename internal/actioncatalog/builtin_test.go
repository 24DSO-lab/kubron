// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package actioncatalog

import (
	"errors"
	"testing"
)

func TestBuiltinCatalogContainsOnlySupportedDiagnosticAction(t *testing.T) {
	catalog, err := NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	operation, err := catalog.Operation(Ref{ID: "incident.investigate", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(operation.ActionRefs) != 1 || operation.ActionRefs[0] != (Ref{ID: "incident.open", Version: 1}) {
		t.Fatalf("unexpected operation action set: %#v", operation.ActionRefs)
	}
	facts, err := catalog.ActionFacts(
		Ref{ID: "incident.investigate", Version: 1},
		Ref{ID: "incident.open", Version: 1},
	)
	if err != nil {
		t.Fatal(err)
	}
	if facts.Execution != ExecutionPlanning || facts.Risk.Level != "low" ||
		len(facts.RequiredLocalPermissions) != 1 || facts.RequiredLocalPermissions[0] != "read" ||
		len(facts.RequiredCapabilities) != 0 || facts.Targets == nil ||
		facts.Targets.Scope != ResourceScopeObject || !facts.Targets.RequireUID ||
		facts.Targets.AllowedKinds[0].Resource != "pods" {
		t.Fatalf("unexpected trusted diagnostic facts: %#v", facts)
	}
	if _, err := catalog.ExecutionAdapter(Ref{ID: "incident.open", Version: 1}); !errors.Is(err, ErrExecutionUnavailable) {
		t.Fatalf("diagnostic catalog unexpectedly supplied an execution adapter: %v", err)
	}
}

func TestBuiltinCatalogRejectsUnsupportedActionsAndInputs(t *testing.T) {
	catalog, err := NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.Action(Ref{ID: "deployment.scale", Version: 1}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unsupported mutating action was registered: %v", err)
	}
	if _, err := catalog.ValidateInput(Ref{ID: "incident.open", Version: 1}, map[string]any{
		"kind": "Secret", "namespace": "default", "name": "credentials",
	}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unsupported resource kind was accepted: %v", err)
	}
	values, err := catalog.ValidateInput(Ref{ID: "incident.open", Version: 1}, map[string]any{
		"kind": "Pod", "namespace": "default", "name": "api",
	})
	if err != nil {
		t.Fatal(err)
	}
	if values["disableLogs"] != true {
		t.Fatalf("sensitive log capture must default to disabled: %#v", values)
	}
}

func TestCurrentActionContractRequiresExactTargetResourceName(t *testing.T) {
	action := sampleAction("deployment.scale", 1)
	action.Targets.AllowedKinds[0].Resource = ""
	if _, err := New(Definition{Action: &action}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("current action without exact API resource accepted: %v", err)
	}
}

func TestBuiltinCatalogContainsDeploymentScaleAction(t *testing.T) {
	catalog, err := NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}

	op, err := catalog.Operation(Ref{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil {
		t.Fatalf("operation not found: %v", err)
	}
	if len(op.ActionRefs) != 1 || op.ActionRefs[0] != (Ref{ID: "kubernetes.deployment.scale", Version: 1}) {
		t.Fatalf("unexpected operation action refs: %#v", op.ActionRefs)
	}

	action, err := catalog.Action(Ref{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil {
		t.Fatalf("action not found: %v", err)
	}

	if action.ID != "kubernetes.deployment.scale" || action.Version != 1 {
		t.Fatalf("unexpected action identity: %s@%d", action.ID, action.Version)
	}
	if action.Execution != ExecutionMutating {
		t.Fatalf("expected mutating execution class, got %s", action.Execution)
	}
	if action.ContractVersion != SupportedActionContractVersion {
		t.Fatalf("expected contract version %d, got %d", SupportedActionContractVersion, action.ContractVersion)
	}
	if action.Risk.Score != 40 || action.Risk.Level != "medium" || action.Risk.Impact != "workload" || action.Risk.BlastRadius != "namespace" || action.Risk.Destructive {
		t.Fatalf("unexpected risk: %#v", action.Risk)
	}

	// Verify targets
	if action.Targets == nil {
		t.Fatal("targets is nil")
	}
	if action.Targets.Scope != ResourceScopeObject || !action.Targets.RequireUID || !action.Targets.RequireResourceVersion {
		t.Fatalf("unexpected target constraints: %#v", action.Targets)
	}
	if len(action.Targets.AllowedKinds) != 1 {
		t.Fatalf("expected exactly one allowed kind, got %d", len(action.Targets.AllowedKinds))
	}
	kind := action.Targets.AllowedKinds[0]
	if kind.Group != "apps" || kind.Version != "v1" || kind.Kind != "Deployment" || kind.Resource != "deployments" || kind.Scope != ResourceScopeNamespace {
		t.Fatalf("unexpected allowed kind: %#v", kind)
	}

	// Verify authorization
	if action.Authorization == nil || len(action.Authorization.RequiredLocalPermissions) != 1 || action.Authorization.RequiredLocalPermissions[0] != "operate" {
		t.Fatalf("unexpected authorization: %#v", action.Authorization)
	}

	// Verify preconditions (sorted alphabetically by cloneAction)
	expectedPreconditions := []string{
		"deployment.current-replicas",
		"deployment.delta-within-bound",
		"deployment.hpa-not-targeting",
		"deployment.not-deleting",
		"deployment.ownership",
		"deployment.target-snapshot",
	}
	if len(action.Preconditions) != len(expectedPreconditions) {
		t.Fatalf("expected %d preconditions, got %d", len(expectedPreconditions), len(action.Preconditions))
	}
	for i, ref := range action.Preconditions {
		if ref.ID != expectedPreconditions[i] || ref.Version != 1 {
			t.Fatalf("precondition %d mismatch: got %#v, want %s@1", i, ref, expectedPreconditions[i])
		}
	}

	// Verify postconditions
	if len(action.Postconditions) != 1 || action.Postconditions[0].ID != "deployment.replicas-verified" || action.Postconditions[0].Version != 1 {
		t.Fatalf("unexpected postconditions: %#v", action.Postconditions)
	}

	// Verify approvals
	if action.Approvals == nil || action.Approvals.Quorum != 1 || !action.Approvals.RequireApproverDistinctFromInitiator {
		t.Fatalf("unexpected approvals: %#v", action.Approvals)
	}
	if action.AutonomousApprovals == nil || action.AutonomousApprovals.Quorum != 1 || !action.AutonomousApprovals.RequireApproverDistinctFromInitiator {
		t.Fatalf("unexpected autonomous approvals: %#v", action.AutonomousApprovals)
	}

	// Verify retry/recovery
	if action.Retry != RetryAfterReconciliation {
		t.Fatalf("unexpected retry class: %s", action.Retry)
	}
	if action.Idempotency == nil || action.Idempotency.ID != "deployment.scale.idempotency" || action.Idempotency.Version != 1 {
		t.Fatalf("unexpected idempotency: %#v", action.Idempotency)
	}
	if action.Verification == nil || action.Verification.ID != "deployment.scale.verify" || action.Verification.Version != 1 {
		t.Fatalf("unexpected verification: %#v", action.Verification)
	}
	if action.Recovery == nil || action.Recovery.Class != RecoveryManualReconciliation || action.Recovery.Reconciliation.ID != "deployment.scale.reconcile" || action.Recovery.Reconciliation.Version != 1 || action.Recovery.CompensationAction != nil {
		t.Fatalf("unexpected recovery: %#v", action.Recovery)
	}

	// Verify budget
	if action.Budget == nil || action.Budget.TimeoutMillis != 30000 || action.Budget.MaxTargets != 1 || action.Budget.MaxRequests != 4 {
		t.Fatalf("unexpected budget: %#v", action.Budget)
	}

	// Verify audit
	if action.Audit == nil || !action.Audit.Critical || len(action.Audit.Events) != 2 || action.Audit.Events[0] != "action.intent" || action.Audit.Events[1] != "action.outcome" {
		t.Fatalf("unexpected audit: %#v", action.Audit)
	}

	// Verify cross-field rules
	if len(action.CrossFieldRules) != 1 {
		t.Fatalf("expected 1 cross-field rule, got %d", len(action.CrossFieldRules))
	}
	rule := action.CrossFieldRules[0]
	if rule.Type != CrossFieldRuleDelta || rule.Fields != [2]string{"expectedReplicas", "replicas"} || rule.MaxDelta != 3 {
		t.Fatalf("unexpected cross-field rule: %#v", rule)
	}

	// Verify input schema
	if action.InputSchema.Type != TypeObject || len(action.InputSchema.Properties) != 2 {
		t.Fatalf("unexpected input schema: %#v", action.InputSchema)
	}
	expectedReplicasSchema, ok := action.InputSchema.Properties["expectedReplicas"]
	if !ok || expectedReplicasSchema.Type != TypeInteger || *expectedReplicasSchema.Minimum != 1 || *expectedReplicasSchema.Maximum != 10 {
		t.Fatalf("unexpected expectedReplicas schema: %#v", expectedReplicasSchema)
	}
	replicasSchema, ok := action.InputSchema.Properties["replicas"]
	if !ok || replicasSchema.Type != TypeInteger || *replicasSchema.Minimum != 1 || *replicasSchema.Maximum != 10 {
		t.Fatalf("unexpected replicas schema: %#v", replicasSchema)
	}
	if len(action.InputSchema.Required) != 2 {
		t.Fatalf("expected 2 required fields, got %d", len(action.InputSchema.Required))
	}

	// Verify no execution adapter
	if _, err := catalog.ExecutionAdapter(Ref{ID: "kubernetes.deployment.scale", Version: 1}); !errors.Is(err, ErrExecutionUnavailable) {
		t.Fatalf("mutating action unexpectedly has adapter: %v", err)
	}
}

func TestDeploymentScaleInputValidation(t *testing.T) {
	catalog, err := NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	ref := Ref{ID: "kubernetes.deployment.scale", Version: 1}

	testCases := []struct {
		name       string
		input      map[string]any
		wantError  bool
		checkDelta bool
	}{
		{"valid delta 0", map[string]any{"expectedReplicas": int64(3), "replicas": int64(3)}, false, true},
		{"valid delta 1", map[string]any{"expectedReplicas": int64(3), "replicas": int64(4)}, false, true},
		{"valid delta 3", map[string]any{"expectedReplicas": int64(3), "replicas": int64(6)}, false, true},
		{"valid delta 3 reverse", map[string]any{"expectedReplicas": int64(6), "replicas": int64(3)}, false, true},
		{"delta 4 rejected", map[string]any{"expectedReplicas": int64(3), "replicas": int64(7)}, true, true},
		{"delta 5 rejected", map[string]any{"expectedReplicas": int64(3), "replicas": int64(8)}, true, true},
		{"zero expectedReplicas rejected", map[string]any{"expectedReplicas": int64(0), "replicas": int64(3)}, true, false},
		{"zero replicas rejected", map[string]any{"expectedReplicas": int64(3), "replicas": int64(0)}, true, false},
		{"negative expectedReplicas rejected", map[string]any{"expectedReplicas": int64(-1), "replicas": int64(3)}, true, false},
		{"negative replicas rejected", map[string]any{"expectedReplicas": int64(3), "replicas": int64(-1)}, true, false},
		{"expectedReplicas >10 rejected", map[string]any{"expectedReplicas": int64(11), "replicas": int64(3)}, true, false},
		{"replicas >10 rejected", map[string]any{"expectedReplicas": int64(3), "replicas": int64(11)}, true, false},
		{"fractional expectedReplicas rejected", map[string]any{"expectedReplicas": 3.5, "replicas": int64(3)}, true, false},
		{"fractional replicas rejected", map[string]any{"expectedReplicas": int64(3), "replicas": 3.5}, true, false},
		{"string expectedReplicas rejected", map[string]any{"expectedReplicas": "3", "replicas": int64(3)}, true, false},
		{"string replicas rejected", map[string]any{"expectedReplicas": int64(3), "replicas": "3"}, true, false},
		{"unknown field rejected", map[string]any{"expectedReplicas": int64(3), "replicas": int64(3), "extra": true}, true, false},
		{"missing expectedReplicas rejected", map[string]any{"replicas": int64(3)}, true, false},
		{"missing replicas rejected", map[string]any{"expectedReplicas": int64(3)}, true, false},
		{"empty input rejected", map[string]any{}, true, false},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := catalog.ValidateInput(ref, tc.input)
			if tc.wantError {
				if err == nil || !errors.Is(err, ErrInvalid) {
					t.Fatalf("expected ErrInvalid, got %v", err)
				}
			} else {
				if err != nil {
					t.Fatalf("unexpected error: %v", err)
				}
			}
		})
	}
}

func TestDeploymentScaleMinSafeMaxRequests(t *testing.T) {
	// The minimum safe Scale cycle requires at least 4 Kubernetes API calls:
	// 1. Fresh Deployment check
	// 2. HPA check
	// 3. Scale subresource mutation
	// 4. Independent Deployment read after mutation
	// Budget must cover this cycle without reducing mandatory checks.
	catalog, err := NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}
	action, err := catalog.Action(Ref{ID: "kubernetes.deployment.scale", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if action.Budget.MaxRequests < 4 {
		t.Fatalf("MaxRequests=%d must be >= 4 to cover minimum safe scale cycle", action.Budget.MaxRequests)
	}
}

func TestLegacyIncidentOpenActionUnchanged(t *testing.T) {
	catalog, err := NewBuiltinCatalog()
	if err != nil {
		t.Fatal(err)
	}

	action, err := catalog.Action(Ref{ID: "incident.open", Version: 1})
	if err != nil {
		t.Fatal(err)
	}
	if action.ID != "incident.open" || action.Version != 1 || action.Execution != ExecutionPlanning {
		t.Fatalf("legacy action changed: %#v", action)
	}
	if action.Risk.Score != 5 || action.Risk.Level != "low" || action.Risk.Impact != "diagnostic" || action.Risk.BlastRadius != "single-object" {
		t.Fatalf("legacy risk changed: %#v", action.Risk)
	}
	if action.Targets == nil || action.Targets.Scope != ResourceScopeObject || !action.Targets.RequireUID || len(action.Targets.AllowedKinds) != 3 {
		t.Fatalf("legacy targets changed: %#v", action.Targets)
	}
	if action.Authorization == nil || len(action.Authorization.RequiredLocalPermissions) != 1 || action.Authorization.RequiredLocalPermissions[0] != "read" {
		t.Fatalf("legacy authorization changed: %#v", action.Authorization)
	}
	if action.Audit == nil || action.Audit.Critical || len(action.Audit.Events) != 1 || action.Audit.Events[0] != "incident.open" {
		t.Fatalf("legacy audit changed: %#v", action.Audit)
	}
	if len(action.CrossFieldRules) != 0 {
		t.Fatalf("legacy action should not have cross-field rules: %#v", action.CrossFieldRules)
	}
}
