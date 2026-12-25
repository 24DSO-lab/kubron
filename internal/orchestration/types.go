// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package orchestration defines the durable parent/child contract for cross-cluster runs.
// A Parent is deliberately separate from run.Run: it has no Plan, Steps, or execution identity.
package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/target"
)

var (
	ErrInvalid              = errors.New("invalid orchestration contract")
	ErrConflict             = errors.New("orchestration idempotency conflict")
	ErrFenced               = errors.New("coordinator lease fenced")
	ErrChildPlanNotPrepared = errors.New("child plan has not been prepared")
)

type ParentID string
type SlotID string
type IdempotencyKey string
type Digest string
type State string

const (
	Pending            State = "pending"
	Ready              State = "ready"
	Running            State = "running"
	Succeeded          State = "succeeded"
	PartiallySucceeded State = "partially_succeeded"
	Failed             State = "failed"
	Blocked            State = "blocked"
	Unknown            State = "unknown"
	CancelRequested    State = "cancel_requested"
	Cancelled          State = "cancelled"
)

type FailurePolicy string

const (
	StopScheduling      FailurePolicy = "stop_scheduling"
	ContinueIndependent FailurePolicy = "continue_independent"
)

// Manifest is immutable after Create. Slot IDs and dependencies form the durable orchestration plan.
// A child’s Owner is independently authorized and never inferred from Parent.Owner.
type Manifest struct {
	Version              uint32             `json:"version"`
	Slots                []Slot             `json:"slots"`
	MaxConcurrency       uint32             `json:"max_concurrency"`
	MaxConcurrentPerTeam uint32             `json:"max_concurrent_per_team"`
	FailurePolicy        FailurePolicy      `json:"failure_policy"`
	BlastRadius          *BlastRadiusLimits `json:"blast_radius,omitempty"`
}

// BlastRadiusLimits bounds the complete planned impact, including completed slots.
// Each child currently covers exactly one target in one cluster.
type BlastRadiusLimits struct {
	MaxClusters       uint32 `json:"max_clusters"`
	MaxTeams          uint32 `json:"max_teams"`
	MaxTargets        uint32 `json:"max_targets"`
	MaxTargetsPerTeam uint32 `json:"max_targets_per_team"`
}

type Slot struct {
	ID        SlotID                 `json:"id"`
	Owner     run.OwnerScope         `json:"owner"`
	ClusterID string                 `json:"cluster_id"`
	Wave      uint32                 `json:"wave"`
	DependsOn []SlotID               `json:"depends_on,omitempty"`
	Gate      string                 `json:"gate,omitempty"`
	Target    *target.TargetIdentity `json:"target,omitempty"`
}

func (m Manifest) Validate(parentOwner run.OwnerScope) error {
	if parentOwner.Validate() != nil || (m.Version != 1 && m.Version != 2) || len(m.Slots) == 0 || m.MaxConcurrency == 0 || m.MaxConcurrentPerTeam == 0 || m.MaxConcurrentPerTeam > m.MaxConcurrency || (m.FailurePolicy != StopScheduling && m.FailurePolicy != ContinueIndependent) {
		return ErrInvalid
	}
	if (m.Version == 1 && m.BlastRadius != nil) || (m.Version == 2 && (m.BlastRadius == nil ||
		m.BlastRadius.MaxClusters == 0 || m.BlastRadius.MaxTeams == 0 ||
		m.BlastRadius.MaxTargets == 0 || m.BlastRadius.MaxTargetsPerTeam == 0)) {
		return ErrInvalid
	}
	byID := make(map[SlotID]Slot, len(m.Slots))
	clusters := map[string]bool{}
	teams := map[run.OwnerScope]uint32{}
	for _, s := range m.Slots {
		if !opaque(string(s.ID)) || s.Owner.Validate() != nil || s.Owner.OrganizationID != parentOwner.OrganizationID || !opaque(s.ClusterID) || s.Wave == 0 || clusters[s.ClusterID] {
			return ErrInvalid
		}
		clusters[s.ClusterID] = true
		if m.Version == 1 && s.Target != nil {
			return ErrInvalid
		}
		if m.Version == 2 {
			if s.Target == nil || s.Target.Validate() != nil ||
				s.Target.Resource == "" || s.Target.ClusterID != s.ClusterID {
				return ErrInvalid
			}
			if s.Owner.Kind == "team" {
				teams[s.Owner]++
			}
			if uint64(len(clusters)) > uint64(m.BlastRadius.MaxClusters) ||
				uint64(len(teams)) > uint64(m.BlastRadius.MaxTeams) ||
				uint64(len(byID))+1 > uint64(m.BlastRadius.MaxTargets) ||
				teams[s.Owner] > m.BlastRadius.MaxTargetsPerTeam {
				return ErrInvalid
			}
		}
		if s.Gate != "" && !opaque(s.Gate) {
			return ErrInvalid
		}
		if _, ok := byID[s.ID]; ok {
			return ErrInvalid
		}
		byID[s.ID] = s
	}
	for _, s := range m.Slots {
		seen := map[SlotID]bool{}
		for _, dep := range s.DependsOn {
			d, ok := byID[dep]
			if !ok || dep == s.ID || seen[dep] || d.Wave >= s.Wave {
				return ErrInvalid
			}
			seen[dep] = true
		}
	}
	return nil
}

