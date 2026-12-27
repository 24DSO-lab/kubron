// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package trigger defines the server-owned trust boundary for Autonomous trigger
// events. It deliberately has no Kubernetes, Run Engine, or credential dependency.
package trigger

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/24DSO-lab/kubron/internal/identity"
)

var (
	ErrInvalid         = errors.New("trigger: invalid event")
	ErrUnauthenticated = errors.New("trigger: unauthenticated source")
	ErrSourceDisabled  = errors.New("trigger: source disabled")
	ErrRateLimited     = errors.New("trigger: source rate limit exceeded")
	ErrStale           = errors.New("trigger: stale event")
	ErrConflict        = errors.New("trigger: idempotency digest conflict")
	ErrUnavailable     = errors.New("trigger: durable store unavailable")
	ErrNotFound        = errors.New("trigger: not found")
)

const (
	ProtocolVersion     = "kubron-trigger-v1"
	MaxEnvelopeBytes    = 64 << 10
	MaxActionCandidates = 16
	MaxEventAge         = 24 * time.Hour
	MaxFutureSkew       = 2 * time.Minute
)

type SourceState string

const (
	SourceEnabled  SourceState = "enabled"
	SourceDisabled SourceState = "disabled"
	SourceRevoked  SourceState = "revoked"
)

type EventVersion struct {
	Type    string `json:"type"`
	Version string `json:"version"`
}

// ActionCandidate is a server-owned, exact Action mapping. CatalogID/Version identify
// the Action; OperationID/OperationVersion bind it to one exact Operation. InputTemplate
// is a static JSON object authored in Source configuration. Dynamic payload mappings are
// intentionally unsupported until the immutable event payload is durably retained.
type ActionCandidate struct {
	CatalogID        string          `json:"catalogId"`
	Version          uint64          `json:"version"`
	OperationID      string          `json:"operationId,omitempty"`
	OperationVersion uint64          `json:"operationVersion,omitempty"`
	InputTemplate    json.RawMessage `json:"inputTemplate,omitempty"`
}

// Equal reports whether both candidates name the same Action and Operation and carry
// byte-identical input templates. json.RawMessage makes the struct non-comparable with ==.
func (c ActionCandidate) Equal(other ActionCandidate) bool {
	return c.CatalogID == other.CatalogID && c.Version == other.Version &&
		c.OperationID == other.OperationID && c.OperationVersion == other.OperationVersion &&
		bytes.Equal(c.InputTemplate, other.InputTemplate)
}

// HasStaticPlanMapping reports whether this legacy candidate carries a complete exact
// Operation/Action reference and a static input object. Legacy candidates remain readable
// for compatibility but are not executable by the Autonomous Plan path.
func (c ActionCandidate) HasStaticPlanMapping() bool {
	if !validToken(c.CatalogID, 128) || c.Version == 0 ||
		!validToken(c.OperationID, 128) || c.OperationVersion == 0 ||
		len(c.InputTemplate) == 0 || !json.Valid(c.InputTemplate) {
		return false
	}
	dec := json.NewDecoder(strings.NewReader(string(c.InputTemplate)))
	var object map[string]json.RawMessage
	if err := dec.Decode(&object); err != nil || object == nil {
		return false
	}
	var extra any
	return dec.Decode(&extra) == io.EOF
}

// StaticInputs returns a defensive copy of the server-authored JSON object. It never
// reads Trigger Event fields and never performs implicit coercion or expression evaluation.
func (c ActionCandidate) StaticInputs() (json.RawMessage, error) {
	if !c.HasStaticPlanMapping() {
		return nil, ErrInvalid
	}
	return append(json.RawMessage(nil), c.InputTemplate...), nil
}

