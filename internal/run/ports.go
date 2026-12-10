// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

// PlanReader exposes only committed immutable Plan reads and append-only approval history.
type PlanReader interface {
	GetPlan(ctx context.Context, owner OwnerScope, planID string) (plan.Plan, error)
	ListApprovals(ctx context.Context, owner OwnerScope, planID string) ([]plan.ApprovalEvent, error)
}

// RunAuthorizer verifies that the authenticated requester may launch this tenant-owned Plan.
// Owner is already resolved by the application boundary and is never trusted from an RPC payload.
type RunAuthorizer interface {
	AuthorizeCreateRun(ctx context.Context, requester plan.ActorRef, owner OwnerScope, planID string) error
}

// ActionCatalogValidator verifies that an exact Operation/Action pair belongs to the immutable
// catalog snapshot committed into a Plan. It deliberately does not decide whether execution is
// allowlisted; that is a separate worker/SecurityGate decision.
type ActionCatalogValidator interface {
	ValidateAction(ctx context.Context, catalogVersion string, operation plan.OperationRef, action plan.ActionRef) error
}

type RunFilter struct {
	States        []RunState
	PlanID        string
	CreatedAfter  time.Time
	CreatedBefore time.Time
}
type PageCursor struct {
	CreatedAt time.Time
	ID        string
}

// WorkRef identifies a non-terminal Run that may need worker attention. It exposes no Run
// content: the worker re-reads everything through the tenant-scoped repositories.
type WorkRef struct {
	Owner OwnerScope
	RunID RunID
}

// WorkCursor orders work discovery by (UpdatedAt, RunID) so a sweep can page through all
// candidates without starving older ones.
type WorkCursor struct {
	UpdatedAt time.Time
	RunID     RunID
}

// WorkSource is the cross-tenant discovery port used only by the background worker runtime.
// It returns Runs in queued, running, cancel_requested, interrupted or unknown state; blocked
// Runs need an operator and terminal Runs need nothing. Implementations must not widen what a
// tenant-scoped caller can read: the result carries identifiers only.
type WorkSource interface {
	ListWork(ctx context.Context, after WorkCursor, limit int) ([]WorkRef, WorkCursor, error)
}

type RunReader interface {
	GetRun(ctx context.Context, owner OwnerScope, runID RunID) (Run, error)
	ListRuns(ctx context.Context, owner OwnerScope, filter RunFilter, cursor PageCursor, limit int) ([]Run, PageCursor, error)
}
type StepReader interface {
	GetStep(ctx context.Context, owner OwnerScope, stepID StepID) (Step, error)
	ListSteps(ctx context.Context, owner OwnerScope, runID RunID, cursor PageCursor, limit int) ([]Step, PageCursor, error)
}

// RunRepository owns atomic persistence boundaries. CreateRun must insert the Run, the complete
// ordered Step manifest, and the tenant-scoped idempotency record in one transaction. Reusing
// (Owner, IdempotencyKey) with the same RequestDigest returns the original receipt; a different
// digest returns ErrIdempotencyConflict. All command methods replay the original receipt for the
// same CommandID/digest and reject a reused ID with different content.
type RunRepository interface {
	RunReader
	ResolveCreateRunIdempotency(ctx context.Context, owner OwnerScope, key IdempotencyKey, digest Digest) (CreateRunReceipt, error)
	CreateRun(ctx context.Context, request CreateRunRequest) (CreateRunReceipt, error)
	TransitionRun(ctx context.Context, command TransitionRunCommand) (TransitionRunReceipt, error)
	// UpdateOutcomeSummary must verify the complete StepOutcomes projection against the Run
	// manifest and tenant-scoped Step versions/states in the same transaction before persisting.
	UpdateOutcomeSummary(ctx context.Context, command UpdateOutcomeSummaryCommand) (TransitionRunReceipt, error)
	RequestCancel(ctx context.Context, command CancelRunCommand) (CancelRunReceipt, error)
}

// StepRepository methods must atomically enforce OwnerScope, ExpectedVersion, command
// idempotency, lease owner, fencing token, and LeaseRevision. ClaimStep creates the attempt
// reservation and a monotonically increasing fencing epoch in the same commit.
type StepRepository interface {
	StepReader
	GetAttempt(ctx context.Context, owner OwnerScope, stepID StepID, attemptID AttemptID) (Attempt, error)
	ClaimStep(ctx context.Context, command ClaimStepCommand) (ClaimStepReceipt, error)
	RecordStepIntent(ctx context.Context, command RecordStepIntentCommand) (TransitionStepReceipt, error)
	RenewLease(ctx context.Context, command RenewLeaseCommand) (RenewLeaseReceipt, error)
	TransitionStep(ctx context.Context, command TransitionStepCommand) (TransitionStepReceipt, error)
}

// RecoveryRepository is the only persistence boundary allowed to classify interrupted
// or unknown work. Reconciliation must preserve Attempt history and require durable evidence.
type RecoveryRepository interface {
	ReconcileInterrupted(ctx context.Context, command ReconcileCommand) (ReconcileReceipt, error)
}
