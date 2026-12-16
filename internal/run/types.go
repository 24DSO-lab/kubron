// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
)

// OwnerScope is the trusted ownership value resolved by the Plan domain.
type OwnerScope = plan.OwnerScope

type RunID string
type StepID string
type AttemptID string
type CommandID string
type WorkerID string
type IdempotencyKey string
type Digest string

const (
	CanonicalizationVersion uint32 = 1
	DigestAlgorithm                = "sha256"
)

type RunState string

const (
	RunDraft              RunState = "draft"
	RunPlanned            RunState = "planned"
	RunAwaitingApproval   RunState = "awaiting_approval"
	RunApproved           RunState = "approved"
	RunQueued             RunState = "queued"
	RunRunning            RunState = "running"
	RunVerifying          RunState = "verifying"
	RunSucceeded          RunState = "succeeded"
	RunPartiallySucceeded RunState = "partially_succeeded"
	RunFailed             RunState = "failed"
	RunBlocked            RunState = "blocked"
	RunCancelRequested    RunState = "cancel_requested"
	RunCancelled          RunState = "cancelled"
	RunInterrupted        RunState = "interrupted"
	RunUnknown            RunState = "unknown"
	RunExpired            RunState = "expired"
)

func (s RunState) Terminal() bool {
	switch s {
	case RunSucceeded, RunPartiallySucceeded, RunFailed, RunCancelled, RunExpired:
		return true
	default:
		return false
	}
}

type StepState string

const (
	StepPending             StepState = "pending"
	StepClaimed             StepState = "claimed"
	StepPreconditionCheck   StepState = "precondition_check"
	StepExecuting           StepState = "executing"
	StepVerificationPending StepState = "verification_pending"
	StepSucceeded           StepState = "succeeded"
	StepFailed              StepState = "failed"
	StepBlocked             StepState = "blocked"
	StepRetryWait           StepState = "retry_wait"
	StepCancelRequested     StepState = "cancel_requested"
	StepInterrupted         StepState = "interrupted"
	StepUnknown             StepState = "unknown"
	StepCompensating        StepState = "compensating"
	StepCompensated         StepState = "compensated"
	StepCompensationFailed  StepState = "compensation_failed"
)

func (s StepState) TerminalWithoutDispatch() bool { return s == StepCancelRequested }

// MaxLeaseDuration is the common upper bound for execution and renewal leases.
const MaxLeaseDuration = 5 * time.Minute

type LeasePurpose string

const (
	LeaseExecution      LeasePurpose = "execution"
	LeaseReconciliation LeasePurpose = "reconciliation"
)

type Lease struct {
	owner     WorkerID
	expiresAt time.Time
	fencing   uint64
	revision  uint64
	purpose   LeasePurpose
}

func NewLease(owner WorkerID, expiresAt time.Time, fencing, revision uint64, purpose LeasePurpose) (Lease, error) {
	if !validOpaqueID(string(owner)) || expiresAt.IsZero() || fencing == 0 || revision == 0 ||
		(purpose != LeaseExecution && purpose != LeaseReconciliation) {
		return Lease{}, ErrInvalid
	}
	return Lease{owner: owner, expiresAt: expiresAt.UTC(), fencing: fencing, revision: revision, purpose: purpose}, nil
}
func (l Lease) Owner() WorkerID       { return l.owner }
func (l Lease) ExpiresAt() time.Time  { return l.expiresAt }
func (l Lease) FencingToken() uint64  { return l.fencing }
func (l Lease) Revision() uint64      { return l.revision }
func (l Lease) Purpose() LeasePurpose { return l.purpose }
func (l Lease) Empty() bool {
	return l.owner == "" && l.expiresAt.IsZero() && l.fencing == 0 && l.revision == 0 && l.purpose == ""
}

type OutcomeSummary struct {
	succeeded  int
	failed     int
	blocked    int
	unknown    int
	hasUnknown bool
}