type Source struct {
	ID             string                `json:"id"`
	OrganizationID string                `json:"organizationId"`
	SourceType     string                `json:"sourceType"`
	Principal      identity.PrincipalRef `json:"principal"`
	KeyID          string                `json:"keyId"`
	PublicKey      []byte                `json:"publicKey"`
	AllowedEvents  []EventVersion        `json:"allowedEvents"`
	// Mappings and TargetBindings are server-owned. No event field can add or alter either.
	Mappings           map[string][]ActionCandidate `json:"mappings"`
	TargetBindings     map[string]TargetBinding     `json:"targetBindings"`
	MaxEventAge        time.Duration                `json:"maxEventAge"`
	RateLimitPerMinute int                          `json:"rateLimitPerMinute"`
	State              SourceState                  `json:"state"`
	Revision           uint64                       `json:"revision"`
	CreatedAt          time.Time                    `json:"createdAt"`
	UpdatedAt          time.Time                    `json:"updatedAt"`
	MutationID         string                       `json:"mutationId"`
	LastAuditEventID   string                       `json:"lastAuditEventId"`
}

func (s Source) Validate() error {
	if !identity.ValidID(s.ID) || !identity.ValidID(s.OrganizationID) ||
		!identity.ValidID(s.KeyID) || !validToken(s.SourceType, 64) || s.Principal.Kind != identity.PrincipalService ||
		s.Principal.OrgID != s.OrganizationID || s.Principal.TeamID != "" ||
		s.Principal.Validate() != nil || len(s.PublicKey) != ed25519.PublicKeySize ||
		s.MaxEventAge <= 0 || s.MaxEventAge > MaxEventAge || s.RateLimitPerMinute < 1 || s.RateLimitPerMinute > 10000 || s.Revision == 0 || s.Revision > 1<<63-1 || !identity.ValidID(s.MutationID) || !identity.ValidID(s.LastAuditEventID) || s.CreatedAt.IsZero() || s.UpdatedAt.IsZero() || s.UpdatedAt.Before(s.CreatedAt) {
		return ErrInvalid
	}
	switch s.State {
	case SourceEnabled, SourceDisabled, SourceRevoked:
	default:
		return ErrInvalid
	}
	if len(s.AllowedEvents) == 0 || len(s.AllowedEvents) > 64 {
		return ErrInvalid
	}
	seen := map[string]bool{}
	for _, e := range s.AllowedEvents {
		if !validToken(e.Type, 96) || !validToken(e.Version, 32) {
			return ErrInvalid
		}
		k := e.Type + "\x00" + e.Version
		if seen[k] {
			return ErrInvalid
		}
		seen[k] = true
		if candidates, ok := s.Mappings[mappingKey(e.Type, e.Version)]; ok {
			if len(candidates) == 0 || len(candidates) > MaxActionCandidates {
				return ErrInvalid
			}
			ids := map[string]bool{}
			for _, c := range candidates {
				if !validToken(c.CatalogID, 128) || c.Version == 0 || ids[c.CatalogID] {
					return ErrInvalid
				}
				// Exact Plan mappings are all-or-nothing. Older Source documents may
				// still contain the legacy pair, but the Autonomous processor rejects
				// those candidates because they do not specify an Operation/input.
				exact := c.OperationID != "" || c.OperationVersion != 0 || len(c.InputTemplate) != 0
				if exact && !c.HasStaticPlanMapping() {
					return ErrInvalid
				}
				ids[c.CatalogID] = true
			}
		}
	}
	for key := range s.Mappings {
		if !seenMappingKey(key, seen) {
			return ErrInvalid
		}
	}
	for reference, binding := range s.TargetBindings {
		if !validReference(reference) || !identity.ValidID(binding.SnapshotRef) {
			return ErrInvalid
		}
	}
	return nil
}

func validToken(s string, maxLen int) bool {
	if s == "" || len(s) > maxLen || strings.TrimSpace(s) != s {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' ||
			r >= '0' && r <= '9' || strings.ContainsRune("._:-", r)) {
			return false
		}
	}
	return true
}

func mappingKey(eventType, version string) string { return eventType + "@" + version }

func seenMappingKey(key string, allowed map[string]bool) bool {
	for event := range allowed {
		parts := strings.SplitN(event, "\x00", 2)
		if len(parts) == 2 && key == mappingKey(parts[0], parts[1]) {
			return true
		}
	}
	return false
}

