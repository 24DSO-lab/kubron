// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package engine coordinates durable execution of immutable committed Plans.
// It deliberately contains no persistence implementation and no provider clients.
package engine

import (
	"context"
	"errors"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/plan"
)

var (
	ErrNotFound     = errors.New("run engine: record not found")
	ErrConflict     = errors.New("run engine: concurrent state change")
	ErrFenced       = errors.New("run engine: worker lease fenced")
	ErrCancelled    = errors.New("run engine: run cancellation requested")
	ErrBlocked      = errors.New("run engine: execution blocked")
	ErrUnknown      = errors.New("run engine: outcome unknown")
	ErrIntegrity    = errors.New("run engine: integrity validation failed")
	ErrUnsafeAction = errors.New("run engine: action is not phase-4 safe")
)

type RunState string

const (
	RunQueued             RunState = "queued"
	RunRunning            RunState = "running"
	RunVerifying          RunState = "verifying"
	RunBlocked            RunState = "blocked"
	RunInterrupted        RunState = "interrupted"
	RunUnknown            RunState = "unknown"
	RunCancelRequested    RunState = "cancel_requested"
	RunSucceeded          RunState = "succeeded"
	RunPartiallySucceeded RunState = "partially_succeeded"
	RunFailed             RunState = "failed"
	RunCancelled          RunState = "cancelled"
	RunExpired            RunState = "expired"
)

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
)

type Run struct {
	ID              string
	Owner           plan.OwnerScope
	PlanID          string
	PlanDigest      string
	Initiator       plan.ActorRef
	Trigger         plan.Provenance
	RequestedBy     plan.ActorRef
	CorrelationRef  string
	CreatedAt       time.Time
	State           RunState
	Version         uint64
	CancelRequested bool
	StepIDs         []string
}

type Lease struct {
	Owner        string
	ExpiresAt    time.Time
	FencingToken uint64
	Revision     uint64
}

type Step struct {
	ID                  string
	Owner               plan.OwnerScope
	RunID               string
	Ordinal             uint32
	Action              plan.ActionRef
	InputDigest         string
	TargetBindingRef    string
	TargetDigest        string
	ClusterID           string
	IdentityBindingRef  string
	IdentityDigest      string
	State               StepState
	Version             uint64
	Attempt             uint32
	Lease               Lease
	LastAttemptID       string
	IntentAuditEventID  string
	OutcomeAuditEventID string
	DispatchStarted     bool
	Provisional         *VerifiedOutcome
	UnknownReasonCode   string
}

type Attempt struct {
	ID                  string
	StepID              string
	Number              uint32
	Action              plan.ActionRef
	InputDigest         string
	WorkerID            string
	FencingToken        uint64
	IntentAt            time.Time
	DispatchStarted     bool
	OutcomeAuditEventID string
	ResultCode          string
}

type Claim struct {
	Run  Run
	Step Step
	Plan plan.Plan
}

type ActionContract struct {
	Action            plan.ActionRef
	ReadOnly          bool
	SideEffectFree    bool
	RequiresPreflight bool
	Retry             RetryClass
	Timeout           time.Duration
}

type RetryClass string

const (
	RetryNever                         RetryClass = "never"
	RetryOnlyIfNotDispatched           RetryClass = "only_if_not_dispatched"
	RetryIdempotentAfterReconciliation RetryClass = "idempotent_after_reconciliation"
)

type ActionCall struct {
	Owner           plan.OwnerScope
	RunID           string
	StepID          string
	AttemptID       string
	Ordinal         uint32
	Action          plan.ActionRef
	CanonicalInputs []byte
	InputDigest     string
	Target          plan.TargetBinding
	Identity        plan.IdentityBinding
	DecisionRef     string
	FencingToken    uint64
	Preflight       *DeploymentScalePreflight
}

type Observation struct {
	ObservedAt     time.Time
	TargetRevision string
	SnapshotDigest string
	SafeCode       string
}
type InvocationResult struct {
	Completed                 bool
	DefinitivelyNotDispatched bool
	SafeCode                  string
	ProviderRevision          string
}
type Verification struct {
	Verified       bool
	Definitive     bool
	ObservedAt     time.Time
	TargetRevision string
	SafeCode       string
}
type VerifiedOutcome struct {
	Result           audit.CriticalResult
	ReasonCode       string
	ResourceRevision uint64
	VerifiedAt       time.Time
	EvidenceRef      string
}

