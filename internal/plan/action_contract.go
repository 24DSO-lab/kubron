// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/target"
)

// phase5AssistedWriteOperation / phase5AssistedWriteAction are the only mutating Action
// contract that may appear in a Plan during Phase 5. ExecutionMutating alone is never
// sufficient: eligibility is an explicit allowlist of exact Operation/Action versions.
var (
	phase5AssistedWriteOperation = OperationRef{ID: desktopScaleActionID, Version: 1}
	phase5AssistedWriteAction    = ActionRef{ID: desktopScaleActionID, Version: 1}
)

// Phase5AssistedWriteEligible reports whether the exact Operation/Action pair may be represented
// in a Plan as a Restricted Assisted mutating Action. It checks the trusted Catalog facts, not
// client input, and it does not authorize execution: Grants, Delegations, Approval, SecurityGate
// and Kubernetes RBAC are all evaluated independently.
//
// Local permissions must be exactly {"operate"}; Phase 5 introduces no new Kubron permission.
func Phase5AssistedWriteEligible(operation OperationRef, action ActionRef, facts actioncatalog.ActionFacts) bool {
	if operation != phase5AssistedWriteOperation || action != phase5AssistedWriteAction ||
		facts.Historical || facts.Execution != actioncatalog.ExecutionMutating ||
		facts.Operation.ID != operation.ID || facts.Operation.Version != operation.Version ||
		facts.Action.ID != action.ID || facts.Action.Version != action.Version {
		return false
	}
	if len(facts.RequiredCapabilities) != 0 || len(facts.RequiredLocalPermissions) != 1 ||
		facts.RequiredLocalPermissions[0] != "operate" {
		return false
	}
	t := facts.Targets
	if t == nil || t.Scope != actioncatalog.ResourceScopeObject || !t.RequireUID || !t.RequireResourceVersion {
		return false
	}
	a := facts.Approvals
	if a == nil || a.Quorum < 1 || !a.RequireApproverDistinctFromInitiator {
		return false
	}
	if facts.Audit == nil || !facts.Audit.Critical {
		return false
	}
	b := facts.Budget
	return b != nil && b.MaxTargets == 1
}

// ActionClassAllowedInPlan decides whether an Action may be represented in a Plan at all.
// Planning and read-only Actions follow the existing contract; a mutating Action is admitted
// only through Phase5AssistedWriteEligible. The result never implies permission to execute.
func ActionClassAllowedInPlan(operation OperationRef, action ActionRef, facts actioncatalog.ActionFacts) bool {
	switch facts.Execution {
	case actioncatalog.ExecutionPlanning, actioncatalog.ExecutionReadOnly:
		return true
	case actioncatalog.ExecutionMutating:
		return Phase5AssistedWriteEligible(operation, action, facts)
	default:
		return false
	}
}

// ValidateActionInputContract independently re-validates one ActionInput against the trusted
// Catalog: strict schema normalization, cross-field rules, canonical bytes and input digest.
//
// Target Identity comes only from the trusted Target Snapshot. Diagnostic Actions that carry a
// target inside their inputs must match it; Phase 5 mutating Actions must not carry one at all
// (their schema has no kind/namespace/name, so any such key fails strict normalization).
func ValidateActionInputContract(catalog *actioncatalog.Catalog, operation OperationRef, in ActionInput,
	identity target.TargetIdentity) error {
	if catalog == nil || catalog.IsHistorical() {
		return ErrUnavailable
	}
	ref := actioncatalog.Ref{ID: in.Action.ID, Version: in.Action.Version}
	def, err := catalog.Action(ref)
	if err != nil {
		return ErrUnavailable
	}
	if in.SchemaVersion != def.InputSchema.Version {
		return ErrConflict
	}
	dec := json.NewDecoder(bytes.NewReader(in.CanonicalInputs))
	dec.UseNumber()
	var raw map[string]any
	if err := dec.Decode(&raw); err != nil || raw == nil {
		return ErrInvalid
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return ErrInvalid
	}
	// ValidateInput applies schema normalization AND cross-field rules (delta bound).
	normalized, err := catalog.ValidateInput(ref, raw)
	if err != nil {
		return ErrInvalid
	}
	canonical, err := json.Marshal(normalized)
	if err != nil || !bytes.Equal(canonical, in.CanonicalInputs) {
		return ErrConflict
	}
	_, digest, err := actioncatalog.NormalizeAndDigest(def.InputSchema, raw)
	if err != nil || digest != in.InputDigest {
		return ErrConflict
	}
	if in.Action == phase5AssistedWriteAction {
		for _, key := range [...]string{"kind", "namespace", "name", "uid", "resource", "group", "version", "clusterId"} {
			if _, present := normalized[key]; present {
				return ErrForbidden
			}
		}
		return nil
	}
	if normalized["kind"] != identity.Kind || normalized["namespace"] != identity.Namespace ||
		normalized["name"] != identity.Name {
		return ErrForbidden
	}
	return nil
}

// ValidateCommitAction is the single trusted-contract check CommitPlan applies to every Action of a
// Plan, independently of whichever resolver produced it. It never calls an Action Adapter and never
// touches Kubernetes. All target facts come from the committed Snapshot's resolved target.
func ValidateCommitAction(catalog *actioncatalog.Catalog, payload OperationPayload, in ActionInput,
	resolved target.ResolvedTarget, approvals ApprovalRequirements) error {
	return validateCommitAction(catalog, payload, in, resolved, approvals, false)
}

// ValidateAutonomousCommitAction applies the separate, explicit catalog-owned Autonomous
// approval contract. An Action without AutonomousApprovals is never eligible for this path;
// its ordinary/manual approval requirements remain untouched.
func ValidateAutonomousCommitAction(catalog *actioncatalog.Catalog, payload OperationPayload, in ActionInput,
	resolved target.ResolvedTarget, approvals ApprovalRequirements) error {
	return validateCommitAction(catalog, payload, in, resolved, approvals, true)
}

func validateCommitAction(catalog *actioncatalog.Catalog, payload OperationPayload, in ActionInput,
	resolved target.ResolvedTarget, approvals ApprovalRequirements, autonomous bool) error {
	facts, err := CatalogAdapter{Catalog: catalog}.ActionFacts(payload.Operation, in.Action)
	if err != nil {
		return ErrUnavailable
	}
	if !ActionClassAllowedInPlan(payload.Operation, in.Action, facts) {
		return ErrForbidden
	}
	if facts.Execution == actioncatalog.ExecutionMutating && len(payload.Actions) != 1 {
		return ErrForbidden
	}
	tc := facts.Targets
	if tc == nil || tc.Scope != actioncatalog.ResourceScopeObject || facts.Budget == nil ||
		len(facts.RequiredCapabilities) != 0 || !desktopActionTargetAllowed(*tc, resolved.Identity) {
		return ErrForbidden
	}
	if tc.RequireUID && resolved.Identity.UID == "" || resolved.Identity.ClusterID == "" ||
		tc.RequireResourceVersion && resolved.ResourceVersion == "" {
		return ErrConflict
	}
	requiredApprovals := facts.Approvals
	if autonomous {
		requiredApprovals = facts.AutonomousApprovals
		if requiredApprovals == nil {
			return ErrForbidden
		}
	}
	if a := requiredApprovals; a != nil {
		if approvals.Quorum < a.Quorum ||
			a.RequireApproverDistinctFromInitiator && !approvals.RequireApproverDistinctFromInitiator ||
			a.RequireDistinctApprovers && !approvals.RequireDistinctApprovers {
			return ErrConflict
		}
	}
	return ValidateActionInputContract(catalog, payload.Operation, in, resolved.Identity)
}