// TargetBinding is a server-owned mapping from one opaque source reference to an immutable
// TargetSnapshot. The referenced snapshot must contain exactly one target when resolved.
type TargetBinding struct {
	SnapshotRef string `json:"snapshotRef"`
}

type TargetReference struct {
	// Reference is an opaque key scoped to its Trigger Source, never a Kubernetes selector.
	Reference string `json:"reference"`
}

type Envelope struct {
	ProtocolVersion string          `json:"protocolVersion"`
	KeyID           string          `json:"keyId"`
	SourceID        string          `json:"sourceId"`
	OrganizationID  string          `json:"organizationId"`
	TriggerID       string          `json:"triggerId"`
	EventType       string          `json:"eventType"`
	EventVersion    string          `json:"eventVersion"`
	ObservedAt      time.Time       `json:"observedAt"`
	TargetReference TargetReference `json:"targetReference"`
	CorrelationID   string          `json:"correlationId"`
	PayloadDigest   string          `json:"payloadDigest"`
	Signature       string          `json:"signature"`
}

// MappingDigest returns a stable digest of the complete server-owned mapping set.
// encoding/json sorts string map keys; the source revision remains the authoritative
// mutation fence, while this digest makes the exact mapping snapshot explicit.
func (s Source) MappingDigest() (string, error) {
	if s.Validate() != nil {
		return "", ErrInvalid
	}
	b, err := json.Marshal(s.Mappings)
	if err != nil {
		return "", ErrInvalid
	}
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:]), nil
}

type Trigger struct {
	SourceID        string
	SourceType      string
	OrganizationID  string
	TriggerID       string
	EventType       string
	EventVersion    string
	ObservedAt      time.Time
	TargetReference TargetReference
	CorrelationID   string
	PayloadDigest   string
	SourceRevision  uint64
	KeyID           string
	AuthenticatedAt time.Time
}

func (t Trigger) Validate() error {
	if !identity.ValidID(t.SourceID) || !identity.ValidID(t.OrganizationID) ||
		!identity.ValidID(t.TriggerID) || !identity.ValidID(t.CorrelationID) ||
		!validToken(t.EventType, 96) || !validToken(t.EventVersion, 32) ||
		!validToken(t.SourceType, 64) || !identity.ValidID(t.KeyID) ||
		t.ObservedAt.IsZero() || t.ObservedAt.Location() != time.UTC ||
		!validReference(t.TargetReference.Reference) ||
		!validDigest(t.PayloadDigest) ||
		t.SourceRevision == 0 || t.AuthenticatedAt.IsZero() {
		return ErrInvalid
	}
	return nil
}

type ReceiptState string

const (
	ReceiptAccepted   ReceiptState = "accepted"
	ReceiptProcessing ReceiptState = "processing"
	ReceiptCompleted  ReceiptState = "completed"
	ReceiptRejected   ReceiptState = "rejected"
)

type Receipt struct {
	// Immutable processing provenance captured atomically with inbox acceptance.
	SourceType             string                `json:"sourceType"`
	KeyID                  string                `json:"keyId"`
	SourceRevision         uint64                `json:"sourceRevision"`
	MappingDigest          string                `json:"mappingDigest"`
	SourcePrincipal        identity.PrincipalRef `json:"sourcePrincipal"`
	SourceMutationID       string                `json:"sourceMutationId"`
	SourceAuditID          string                `json:"sourceAuditId"`
	SourcePrincipalAuditID string                `json:"sourcePrincipalAuditId"`
	EventType              string                `json:"eventType"`
	EventVersion           string                `json:"eventVersion"`
	ObservedAt             time.Time             `json:"observedAt"`
	TargetReference        TargetReference       `json:"targetReference"`
	CorrelationID          string                `json:"correlationId"`
	ID                     string
	OrganizationID         string
	SourceID               string
	TriggerID              string
	PayloadDigest          string
	State                  ReceiptState
	CreatedAt              time.Time
	UpdatedAt              time.Time
	LeaseOwner             string
	LeaseUntil             time.Time
	FencingEpoch           uint64
	ReasonCode             string
	PlanID                 string
	PlanDigest             string
	RunID                  string
	Replay                 bool `json:"-"`
}

