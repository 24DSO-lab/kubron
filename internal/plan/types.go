// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
)

const (
	CanonicalizationVersion uint32 = 1
	DigestAlgorithm                = "sha256"
)

type OwnerKind string

const (
	OwnerOrganization OwnerKind = "organization"
	OwnerTeam         OwnerKind = "team"
)

// OwnerScope is trusted server-resolved ownership, never a client authorization claim.
type OwnerScope struct {
	Kind           OwnerKind `json:"kind"`
	OrganizationID string    `json:"organization_id"`
	TeamID         string    `json:"team_id,omitempty"`
}

func (o OwnerScope) Validate() error {
	if !validID(o.OrganizationID) {
		return invalid("owner.organization_id")
	}
	switch o.Kind {
	case OwnerOrganization:
		if o.TeamID != "" {
			return invalid("owner.team_id")
		}
	case OwnerTeam:
		if !validID(o.TeamID) {
			return invalid("owner.team_id")
		}
	default:
		return invalid("owner.kind")
	}
	return nil
}
func (o OwnerScope) Equal(v OwnerScope) bool { return o == v }

type ActorRef struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

func (a ActorRef) Validate() error {
	if !validID(a.Kind) || !validID(a.ID) {
		return invalid("actor")
	}
	return nil
}

type ActionRef struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}

func (a ActionRef) Validate() error {
	if !validID(a.ID) || a.Version == 0 {
		return invalid("action_ref")
	}
	return nil
}

type OperationRef struct {
	ID      string `json:"id"`
	Version uint64 `json:"version"`
}

func (o OperationRef) Validate() error {
	if !validID(o.ID) || o.Version == 0 {
		return invalid("operation_ref")
	}
	return nil
}

// TargetBinding binds the immutable snapshot bytes to the exact target domain revision.
// SnapshotRef is opaque; SnapshotDigest is SHA-256 of canonical snapshot content.
type TargetBinding struct {
	SnapshotRef         string `json:"snapshot_ref"`
	SnapshotDigest      string `json:"snapshot_digest"`
	TargetGroupID       string `json:"target_group_id,omitempty"`
	TargetGroupRevision uint64 `json:"target_group_revision,omitempty"`
}

func (t TargetBinding) Validate() error {
	if !validID(t.SnapshotRef) || !validDigest(t.SnapshotDigest) {
		return invalid("target_binding")
	}
	if t.TargetGroupID == "" && t.TargetGroupRevision != 0 {
		return invalid("target_group_revision")
	}
	if t.TargetGroupID != "" && (!validID(t.TargetGroupID) || t.TargetGroupRevision == 0) {
		return invalid("target_group")
	}
	return nil
}

const (
	IdentityBindingTechnical = "technical"
	IdentityBindingLocalUser = "local-user"
)

// IdentityBinding is an explicit tagged union. The zero Kind preserves the original
// technical wire representation; local users never masquerade as technical principals.
type IdentityBinding struct {
	Kind                      string `json:"kind,omitempty"`
	PrincipalRef              string `json:"principal_ref,omitempty"`
	PrincipalRevision         uint64 `json:"principal_revision,omitempty"`
	CredentialBindingRef      string `json:"credential_binding_ref,omitempty"`
	CredentialBindingRevision uint64 `json:"credential_binding_revision,omitempty"`
	LocalUserID               string `json:"local_user_id,omitempty"`
	// CredentialVersion is the exact credential-store record version. Zero is accepted only for legacy Plans.
	CredentialVersion uint64 `json:"credential_version,omitempty"`
	ClusterID         string `json:"cluster_id"`
}

func (i IdentityBinding) Validate() error {
	if !validID(i.ClusterID) {
		return invalid("identity_binding")
	}
	switch i.Kind {
	case "", IdentityBindingTechnical:
		if i.LocalUserID != "" || !validID(i.PrincipalRef) || i.PrincipalRevision == 0 ||
			!validID(i.CredentialBindingRef) || i.CredentialBindingRevision == 0 {
			return invalid("identity_binding")
		}
	case IdentityBindingLocalUser:
		if !validID(i.LocalUserID) || i.PrincipalRef != "" || i.PrincipalRevision != 0 ||
			i.CredentialBindingRef != "" || i.CredentialBindingRevision != 0 || i.CredentialVersion == 0 {
			return invalid("identity_binding")
		}
	default:
		return invalid("identity_binding_kind")
	}
	return nil
}

type Revision struct {
	Domain string `json:"domain"`
	Ref    string `json:"ref"`
	Value  uint64 `json:"value"`
}

