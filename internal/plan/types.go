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

type IdentityBinding struct {
	PrincipalRef              string `json:"principal_ref"`
	PrincipalRevision         uint64 `json:"principal_revision"`
	CredentialBindingRef      string `json:"credential_binding_ref"`
	CredentialBindingRevision uint64 `json:"credential_binding_revision"`
	ClusterID                 string `json:"cluster_id"`
}

func (i IdentityBinding) Validate() error {
	if !validID(i.PrincipalRef) || i.PrincipalRevision == 0 || !validID(i.CredentialBindingRef) ||
		i.CredentialBindingRevision == 0 || !validID(i.ClusterID) {
		return invalid("identity_binding")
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

type PolicyDecision struct {
	PolicyRef       string   `json:"policy_ref"`
	PolicyRevision  uint64   `json:"policy_revision"`
	ProfileRef      string   `json:"profile_ref,omitempty"`
	ProfileRevision uint64   `json:"profile_revision,omitempty"`
	BindingRef      string   `json:"binding_ref,omitempty"`
	BindingRevision uint64   `json:"binding_revision,omitempty"`
	Decision        string   `json:"decision"`
	Risk            uint8    `json:"risk"`
	ReasonCodes     []string `json:"reason_codes,omitempty"`
}

func (p PolicyDecision) Validate() error {
	if !validID(p.PolicyRef) || p.PolicyRevision == 0 || p.Risk > 100 {
		return invalid("policy_decision")
	}
	switch autonomy.Mode(p.Decision) {
	case autonomy.Observe, autonomy.Assisted, autonomy.Autonomous:
	default:
		return invalid("policy_decision")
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
	for _, x := range p.ReasonCodes {
		if !validID(x) {
			return invalid("reason_code")
		}
	}
	p.ReasonCodes = append([]string(nil), p.ReasonCodes...)
	sort.Strings(p.ReasonCodes)
	return nil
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
	if err := p.Revisions.Validate(); err != nil {
		return err
	}
	if err := p.Policy.Validate(); err != nil {
		return err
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
	p.Policy.ReasonCodes = uniqueSorted(p.Policy.ReasonCodes)
	return p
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