type Registry interface {
	GetSourceByKeyID(context.Context, string) (Source, error)
}

type PrincipalProvenance struct {
	State        identity.IdentityState
	AuditEventID string
}

// PrincipalProvenanceRegistry provides the current authoritative identity revision
// so an accepted event cannot silently continue after its service principal changes.
type PrincipalProvenanceRegistry interface {
	GetPrincipalProvenance(context.Context, identity.PrincipalRef) (PrincipalProvenance, error)
}

// PendingInbox is the scanner surface used by the Lane E worker. Listing is advisory:
// Claim remains the per-receipt PostgreSQL fencing authority and must be attempted for
// every candidate before processing.
type PendingInbox interface {
	ListPending(context.Context, int) ([]Receipt, error)
}

// ReceiptReaderByID is the tenant-scoped readback port used by downstream processing.
// Implementations must not reveal whether a receipt exists in another tenant.
type ReceiptReaderByID interface {
	GetReceiptByID(context.Context, string, string) (Receipt, error)
}

type Inbox interface {
	// Accept must reserve (OrganizationID, SourceID, TriggerID) atomically.
	// It returns the existing receipt for an identical digest and ErrConflict otherwise.
	Accept(context.Context, Trigger) (Receipt, error)
	Get(context.Context, string, string, string) (Receipt, error)
	Lookup(context.Context, Trigger) (Receipt, error)
	Claim(context.Context, string, string, string, string, time.Duration) (Receipt, error)
	Complete(context.Context, string, string, string, string, uint64, string, string, string) (Receipt, error)
	Reject(context.Context, string, string, string, string, uint64, string) (Receipt, error)
}

type Ingress struct {
	Registry Registry
	Inbox    Inbox
	Now      func() time.Time
}

// ProcessingContext is an immutable, minimal view of the accepted event and the
// exact source/mapping provenance. It intentionally does not expose Source maps,
// credentials, public keys, or mutable registry objects.
type ProcessingContext struct {
	trigger        Trigger
	receipt        Receipt
	principal      identity.PrincipalRef
	mapping        []ActionCandidate
	targetBindings map[string]TargetBinding
	mappingDigest  string
	fencingEpoch   uint64
}

func (c ProcessingContext) Trigger() Trigger                       { return c.trigger }
func (c ProcessingContext) Receipt() Receipt                       { return c.receipt }
func (c ProcessingContext) SourcePrincipal() identity.PrincipalRef { return c.principal }
func (c ProcessingContext) PrincipalAuditEventID() string          { return c.receipt.SourcePrincipalAuditID }
func (c ProcessingContext) MappingDigest() string                  { return c.mappingDigest }
func (c ProcessingContext) MappingCandidates() []ActionCandidate {
	return append([]ActionCandidate(nil), c.mapping...)
}

// MatchesMapping reports whether candidates are exactly the mapping captured by this
// context, in the same order.
func (c ProcessingContext) MatchesMapping(candidates []ActionCandidate) bool {
	return slices.EqualFunc(c.mapping, candidates, ActionCandidate.Equal)
}

// StaticActionMapping resolves the one exact server-owned mapping allowed to create a
// Plan. Multiple candidates are intentionally ambiguous; legacy candidates and dynamic
// payload mappings fail closed. The returned template is detached from Source storage.
func (c ProcessingContext) StaticActionMapping() (ActionCandidate, error) {
	if len(c.mapping) != 1 || !c.mapping[0].HasStaticPlanMapping() {
		return ActionCandidate{}, ErrNotFound
	}
	mapping := c.mapping[0]
	template, err := mapping.StaticInputs()
	if err != nil {
		return ActionCandidate{}, err
	}
	mapping.InputTemplate = template
	return mapping, nil
}