func (m Manifest) Digest() (Digest, error) {
	copyM := m
	copyM.Slots = append([]Slot(nil), m.Slots...)
	sort.Slice(copyM.Slots, func(i, j int) bool { return copyM.Slots[i].ID < copyM.Slots[j].ID })
	for i := range copyM.Slots {
		copyM.Slots[i].DependsOn = append([]SlotID(nil), copyM.Slots[i].DependsOn...)
		sort.Slice(copyM.Slots[i].DependsOn, func(a, b int) bool { return copyM.Slots[i].DependsOn[a] < copyM.Slots[i].DependsOn[b] })
	}
	b, err := json.Marshal(copyM)
	if err != nil {
		return "", err
	}
	h := sha256.Sum256(b)
	return Digest(hex.EncodeToString(h[:])), nil
}

type ChildLink struct {
	SlotID    SlotID    `json:"slot_id"`
	RunID     run.RunID `json:"run_id"`
	State     State     `json:"state"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ChildIntent records the decision to launch a slot before invoking the Run service.
// It survives a lost response and keeps the same idempotency key across coordinator takeovers.
type ChildIntent struct {
	SlotID     SlotID         `json:"slot_id"`
	Key        IdempotencyKey `json:"key"`
	ReservedAt time.Time      `json:"reserved_at"`
}

// AggregateState preserves unknown outcomes and partial completion. It never interprets
// cancellation as proof that an already dispatched child stopped executing.
func AggregateState(links []ChildLink, slotCount int, cancelRequested bool) (State, error) {
	if slotCount < 1 || len(links) > slotCount {
		return "", ErrInvalid
	}
	if cancelRequested {
		for _, l := range links {
			if l.State == Running || l.State == Unknown || l.State == CancelRequested {
				return CancelRequested, nil
			}
		}
		if len(links) == slotCount {
			return Cancelled, nil
		}
		return CancelRequested, nil
	}
	if len(links) == 0 {
		return Pending, nil
	}
	var succeeded, partial, failed, blocked, cancelled, unknown, active int
	for _, l := range links {
		switch l.State {
		case Succeeded:
			succeeded++
		case PartiallySucceeded:
			partial++
		case Failed:
			failed++
		case Blocked:
			blocked++
		case Unknown:
			unknown++
		case Pending, Ready, Running, CancelRequested:
			active++
		case Cancelled:
			cancelled++
		default:
			return "", ErrInvalid
		}
	}
	if unknown > 0 {
		return Unknown, nil
	}
	if active > 0 || len(links) < slotCount {
		return Running, nil
	}
	if partial > 0 || (failed+blocked+cancelled > 0 && succeeded > 0) {
		return PartiallySucceeded, nil
	}
	if cancelled == slotCount {
		return Cancelled, nil
	}
	if blocked == slotCount {
		return Blocked, nil
	}
	if failed+blocked+cancelled > 0 {
		return Failed, nil
	}
	return Succeeded, nil
}

// RecomputeAggregateState updates only the parent summary from durable child links.
func RecomputeAggregateState(p *ParentSnapshot) error {
	if p == nil {
		return ErrInvalid
	}
	links := append([]ChildLink(nil), p.Links...)
	states := make(map[SlotID]State, len(links))
	stop := false
	for _, l := range links {
		states[l.SlotID] = l.State
		if l.State == Failed || l.State == Blocked || l.State == PartiallySucceeded || l.State == Cancelled {
			stop = true
		}
	}
	slots := append([]Slot(nil), p.Manifest.Slots...)
	sort.Slice(slots, func(i, j int) bool { return slots[i].Wave < slots[j].Wave })
	for _, slot := range slots {
		if _, exists := states[slot.ID]; exists {
			continue
		}
		blocked := stop && p.Manifest.FailurePolicy == StopScheduling
		for _, dep := range slot.DependsOn {
			s := states[dep]
			if s == Failed || s == Blocked || s == PartiallySucceeded || s == Cancelled {
				blocked = true
			}
		}
		if blocked {
			states[slot.ID] = Blocked
			links = append(links, ChildLink{SlotID: slot.ID, State: Blocked})
		}
	}
	state, err := AggregateState(links, len(p.Manifest.Slots), p.State == CancelRequested)
	if err != nil {
		return err
	}
	// A blocked child can still resume. Keep it observable until the Run is resolved.
	for _, l := range p.Links {
		if l.State == Blocked && state != Unknown && p.State != CancelRequested {
			state = Blocked
			break
		}
	}
	p.State = state
	return nil
}

// ParentSnapshot is persisted independently from executable Run snapshots.
type ParentSnapshot struct {
	ID             ParentID       `json:"id"`
	Owner          run.OwnerScope `json:"owner"`
	Manifest       Manifest       `json:"manifest"`
	ManifestDigest Digest         `json:"manifest_digest"`
	IdempotencyKey IdempotencyKey `json:"idempotency_key"`
	RequestDigest  Digest         `json:"request_digest"`
	State          State          `json:"state"`
	Version        uint64         `json:"version"`
	Links          []ChildLink    `json:"child_links"`
	Intents        []ChildIntent  `json:"child_intents,omitempty"`
	Lease          Lease          `json:"coordinator_lease"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
}