func NewOutcomeSummary(succeeded, failed, blocked, unknown int) (OutcomeSummary, error) {
	if succeeded < 0 || failed < 0 || blocked < 0 || unknown < 0 {
		return OutcomeSummary{}, ErrInvalid
	}
	return OutcomeSummary{succeeded: succeeded, failed: failed, blocked: blocked, unknown: unknown, hasUnknown: unknown > 0}, nil
}
func (s OutcomeSummary) Succeeded() int          { return s.succeeded }
func (s OutcomeSummary) Failed() int             { return s.failed }
func (s OutcomeSummary) Blocked() int            { return s.blocked }
func (s OutcomeSummary) Unknown() int            { return s.unknown }
func (s OutcomeSummary) Total() int              { return s.succeeded + s.failed + s.blocked + s.unknown }
func (s OutcomeSummary) HasUnknownOutcome() bool { return s.hasUnknown }
func (s OutcomeSummary) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Succeeded  int  `json:"succeeded"`
		Failed     int  `json:"failed"`
		Blocked    int  `json:"blocked"`
		Unknown    int  `json:"unknown"`
		HasUnknown bool `json:"has_unknown_outcome"`
	}{s.succeeded, s.failed, s.blocked, s.unknown, s.hasUnknown})
}

type Run struct {
	id                             RunID
	owner                          OwnerScope
	planID                         string
	planDigest                     Digest
	rolloutScope                   *autonomy.RolloutScope
	rolloutRevision                uint64
	planSchemaVersion              uint32
	initiator                      plan.ActorRef
	trigger                        plan.Provenance
	requestedBy                    plan.ActorRef
	correlationRef                 string
	idempotencyKey                 IdempotencyKey
	requestDigest                  Digest
	requestCanonicalizationVersion uint32
	requestDigestAlgorithm         string
	state                          RunState
	version                        uint64
	createdAt                      time.Time
	updatedAt                      time.Time
	startedAt                      time.Time
	finishedAt                     time.Time
	expiresAt                      time.Time
	cancelRequestedAt              time.Time
	cancelReasonCode               string
	stepIDs                        []StepID
	manifestDigest                 Digest
	outcome                        OutcomeSummary
	lastErrorCode                  string
}

func (r Run) ID() RunID                              { return r.id }
func (r Run) Owner() OwnerScope                      { return r.owner }
func (r Run) PlanID() string                         { return r.planID }
func (r Run) PlanDigest() Digest                     { return r.planDigest }
func (r Run) RolloutBinding() (autonomy.RolloutScope, uint64, bool) {
	if r.rolloutScope == nil { return autonomy.RolloutScope{}, 0, false }
	return *r.rolloutScope, r.rolloutRevision, true
}
func (r Run) WithRolloutBinding(scope autonomy.RolloutScope, revision uint64) (Run, error) {
	if scope.Validate() != nil || revision == 0 || scope.OrganizationID != r.owner.OrganizationID || !validDigest(r.planDigest) || r.rolloutScope != nil || r.rolloutRevision != 0 { return Run{}, ErrInvalid }
	r.rolloutScope = &scope
	r.rolloutRevision = revision
	return r, nil
}
func (r Run) PlanSchemaVersion() uint32              { return r.planSchemaVersion }
func (r Run) Initiator() plan.ActorRef               { return r.initiator }
func (r Run) Trigger() plan.Provenance               { return r.trigger }
func (r Run) RequestedBy() plan.ActorRef             { return r.requestedBy }
func (r Run) CorrelationRef() string                 { return r.correlationRef }
func (r Run) IdempotencyKey() IdempotencyKey         { return r.idempotencyKey }
func (r Run) RequestDigest() Digest                  { return r.requestDigest }
func (r Run) RequestCanonicalizationVersion() uint32 { return r.requestCanonicalizationVersion }
func (r Run) RequestDigestAlgorithm() string         { return r.requestDigestAlgorithm }
func (r Run) State() RunState                        { return r.state }
func (r Run) Version() uint64                        { return r.version }
func (r Run) CreatedAt() time.Time                   { return r.createdAt }
func (r Run) UpdatedAt() time.Time                   { return r.updatedAt }
func (r Run) StartedAt() time.Time                   { return r.startedAt }
func (r Run) FinishedAt() time.Time                  { return r.finishedAt }
func (r Run) ExpiresAt() time.Time                   { return r.expiresAt }
func (r Run) CancelRequestedAt() time.Time           { return r.cancelRequestedAt }
func (r Run) CancelReasonCode() string               { return r.cancelReasonCode }
func (r Run) StepIDs() []StepID                      { return append([]StepID(nil), r.stepIDs...) }
func (r Run) ManifestDigest() Digest                 { return r.manifestDigest }
func (r Run) Outcome() OutcomeSummary                { return r.outcome }
func (r Run) LastErrorCode() string                  { return r.lastErrorCode }