// TargetBindingFor returns the immutable Source-owned binding for this accepted receipt.
// The lookup is scoped to the Source captured by ProcessingContext, never to the event payload alone.
func (c ProcessingContext) TargetBinding() (TargetBinding, error) {
	reference := c.trigger.TargetReference
	if !validReference(reference.Reference) {
		return TargetBinding{}, ErrInvalid
	}
	binding, ok := c.targetBindings[reference.Reference]
	if !ok || !identity.ValidID(binding.SnapshotRef) {
		return TargetBinding{}, ErrNotFound
	}
	return binding, nil
}

func (c ProcessingContext) FencingEpoch() uint64 { return c.fencingEpoch }

// ProcessingContext reloads the authoritative source after a durable claim. A
// changed/revoked source is rejected; old events are never rebound to new mappings.
func (i *Ingress) ProcessingContext(ctx context.Context, receipt Receipt) (ProcessingContext, error) {
	if i == nil || i.Registry == nil || i.Inbox == nil || receipt.ValidateSnapshot() != nil ||
		receipt.State != ReceiptProcessing || receipt.FencingEpoch == 0 ||
		receipt.ID != ReceiptID(receipt.OrganizationID, receipt.SourceID, receipt.TriggerID) {
		return ProcessingContext{}, ErrInvalid
	}
	stored, err := i.Inbox.Get(ctx, receipt.OrganizationID, receipt.SourceID, receipt.TriggerID)
	if err != nil {
		return ProcessingContext{}, err
	}
	if !sameProcessingReceipt(stored, receipt) {
		return ProcessingContext{}, ErrConflict
	}
	return i.contextForCurrentSource(ctx, stored)
}

// EvidenceContext reloads current Source/mapping/identity provenance for a durable receipt
// while it is processing or after its Plan/Run handoff completed. It is an observation-only
// path: it cannot claim, complete, reject or renew the receipt.
func (i *Ingress) EvidenceContext(ctx context.Context, receipt Receipt) (ProcessingContext, error) {
	if i == nil || i.Registry == nil || i.Inbox == nil || receipt.ValidateSnapshot() != nil ||
		(receipt.State != ReceiptProcessing && receipt.State != ReceiptCompleted) || receipt.FencingEpoch == 0 ||
		receipt.ID != ReceiptID(receipt.OrganizationID, receipt.SourceID, receipt.TriggerID) {
		return ProcessingContext{}, ErrInvalid
	}
	stored, err := i.Inbox.Get(ctx, receipt.OrganizationID, receipt.SourceID, receipt.TriggerID)
	if err != nil {
		return ProcessingContext{}, err
	}
	if stored.ValidateSnapshot() != nil ||
		(stored.State != ReceiptProcessing && stored.State != ReceiptCompleted) || stored.FencingEpoch == 0 ||
		stored.ID != ReceiptID(stored.OrganizationID, stored.SourceID, stored.TriggerID) ||
		(stored.State == ReceiptCompleted && (!stored.LeaseUntil.IsZero() ||
			!identity.ValidID(stored.PlanID) || !validDigest(stored.PlanDigest) || !identity.ValidID(stored.RunID))) {
		return ProcessingContext{}, ErrConflict
	}
	if !stored.SameProcessingSnapshot(receipt) {
		// The Worker may finish the already-committed Plan/Run handoff between the
		// caller's receipt read and this observation-only read. Accept only that
		// monotonic transition under the same fencing epoch and immutable event
		// provenance. The evidence caller must still bind the completed Plan/Run.
		completedHandoff := receipt.State == ReceiptProcessing && stored.State == ReceiptCompleted &&
			stored.SameAcceptedSnapshot(receipt) && stored.FencingEpoch == receipt.FencingEpoch &&
			stored.LeaseUntil.IsZero() && identity.ValidID(stored.PlanID) &&
			validDigest(stored.PlanDigest) && identity.ValidID(stored.RunID)
		if !completedHandoff {
			return ProcessingContext{}, ErrConflict
		}
	}
	return i.contextForCurrentSource(ctx, stored)
}