func (r Revision) Validate() error {
	if !validID(r.Domain) || !validID(r.Ref) || r.Value == 0 {
		return invalid("revision")
	}
	return nil
}

// RevisionVector is complete only when it contains the organization/local fence and every
// applicable domain-owned revision. The coordinator decides which sources are mandatory.
type RevisionVector struct {
	FenceDomain   string     `json:"fence_domain"`
	FenceRevision uint64     `json:"fence_revision"`
	Items         []Revision `json:"items"`
}

func (v RevisionVector) Validate() error {
	if !validID(v.FenceDomain) || v.FenceRevision == 0 || len(v.Items) == 0 {
		return invalid("revision_vector")
	}
	seen := map[string]struct{}{}
	for _, r := range v.Items {
		if err := r.Validate(); err != nil {
			return err
		}
		k := r.Domain + "/" + r.Ref
		if _, ok := seen[k]; ok {
			return invalid("duplicate_revision")
		}
		seen[k] = struct{}{}
	}
	return nil
}
func (v RevisionVector) canonical() RevisionVector {
	v.Items = append([]Revision(nil), v.Items...)
	sort.Slice(v.Items, func(i, j int) bool {
		if v.Items[i].Domain != v.Items[j].Domain {
			return v.Items[i].Domain < v.Items[j].Domain
		}
		return v.Items[i].Ref < v.Items[j].Ref
	})
	return v
}

// PolicyFactRef binds an applied Autonomy aggregate to the exact immutable revision
// used by the evaluator. Lists are canonicalized by Ref, then Revision.
type PolicyFactRef struct {
	Ref      string `json:"ref"`
	Revision uint64 `json:"revision"`
}

func (r PolicyFactRef) Validate() error {
	if !validID(r.Ref) || r.Revision == 0 {
		return invalid("policy_fact_ref")
	}
	return nil
}

const PolicyDecisionVersion uint32 = 1

// ActionPolicyDecision preserves the complete evaluator result for one exact Action version.
// Operation-level policy is the restrictive composition of these per-action decisions.
type ActionPolicyDecision struct {
	Action          ActionRef                      `json:"action"`
	Decision        string                         `json:"decision"`
	Allowed         bool                           `json:"allowed"`
	MutatingAllowed bool                           `json:"mutating_allowed"`
	Risk            uint8                          `json:"risk"`
	Effective       *autonomy.EffectiveConstraints `json:"effective,omitempty"`
	ReasonCodes     []string                       `json:"reason_codes,omitempty"`
	UnknownInputs   []string                       `json:"unknown_inputs,omitempty"`
	Policies        []PolicyFactRef                `json:"policies,omitempty"`
	Profiles        []PolicyFactRef                `json:"profiles,omitempty"`
	Bindings        []PolicyFactRef                `json:"bindings,omitempty"`
}

func (d ActionPolicyDecision) Validate() error {
	if err := d.Action.Validate(); err != nil || d.Risk > 100 {
		return invalid("action_policy_decision")
	}
	switch autonomy.Mode(d.Decision) {
	case autonomy.Observe, autonomy.Assisted, autonomy.Autonomous:
	default:
		return invalid("action_policy_decision")
	}
	if d.Effective == nil || d.Effective.Mode != autonomy.Mode(d.Decision) ||
		d.MutatingAllowed && (!d.Allowed || autonomy.Mode(d.Decision) == autonomy.Observe) {
		return invalid("action_policy_decision")
	}
	if validateEffectiveConstraints(d.Effective) != nil {
		return invalid("action_policy_effective")
	}
	if containsString(d.ReasonCodes, "no_applicable_policy") &&
		(d.Allowed || d.MutatingAllowed || autonomy.Mode(d.Decision) != autonomy.Observe || d.Risk != 0 || d.Effective.MaxRisk != 0 ||
			len(d.Policies) != 0 || len(d.Profiles) != 0 || len(d.Bindings) != 0) {
		return invalid("no_applicable_policy_action")
	}
	if err := validatePolicyFactRefs(d.Policies); err != nil {
		return err
	}
	if err := validatePolicyFactRefs(d.Profiles); err != nil {
		return err
	}
	if err := validatePolicyFactRefs(d.Bindings); err != nil {
		return err
	}
	return nil
}