type Lease struct {
	Owner     string    `json:"owner"`
	ExpiresAt time.Time `json:"expires_at"`
	Fencing   uint64    `json:"fencing"`
	Revision  uint64    `json:"revision"`
}

// ClaimLease advances the fencing epoch on acquisition and the revision on renewal.
func ClaimLease(current Lease, worker string, now time.Time, ttl time.Duration) (Lease, error) {
	if !opaque(worker) || now.IsZero() || ttl <= 0 || ttl > run.MaxLeaseDuration {
		return Lease{}, ErrInvalid
	}
	if current.Owner != "" && now.Before(current.ExpiresAt) && current.Owner != worker {
		return Lease{}, ErrFenced
	}
	if current.Owner == "" || !now.Before(current.ExpiresAt) {
		if current.Fencing == ^uint64(0) {
			return Lease{}, ErrFenced
		}
		current.Fencing++
	}
	if current.Revision == ^uint64(0) {
		return Lease{}, ErrFenced
	}
	current.Owner = worker
	current.ExpiresAt = now.Add(ttl).UTC()
	current.Revision++
	return current, nil
}

func LeaseValid(current, supplied Lease, now time.Time) bool {
	return supplied.Owner != "" && current == supplied && !now.IsZero() && now.Before(current.ExpiresAt)
}