func (i *Ingress) contextForCurrentSource(ctx context.Context, receipt Receipt) (ProcessingContext, error) {
	source, err := i.Registry.GetSourceByKeyID(ctx, receipt.KeyID)
	if err != nil {
		return ProcessingContext{}, err
	}
	digest, err := source.MappingDigest()
	if err != nil || source.State != SourceEnabled || source.OrganizationID != receipt.OrganizationID ||
		source.ID != receipt.SourceID || source.SourceType != receipt.SourceType || source.KeyID != receipt.KeyID ||
		source.Revision != receipt.SourceRevision || source.Principal != receipt.SourcePrincipal ||
		source.MutationID != receipt.SourceMutationID || source.LastAuditEventID != receipt.SourceAuditID || digest != receipt.MappingDigest {
		return ProcessingContext{}, ErrSourceDisabled
	}
	principalRegistry, ok := i.Registry.(PrincipalProvenanceRegistry)
	if !ok {
		return ProcessingContext{}, ErrUnavailable
	}
	principal, err := principalRegistry.GetPrincipalProvenance(ctx, receipt.SourcePrincipal)
	if err != nil || principal.State != identity.IdentityActive || principal.AuditEventID != receipt.SourcePrincipalAuditID {
		return ProcessingContext{}, ErrSourceDisabled
	}
	t := Trigger{SourceID: receipt.SourceID, SourceType: receipt.SourceType, OrganizationID: receipt.OrganizationID,
		TriggerID: receipt.TriggerID, EventType: receipt.EventType, EventVersion: receipt.EventVersion,
		ObservedAt: receipt.ObservedAt.UTC(), TargetReference: receipt.TargetReference, CorrelationID: receipt.CorrelationID,
		PayloadDigest: receipt.PayloadDigest, SourceRevision: receipt.SourceRevision, KeyID: receipt.KeyID,
		AuthenticatedAt: receipt.CreatedAt.UTC()}
	if t.Validate() != nil {
		return ProcessingContext{}, ErrUnavailable
	}
	mapping := append([]ActionCandidate(nil), source.Mappings[mappingKey(t.EventType, t.EventVersion)]...)
	return ProcessingContext{trigger: t, receipt: receipt, principal: receipt.SourcePrincipal, mapping: mapping,
		targetBindings: cloneTargetBindings(source.TargetBindings), mappingDigest: digest, fencingEpoch: receipt.FencingEpoch}, nil
}

// ValidateProcessingContext must be called immediately before Plan creation. It
// rechecks the live inbox fencing epoch and authoritative source revision/mapping;
// a context cannot survive lease takeover or source mutation.
func (i *Ingress) ValidateProcessingContext(ctx context.Context, c ProcessingContext) error {
	if i == nil {
		return ErrInvalid
	}
	fresh, err := i.ProcessingContext(ctx, c.receipt)
	if err != nil {
		return err
	}
	if fresh.fencingEpoch != c.fencingEpoch || fresh.mappingDigest != c.mappingDigest || fresh.trigger != c.trigger ||
		!c.MatchesMapping(fresh.mapping) || !sameTargetBindings(fresh.targetBindings, c.targetBindings) ||
		!sameProcessingReceipt(fresh.receipt, c.receipt) {
		return ErrConflict
	}
	return nil
}

func cloneTargetBindings(source map[string]TargetBinding) map[string]TargetBinding {
	if source == nil {
		return nil
	}
	clone := make(map[string]TargetBinding, len(source))
	for reference, binding := range source {
		clone[reference] = binding
	}
	return clone
}

func sameTargetBindings(a, b map[string]TargetBinding) bool {
	if len(a) != len(b) {
		return false
	}
	for reference, binding := range a {
		if b[reference] != binding {
			return false
		}
	}
	return true
}

func sameProcessingReceipt(a, b Receipt) bool { return a.SameProcessingSnapshot(b) }