type PolicyDecision struct {
	// Version 0 is the original single-reference wire representation. It remains
	// readable so existing immutable Plans retain their original canonical digest.
	// New Plans must use Version 1 and the complete reference lists below.
	Version uint32 `json:"version,omitempty"`

	// Legacy fields are retained only for decoding and digest verification of
	// version-0 Plans. Version-1 decisions must leave them empty.
	PolicyRef       string `json:"policy_ref,omitempty"`
	PolicyRevision  uint64 `json:"policy_revision,omitempty"`
	ProfileRef      string `json:"profile_ref,omitempty"`
	ProfileRevision uint64 `json:"profile_revision,omitempty"`
	BindingRef      string `json:"binding_ref,omitempty"`
	BindingRevision uint64 `json:"binding_revision,omitempty"`

	NoApplicablePolicy bool                           `json:"no_applicable_policy,omitempty"`
	Policies           []PolicyFactRef                `json:"policies,omitempty"`
	Profiles           []PolicyFactRef                `json:"profiles,omitempty"`
	Bindings           []PolicyFactRef                `json:"bindings,omitempty"`
	Decision           string                         `json:"decision"`
	Allowed            bool                           `json:"allowed,omitempty"`
	MutatingAllowed    bool                           `json:"mutating_allowed,omitempty"`
	Effective          *autonomy.EffectiveConstraints `json:"effective,omitempty"`
	Risk               uint8                          `json:"risk"`
	ReasonCodes        []string                       `json:"reason_codes,omitempty"`
	UnknownInputs      []string                       `json:"unknown_inputs,omitempty"`
	ActionDecisions    []ActionPolicyDecision         `json:"action_decisions,omitempty"`
}

func (p PolicyDecision) Validate() error {
	if p.Risk > 100 {
		return invalid("policy_decision")
	}
	switch autonomy.Mode(p.Decision) {
	case autonomy.Observe, autonomy.Assisted, autonomy.Autonomous:
	default:
		return invalid("policy_decision")
	}
	switch p.Version {
	case 0:
		// Backward-compatible validation of the frozen single-policy contract.
		if p.NoApplicablePolicy || len(p.Policies) != 0 || len(p.Profiles) != 0 || len(p.Bindings) != 0 ||
			!validID(p.PolicyRef) || p.PolicyRevision == 0 {
			return invalid("legacy_policy_decision")
		}
		if (p.ProfileRef == "") != (p.ProfileRevision == 0) || (p.BindingRef == "") != (p.BindingRevision == 0) {
			return invalid("policy_binding")
		}
		if p.ProfileRef != "" && !validID(p.ProfileRef) {
			return invalid("profile_ref")
		}
		if p.BindingRef != "" && !validID(p.BindingRef) {
			return invalid("binding_ref")
		}
	case PolicyDecisionVersion:
		if len(p.ActionDecisions) == 0 {
			return invalid("action_policy_decisions")
		}
		seenActions := make(map[ActionRef]bool, len(p.ActionDecisions))
		for _, action := range p.ActionDecisions {
			if err := action.Validate(); err != nil || seenActions[action.Action] {
				return invalid("action_policy_decisions")
			}
			seenActions[action.Action] = true
		}
		if p.PolicyRef != "" || p.PolicyRevision != 0 || p.ProfileRef != "" || p.ProfileRevision != 0 ||
			p.BindingRef != "" || p.BindingRevision != 0 {
			return invalid("mixed_policy_decision_versions")
		}
		if p.NoApplicablePolicy {
			if len(p.Policies) != 0 || len(p.Profiles) != 0 || len(p.Bindings) != 0 ||
				autonomy.Mode(p.Decision) != autonomy.Observe || p.Risk != 0 || p.Allowed || p.MutatingAllowed ||
				(p.Effective == nil || p.Effective.Mode != autonomy.Observe || p.Effective.MaxRisk != 0) ||
				!containsString(p.ReasonCodes, "no_applicable_policy") {
				return invalid("no_applicable_policy")
			}
			for _, action := range p.ActionDecisions {
				if autonomy.Mode(action.Decision) != autonomy.Observe || action.Allowed || action.MutatingAllowed || action.Risk != 0 {
					return invalid("no_applicable_policy_action")
				}
			}
		} else if len(p.Policies) == 0 {
			return invalid("policy_references")
		}
		if err := validatePolicyFactRefs(p.Policies); err != nil {
			return err
		}
		if err := validatePolicyFactRefs(p.Profiles); err != nil {
			return err
		}
		if err := validatePolicyFactRefs(p.Bindings); err != nil {
			return err
		}
		// Version-1 Plans written before per-Action provenance existed have no references
		// on any ActionDecision. Keep their wire representation and canonical digest unchanged.
		// Once per-Action references are present, the top-level lists must be the exact union.
		hasActionReferences := false
		for _, action := range p.ActionDecisions {
			if containsString(action.ReasonCodes, "no_applicable_policy") &&
				(len(action.Policies)+len(action.Profiles)+len(action.Bindings) != 0 ||
					action.Allowed || action.MutatingAllowed || autonomy.Mode(action.Decision) != autonomy.Observe ||
					action.Risk != 0 || action.Effective == nil || action.Effective.MaxRisk != 0) {
				return invalid("no_applicable_policy_action")
			}
			if len(action.Policies)+len(action.Profiles)+len(action.Bindings) > 0 {
				hasActionReferences = true
			}
		}
		if hasActionReferences &&
			(!actionPolicyRefsExactUnion(p.ActionDecisions, p.Policies, "policy") ||
				!actionPolicyRefsExactUnion(p.ActionDecisions, p.Profiles, "profile") ||
				!actionPolicyRefsExactUnion(p.ActionDecisions, p.Bindings, "binding")) {
			return invalid("action_policy_reference_union")
		}
		if p.MutatingAllowed && !p.Allowed {
			return invalid("policy_mutating_without_allow")
		}
		if p.Effective == nil || autonomy.Mode(p.Effective.Mode) != autonomy.Mode(p.Decision) || p.Effective.MaxRisk > 100 {
			return invalid("policy_effective")
		}
		if validateEffectiveConstraints(p.Effective) != nil {
			return invalid("policy_effective")
		}
		if p.NoApplicablePolicy && (p.Allowed || p.MutatingAllowed) {
			return invalid("no_policy_allow")
		}
	default:
		return invalid("policy_decision_version")
	}
	for _, x := range p.ReasonCodes {
		if !validID(x) {
			return invalid("reason_code")
		}
	}
	for _, x := range p.UnknownInputs {
		if !validID(x) {
			return invalid("unknown_input")
		}
	}
	return nil
}