// NewParent constructs an initial aggregate and binds the idempotency digest to its manifest.
func NewParent(id ParentID, owner run.OwnerScope, key IdempotencyKey, manifest Manifest, now time.Time) (ParentSnapshot, error) {
	if manifest.Validate(owner) != nil {
		return ParentSnapshot{}, ErrInvalid
	}
	md, err := manifest.Digest()
	if err != nil {
		return ParentSnapshot{}, err
	}
	rd, err := parentRequestDigest(owner, md)
	if err != nil {
		return ParentSnapshot{}, err
	}
	p := ParentSnapshot{ID: id, Owner: owner, Manifest: manifest, ManifestDigest: md, IdempotencyKey: key, RequestDigest: rd, State: Pending, Version: 1, CreatedAt: now.UTC(), UpdatedAt: now.UTC()}
	// Copy nested slices so subsequent caller changes cannot mutate the aggregate.
	raw, err := json.Marshal(p)
	if err != nil {
		return ParentSnapshot{}, ErrInvalid
	}
	var copyP ParentSnapshot
	if json.Unmarshal(raw, &copyP) != nil || copyP.Validate() != nil {
		return ParentSnapshot{}, ErrInvalid
	}
	return copyP, nil
}

func parentRequestDigest(owner run.OwnerScope, manifest Digest) (Digest, error) {
	b, err := json.Marshal([]any{"kubron.parent.create.v1", owner, manifest})
	if err != nil {
		return "", ErrInvalid
	}
	h := sha256.Sum256(b)
	return Digest(hex.EncodeToString(h[:])), nil
}

func (p ParentSnapshot) Validate() error {
	if !opaque(string(p.ID)) || p.Owner.Validate() != nil || p.Manifest.Validate(p.Owner) != nil || p.Version == 0 || !validState(p.State) || p.CreatedAt.IsZero() || p.UpdatedAt.Before(p.CreatedAt) || !digest(string(p.RequestDigest)) || !digest(string(p.ManifestDigest)) || !opaque(string(p.IdempotencyKey)) {
		return ErrInvalid
	}
	d, err := p.Manifest.Digest()
	if err != nil || d != p.ManifestDigest {
		return ErrInvalid
	}
	rd, err := parentRequestDigest(p.Owner, d)
	if err != nil || rd != p.RequestDigest {
		return ErrInvalid
	}
	validSlots := map[SlotID]bool{}
	for _, s := range p.Manifest.Slots {
		validSlots[s.ID] = true
	}
	seen := map[SlotID]bool{}
	for _, intent := range p.Intents {
		key, err := ChildIdempotencyKey(p.Owner, p.ID, p.ManifestDigest, intent.SlotID)
		if !validSlots[intent.SlotID] || seen[intent.SlotID] || err != nil || key != intent.Key || intent.ReservedAt.IsZero() {
			return ErrInvalid
		}
		seen[intent.SlotID] = true
	}
	reserved := seen
	seen = map[SlotID]bool{}
	runs := map[run.RunID]bool{}
	for _, l := range p.Links {
		if !validSlots[l.SlotID] || !reserved[l.SlotID] || seen[l.SlotID] || l.RunID == "" || runs[l.RunID] || !validState(l.State) {
			return ErrInvalid
		}
		seen[l.SlotID] = true
		runs[l.RunID] = true
	}
	if p.Lease.Owner == "" {
		if !p.Lease.ExpiresAt.IsZero() || p.Lease.Fencing != 0 || p.Lease.Revision != 0 {
			return ErrInvalid
		}
	} else if !opaque(p.Lease.Owner) || p.Lease.ExpiresAt.IsZero() || p.Lease.Fencing == 0 || p.Lease.Revision == 0 {
		return ErrInvalid
	}
	return nil
}

func validState(s State) bool {
	switch s {
	case Pending, Ready, Running, Succeeded, PartiallySucceeded, Failed, Blocked, Unknown, CancelRequested, Cancelled:
		return true
	}
	return false
}

type CreateCommand struct{ Parent ParentSnapshot }

func (c CreateCommand) Validate() error {
	p := c.Parent
	if p.Validate() != nil || p.Version != 1 || p.State != Pending || len(p.Links) != 0 || len(p.Intents) != 0 || p.Lease != (Lease{}) || !p.CreatedAt.Equal(p.UpdatedAt) {
		return ErrInvalid
	}
	return nil
}

// ChildRunRequest is the handoff from the coordinator to the ordinary Plan/Run creation path.
// It contains no credentials or identity choice; the child service must resolve those itself.
type ChildRunRequest struct {
	ParentID       ParentID
	ParentOwner    run.OwnerScope
	ManifestDigest Digest
	Slot           Slot
	IdempotencyKey IdempotencyKey
	Lease          Lease
}