type Step struct {
	id                    StepID
	owner                 OwnerScope
	runID                 RunID
	ordinal               uint32
	actionID              string
	actionVersion         uint64
	inputDigest           Digest
	inputRef              string
	targetBindingRef      string
	targetBindingDigest   Digest
	clusterID             string
	rolloutBinding        *autonomy.RolloutBinding
	identityBindingRef    string
	identityBindingDigest Digest
	state                 StepState
	version               uint64
	attempt               uint32
	createdAt             time.Time
	updatedAt             time.Time
	startedAt             time.Time
	finishedAt            time.Time
	nextAttemptAt         time.Time
	lease                 Lease
	intentAuditEventID    string
	outcomeAuditEventID   string
	lastAttemptID         AttemptID
	verificationRef       string
	resultCode            string
	unknownReasonCode     string
	dispatchCommitted     bool
	lastFencingToken      uint64
	lastLeaseRevision     uint64
}

func (s Step) ID() StepID                    { return s.id }
func (s Step) Owner() OwnerScope             { return s.owner }
func (s Step) RunID() RunID                  { return s.runID }
func (s Step) Ordinal() uint32               { return s.ordinal }
func (s Step) ActionID() string              { return s.actionID }
func (s Step) ActionVersion() uint64         { return s.actionVersion }
func (s Step) InputDigest() Digest           { return s.inputDigest }
func (s Step) InputRef() string              { return s.inputRef }
func (s Step) TargetBindingRef() string      { return s.targetBindingRef }
func (s Step) TargetBindingDigest() Digest   { return s.targetBindingDigest }
func (s Step) ClusterID() string             { return s.clusterID }
func (s Step) RolloutBinding() (autonomy.RolloutBinding, bool) {
	if s.rolloutBinding == nil { return autonomy.RolloutBinding{}, false }
	return *s.rolloutBinding, true
}
func (s Step) WithRolloutBinding(binding autonomy.RolloutBinding) (Step, error) {
	if binding.Validate() != nil || s.rolloutBinding != nil || binding.StepID != string(s.id) || binding.Action.ID != s.actionID || binding.Action.Version != s.actionVersion || binding.Target.ClusterID != s.clusterID || binding.TargetBindingRef != s.targetBindingRef || binding.TargetBindingDigest != string(s.targetBindingDigest) || binding.IdentityBindingRef != s.identityBindingRef || binding.IdentityBindingDigest != string(s.identityBindingDigest) { return Step{}, ErrInvalid }
	s.rolloutBinding = &binding
	return s, nil
}
func (s Step) IdentityBindingRef() string    { return s.identityBindingRef }
func (s Step) IdentityBindingDigest() Digest { return s.identityBindingDigest }
func (s Step) State() StepState              { return s.state }
func (s Step) Version() uint64               { return s.version }
func (s Step) Attempt() uint32               { return s.attempt }
func (s Step) CreatedAt() time.Time          { return s.createdAt }
func (s Step) UpdatedAt() time.Time          { return s.updatedAt }
func (s Step) StartedAt() time.Time          { return s.startedAt }
func (s Step) FinishedAt() time.Time         { return s.finishedAt }
func (s Step) NextAttemptAt() time.Time      { return s.nextAttemptAt }
func (s Step) Lease() Lease                  { return s.lease }
func (s Step) IntentAuditEventID() string    { return s.intentAuditEventID }
func (s Step) OutcomeAuditEventID() string   { return s.outcomeAuditEventID }
func (s Step) LastAttemptID() AttemptID      { return s.lastAttemptID }
func (s Step) VerificationRef() string       { return s.verificationRef }
func (s Step) ResultCode() string            { return s.resultCode }
func (s Step) UnknownReasonCode() string     { return s.unknownReasonCode }
func (s Step) DispatchCommitted() bool       { return s.dispatchCommitted }
func (s Step) LeaseRevision() uint64         { return s.lastLeaseRevision }
func (s Step) LastFencingToken() uint64      { return s.lastFencingToken }

type Attempt struct {
	id                  AttemptID
	stepID              StepID
	number              uint32
	actionID            string
	actionVersion       uint64
	inputDigest         Digest
	workerID            WorkerID
	fencingToken        uint64
	intentAt            time.Time
	dispatchCommittedAt time.Time
	outcomeRef          string
	verificationRef     string
	resultCode          string
}