func actionPolicyRefsExactUnion(actions []ActionPolicyDecision, overall []PolicyFactRef, kind string) bool {
	union := make(map[string]uint64)
	for _, action := range actions {
		var values []PolicyFactRef
		switch kind {
		case "policy":
			values = action.Policies
		case "profile":
			values = action.Profiles
		case "binding":
			values = action.Bindings
		default:
			return false
		}
		for _, ref := range values {
			if revision, ok := union[ref.Ref]; ok && revision != ref.Revision {
				return false
			}
			union[ref.Ref] = ref.Revision
		}
	}
	combined := make(map[string]uint64, len(overall))
	for _, ref := range overall {
		if revision, ok := combined[ref.Ref]; ok && revision != ref.Revision {
			return false
		}
		combined[ref.Ref] = ref.Revision
	}
	if len(union) != len(combined) {
		return false
	}
	for ref, revision := range union {
		if combined[ref] != revision {
			return false
		}
	}
	return true
}

func validatePolicyFactRefs(refs []PolicyFactRef) error {
	type revisionKey struct {
		ref      string
		revision uint64
	}
	seen := make(map[revisionKey]struct{}, len(refs))
	for _, ref := range refs {
		if err := ref.Validate(); err != nil {
			return err
		}
		key := revisionKey{ref: ref.Ref, revision: ref.Revision}
		if _, ok := seen[key]; ok {
			return invalid("duplicate_policy_fact_ref")
		}
		seen[key] = struct{}{}
	}
	return nil
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

type ApprovalRequirements struct {
	Quorum                               uint16   `json:"quorum"`
	RequireApproverDistinctFromInitiator bool     `json:"require_approver_distinct_from_initiator"`
	RequireDistinctApprovers             bool     `json:"require_distinct_approvers"`
	AllowedApproverKinds                 []string `json:"allowed_approver_kinds,omitempty"`
	RequiredScopes                       []string `json:"required_scopes,omitempty"`
}

func (r ApprovalRequirements) Validate() error {
	if r.Quorum > 100 {
		return invalid("approval_quorum")
	}
	for _, s := range r.AllowedApproverKinds {
		if !validID(s) {
			return invalid("approver_kind")
		}
	}
	for _, s := range r.RequiredScopes {
		if !validID(s) {
			return invalid("approval_scope")
		}
	}
	return nil
}
func (r ApprovalRequirements) canonical() ApprovalRequirements {
	r.AllowedApproverKinds = uniqueSorted(r.AllowedApproverKinds)
	r.RequiredScopes = uniqueSorted(r.RequiredScopes)
	return r
}

type ExpiryConstraints struct {
	CommitExpiresAt   time.Time `json:"commit_expires_at"`
	ApprovalExpiresAt time.Time `json:"approval_expires_at,omitempty"`
}

func (e ExpiryConstraints) Validate() error {
	if e.CommitExpiresAt.IsZero() {
		return invalid("commit_expiry")
	}
	if !e.ApprovalExpiresAt.IsZero() && e.ApprovalExpiresAt.After(e.CommitExpiresAt) {
		return invalid("approval_expiry")
	}
	return nil
}

// ActionInput is the catalog-normalized representation for one exact Action version.
// Inputs must already contain defaults and be canonical JSON, with no secret material.
type ActionInput struct {
	Action          ActionRef       `json:"action"`
	SchemaVersion   uint32          `json:"schema_version"`
	CanonicalInputs json.RawMessage `json:"canonical_inputs"`
	InputDigest     string          `json:"input_digest"`
}

func (a ActionInput) Validate() error {
	if err := a.Action.Validate(); err != nil {
		return err
	}
	if a.SchemaVersion == 0 || !json.Valid(a.CanonicalInputs) || !validDigest(a.InputDigest) {
		return invalid("action_input")
	}
	c, err := CanonicalJSON(a.CanonicalInputs)
	if err != nil || !bytes.Equal(c, a.CanonicalInputs) {
		return invalid("noncanonical_action_input")
	}
	// actioncatalog.NormalizeAndDigest includes schema and canonicalization versions in its envelope.
	// CatalogAdapter verifies the digest against the exact trusted schema; it is not Digest(c).
	return nil
}

type OperationPayload struct {
	Operation OperationRef  `json:"operation"`
	Actions   []ActionInput `json:"actions"`
	// Order is semantic and is preserved exactly.
}

func (o OperationPayload) Validate() error {
	if err := o.Operation.Validate(); err != nil {
		return err
	}
	if len(o.Actions) == 0 {
		return invalid("actions")
	}
	for _, a := range o.Actions {
		if err := a.Validate(); err != nil {
			return err
		}
	}
	return nil
}

type Provenance struct {
	Initiator   ActorRef  `json:"initiator"`
	TriggerKind string    `json:"trigger_kind"`
	TriggerRef  string    `json:"trigger_ref,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

func (p Provenance) Validate() error {
	if err := p.Initiator.Validate(); err != nil {
		return err
	}
	if !validID(p.TriggerKind) || (p.TriggerRef != "" && !validID(p.TriggerRef)) || p.CreatedAt.IsZero() {
		return invalid("provenance")
	}
	return nil
}

// Payload is the immutable security-relevant content covered by Digest.
type Payload struct {
	CanonicalizationVersion uint32               `json:"canonicalization_version"`
	Operation               OperationPayload     `json:"operation"`
	CatalogVersion          string               `json:"catalog_version"`
	Target                  TargetBinding        `json:"target"`
	Identities              []IdentityBinding    `json:"identities"`
	Provenance              Provenance           `json:"provenance"`
	Revisions               RevisionVector       `json:"revisions"`
	Policy                  PolicyDecision       `json:"policy"`
	Approvals               ApprovalRequirements `json:"approvals"`
	Expiry                  ExpiryConstraints    `json:"expiry"`
	// Autonomous is present if and only if Provenance.TriggerKind is "autonomous". It is omitted
	// from the canonical encoding of every other Plan, so legacy digests are byte-for-byte unchanged.
	Autonomous *AutonomousProvenance `json:"autonomous,omitempty"`
}

func (p Payload) Validate() error {
	if p.CanonicalizationVersion != CanonicalizationVersion || !validDigest(p.CatalogVersion) {
		return invalid("payload_version")
	}
	if err := p.Operation.Validate(); err != nil {
		return err
	}
	if err := p.Target.Validate(); err != nil {
		return err
	}
	if len(p.Identities) == 0 {
		return invalid("identities")
	}
	seen := map[string]bool{}
	for _, i := range p.Identities {
		if err := i.Validate(); err != nil {
			return err
		}
		if seen[i.ClusterID] {
			return invalid("duplicate_cluster_identity")
		}
		seen[i.ClusterID] = true
	}
	if err := p.Provenance.Validate(); err != nil {
		return err
	}
	if err := p.validateAutonomous(); err != nil {
		return err
	}
	if err := p.Revisions.Validate(); err != nil {
		return err
	}
	if err := p.Policy.Validate(); err != nil {
		return err
	}
	if p.Policy.Version == PolicyDecisionVersion {
		for _, identity := range p.Identities {
			if identity.CredentialVersion == 0 {
				return invalid("identity_credential_version")
			}
		}
		if len(p.Policy.ActionDecisions) != len(p.Operation.Actions) {
			return invalid("action_policy_decision_set")
		}
		seen := make(map[ActionRef]bool, len(p.Policy.ActionDecisions))
		for _, decision := range p.Policy.ActionDecisions {
			seen[decision.Action] = true
		}
		for _, action := range p.Operation.Actions {
			if !seen[action.Action] {
				return invalid("action_policy_decision_set")
			}
		}
	}
	if err := p.Approvals.Validate(); err != nil {
		return err
	}
	if err := p.Expiry.Validate(); err != nil {
		return err
	}
	if !p.Expiry.CommitExpiresAt.After(p.Provenance.CreatedAt) {
		return invalid("commit_expiry_before_creation")
	}
	return nil
}
func (p Payload) canonical() Payload {
	p.Revisions = p.Revisions.canonical()
	p.Approvals = p.Approvals.canonical()
	p.Identities = append([]IdentityBinding(nil), p.Identities...)
	sort.Slice(p.Identities, func(i, j int) bool { return p.Identities[i].ClusterID < p.Identities[j].ClusterID })
	p.Operation.Actions = append([]ActionInput(nil), p.Operation.Actions...)
	for i := range p.Operation.Actions {
		p.Operation.Actions[i].CanonicalInputs = append(json.RawMessage(nil), p.Operation.Actions[i].CanonicalInputs...)
	}
	p.Policy = canonicalPolicyDecision(p.Policy)
	p.Autonomous = canonicalAutonomous(p.Autonomous)
	return p
}

func canonicalPolicyDecision(in PolicyDecision) PolicyDecision {
	out := in
	out.ReasonCodes = uniqueSorted(in.ReasonCodes)
	out.UnknownInputs = uniqueSorted(in.UnknownInputs)
	if in.Effective != nil {
		effective := canonicalEffectiveConstraints(*in.Effective)
		out.Effective = &effective
	}
	out.Policies = canonicalPolicyFactRefs(in.Policies)
	out.Profiles = canonicalPolicyFactRefs(in.Profiles)
	out.Bindings = canonicalPolicyFactRefs(in.Bindings)
	out.ActionDecisions = append([]ActionPolicyDecision(nil), in.ActionDecisions...)
	for i := range out.ActionDecisions {
		out.ActionDecisions[i].ReasonCodes = uniqueSorted(out.ActionDecisions[i].ReasonCodes)
		out.ActionDecisions[i].UnknownInputs = uniqueSorted(out.ActionDecisions[i].UnknownInputs)
		out.ActionDecisions[i].Policies = canonicalPolicyFactRefs(in.ActionDecisions[i].Policies)
		out.ActionDecisions[i].Profiles = canonicalPolicyFactRefs(in.ActionDecisions[i].Profiles)
		out.ActionDecisions[i].Bindings = canonicalPolicyFactRefs(in.ActionDecisions[i].Bindings)
		if in.ActionDecisions[i].Effective != nil {
			effective := canonicalEffectiveConstraints(*in.ActionDecisions[i].Effective)
			out.ActionDecisions[i].Effective = &effective
		}
	}
	sort.Slice(out.ActionDecisions, func(i, j int) bool {
		if out.ActionDecisions[i].Action.ID != out.ActionDecisions[j].Action.ID {
			return out.ActionDecisions[i].Action.ID < out.ActionDecisions[j].Action.ID
		}
		return out.ActionDecisions[i].Action.Version < out.ActionDecisions[j].Action.Version
	})
	return out
}

func PolicyDecisionDigest(decision PolicyDecision) (string, error) {
	if err := decision.Validate(); err != nil {
		return "", err
	}
	raw, err := json.Marshal(canonicalPolicyDecision(decision))
	if err != nil {
		return "", fmt.Errorf("%w: policy decision encoding", ErrInvalid)
	}
	return Digest(raw), nil
}

func validateEffectiveConstraints(in *autonomy.EffectiveConstraints) error {
	if in == nil {
		return invalid("policy_effective")
	}
	base := autonomy.Constraints{
		ModeCeiling: in.Mode, AllowedActions: in.AllowedActions, DeniedActions: in.DeniedActions,
		MaxRisk: in.MaxRisk, RequiredApprovals: in.RequiredApprovals, Budgets: in.Budgets,
		AllowedTimeWindows: in.AllowedTimeWindows, RequireVerification: in.RequireVerification,
		RequireRecovery: in.RequireRecovery, RequireAudit: in.RequireAudit,
	}
	if base.Validate() != nil {
		return invalid("policy_effective")
	}
	for _, rule := range in.BudgetRules {
		if rule.Validate() != nil {
			return invalid("policy_effective_budget_rule")
		}
	}
	for _, set := range in.TimeWindowSets {
		if len(set) == 0 {
			return invalid("policy_effective_time_window_set")
		}
		seen := make(map[string]bool, len(set))
		for _, rule := range set {
			if rule.Validate() != nil {
				return invalid("policy_effective_time_window_rule")
			}
			key := rule.ID + "/" + strconv.FormatUint(rule.Revision, 10)
			if seen[key] {
				return invalid("policy_effective_time_window_set")
			}
			seen[key] = true
		}
	}
	return nil
}

func lessEffectiveBudgetRule(a, b autonomy.BudgetRule) bool {
	return autonomy.LessBudgetRule(a, b)
}

func lessEffectiveTimeWindowRule(a, b autonomy.TimeWindowRule) bool {
	return autonomy.LessTimeWindowRule(a, b)
}

func lessEffectiveTimeWindowSet(a, b []autonomy.TimeWindowRule) bool {
	return autonomy.LessTimeWindowSet(a, b)
}

func canonicalEffectiveConstraints(in autonomy.EffectiveConstraints) autonomy.EffectiveConstraints {
	out := in
	out.AllowedActions = append([]autonomy.ActionRef(nil), in.AllowedActions...)
	out.DeniedActions = append([]autonomy.ActionRef(nil), in.DeniedActions...)
	out.BudgetRules = append([]autonomy.BudgetRule(nil), in.BudgetRules...)
	sort.Slice(out.BudgetRules, func(i, j int) bool {
		return lessEffectiveBudgetRule(out.BudgetRules[i], out.BudgetRules[j])
	})
	out.TimeWindowSets = make([][]autonomy.TimeWindowRule, len(in.TimeWindowSets))
	for i, set := range in.TimeWindowSets {
		out.TimeWindowSets[i] = append([]autonomy.TimeWindowRule(nil), set...)
		for j := range out.TimeWindowSets[i] {
			out.TimeWindowSets[i][j].Days = append([]time.Weekday(nil), set[j].Days...)
			sort.Slice(out.TimeWindowSets[i][j].Days, func(a, b int) bool {
				return out.TimeWindowSets[i][j].Days[a] < out.TimeWindowSets[i][j].Days[b]
			})
			out.TimeWindowSets[i][j].Days = compactWeekdays(out.TimeWindowSets[i][j].Days)
		}
		sort.Slice(out.TimeWindowSets[i], func(a, b int) bool {
			return lessEffectiveTimeWindowRule(out.TimeWindowSets[i][a], out.TimeWindowSets[i][b])
		})
	}
	sort.Slice(out.TimeWindowSets, func(i, j int) bool {
		return lessEffectiveTimeWindowSet(out.TimeWindowSets[i], out.TimeWindowSets[j])
	})
	sort.Slice(out.AllowedActions, func(i, j int) bool {
		if out.AllowedActions[i].ID != out.AllowedActions[j].ID {
			return out.AllowedActions[i].ID < out.AllowedActions[j].ID
		}
		return out.AllowedActions[i].Version < out.AllowedActions[j].Version
	})
	sort.Slice(out.DeniedActions, func(i, j int) bool {
		if out.DeniedActions[i].ID != out.DeniedActions[j].ID {
			return out.DeniedActions[i].ID < out.DeniedActions[j].ID
		}
		return out.DeniedActions[i].Version < out.DeniedActions[j].Version
	})
	out.RequiredApprovals = uniqueSorted(in.RequiredApprovals)
	out.Budgets = append([]autonomy.Budget(nil), in.Budgets...)
	sort.Slice(out.Budgets, func(i, j int) bool {
		a, b := out.Budgets[i], out.Budgets[j]
		if a.Period != b.Period {
			return a.Period < b.Period
		}
		if a.MaxExecutions != b.MaxExecutions {
			return a.MaxExecutions < b.MaxExecutions
		}
		return a.MaxConcurrent < b.MaxConcurrent
	})
	out.AllowedTimeWindows = append([]autonomy.TimeWindow(nil), in.AllowedTimeWindows...)
	for i := range out.AllowedTimeWindows {
		out.AllowedTimeWindows[i].Days = append([]time.Weekday(nil), in.AllowedTimeWindows[i].Days...)
		sort.Slice(out.AllowedTimeWindows[i].Days, func(a, b int) bool { return out.AllowedTimeWindows[i].Days[a] < out.AllowedTimeWindows[i].Days[b] })
		out.AllowedTimeWindows[i].Days = compactWeekdays(out.AllowedTimeWindows[i].Days)
	}
	sort.Slice(out.AllowedTimeWindows, func(i, j int) bool {
		a, b := out.AllowedTimeWindows[i], out.AllowedTimeWindows[j]
		if a.StartMinute != b.StartMinute {
			return a.StartMinute < b.StartMinute
		}
		if a.EndMinute != b.EndMinute {
			return a.EndMinute < b.EndMinute
		}
		for k := 0; k < min(len(a.Days), len(b.Days)); k++ {
			if a.Days[k] != b.Days[k] {
				return a.Days[k] < b.Days[k]
			}
		}
		return len(a.Days) < len(b.Days)
	})
	return out
}

func compactWeekdays(in []time.Weekday) []time.Weekday {
	if len(in) < 2 {
		return in
	}
	n := 1
	for _, day := range in[1:] {
		if day != in[n-1] {
			in[n] = day
			n++
		}
	}
	return in[:n]
}

func canonicalPolicyFactRefs(in []PolicyFactRef) []PolicyFactRef {
	out := append([]PolicyFactRef(nil), in...)
	sort.Slice(out, func(i, j int) bool {
		if out[i].Ref != out[j].Ref {
			return out[i].Ref < out[j].Ref
		}
		return out[i].Revision < out[j].Revision
	})
	return out
}

type Draft struct {
	ID        string
	Owner     OwnerScope
	Revision  uint64
	Payload   Payload
	UpdatedAt time.Time
}

func (d Draft) Validate() error {
	if !validID(d.ID) || !validID(d.Owner.OrganizationID) || d.Revision == 0 || d.UpdatedAt.IsZero() {
		return invalid("draft")
	}
	if err := d.Owner.Validate(); err != nil {
		return err
	}
	return d.Payload.Validate()
}

type Plan struct {
	ID           string     `json:"id"`
	Owner        OwnerScope `json:"owner"`
	Digest       string     `json:"digest"`
	Payload      Payload    `json:"payload"`
	CommittedAt  time.Time  `json:"committed_at"`
	AuditEventID string     `json:"audit_event_id"`
}

func (p Plan) Validate() error {
	if !validID(p.ID) || !validDigest(p.Digest) || p.CommittedAt.IsZero() || !validID(p.AuditEventID) {
		return invalid("plan")
	}
	if err := p.Owner.Validate(); err != nil {
		return err
	}
	if err := p.Payload.Validate(); err != nil {
		return err
	}
	if !p.CommittedAt.Before(p.Payload.Expiry.CommitExpiresAt) {
		return invalid("plan_expired_at_commit")
	}
	got, err := PayloadDigest(p.Payload)
	if err != nil || got != p.Digest {
		return invalid("plan_digest")
	}
	return nil
}

// CanonicalJSON uses encoding/json's deterministic map-key ordering and rejects trailing data.
func CanonicalJSON(raw []byte) ([]byte, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var value any
	if err := dec.Decode(&value); err != nil {
		return nil, fmt.Errorf("%w: canonical json", ErrInvalid)
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%w: trailing json", ErrInvalid)
	}
	out, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("%w: canonical json", ErrInvalid)
	}
	return out, nil
}
func PayloadDigest(p Payload) (string, error) {
	if err := p.Validate(); err != nil {
		return "", err
	}
	b, err := json.Marshal(p.canonical())
	if err != nil {
		return "", fmt.Errorf("%w: payload encoding", ErrInvalid)
	}
	return Digest(b), nil
}
func Digest(b []byte) string { sum := sha256.Sum256(b); return "sha256:" + hex.EncodeToString(sum[:]) }
func validDigest(s string) bool {
	if !strings.HasPrefix(s, "sha256:") || len(s) != 71 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(s, "sha256:"))
	return err == nil
}
func validID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			continue
		}
		if i > 0 && strings.ContainsRune("._:@+=/-", r) {
			continue
		}
		return false
	}
	return true
}
func uniqueSorted(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	n := 0
	for _, s := range out {
		if n == 0 || out[n-1] != s {
			out[n] = s
			n++
		}
	}
	return out[:n]
}
func invalid(field string) error { return fmt.Errorf("%w: %s", ErrInvalid, field) }