// ChildIdempotencyKey derives a stable per-parent/per-slot key for the normal Run service.
func ChildIdempotencyKey(owner run.OwnerScope, parent ParentID, manifest Digest, slot SlotID) (IdempotencyKey, error) {
	if owner.Validate() != nil || !opaque(string(parent)) || !digest(string(manifest)) || !opaque(string(slot)) {
		return "", ErrInvalid
	}
	b, err := json.Marshal([]any{owner, string(parent), string(manifest), string(slot)})
	if err != nil {
		return "", ErrInvalid
	}
	h := sha256.Sum256(b)
	return IdempotencyKey("parent-child-" + hex.EncodeToString(h[:])), nil
}

// ChildRunCreator is implemented by the application composition using the regular child Run service.
type ChildRunCreator interface {
	// CreateChildRun must use the supplied key with the regular Run service and independently
	// authorize the slot owner, Plan, approval and execution identity. Repeated calls must replay.
	CreateChildRun(context.Context, ChildRunRequest) (run.RunID, error)
	FindChildRun(context.Context, ChildRunRequest) (run.RunID, bool, error)
}

// Repository methods define the required durable transaction/locking boundary shared by File and PostgreSQL implementations.
// Create atomically stores Parent, full immutable manifest, and tenant-scoped idempotency evidence.
// Claim atomically acquires or takes over an expired lease and increments fencing on takeover.
// BindChild atomically rejects stale fencing and makes each manifest slot point to at most one Run.
// Implementations must scope all reads and writes by the exact trusted OwnerScope supplied by the caller.
type Repository interface {
	Create(context.Context, CreateCommand) (ParentSnapshot, bool, error)
	Get(context.Context, run.OwnerScope, ParentID) (ParentSnapshot, error)
	Claim(context.Context, run.OwnerScope, ParentID, string, time.Time, time.Duration) (Lease, error)
	ReserveChild(context.Context, run.OwnerScope, ParentID, SlotID, Lease, time.Time) (ParentSnapshot, error)
	BindChild(context.Context, run.OwnerScope, ParentID, SlotID, Lease, run.RunID, State, time.Time) (ParentSnapshot, error)
	UpdateChild(context.Context, run.OwnerScope, ParentID, SlotID, Lease, run.RunID, State, time.Time) (ParentSnapshot, error)
}

// ReserveIntent applies the shared fenced reservation rules inside a repository transaction.
func ReserveIntent(p *ParentSnapshot, slot SlotID, lease Lease, now time.Time) (bool, error) {
	if p == nil || !LeaseValid(p.Lease, lease, now) {
		return false, ErrFenced
	}
	if p.State == CancelRequested || p.State == Cancelled || p.State == Succeeded || p.State == Failed || p.State == PartiallySucceeded {
		return false, ErrFenced
	}
	// Legacy manifests remain readable for recovery, but cannot authorize new launches
	// without an immutable target scope and explicit impact limits.
	if p.Manifest.Version != 2 || p.Manifest.Validate(p.Owner) != nil {
		return false, ErrFenced
	}
	if !opaque(string(slot)) {
		return false, ErrInvalid
	}
	var target Slot
	for _, s := range p.Manifest.Slots {
		if s.ID == slot {
			target = s
			break
		}
	}
	if target.ID == "" {
		return false, ErrInvalid
	}
	for _, i := range p.Intents {
		if i.SlotID == slot {
			return false, nil
		}
	}
	if !eligible(*p, target) {
		return false, ErrFenced
	}
	key, err := ChildIdempotencyKey(p.Owner, p.ID, p.ManifestDigest, slot)
	if err != nil {
		return false, err
	}
	p.Intents = append(p.Intents, ChildIntent{SlotID: slot, Key: key, ReservedAt: now.UTC()})
	p.Version++
	p.UpdatedAt = now.UTC()
	return true, nil
}

func opaque(s string) bool {
	return s != "" && len(s) <= 160 && strings.TrimSpace(s) == s && !strings.ContainsAny(s, "\x00\r\n")
}
func digest(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
