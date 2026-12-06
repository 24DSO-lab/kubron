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

// Phase4ActionValidator rejects Actions that are not in the frozen read-only/side-effect-free allowlist.
// The domain owns this consumer port; the catalog adapter is implemented outside this package.
type Phase4ActionValidator interface {
	ValidatePhase4Action(ctx context.Context, catalogVersion string, action plan.ActionRef) error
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

type RunReader interface {
	GetRun(ctx context.Context, owner OwnerScope, runID RunID) (Run, error)
	ListRuns(ctx context.Context, owner OwnerScope, filter RunFilter, cursor PageCursor, limit int) ([]Run, PageCursor, error)
}
type StepReader interface {
	GetStep(ctx context.Context, owner OwnerScope, stepID StepID) (Step, error)
	ListSteps(ctx context.Context, owner OwnerScope, runID RunID, cursor PageCursor, limit int) ([]Step, PageCursor, error)
}

type RunRepository interface {
	RunReader
	CreateRun(ctx context.Context, request CreateRunRequest) (CreateRunReceipt, error)
	TransitionRun(ctx context.Context, command TransitionRunCommand) (TransitionRunReceipt, error)
	UpdateOutcomeSummary(ctx context.Context, command UpdateOutcomeSummaryCommand) (TransitionRunReceipt, error)
	RequestCancel(ctx context.Context, command CancelRunCommand) (CancelRunReceipt, error)
}
type StepRepository interface {
	StepReader
	ClaimStep(ctx context.Context, command ClaimStepCommand) (ClaimStepReceipt, error)
	RecordStepIntent(ctx context.Context, command RecordStepIntentCommand) (TransitionStepReceipt, error)
	RenewLease(ctx context.Context, command RenewLeaseCommand) (RenewLeaseReceipt, error)
	TransitionStep(ctx context.Context, command TransitionStepCommand) (TransitionStepReceipt, error)
}
type RecoveryRepository interface {
	ReconcileInterrupted(ctx context.Context, command ReconcileCommand) (ReconcileReceipt, error)
}
