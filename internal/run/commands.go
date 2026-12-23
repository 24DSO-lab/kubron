// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

type CreateRunCommand struct {
	Owner          OwnerScope
	PlanID         string
	PlanDigest     Digest
	Provenance     plan.Provenance
	RequestedBy    plan.ActorRef
	IdempotencyKey IdempotencyKey
	CorrelationRef string
}

func (c CreateRunCommand) Validate() error {
	if err := c.Owner.Validate(); err != nil {
		return ErrInvalid
	}
	if !validOpaqueID(c.PlanID) || !validDigest(c.PlanDigest) || !validKey(c.IdempotencyKey) {
		return ErrInvalid
	}
	if err := c.Provenance.Validate(); err != nil {
		return ErrInvalid
	}
	if err := c.RequestedBy.Validate(); err != nil {
		return ErrInvalid
	}
	if c.CorrelationRef != "" && !validOpaqueID(c.CorrelationRef) {
		return ErrInvalid
	}
	return nil
}

type CreateRunRequest struct {
	Plan           plan.Plan
	RequestedBy    plan.ActorRef
	IdempotencyKey IdempotencyKey
	CorrelationRef string
	RequestDigest  Digest
	Run            Run
	Steps          []Step
	ManifestDigest Digest
	// Autonomous is set only by AutonomousRunService. A Plan with the autonomous trigger kind is
	// valid only together with it, and it is invalid for every other Plan.
	Autonomous *AutonomousRunBinding
}

func (r CreateRunRequest) Validate() error {
	if err := r.Plan.Validate(); err != nil {
		return ErrPlanMismatch
	}
	if r.Run.id == "" || !r.Plan.Owner.Equal(r.Run.owner) || r.Plan.ID != r.Run.planID ||
		Digest(r.Plan.Digest) != r.Run.planDigest || r.Run.planSchemaVersion != r.Plan.Payload.CanonicalizationVersion ||
		r.Run.initiator != r.Plan.Payload.Provenance.Initiator || r.Run.trigger != r.Plan.Payload.Provenance ||
		r.RequestedBy != r.Run.requestedBy || r.Plan.Payload.Provenance != r.Run.trigger ||
		r.IdempotencyKey != r.Run.idempotencyKey ||
		r.CorrelationRef != r.Run.correlationRef || r.RequestDigest != r.Run.requestDigest || !validDigest(r.RequestDigest) ||
		r.Run.requestCanonicalizationVersion != CanonicalizationVersion || r.Run.requestDigestAlgorithm != DigestAlgorithm ||
		!validOpaqueID(string(r.Run.id)) || !validDigest(r.Run.manifestDigest) ||
		r.ManifestDigest != r.Run.manifestDigest || r.Run.state != RunQueued || r.Run.version != 1 ||
		r.Run.createdAt.IsZero() || r.Run.updatedAt != r.Run.createdAt ||
		r.Run.createdAt.Before(r.Plan.CommittedAt) || r.Run.createdAt.Before(r.Plan.Payload.Provenance.CreatedAt) ||
		!r.Run.expiresAt.Equal(r.Plan.Payload.Expiry.CommitExpiresAt) ||
		len(r.Steps) == 0 || len(r.Steps) != len(r.Run.stepIDs) ||
		len(r.Steps) != len(r.Plan.Payload.Operation.Actions) {
		return ErrPlanMismatch
	}
	command := CreateRunCommand{Owner: r.Plan.Owner, PlanID: r.Plan.ID, PlanDigest: Digest(r.Plan.Digest),
		Provenance: r.Plan.Payload.Provenance, RequestedBy: r.RequestedBy,
		IdempotencyKey: r.IdempotencyKey, CorrelationRef: r.CorrelationRef}
	isAutonomousPlan := r.Plan.Payload.Provenance.TriggerKind == plan.TriggerKindAutonomous
	if isAutonomousPlan != (r.Autonomous != nil) {
		return ErrPlanMismatch
	}
	if r.Autonomous != nil && (r.Plan.Payload.Autonomous == nil ||
		r.Autonomous.Processor != r.Plan.Payload.Autonomous.ProcessorPrincipal ||
		r.Autonomous.ProcessingAuthorization.Validate(r.Autonomous.Processor) != nil ||
		!reflect.DeepEqual(r.Autonomous.ProcessingAuthorization, r.Plan.Payload.Autonomous.ProcessingAuthorization)) {
		return ErrPlanMismatch
	}
	var expectedDigest Digest
	var digestErr error
	if r.Autonomous != nil {
		expectedDigest, digestErr = autonomousRunRequestDigest(r.Plan, *r.Autonomous)
	} else {
		expectedDigest, digestErr = createRunRequestDigest(command)
	}
	if digestErr != nil || expectedDigest != r.RequestDigest {
		return ErrPlanMismatch
	}
	seen := make(map[StepID]bool, len(r.Steps))
	for i, step := range r.Steps {
		action := r.Plan.Payload.Operation.Actions[i]
		if step.owner != r.Run.owner || step.runID != r.Run.id || step.ordinal != uint32(i) ||
			step.id != r.Run.stepIDs[i] || seen[step.id] || step.state != StepPending || step.version != 1 || step.createdAt != r.Run.createdAt || step.updatedAt != r.Run.createdAt ||
			step.actionID != action.Action.ID || step.actionVersion != action.Action.Version ||
			step.inputDigest != Digest(action.InputDigest) || step.attempt != 0 || !step.lease.Empty() ||
			step.dispatchCommitted || step.intentAuditEventID != "" || step.outcomeAuditEventID != "" ||
			step.lastAttemptID != "" || !step.startedAt.IsZero() || !step.finishedAt.IsZero() ||
			step.targetBindingRef != r.Plan.Payload.Target.SnapshotRef ||
			step.targetBindingDigest != Digest(r.Plan.Payload.Target.SnapshotDigest) {
			return ErrPlanMismatch
		}
		identity, identityErr := identityForAction(action, r.Plan.Payload.Identities)
		if identityErr != nil {
			return ErrPlanMismatch
		}
		runScope, runRevision, runBound := r.Run.RolloutBinding()
		stepBinding, stepBound := step.RolloutBinding()
		if runBound != stepBound || (runBound && (runScope.Validate() != nil || runRevision == 0 ||
			stepBinding.Validate() != nil || stepBinding.Scope != runScope || stepBinding.Revision != runRevision ||
			stepBinding.PlanDigest != string(r.Run.PlanDigest()) || stepBinding.StepID != string(step.ID()))) {
			return ErrPlanMismatch
		}
		identityRef := identity.CredentialBindingRef
		if identity.Kind == plan.IdentityBindingLocalUser {
			identityRef = identity.LocalUserID
		}
		if step.identityBindingRef != identityRef || step.identityBindingDigest != digestValue(identity) {
			return ErrPlanMismatch
		}
		seen[step.id] = true
	}
	manifest, err := stepManifestDigest(r.Steps)
	if err != nil || manifest != r.ManifestDigest {
		return ErrPlanMismatch
	}
	return nil
}