type SecurityRequest struct {
	Run            Run
	Step           Step
	Plan           plan.Plan
	Action         ActionContract
	BeforeDispatch bool
}
type SecurityDecision struct {
	Allowed     bool
	DecisionRef string
	CheckedAt   time.Time
	ExpiresAt   time.Time
}

// PlanReader returns only committed immutable Plans. It is not a storage implementation.
type PlanReader interface {
	GetCommittedPlan(context.Context, plan.OwnerScope, string) (plan.Plan, error)
}

// Repository exposes semantic, fenced durable operations only. Implementations own atomicity,
// idempotency, lease arbitration, versions, and authoritative time.
type Repository interface {
	GetRun(context.Context, plan.OwnerScope, string) (Run, error)
	GetStep(context.Context, plan.OwnerScope, string, string) (Step, error)
	ClaimNextStep(context.Context, ClaimRequest) (Claim, error)
	RenewLease(context.Context, LeaseRenewalRequest) (Lease, error)
	BeginStepIntent(context.Context, IntentRequest) (Step, Attempt, error)
	MarkDispatchBoundary(context.Context, DispatchRequest) (Step, error)
	ValidateFence(context.Context, plan.OwnerScope, string, string, string, uint64, uint64) error
	RecordProvisionalOutcome(context.Context, ProvisionalRequest) (Step, error)
	FinalizeStepOutcome(context.Context, FinalizeRequest) (Step, error)
	BlockUndispatchedStep(context.Context, BlockRequest) (Step, error)
	MarkStepUnknown(context.Context, UnknownRequest) (Step, error)
	RequestCancel(context.Context, CancelRequest) (Run, error)
	ClaimReconciliation(context.Context, ReconcileClaimRequest) (Claim, error)
	FinalizeRecoveredOutcome(context.Context, FinalizeRequest) (Step, error)
	MarkRecoveredUnknown(context.Context, UnknownRequest) (Step, error)
}

type ClaimRequest struct {
	Owner      plan.OwnerScope
	RunID      string
	WorkerID   string
	LeaseUntil time.Time
}
type LeaseRenewalRequest struct {
	Owner         plan.OwnerScope
	RunID         string
	StepID        string
	WorkerID      string
	CommandID     string
	FencingToken  uint64
	LeaseRevision uint64
	LeaseDuration time.Duration
}
type IntentRequest struct {
	Owner           plan.OwnerScope
	RunID           string
	StepID          string
	ExpectedVersion uint64
	WorkerID        string
	FencingToken    uint64
	LeaseRevision   uint64
	AttemptID       string
	AuditEventID    string
	At              time.Time
}
type DispatchRequest struct {
	Owner           plan.OwnerScope
	RunID           string
	StepID          string
	ExpectedVersion uint64
	WorkerID        string
	FencingToken    uint64
	LeaseRevision   uint64
	AttemptID       string
	At              time.Time
}
type ProvisionalRequest struct {
	Owner           plan.OwnerScope
	RunID           string
	StepID          string
	ExpectedVersion uint64
	WorkerID        string
	FencingToken    uint64
	LeaseRevision   uint64
	AttemptID       string
	AuditEventID    string
	Outcome         VerifiedOutcome
}
type FinalizeRequest struct {
	Owner           plan.OwnerScope
	RunID           string
	StepID          string
	ExpectedVersion uint64
	WorkerID        string
	FencingToken    uint64
	LeaseRevision   uint64
	AttemptID       string
	AuditEventID    string
	// Outcome is set only when recovery finalizes an unknown/interrupted Step that has no durable
	// provisional result: such a Step cannot enter verification_pending, so the freshly verified
	// (or Critical-Audit-confirmed) result travels with the atomic reconciliation command.
	Outcome *VerifiedOutcome
}
type BlockRequest struct {
	Owner           plan.OwnerScope
	RunID           string
	StepID          string
	ExpectedVersion uint64
	WorkerID        string
	FencingToken    uint64
	LeaseRevision   uint64
	ReasonCode      string
}
type UnknownRequest struct {
	Owner           plan.OwnerScope
	RunID           string
	StepID          string
	ExpectedVersion uint64
	WorkerID        string
	FencingToken    uint64
	LeaseRevision   uint64
	ReasonCode      string
}
type CancelRequest struct {
	Owner           plan.OwnerScope
	RunID           string
	ExpectedVersion uint64
	Actor           plan.ActorRef
	CommandID       string
	ReasonCode      string
}
type ReconcileClaimRequest struct {
	Owner      plan.OwnerScope
	RunID      string
	StepID     string
	WorkerID   string
	LeaseUntil time.Time
}