// SameAcceptedSnapshot compares the immutable event/source provenance fields while
// intentionally ignoring mutable lease, state and fencing fields.
func (r Receipt) SameAcceptedSnapshot(other Receipt) bool {
	return r.ID == other.ID && r.OrganizationID == other.OrganizationID && r.SourceID == other.SourceID &&
		r.TriggerID == other.TriggerID && r.PayloadDigest == other.PayloadDigest && r.SourceType == other.SourceType &&
		r.KeyID == other.KeyID && r.SourceRevision == other.SourceRevision && r.MappingDigest == other.MappingDigest &&
		r.SourcePrincipal == other.SourcePrincipal && r.SourceMutationID == other.SourceMutationID && r.SourceAuditID == other.SourceAuditID &&
		r.SourcePrincipalAuditID == other.SourcePrincipalAuditID && r.EventType == other.EventType && r.EventVersion == other.EventVersion && r.ObservedAt.Equal(other.ObservedAt) &&
		r.TargetReference == other.TargetReference && r.CorrelationID == other.CorrelationID
}

// SameProcessingSnapshot additionally compares mutable inbox lease/state fields. It
// is used while the receipt row is locked in the Plan-creation transaction.
func (r Receipt) SameProcessingSnapshot(other Receipt) bool {
	return r.SameAcceptedSnapshot(other) && r.State == other.State && r.CreatedAt.Equal(other.CreatedAt) &&
		r.UpdatedAt.Equal(other.UpdatedAt) && r.LeaseOwner == other.LeaseOwner && r.LeaseUntil.Equal(other.LeaseUntil) &&
		r.FencingEpoch == other.FencingEpoch && r.ReasonCode == other.ReasonCode && r.PlanID == other.PlanID &&
		r.PlanDigest == other.PlanDigest && r.RunID == other.RunID
}

func (r Receipt) ValidateSnapshot() error {
	if !identity.ValidID(r.OrganizationID) || !identity.ValidID(r.SourceID) || !identity.ValidID(r.TriggerID) ||
		!validDigest(r.PayloadDigest) || !validToken(r.SourceType, 64) || !identity.ValidID(r.KeyID) || r.SourceRevision == 0 ||
		!validDigest(r.MappingDigest) || r.SourcePrincipal.Validate() != nil || r.SourcePrincipal.Kind != identity.PrincipalService ||
		r.SourcePrincipal.OrgID != r.OrganizationID || !identity.ValidID(r.SourceMutationID) || !identity.ValidID(r.SourceAuditID) ||
		!identity.ValidID(r.SourcePrincipalAuditID) ||
		!validToken(r.EventType, 96) || !validToken(r.EventVersion, 32) || r.ObservedAt.IsZero() ||
		!validReference(r.TargetReference.Reference) || !identity.ValidID(r.CorrelationID) {
		return ErrInvalid
	}
	if r.State == ReceiptProcessing && (!identity.ValidID(r.LeaseOwner) || r.LeaseUntil.IsZero() || r.FencingEpoch == 0) {
		return ErrInvalid
	}
	return nil
}

type Authenticated struct {
	Trigger Trigger
	Receipt Receipt
	Replay  bool
}