type CreateRunReceipt struct {
	run      Run
	steps    []Step
	replayed bool
}

func NewCreateRunReceipt(r Run, steps []Step, replayed bool) (CreateRunReceipt, error) {
	if r.id == "" || len(steps) != len(r.stepIDs) {
		return CreateRunReceipt{}, ErrInvalid
	}
	return CreateRunReceipt{run: r, steps: append([]Step(nil), steps...), replayed: replayed}, nil
}
func (r CreateRunReceipt) Run() Run       { return r.run }
func (r CreateRunReceipt) Steps() []Step  { return append([]Step(nil), r.steps...) }
func (r CreateRunReceipt) Replayed() bool { return r.replayed }

type TransitionRunCommand struct {
	Owner           OwnerScope
	RunID           RunID
	ExpectedVersion uint64
	CommandID       CommandID
	CommandDigest   Digest
	Transition      RunTransition
}

func (c TransitionRunCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(string(c.RunID)) || c.ExpectedVersion == 0 ||
		!validOpaqueID(string(c.CommandID)) || !validDigest(c.CommandDigest) || c.Transition.at.IsZero() ||
		c.Transition.next == RunCancelRequested {
		return ErrInvalid
	}
	expected, err := TransitionRunCommandDigest(c)
	if err != nil || c.CommandDigest != expected {
		return ErrInvalid
	}
	return nil
}

type TransitionStepCommand struct {
	Owner           OwnerScope
	StepID          StepID
	ExpectedVersion uint64
	CommandID       CommandID
	CommandDigest   Digest
	WorkerID        WorkerID
	FencingToken    uint64
	LeaseRevision   uint64
	Transition      StepTransition
}

