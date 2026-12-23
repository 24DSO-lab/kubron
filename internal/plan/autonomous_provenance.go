// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"sort"
	"time"

	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
)

// TriggerKindAutonomous marks a Plan built for a trigger-driven Autonomous Run. A Plan carries
// this kind if and only if it carries AutonomousProvenance.
const TriggerKindAutonomous = "autonomous"

// AutonomousProvenanceVersion is the explicit schema/canonicalization version of the Autonomous
// provenance block. Legacy Plans carry no such block and keep their exact historical digest.
const AutonomousProvenanceVersion uint32 = 3

// AutonomousProvenance is the immutable, digest-covered provenance of an Autonomous Plan. The
// Source ServicePrincipal is both Source trust identity and the execution identity for the one
// server-mapped Action; Payload.Identities pins its exact credential binding/version. The separate
// processor principal is only the processing actor and Plan Initiator. Neither identity impersonates
// an interactive user, and the processor never supplies Action credentials.
type AutonomousProvenance struct {
	SchemaVersion           uint32                            `json:"schema_version"`
	Source                  SourceProvenance                  `json:"source"`
	Trigger                 TriggerProvenance                 `json:"trigger"`
	SourcePrincipal         PrincipalProvenance               `json:"source_principal"`
	ProcessorPrincipal      PrincipalProvenance               `json:"processor_principal"`
	Receipt                 ReceiptProvenance                 `json:"receipt"`
	DeploymentID            string                            `json:"deployment_id"`
	Target                  autonomy.TargetRef                `json:"target"`
	Action                  ActionRef                         `json:"action"`
	ActionInputDigest       string                            `json:"action_input_digest"`
	ProcessingAuthorization ProcessingAuthorizationProvenance `json:"processing_authorization"`
	Budgets                 []BudgetProvenance                `json:"budgets"`
	TimeWindow              *TimeWindowProvenance             `json:"time_window,omitempty"`
	Rollout                 *RolloutProvenance                `json:"rollout,omitempty"`
}

// SourceProvenance pins the trigger Source. Mappings are part of the Source, so SourceRevision
// covers their changes; there is deliberately no separate mapping revision.
type SourceProvenance struct {
	ID             string `json:"id"`
	Type           string `json:"type"`
	OrganizationID string `json:"organization_id"`
	Revision       uint64 `json:"revision"`
	MappingDigest  string `json:"mapping_digest"`
}

type TriggerProvenance struct {
	ID            string    `json:"id"`
	EventType     string    `json:"event_type"`
	EventVersion  uint32    `json:"event_version"`
	ObservedAt    time.Time `json:"observed_at"`
	CorrelationID string    `json:"correlation_id"`
	PayloadDigest string    `json:"payload_digest"`
}

// PrincipalProvenance is a typed principal reference at an exact revision.
type PrincipalProvenance struct {
	Kind     string `json:"kind"`
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
}

// AuthorizationRevision pins one exact existing Organization Grant/Delegation revision.
type AuthorizationRevision struct {
	ID       string `json:"id"`
	Revision uint64 `json:"revision"`
}

// ProcessingAuthorizationProvenance records the narrow, non-dispatch permission used to
// process this receipt. It is independent of the Kubernetes Action grants in Payload.Revisions.
type ProcessingAuthorizationProvenance struct {
	OperationID       string                  `json:"operation_id"`
	ActionID          string                  `json:"action_id"`
	PrincipalRevision uint64                  `json:"principal_revision"`
	Grants            []AuthorizationRevision `json:"grants"`
	Delegation        *AuthorizationRevision  `json:"delegation,omitempty"`
}

func (p ProcessingAuthorizationProvenance) Validate(processor PrincipalProvenance) error {
	if p.OperationID != authorization.ProcessingOperationID || p.ActionID != authorization.ProcessingActionID ||
		p.PrincipalRevision == 0 || p.PrincipalRevision != processor.Revision || len(p.Grants) == 0 {
		return invalid("autonomous_processing_authorization")
	}
	seen := make(map[string]bool, len(p.Grants))
	for _, grant := range p.Grants {
		if !validID(grant.ID) || grant.Revision == 0 || seen[grant.ID] {
			return invalid("autonomous_processing_grant")
		}
		seen[grant.ID] = true
	}
	if p.Delegation != nil && (!validID(p.Delegation.ID) || p.Delegation.Revision == 0) {
		return invalid("autonomous_processing_delegation")
	}
	return nil
}

// Canonical returns a detached, deterministically ordered processing authorization proof.
func (p ProcessingAuthorizationProvenance) Canonical() ProcessingAuthorizationProvenance {
	return p.canonical()
}

func (p ProcessingAuthorizationProvenance) canonical() ProcessingAuthorizationProvenance {
	p.Grants = append([]AuthorizationRevision(nil), p.Grants...)
	sort.Slice(p.Grants, func(i, j int) bool { return p.Grants[i].ID < p.Grants[j].ID })
	if p.Delegation != nil {
		d := *p.Delegation
		p.Delegation = &d
	}
	return p
}