func (i *Ingress) Accept(ctx context.Context, raw []byte) (Authenticated, error) {
	if i == nil || i.Registry == nil || i.Inbox == nil || len(raw) == 0 || len(raw) > MaxEnvelopeBytes {
		return Authenticated{}, ErrInvalid
	}
	now := time.Now().UTC()
	if i.Now != nil {
		now = i.Now().UTC()
	}
	env, err := decodeEnvelope(raw)
	if err != nil {
		return Authenticated{}, ErrInvalid
	}
	if env.ProtocolVersion != ProtocolVersion || !identity.ValidID(env.KeyID) {
		return Authenticated{}, ErrInvalid
	}
	source, err := i.Registry.GetSourceByKeyID(ctx, env.KeyID)
	if errors.Is(err, ErrNotFound) {
		return Authenticated{}, ErrUnauthenticated
	}
	if errors.Is(err, ErrSourceDisabled) {
		return Authenticated{}, ErrSourceDisabled
	}
	if err != nil {
		return Authenticated{}, ErrUnavailable
	}
	if err := source.Validate(); err != nil || source.KeyID != env.KeyID ||
		source.ID != env.SourceID || source.OrganizationID != env.OrganizationID {
		return Authenticated{}, ErrUnauthenticated
	}
	if source.State != SourceEnabled {
		return Authenticated{}, ErrSourceDisabled
	}
	observed := env.ObservedAt.UTC()
	allowed := false
	for _, event := range source.AllowedEvents {
		if event.Type == env.EventType && event.Version == env.EventVersion {
			allowed = true
			break
		}
	}
	if !allowed {
		return Authenticated{}, ErrInvalid
	}
	if env.TargetReference.Reference == "" || env.CorrelationID == "" {
		return Authenticated{}, ErrInvalid
	}
	digest := canonicalDigest(env)
	if env.PayloadDigest != digest {
		return Authenticated{}, ErrInvalid
	}
	sig, err := base64.RawURLEncoding.DecodeString(env.Signature)
	if err != nil || len(sig) != ed25519.SignatureSize ||
		base64.RawURLEncoding.EncodeToString(sig) != env.Signature ||
		!ed25519.Verify(ed25519.PublicKey(source.PublicKey), signingBytes(env), sig) {
		return Authenticated{}, ErrUnauthenticated
	}
	t := Trigger{
		SourceID: source.ID, SourceType: source.SourceType, OrganizationID: source.OrganizationID,
		TriggerID: env.TriggerID, EventType: env.EventType, EventVersion: env.EventVersion,
		ObservedAt: observed, TargetReference: env.TargetReference, CorrelationID: env.CorrelationID,
		PayloadDigest: digest, SourceRevision: source.Revision, KeyID: source.KeyID, AuthenticatedAt: now,
	}
	if err := t.Validate(); err != nil {
		return Authenticated{}, err
	}
	// A signed retry of an already-reserved event returns its durable receipt even
	// after the freshness window. A different digest for the same key is always conflict.
	existing, readErr := i.Inbox.Lookup(ctx, t)
	if readErr == nil {
		existing.Replay = true
		return Authenticated{Trigger: t, Receipt: existing, Replay: true}, nil
	}
	if errors.Is(readErr, ErrConflict) {
		return Authenticated{}, ErrConflict
	}
	if errors.Is(readErr, ErrSourceDisabled) || errors.Is(readErr, ErrUnauthenticated) {
		return Authenticated{}, readErr
	}
	if !errors.Is(readErr, ErrNotFound) {
		return Authenticated{}, ErrUnavailable
	}
	if env.ObservedAt.IsZero() || now.Sub(observed) > source.MaxEventAge ||
		observed.After(now.Add(MaxFutureSkew)) {
		return Authenticated{}, ErrStale
	}
	receipt, err := i.Inbox.Accept(ctx, t)
	if err != nil {
		if errors.Is(err, ErrSourceDisabled) {
			return Authenticated{}, ErrSourceDisabled
		}
		if errors.Is(err, ErrUnauthenticated) {
			return Authenticated{}, ErrUnauthenticated
		}
		// A lost acknowledgement is resolved by reading the same tenant-scoped key.
		got, readErr := i.Inbox.Get(ctx, t.OrganizationID, t.SourceID, t.TriggerID)
		if readErr == nil && got.PayloadDigest == t.PayloadDigest {
			return Authenticated{Trigger: t, Receipt: got, Replay: true}, nil
		}
		if readErr == nil && got.PayloadDigest != t.PayloadDigest {
			return Authenticated{}, ErrConflict
		}
		return Authenticated{}, fmt.Errorf("%w: ambiguous reservation", ErrUnavailable)
	}
	return Authenticated{Trigger: t, Receipt: receipt, Replay: receipt.Replay}, nil
}

func validDigest(value string) bool {
	if len(value) != 71 || !strings.HasPrefix(value, "sha256:") {
		return false
	}
	decoded, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil && len(decoded) == 32
}

// ValidDigest reports whether value is a canonical SHA-256 digest.
func ValidDigest(value string) bool { return validDigest(value) }

func validReference(value string) bool {
	if value == "" || len(value) > 256 || strings.TrimSpace(value) != value || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if unicode.IsControl(r) {
			return false
		}
	}
	return true
}