func (c TransitionStepCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(string(c.StepID)) || c.ExpectedVersion == 0 ||
		!validOpaqueID(string(c.CommandID)) || !validDigest(c.CommandDigest) || c.Transition.at.IsZero() ||
		c.Transition.next == StepInterrupted || c.Transition.next == StepCancelRequested ||
		c.Transition.next == StepClaimed {
		return ErrInvalid
	}
	needsWorker := c.Transition.next == StepPreconditionCheck || c.Transition.next == StepExecuting ||
		c.Transition.next == StepVerificationPending || c.Transition.next == StepSucceeded ||
		c.Transition.next == StepFailed || c.Transition.next == StepRetryWait || c.Transition.next == StepUnknown
	if c.WorkerID == "" {
		if c.FencingToken != 0 || c.LeaseRevision != 0 || needsWorker {
			return ErrInvalid
		}
	} else if !validOpaqueID(string(c.WorkerID)) || c.FencingToken == 0 || c.LeaseRevision == 0 {
		return ErrInvalid
	}
	expected, err := TransitionStepCommandDigest(c)
	if err != nil || c.CommandDigest != expected {
		return ErrInvalid
	}
	return nil
}

type CancelRunCommand struct {
	Owner           OwnerScope
	RunID           RunID
	ExpectedVersion uint64
	CommandID       CommandID
	CommandDigest   Digest
	ReasonCode      string
	RequestedAt     time.Time
}

func (c CancelRunCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(string(c.RunID)) || c.ExpectedVersion == 0 ||
		!validOpaqueID(string(c.CommandID)) || !validDigest(c.CommandDigest) || !validOpaqueID(c.ReasonCode) || c.RequestedAt.IsZero() {
		return ErrInvalid
	}
	expected, err := CancelRunCommandDigest(c)
	if err != nil || c.CommandDigest != expected {
		return ErrInvalid
	}
	return nil
}

type ClaimStepCommand struct {
	Owner           OwnerScope
	RunID           RunID
	StepID          StepID
	WorkerID        WorkerID
	ExpectedVersion uint64
	CommandID       CommandID
	CommandDigest   Digest
	LeaseDuration   time.Duration
	Purpose         LeasePurpose
}

func (c ClaimStepCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(string(c.RunID)) || !validOpaqueID(string(c.StepID)) ||
		!validOpaqueID(string(c.WorkerID)) || c.ExpectedVersion == 0 ||
		!validOpaqueID(string(c.CommandID)) || !validDigest(c.CommandDigest) || c.LeaseDuration <= 0 || c.LeaseDuration > MaxLeaseDuration ||
		c.Purpose != LeaseExecution {
		return ErrInvalid
	}
	expected, err := ClaimStepCommandDigest(c)
	if err != nil || c.CommandDigest != expected {
		return ErrInvalid
	}
	return nil
}

type RenewLeaseCommand struct {
	Owner                 OwnerScope
	StepID                StepID
	WorkerID              WorkerID
	FencingToken          uint64
	ExpectedLeaseRevision uint64
	CommandID             CommandID
	CommandDigest         Digest
	LeaseDuration         time.Duration
}

func (c RenewLeaseCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(string(c.StepID)) || !validOpaqueID(string(c.WorkerID)) ||
		c.FencingToken == 0 || c.ExpectedLeaseRevision == 0 ||
		!validOpaqueID(string(c.CommandID)) || !validDigest(c.CommandDigest) || c.LeaseDuration <= 0 || c.LeaseDuration > MaxLeaseDuration {
		return ErrInvalid
	}
	expected, err := RenewLeaseCommandDigest(c)
	if err != nil || c.CommandDigest != expected {
		return ErrInvalid
	}
	return nil
}

type ReconcileCommand struct {
	Owner               OwnerScope
	RunID               RunID
	StepID              StepID
	ExpectedRunVersion  uint64
	ExpectedStepVersion uint64
	LeaseRevision       uint64
	CommandID           CommandID
	CommandDigest       Digest
	WorkerID            WorkerID
	FencingToken        uint64
	EvidenceRef         string
	AuditEventID        string
	Outcome             StepState
	ReasonCode          string
	LeaseUntil          time.Time
	ReconciledAt        time.Time
}

func (c ReconcileCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(string(c.RunID)) || !validOpaqueID(string(c.StepID)) ||
		c.ExpectedRunVersion == 0 || c.ExpectedStepVersion == 0 || c.LeaseRevision == 0 || !validOpaqueID(string(c.CommandID)) ||
		!validDigest(c.CommandDigest) || !validOpaqueID(string(c.WorkerID)) || c.FencingToken == 0 ||
		!validOpaqueID(c.EvidenceRef) || !validOpaqueID(c.AuditEventID) || c.ReconciledAt.IsZero() ||
		(!c.LeaseUntil.IsZero() && (!c.LeaseUntil.After(c.ReconciledAt) || c.LeaseUntil.After(c.ReconciledAt.Add(MaxLeaseDuration)))) {
		return ErrInvalid
	}
	switch c.Outcome {
	case StepUnknown, StepBlocked, StepInterrupted:
		if !validOpaqueID(c.ReasonCode) {
			return ErrInvalid
		}
	case StepPending, StepSucceeded, StepFailed, StepRetryWait:
	default:
		return ErrInvalid
	}
	expected, err := ReconcileCommandDigest(c)
	if err != nil || c.CommandDigest != expected {
		return ErrInvalid
	}
	return nil
}

