// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package trigger defines the server-owned trust boundary for Autonomous trigger
// events. It deliberately has no Kubernetes, Run Engine, or credential dependency.
package trigger

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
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

type ActionCandidate struct {
	CatalogID string `json:"catalogId"`
	Version   uint64 `json:"version"`
}

type Source struct {
	ID             string                `json:"id"`
	OrganizationID string                `json:"organizationId"`
	SourceType     string                `json:"sourceType"`
	Principal      identity.PrincipalRef `json:"principal"`
	KeyID          string                `json:"keyId"`
	PublicKey      []byte                `json:"publicKey"`
	AllowedEvents  []EventVersion        `json:"allowedEvents"`
	// Mappings are server-owned. No event field can add or alter candidates.
	Mappings           map[string][]ActionCandidate `json:"mappings"`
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
				ids[c.CatalogID] = true
			}
		}
	}
	for key := range s.Mappings {
		if !seenMappingKey(key, seen) {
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

type TargetReference struct {
	// Reference is an opaque source-side lookup hint, never a Kubernetes selector.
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
	ID             string
	OrganizationID string
	SourceID       string
	TriggerID      string
	PayloadDigest  string
	State          ReceiptState
	CreatedAt      time.Time
	UpdatedAt      time.Time
	LeaseOwner     string
	LeaseUntil     time.Time
	FencingEpoch   uint64
	ReasonCode     string
	PlanID         string
	PlanDigest     string
	RunID          string
	Replay         bool `json:"-"`
}

type Registry interface {
	GetSourceByKeyID(context.Context, string) (Source, error)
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