func (a Attempt) ID() AttemptID                  { return a.id }
func (a Attempt) StepID() StepID                 { return a.stepID }
func (a Attempt) Number() uint32                 { return a.number }
func (a Attempt) ActionID() string               { return a.actionID }
func (a Attempt) ActionVersion() uint64          { return a.actionVersion }
func (a Attempt) InputDigest() Digest            { return a.inputDigest }
func (a Attempt) WorkerID() WorkerID             { return a.workerID }
func (a Attempt) FencingToken() uint64           { return a.fencingToken }
func (a Attempt) IntentAt() time.Time            { return a.intentAt }
func (a Attempt) DispatchCommittedAt() time.Time { return a.dispatchCommittedAt }
func (a Attempt) OutcomeRef() string             { return a.outcomeRef }
func (a Attempt) VerificationRef() string        { return a.verificationRef }
func (a Attempt) ResultCode() string             { return a.resultCode }

// NewID creates a globally unique opaque UUIDv4. IDs are values, not tenant authorization claims.
func NewID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", ErrUnavailable
	}
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	encoded := hex.EncodeToString(b[:])
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

func validOpaqueID(v string) bool {
	if v == "" || len(v) > 128 {
		return false
	}
	for i, r := range v {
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
func validDigest(v Digest) bool {
	if len(v) != 71 || !strings.HasPrefix(string(v), "sha256:") {
		return false
	}
	_, err := hex.DecodeString(string(v)[7:])
	return err == nil
}
func validKey(v IdempotencyKey) bool {
	s := string(v)
	return len(s) >= 1 && len(s) <= 128 && utf8.ValidString(s) && strings.TrimSpace(s) != ""
}
func utc(t time.Time) time.Time { return t.UTC().Round(0) }

func (a Attempt) MarkDispatchCommitted(at time.Time) (Attempt, error) {
	at = utc(at)
	if at.IsZero() || !validOpaqueID(string(a.id)) || !validOpaqueID(string(a.stepID)) || a.number == 0 ||
		!validOpaqueID(string(a.workerID)) || a.fencingToken == 0 || a.intentAt.IsZero() ||
		at.Before(a.intentAt) || !a.dispatchCommittedAt.IsZero() {
		return Attempt{}, ErrInvalid
	}
	next := a
	next.dispatchCommittedAt = at
	return next, nil
}

// WithOutcome returns a new immutable Attempt value; the original intent record is unchanged.
func (a Attempt) WithOutcome(outcomeRef, verificationRef, resultCode string) (Attempt, error) {
	if a.dispatchCommittedAt.IsZero() || a.outcomeRef != "" || a.verificationRef != "" || a.resultCode != "" ||
		!validOpaqueID(outcomeRef) || (verificationRef != "" && !validOpaqueID(verificationRef)) ||
		!validOpaqueID(resultCode) {
		return Attempt{}, ErrInvalid
	}
	next := a
	next.outcomeRef = outcomeRef
	next.verificationRef = verificationRef
	next.resultCode = resultCode
	return next, nil
}
func (a Attempt) WithVerification(verificationRef string) (Attempt, error) {
	if a.dispatchCommittedAt.IsZero() || !validOpaqueID(a.outcomeRef) ||
		a.verificationRef != "" || !validOpaqueID(verificationRef) {
		return Attempt{}, ErrInvalid
	}
	next := a
	next.verificationRef = verificationRef
	return next, nil
}

func (a Attempt) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ID                  AttemptID `json:"id"`
		StepID              StepID    `json:"step_id"`
		Number              uint32    `json:"number"`
		ActionID            string    `json:"action_id"`
		ActionVersion       uint64    `json:"action_version"`
		InputDigest         Digest    `json:"input_digest"`
		WorkerID            WorkerID  `json:"worker_id"`
		FencingToken        uint64    `json:"fencing_token"`
		IntentAt            time.Time `json:"intent_at"`
		DispatchCommittedAt time.Time `json:"dispatch_committed_at,omitempty"`
		OutcomeRef          string    `json:"outcome_ref,omitempty"`
		VerificationRef     string    `json:"verification_ref,omitempty"`
		ResultCode          string    `json:"result_code,omitempty"`
	}{a.id, a.stepID, a.number, a.actionID, a.actionVersion, a.inputDigest, a.workerID, a.fencingToken, a.intentAt, a.dispatchCommittedAt, a.outcomeRef, a.verificationRef, a.resultCode})
}

func (l Lease) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Owner        WorkerID     `json:"owner"`
		ExpiresAt    time.Time    `json:"expires_at"`
		FencingToken uint64       `json:"fencing_token"`
		Revision     uint64       `json:"revision"`
		Purpose      LeasePurpose `json:"purpose"`
	}{l.owner, l.expiresAt, l.fencing, l.revision, l.purpose})
}