// CommandDigest hashes a versioned, domain-separated canonical command envelope.
func CommandDigest(kind string, value any) (Digest, error) {
	if !validOpaqueID(kind) {
		return "", ErrInvalid
	}
	body, err := json.Marshal(value)
	if err != nil {
		return "", ErrInvalid
	}
	envelope := append([]byte("kubron.run.command.v1:"+kind+"\x00"), body...)
	sum := sha256.Sum256(envelope)
	return Digest("sha256:" + hex.EncodeToString(sum[:])), nil
}

type RecordStepIntentCommand struct {
	Owner           OwnerScope
	StepID          StepID
	ExpectedVersion uint64
	CommandID       CommandID
	CommandDigest   Digest
	WorkerID        WorkerID
	FencingToken    uint64
	LeaseRevision   uint64
	Attempt         Attempt
	AuditEventID    string
	RecordedAt      time.Time
}

func (c RecordStepIntentCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(string(c.StepID)) || c.ExpectedVersion == 0 ||
		!validOpaqueID(string(c.CommandID)) || !validDigest(c.CommandDigest) ||
		!validOpaqueID(string(c.WorkerID)) || c.FencingToken == 0 || c.LeaseRevision == 0 ||
		!validOpaqueID(string(c.Attempt.id)) || !validOpaqueID(c.AuditEventID) || c.RecordedAt.IsZero() {
		return ErrInvalid
	}
	if c.Attempt.stepID != c.StepID || c.Attempt.workerID != c.WorkerID || c.Attempt.fencingToken != c.FencingToken ||
		!c.Attempt.dispatchCommittedAt.IsZero() || c.Attempt.intentAt.After(c.RecordedAt) {
		return ErrInvalid
	}
	expected, err := RecordStepIntentCommandDigest(c)
	if err != nil || c.CommandDigest != expected {
		return ErrInvalid
	}
	return nil
}

// StepOutcome is the versioned state projection used to derive a Run aggregate.
// The slice must contain every Step in the Run. Repositories compare every item to the
// tenant-scoped Step row and Run manifest in the same transaction.
type StepOutcome struct {
	StepID          StepID
	ExpectedVersion uint64
	State           StepState
}

type UpdateOutcomeSummaryCommand struct {
	Owner           OwnerScope
	RunID           RunID
	ExpectedVersion uint64
	CommandID       CommandID
	CommandDigest   Digest
	Summary         OutcomeSummary
	StepOutcomes    []StepOutcome
	UpdatedAt       time.Time
}

func (c UpdateOutcomeSummaryCommand) Validate() error {
	if c.Owner.Validate() != nil || !validOpaqueID(string(c.RunID)) || c.ExpectedVersion == 0 ||
		!validOpaqueID(string(c.CommandID)) || !validDigest(c.CommandDigest) ||
		c.Summary.Total() <= 0 || c.Summary.HasUnknownOutcome() != (c.Summary.Unknown() > 0) ||
		len(c.StepOutcomes) == 0 || c.Summary.Total() > len(c.StepOutcomes) || c.UpdatedAt.IsZero() {
		return ErrInvalid
	}
	if err := validateStepOutcomes(c.StepOutcomes, c.Summary); err != nil {
		return err
	}
	expected, err := UpdateOutcomeSummaryCommandDigest(c)
	if err != nil || c.CommandDigest != expected {
		return ErrInvalid
	}
	return nil
}

func validateStepOutcomes(outcomes []StepOutcome, summary OutcomeSummary) error {
	seen := make(map[StepID]struct{}, len(outcomes))
	counts := map[StepState]int{}
	for _, outcome := range outcomes {
		if !validOpaqueID(string(outcome.StepID)) || outcome.ExpectedVersion == 0 {
			return ErrInvalid
		}
		if _, ok := seen[outcome.StepID]; ok {
			return ErrInvalid
		}
		seen[outcome.StepID] = struct{}{}
		switch outcome.State {
		case StepSucceeded, StepFailed, StepBlocked, StepUnknown:
			counts[outcome.State]++
		default:
			if !validStepState(outcome.State) {
				return ErrInvalid
			}
		}
	}
	if counts[StepSucceeded] != summary.Succeeded() || counts[StepFailed] != summary.Failed() ||
		counts[StepBlocked] != summary.Blocked() || counts[StepUnknown] != summary.Unknown() {
		return ErrInvalid
	}
	return nil
}