type ReceiptProvenance struct {
	ID           string `json:"id"`
	Digest       string `json:"digest"`
	State        string `json:"state"`
	FencingEpoch uint64 `json:"fencing_epoch"`
}

// BudgetProvenance is one effective Budget rule at its revision and limit.
type BudgetProvenance struct {
	RuleID    string `json:"rule_id"`
	Revision  uint64 `json:"revision"`
	Dimension string `json:"dimension"`
	Limit     uint64 `json:"limit"`
}

// TimeWindowProvenance pins the Time Window rule and the exact timezone semantics it was
// evaluated under (IANA zone plus the embedded tzdata version).
type TimeWindowProvenance struct {
	RuleRef       string `json:"rule_ref"`
	RuleRevision  uint64 `json:"rule_revision"`
	TimeZone      string `json:"time_zone"`
	TZDataVersion string `json:"tzdata_version"`
}

// RolloutProvenance pins the Rollout revision/stage and the exact Canary target.
type RolloutProvenance struct {
	ID       string             `json:"id"`
	Revision uint64             `json:"revision"`
	Stage    string             `json:"stage"`
	Target   autonomy.TargetRef `json:"target"`
}

func (p PrincipalProvenance) validate() error {
	if !validID(p.Kind) || !validID(p.ID) || p.Revision == 0 {
		return invalid("autonomous_principal")
	}
	return nil
}

// Validate checks structure only; Payload.validateAutonomous cross-checks it against the
// rest of the immutable payload.
func (a AutonomousProvenance) Validate() error {
	if a.SchemaVersion != AutonomousProvenanceVersion {
		return invalid("autonomous_provenance_version")
	}
	s := a.Source
	if !validID(s.ID) || !validID(s.Type) || !validID(s.OrganizationID) || s.Revision == 0 || !validDigest(s.MappingDigest) {
		return invalid("autonomous_source")
	}
	t := a.Trigger
	if !validID(t.ID) || !validID(t.EventType) || t.EventVersion == 0 || t.ObservedAt.IsZero() ||
		!validID(t.CorrelationID) || !validDigest(t.PayloadDigest) {
		return invalid("autonomous_trigger")
	}
	if err := a.SourcePrincipal.validate(); err != nil || a.SourcePrincipal.Kind != "service" {
		return invalid("autonomous_source_principal")
	}
	if err := a.ProcessorPrincipal.validate(); err != nil || a.ProcessorPrincipal.Kind != "service" ||
		a.ProcessorPrincipal.ID == a.SourcePrincipal.ID {
		return invalid("autonomous_processor_principal")
	}
	if err := a.ProcessingAuthorization.Validate(a.ProcessorPrincipal); err != nil {
		return err
	}
	r := a.Receipt
	if !validID(r.ID) || !validDigest(r.Digest) || !validID(r.State) || r.FencingEpoch == 0 {
		return invalid("autonomous_receipt")
	}
	if !validID(a.DeploymentID) {
		return invalid("autonomous_deployment")
	}
	if err := a.Target.Validate(); err != nil {
		return invalid("autonomous_target")
	}
	if err := a.Action.Validate(); err != nil || !validDigest(a.ActionInputDigest) {
		return invalid("autonomous_action")
	}
	if len(a.Budgets) == 0 {
		return invalid("autonomous_budgets")
	}
	seen := map[string]bool{}
	for _, b := range a.Budgets {
		key := b.RuleID + "/" + b.Dimension
		if !validBudgetDimension(autonomy.BudgetDimension(b.Dimension)) || !validID(b.RuleID) || b.Revision == 0 || b.Limit == 0 || seen[key] {
			return invalid("autonomous_budget")
		}
		seen[key] = true
	}
	if w := a.TimeWindow; w != nil && (!validID(w.RuleRef) || w.RuleRevision == 0 || w.TimeZone == "" || w.TZDataVersion == "") {
		return invalid("autonomous_time_window")
	}
	if ro := a.Rollout; ro != nil && (!validID(ro.ID) || ro.Revision == 0 || !validID(ro.Stage) || ro.Target.Validate() != nil || ro.Target != a.Target) {
		return invalid("autonomous_rollout")
	}
	return nil
}

