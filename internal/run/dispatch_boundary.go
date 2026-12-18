// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// ErrDispatchDenied is returned by the atomic dispatch boundary when any trusted fact is
// stale, missing, ambiguous or forbids dispatch. Nothing was committed and the Runner must
// not be invoked.
var ErrDispatchDenied = errors.New("run engine: dispatch denied")

// DispatchBoundaryKind distinguishes a boundary committed by this call from a replay.
type DispatchBoundaryKind uint8

const (
	// DispatchBoundaryFresh means this very call committed the boundary. Only this result
	// may authorize the current Engine invocation to call Runner.Invoke.
	DispatchBoundaryFresh DispatchBoundaryKind = iota + 1
	// DispatchBoundaryReplay is an acknowledgement of an earlier commit (lost response,
	// retry, crash recovery). It is never authorization to dispatch again.
	DispatchBoundaryReplay
)

// DispatchBoundaryCommand carries stable identifiers and trusted inputs only. It deliberately
// holds no Step/Attempt snapshot: the repository re-reads them under locks and derives every
// transition value from those locked records. ExpectedStepVersion is a CAS precondition, not
// an input of the transition.
type DispatchBoundaryCommand struct {
	Owner               OwnerScope
	RunID               RunID
	StepID              StepID
	AttemptID           AttemptID
	WorkerID            string
	FencingToken        uint64
	LeaseRevision       uint64
	ExpectedStepVersion uint64

	// CommandID is the stable tenant-scoped idempotency/receipt key of this boundary.
	CommandID CommandID

	PlanID     string
	PlanDigest Digest

	// Facts must come from the committed Plan and the server Run/Step record.
	Facts autonomy.DispatchFacts
	// ExpectedControls is the earlier ControlsProof, if the caller relied on one.
	ExpectedControls *autonomy.ControlsProof

	// BudgetKeys are the Action-attempt reservations of exactly this Attempt. They are
	// consumed in the boundary transaction. Required when RequireBudget is set.
	BudgetKeys    []guardrails.ReservationKey
	RequireBudget bool
	// Autonomous marks a boundary of an Autonomous Run: Budget reservations and an Autonomous
	// per-Action Plan decision are mandatory and missing facts are denied.
	Autonomous bool

	// IntentAuditEventID is the durable Critical Audit intent confirmed before this call.
	IntentAuditEventID string
}

// Validate checks the structural completeness of the command.
func (c DispatchBoundaryCommand) Validate() error {
	if c.Owner.Validate() != nil || c.RunID == "" || c.StepID == "" || c.AttemptID == "" ||
		c.WorkerID == "" || c.FencingToken == 0 || c.LeaseRevision == 0 || c.ExpectedStepVersion == 0 ||
		c.CommandID == "" || c.PlanID == "" || c.PlanDigest == "" || c.IntentAuditEventID == "" ||
		c.Facts.Validate() != nil || c.Facts.Organization != c.Owner.OrganizationID {
		return fmt.Errorf("%w: dispatch boundary command", ErrInvalid)
	}
	if (c.RequireBudget || c.Autonomous) && len(c.BudgetKeys) == 0 {
		return fmt.Errorf("%w: budget reservation required", ErrInvalid)
	}
	return nil
}

// DispatchEvidence is the immutable, secret-free record stored with the boundary receipt.
type DispatchEvidence struct {
	CommandID          CommandID              `json:"command_id"`
	AttemptID          AttemptID              `json:"attempt_id"`
	PlanID             string                 `json:"plan_id"`
	PlanDigest         Digest                 `json:"plan_digest"`
	RunID              RunID                  `json:"run_id"`
	StepID             StepID                 `json:"step_id"`
	ActionID           string                 `json:"action_id"`
	ActionVersion      uint64                 `json:"action_version"`
	Target             autonomy.TargetRef     `json:"target"`
	ControlsProof      autonomy.ControlsProof `json:"controls_proof"`
	OrganizationFence  uint64                 `json:"organization_fence_revision"`
	BudgetReservations []string               `json:"budget_reservations,omitempty"`
	BoundaryAt         time.Time              `json:"boundary_at"`
	WorkerID           string                 `json:"worker_id"`
	FencingToken       uint64                 `json:"fencing_token"`
	StepVersion        uint64                 `json:"step_version"`
	IntentAuditEventID string                 `json:"intent_audit_event_id"`
	BudgetOutcome      string                 `json:"budget_outcome,omitempty"`
}

// DispatchBoundaryResult reports the committed Step and whether the commit is fresh.
type DispatchBoundaryResult struct {
	Kind     DispatchBoundaryKind
	Step     Step
	Evidence DispatchEvidence
}

// AuthorizesRunner is true only for a fresh commit made by the current call.
func (r DispatchBoundaryResult) AuthorizesRunner() bool { return r.Kind == DispatchBoundaryFresh }

// AtomicDispatchBoundaryRepository owns exactly one transaction for the dispatch boundary:
// control guard, revision fence, Plan revalidation, Budget consume, Run/Step/Attempt CAS,
// time/StopCriteria checks and the durable receipt. The Engine never sees a transaction.
//
// An error whose commit outcome cannot be established (ErrOutcomeUnknown) must never be
// treated as Fresh; the caller resolves it only by reading back the same CommandID.
type AtomicDispatchBoundaryRepository interface {
	CommitDispatchBoundary(context.Context, DispatchBoundaryCommand) (DispatchBoundaryResult, error)
	// ReadDispatchBoundary reads the receipt of CommandID on the authoritative primary.
	// It is readback only and never authorizes a dispatch.
	ReadDispatchBoundary(context.Context, OwnerScope, CommandID) (DispatchBoundaryResult, bool, error)
}