// SecurityGate resolves trusted current authorization, identity, credential, delegation,
// approval, policy, tenant and target facts. It returns references, never credentials.
type SecurityGate interface {
	Revalidate(context.Context, SecurityRequest) (SecurityDecision, error)
}

// Runner is a typed Action boundary. It has no repository or Run/Step mutation capability.
type Runner interface {
	ObservePreconditions(context.Context, ActionCall) (Observation, error)
	Invoke(context.Context, ActionCall) (InvocationResult, error)
	Verify(context.Context, ActionCall, Observation, InvocationResult) (Verification, error)
	Reconcile(context.Context, ActionCall) (Verification, error)
}
type ActionCatalog interface {
	Resolve(context.Context, plan.ActionRef) (ActionContract, error)
}
type Clock func() time.Time

// DispatchTrust is the set of trusted, server-resolved inputs of the atomic dispatch boundary.
// It is produced by server composition from the committed Plan and the Run/Step record; it is never
// derived from a trigger payload or any client input.
type DispatchTrust struct {
	Facts            autonomy.DispatchFacts
	ExpectedControls *autonomy.ControlsProof
	BudgetKeys       []guardrails.ReservationKey
	Autonomous       bool
}

// DispatchTrustResolver resolves DispatchTrust for the exact Step and Attempt about to dispatch.
// Any error denies the dispatch before the boundary.
type DispatchTrustResolver interface {
	ResolveDispatchTrust(context.Context, Claim, Step, Attempt) (DispatchTrust, error)
}

// AtomicBoundaryKind tells a boundary committed by this very call from an acknowledgement.
type AtomicBoundaryKind uint8

const (
	AtomicBoundaryFresh AtomicBoundaryKind = iota + 1
	AtomicBoundaryReplay
)

// AtomicDispatchRequest carries stable identifiers and trusted inputs; no Step snapshot is
// authoritative (ExpectedVersion is only a CAS precondition).
type AtomicDispatchRequest struct {
	Owner              plan.OwnerScope
	RunID              string
	StepID             string
	AttemptID          string
	WorkerID           string
	FencingToken       uint64
	LeaseRevision      uint64
	ExpectedVersion    uint64
	CommandID          string
	PlanID             string
	PlanDigest         string
	IntentAuditEventID string
	Trust              DispatchTrust
}

type AtomicDispatchResult struct {
	Kind AtomicBoundaryKind
	Step Step
}

// AtomicDispatcher is the single PostgreSQL boundary. Only Kind == AtomicBoundaryFresh returned
// by the current call authorizes Runner.Invoke. ErrBlocked means nothing was committed;
// ErrUnknown means the commit could not be established and must never be retried blindly.
type AtomicDispatcher interface {
	CommitDispatch(context.Context, AtomicDispatchRequest) (AtomicDispatchResult, error)
}

type Dependencies struct {
	Repository Repository
	// Atomic and Trust are set together. When set, the Engine crosses the dispatch boundary only
	// through Atomic; an Autonomous Plan without them is blocked before the boundary.
	Atomic AtomicDispatcher
	Trust  DispatchTrustResolver
	// Budget is the optional Attempt-bound Budget lifecycle (existing Lane B API). An Autonomous
	// Plan without it is blocked before the dispatch boundary.
	Budget            BudgetLifecycle
	Plans             PlanReader
	Security          SecurityGate
	Catalog           ActionCatalog
	Runner            Runner
	Preflight         ActionPreflight
	Audit             audit.CriticalRecorder
	Clock             Clock
	HeartbeatInterval time.Duration
}
type Request struct {
	Owner         plan.OwnerScope
	RunID         string
	WorkerID      string
	LeaseDuration time.Duration
}
type Result struct {
	Run        Run
	Step       Step
	Dispatched bool
	Unknown    bool
}
type CancelCommand struct {
	Owner           plan.OwnerScope
	RunID           string
	ExpectedVersion uint64
	Actor           plan.ActorRef
	CommandID       string
	ReasonCode      string
}