// validateAutonomous enforces the "kind iff block" invariant and cross-checks the block against
// the rest of the payload, so the digest cannot cover internally inconsistent provenance.
func (p Payload) validateAutonomous() error {
	isAutonomous := p.Provenance.TriggerKind == TriggerKindAutonomous
	if !isAutonomous && p.Autonomous == nil {
		return nil // legacy Plan: untouched semantics
	}
	if isAutonomous != (p.Autonomous != nil) {
		return invalid("autonomous_provenance_presence")
	}
	a := *p.Autonomous
	if err := a.Validate(); err != nil {
		return err
	}
	// The processing actor commits the Plan; it is not an interactive user.
	if p.Provenance.Initiator != (ActorRef{Kind: a.ProcessorPrincipal.Kind, ID: a.ProcessorPrincipal.ID}) ||
		p.Provenance.TriggerRef != a.Trigger.ID {
		return invalid("autonomous_initiator")
	}
	if len(p.Operation.Actions) != 1 || len(p.Identities) != 1 || len(p.Policy.ActionDecisions) != 1 {
		return invalid("autonomous_single_target")
	}
	action := p.Operation.Actions[0]
	if action.Action != a.Action || action.InputDigest != a.ActionInputDigest {
		return invalid("autonomous_action_binding")
	}
	if p.Identities[0].ClusterID != a.Target.ClusterID {
		return invalid("autonomous_cluster_binding")
	}
	// The Source ServicePrincipal is also the immutable execution identity for the one mapped
	// Action. It must match the exact technical IdentityBinding and its principal revision; the
	// processor is a different identity and never supplies credentials for execution.
	sourcePrincipalRef, err := encodeTechnicalPrincipal(identity.PrincipalRef{
		Kind: identity.PrincipalService, ID: a.SourcePrincipal.ID, OrgID: a.Source.OrganizationID,
	})
	if err != nil || p.Identities[0].Kind != IdentityBindingTechnical ||
		p.Identities[0].PrincipalRef != sourcePrincipalRef ||
		p.Identities[0].PrincipalRevision != a.SourcePrincipal.Revision ||
		p.Identities[0].CredentialBindingRef == "" || p.Identities[0].CredentialBindingRevision == 0 ||
		p.Identities[0].CredentialVersion == 0 {
		return invalid("autonomous_execution_identity")
	}
	decision := p.Policy.ActionDecisions[0]
	if decision.Action != a.Action || decision.Effective == nil || decision.Effective.Mode != autonomy.Autonomous ||
		!decision.Allowed || !decision.MutatingAllowed {
		return invalid("autonomous_decision")
	}
	return a.crossCheckEffective(decision.Effective)
}

// crossCheckEffective proves the provenance restates exactly the effective Budget and Time Window
// rules the policy decision already carries, so the two digest-covered views cannot diverge.
func (a AutonomousProvenance) crossCheckEffective(e *autonomy.EffectiveConstraints) error {
	if len(a.Budgets) != len(e.BudgetRules) {
		return invalid("autonomous_budget_rules")
	}
	for _, b := range a.Budgets {
		matched := false
		for _, rule := range e.BudgetRules {
			if rule.ID == b.RuleID && rule.Revision == b.Revision && string(rule.Dimension) == b.Dimension && rule.Limit == b.Limit {
				matched = true
				break
			}
		}
		if !matched {
			return invalid("autonomous_budget_rules")
		}
	}
	var rules []autonomy.TimeWindowRule
	for _, set := range e.TimeWindowSets {
		rules = append(rules, set...)
	}
	if len(rules) == 0 {
		if a.TimeWindow != nil {
			return invalid("autonomous_time_window_rules")
		}
		return nil
	}
	if a.TimeWindow == nil {
		return invalid("autonomous_time_window_rules")
	}
	for _, rule := range rules {
		if rule.ID == a.TimeWindow.RuleRef && rule.Revision == a.TimeWindow.RuleRevision && rule.TimeZone == a.TimeWindow.TimeZone {
			return nil
		}
	}
	return invalid("autonomous_time_window_rules")
}

// canonicalAutonomous returns a deep copy with deterministically ordered collections.
func canonicalAutonomous(in *AutonomousProvenance) *AutonomousProvenance {
	if in == nil {
		return nil
	}
	out := *in
	out.ProcessingAuthorization = in.ProcessingAuthorization.canonical()
	out.Budgets = append([]BudgetProvenance(nil), in.Budgets...)
	sort.Slice(out.Budgets, func(i, j int) bool {
		if out.Budgets[i].RuleID != out.Budgets[j].RuleID {
			return out.Budgets[i].RuleID < out.Budgets[j].RuleID
		}
		return out.Budgets[i].Dimension < out.Budgets[j].Dimension
	})
	if in.TimeWindow != nil {
		w := *in.TimeWindow
		out.TimeWindow = &w
	}
	if in.Rollout != nil {
		r := *in.Rollout
		out.Rollout = &r
	}
	out.Trigger.ObservedAt = in.Trigger.ObservedAt.UTC()
	return &out
}

func validBudgetDimension(d autonomy.BudgetDimension) bool {
	switch d {
	case autonomy.BudgetRunsPerWindow, autonomy.BudgetActionAttempts, autonomy.BudgetConcurrentRuns,
		autonomy.BudgetUniqueTargets, autonomy.BudgetBlastRadius, autonomy.BudgetMinimumInterval:
		return true
	}
	return false
}
