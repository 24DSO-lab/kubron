// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
)

// RunSnapshot, StepSnapshot and AttemptSnapshot are versioned persistence DTOs.
// They deliberately do not expose mutable domain records: callers must pass them
// through RestoreRun/RestoreStep/RestoreAttempt before applying domain behavior.
type RunSnapshot struct {
	ID              RunID                  `json:"id"`
	Owner           OwnerScope             `json:"owner"`
	PlanID          string                 `json:"plan_id"`
	PlanDigest      Digest                 `json:"plan_digest"`
	RolloutScope    *autonomy.RolloutScope `json:"rollout_scope,omitempty"`
	RolloutRevision uint64                 `json:"rollout_revision,omitempty"`
	// RolloutBindingRequired is immutable creation-time evidence. It remains true
	// even if a damaged durable snapshot loses its binding fields, preventing Phase 5
	// fallback. False is tolerated for legacy append-only command receipts that predate it.
	RolloutBindingRequired         bool            `json:"rollout_binding_required,omitempty"`
	PlanSchemaVersion              uint32          `json:"plan_schema_version"`
	Initiator                      plan.ActorRef   `json:"initiator"`
	Trigger                        plan.Provenance `json:"trigger"`
	RequestedBy                    plan.ActorRef   `json:"requested_by"`
	CorrelationRef                 string          `json:"correlation_ref"`
	IdempotencyKey                 IdempotencyKey  `json:"idempotency_key"`
	RequestDigest                  Digest          `json:"request_digest"`
	RequestCanonicalizationVersion uint32          `json:"request_canonicalization_version"`
	RequestDigestAlgorithm         string          `json:"request_digest_algorithm"`
	State                          RunState        `json:"state"`
	Version                        uint64          `json:"version"`
	CreatedAt                      time.Time       `json:"created_at"`
	UpdatedAt                      time.Time       `json:"updated_at"`
	StartedAt                      time.Time       `json:"started_at"`
	FinishedAt                     time.Time       `json:"finished_at"`
	ExpiresAt                      time.Time       `json:"expires_at"`
	CancelRequestedAt              time.Time       `json:"cancel_requested_at"`
	CancelReasonCode               string          `json:"cancel_reason_code"`
	StepIDs                        []StepID        `json:"step_ids"`
	ManifestDigest                 Digest          `json:"manifest_digest"`
	Succeeded                      int             `json:"succeeded"`
	Failed                         int             `json:"failed"`
	Blocked                        int             `json:"blocked"`
	Unknown                        int             `json:"unknown"`
	LastErrorCode                  string          `json:"last_error_code"`
}

type LeaseSnapshot struct {
	Owner        WorkerID     `json:"owner"`
	ExpiresAt    time.Time    `json:"expires_at"`
	FencingToken uint64       `json:"fencing_token"`
	Revision     uint64       `json:"revision"`
	Purpose      LeasePurpose `json:"purpose"`
}

type StepSnapshot struct {
	ID                  StepID                   `json:"id"`
	Owner               OwnerScope               `json:"owner"`
	RunID               RunID                    `json:"run_id"`
	Ordinal             uint32                   `json:"ordinal"`
	ActionID            string                   `json:"action_id"`
	ActionVersion       uint64                   `json:"action_version"`
	InputDigest         Digest                   `json:"input_digest"`
	InputRef            string                   `json:"input_ref"`
	TargetBindingRef    string                   `json:"target_binding_ref"`
	TargetBindingDigest Digest                   `json:"target_binding_digest"`
	ClusterID           string                   `json:"cluster_id"`
	RolloutBinding      *autonomy.RolloutBinding `json:"rollout_binding,omitempty"`
	// RolloutBindingRequired is immutable creation-time evidence, independent of
	// the binding subdocument whose integrity is validated on restore. False remains
	// compatible with legacy command receipts created before this marker existed.
	RolloutBindingRequired bool          `json:"rollout_binding_required,omitempty"`
	IdentityBindingRef     string        `json:"identity_binding_ref"`
	IdentityBindingDigest  Digest        `json:"identity_binding_digest"`
	State                  StepState     `json:"state"`
	Version                uint64        `json:"version"`
	Attempt                uint32        `json:"attempt"`
	CreatedAt              time.Time     `json:"created_at"`
	UpdatedAt              time.Time     `json:"updated_at"`
	StartedAt              time.Time     `json:"started_at"`
	FinishedAt             time.Time     `json:"finished_at"`
	NextAttemptAt          time.Time     `json:"next_attempt_at"`
	Lease                  LeaseSnapshot `json:"lease"`
	IntentAuditEventID     string        `json:"intent_audit_event_id"`
	OutcomeAuditEventID    string        `json:"outcome_audit_event_id"`
	LastAttemptID          AttemptID     `json:"last_attempt_id"`
	VerificationRef        string        `json:"verification_ref"`
	ResultCode             string        `json:"result_code"`
	UnknownReasonCode      string        `json:"unknown_reason_code"`
	DispatchCommitted      bool          `json:"dispatch_committed"`
	LastFencingToken       uint64        `json:"last_fencing_token"`
	LastLeaseRevision      uint64        `json:"last_lease_revision"`
}

type AttemptSnapshot struct {
	ID                  AttemptID `json:"id"`
	StepID              StepID    `json:"step_id"`
	Number              uint32    `json:"number"`
	ActionID            string    `json:"action_id"`
	ActionVersion       uint64    `json:"action_version"`
	InputDigest         Digest    `json:"input_digest"`
	WorkerID            WorkerID  `json:"worker_id"`
	FencingToken        uint64    `json:"fencing_token"`
	IntentAt            time.Time `json:"intent_at"`
	DispatchCommittedAt time.Time `json:"dispatch_committed_at"`
	OutcomeRef          string    `json:"outcome_ref"`
	VerificationRef     string    `json:"verification_ref"`
	ResultCode          string    `json:"result_code"`
}

func (r Run) Snapshot() RunSnapshot {
	return RunSnapshot{
		ID: r.id, Owner: r.owner, PlanID: r.planID, PlanDigest: r.planDigest, RolloutScope: r.rolloutScope, RolloutRevision: r.rolloutRevision, RolloutBindingRequired: r.rolloutScope != nil || r.rolloutRevision != 0, PlanSchemaVersion: r.planSchemaVersion,
		Initiator: r.initiator, Trigger: r.trigger, RequestedBy: r.requestedBy, CorrelationRef: r.correlationRef,
		IdempotencyKey: r.idempotencyKey, RequestDigest: r.requestDigest,
		RequestCanonicalizationVersion: r.requestCanonicalizationVersion, RequestDigestAlgorithm: r.requestDigestAlgorithm,
		State: r.state, Version: r.version, CreatedAt: r.createdAt, UpdatedAt: r.updatedAt, StartedAt: r.startedAt,
		FinishedAt: r.finishedAt, ExpiresAt: r.expiresAt, CancelRequestedAt: r.cancelRequestedAt,
		CancelReasonCode: r.cancelReasonCode, StepIDs: append([]StepID(nil), r.stepIDs...), ManifestDigest: r.manifestDigest,
		Succeeded: r.outcome.Succeeded(), Failed: r.outcome.Failed(), Blocked: r.outcome.Blocked(), Unknown: r.outcome.Unknown(),
		LastErrorCode: r.lastErrorCode,
	}
}

func RestoreRun(s RunSnapshot) (Run, error) {
	if !validOpaqueID(string(s.ID)) || s.Owner.Validate() != nil || !validOpaqueID(s.PlanID) ||
		(s.RolloutScope == nil && s.RolloutRevision != 0) ||
		(s.RolloutScope != nil && (s.RolloutScope.Validate() != nil || s.RolloutRevision == 0 || s.RolloutScope.OrganizationID != s.Owner.OrganizationID)) ||
		(s.RolloutBindingRequired && (s.RolloutScope == nil || s.RolloutRevision == 0)) ||
		!validDigest(s.PlanDigest) || s.PlanSchemaVersion == 0 || !validKey(s.IdempotencyKey) ||
		s.Initiator.Validate() != nil || s.RequestedBy.Validate() != nil || s.Trigger.Validate() != nil ||
		s.Trigger.Initiator != s.Initiator || (s.CorrelationRef != "" && !validOpaqueID(s.CorrelationRef)) ||
		(s.LastErrorCode != "" && !validOpaqueID(s.LastErrorCode)) || !validDigest(s.RequestDigest) || s.RequestCanonicalizationVersion == 0 ||
		s.RequestDigestAlgorithm != DigestAlgorithm || !validRunState(s.State) || s.Version == 0 ||
		s.CreatedAt.IsZero() || s.UpdatedAt.Before(s.CreatedAt) || s.ExpiresAt.IsZero() || len(s.StepIDs) == 0 ||
		s.ExpiresAt.Before(s.CreatedAt) || !validDigest(s.ManifestDigest) {
		return Run{}, ErrInvalid
	}
	if s.State.Terminal() != !s.FinishedAt.IsZero() {
		return Run{}, ErrInvalid
	}
	if s.State == RunCancelRequested && (s.CancelRequestedAt.IsZero() || !validOpaqueID(s.CancelReasonCode)) {
		return Run{}, ErrInvalid
	}
	if s.CancelRequestedAt.IsZero() != (s.CancelReasonCode == "") || s.CancelRequestedAt.After(s.UpdatedAt) ||
		(!s.StartedAt.IsZero() && (s.StartedAt.Before(s.CreatedAt) || s.StartedAt.After(s.UpdatedAt))) {
		return Run{}, ErrInvalid
	}
	seen := make(map[StepID]struct{}, len(s.StepIDs))
	for _, id := range s.StepIDs {
		if !validOpaqueID(string(id)) {
			return Run{}, ErrInvalid
		}
		if _, ok := seen[id]; ok {
			return Run{}, ErrInvalid
		}
		seen[id] = struct{}{}
	}
	outcome, err := NewOutcomeSummary(s.Succeeded, s.Failed, s.Blocked, s.Unknown)
	if err != nil || outcome.Total() > len(s.StepIDs) {
		return Run{}, ErrInvalid
	}
	return Run{
		id: s.ID, owner: s.Owner, planID: s.PlanID, planDigest: s.PlanDigest, rolloutScope: s.RolloutScope, rolloutRevision: s.RolloutRevision, planSchemaVersion: s.PlanSchemaVersion,
		initiator: s.Initiator, trigger: s.Trigger, requestedBy: s.RequestedBy, correlationRef: s.CorrelationRef,
		idempotencyKey: s.IdempotencyKey, requestDigest: s.RequestDigest,
		requestCanonicalizationVersion: s.RequestCanonicalizationVersion, requestDigestAlgorithm: s.RequestDigestAlgorithm,
		state: s.State, version: s.Version, createdAt: utc(s.CreatedAt), updatedAt: utc(s.UpdatedAt), startedAt: utc(s.StartedAt),
		finishedAt: utc(s.FinishedAt), expiresAt: utc(s.ExpiresAt), cancelRequestedAt: utc(s.CancelRequestedAt),
		cancelReasonCode: s.CancelReasonCode, stepIDs: append([]StepID(nil), s.StepIDs...), manifestDigest: s.ManifestDigest,
		outcome: outcome, lastErrorCode: s.LastErrorCode,
	}, nil
}

func (s Step) Snapshot() StepSnapshot {
	return StepSnapshot{
		ID: s.id, Owner: s.owner, RunID: s.runID, Ordinal: s.ordinal, ActionID: s.actionID, ActionVersion: s.actionVersion,
		InputDigest: s.inputDigest, InputRef: s.inputRef, TargetBindingRef: s.targetBindingRef,
		TargetBindingDigest: s.targetBindingDigest, ClusterID: s.clusterID, RolloutBinding: s.rolloutBinding, RolloutBindingRequired: s.rolloutBinding != nil, IdentityBindingRef: s.identityBindingRef,
		IdentityBindingDigest: s.identityBindingDigest, State: s.state, Version: s.version, Attempt: s.attempt,
		CreatedAt: s.createdAt, UpdatedAt: s.updatedAt, StartedAt: s.startedAt, FinishedAt: s.finishedAt,
		NextAttemptAt: s.nextAttemptAt, Lease: LeaseSnapshot{Owner: s.lease.owner, ExpiresAt: s.lease.expiresAt,
			FencingToken: s.lease.fencing, Revision: s.lease.revision, Purpose: s.lease.purpose},
		IntentAuditEventID: s.intentAuditEventID, OutcomeAuditEventID: s.outcomeAuditEventID,
		LastAttemptID: s.lastAttemptID, VerificationRef: s.verificationRef, ResultCode: s.resultCode,
		UnknownReasonCode: s.unknownReasonCode, DispatchCommitted: s.dispatchCommitted,
		LastFencingToken: s.lastFencingToken, LastLeaseRevision: s.lastLeaseRevision,
	}
}

func RestoreStep(s StepSnapshot) (Step, error) {
	if !validOpaqueID(string(s.ID)) || s.Owner.Validate() != nil || !validOpaqueID(string(s.RunID)) ||
		!validOpaqueID(s.ActionID) || s.ActionVersion == 0 || !validDigest(s.InputDigest) ||
		!validStepState(s.State) || s.Version == 0 || s.CreatedAt.IsZero() || s.UpdatedAt.Before(s.CreatedAt) ||
		s.DispatchCommitted && (s.Attempt == 0 || !validOpaqueID(string(s.LastAttemptID)) || !validOpaqueID(s.IntentAuditEventID)) ||
		(s.TargetBindingRef == "" && s.TargetBindingDigest != "") ||
		(s.TargetBindingRef != "" && (!validOpaqueID(s.TargetBindingRef) || !validDigest(s.TargetBindingDigest))) ||
		!validOpaqueID(s.ClusterID) ||
		(s.RolloutBindingRequired && s.RolloutBinding == nil) ||
		(s.RolloutBinding != nil && (s.RolloutBinding.Validate() != nil || s.RolloutBinding.StepID != string(s.ID) || s.RolloutBinding.Action.ID != s.ActionID || s.RolloutBinding.Action.Version != s.ActionVersion || s.RolloutBinding.Target.ClusterID != s.ClusterID || s.RolloutBinding.TargetBindingRef != s.TargetBindingRef || s.RolloutBinding.TargetBindingDigest != string(s.TargetBindingDigest) || s.RolloutBinding.IdentityBindingRef != s.IdentityBindingRef || s.RolloutBinding.IdentityBindingDigest != string(s.IdentityBindingDigest))) ||
		(s.IdentityBindingRef == "" && s.IdentityBindingDigest != "") ||
		(s.IdentityBindingRef != "" && (!validOpaqueID(s.IdentityBindingRef) || !validDigest(s.IdentityBindingDigest))) ||
		(s.VerificationRef != "" && !validOpaqueID(s.VerificationRef)) ||
		(s.OutcomeAuditEventID != "" && !validOpaqueID(s.OutcomeAuditEventID)) ||
		(s.IntentAuditEventID != "" && !validOpaqueID(s.IntentAuditEventID)) ||
		(s.ResultCode != "" && !validOpaqueID(s.ResultCode)) ||
		s.LastFencingToken < s.Lease.FencingToken || s.LastLeaseRevision < s.Lease.Revision {
		return Step{}, ErrInvalid
	}
	lease := Lease{}
	if s.Lease.Owner != "" || !s.Lease.ExpiresAt.IsZero() || s.Lease.FencingToken != 0 || s.Lease.Revision != 0 || s.Lease.Purpose != "" {
		var err error
		lease, err = NewLease(s.Lease.Owner, s.Lease.ExpiresAt, s.Lease.FencingToken, s.Lease.Revision, s.Lease.Purpose)
		if err != nil {
			return Step{}, err
		}
	}
	switch s.State {
	case StepClaimed, StepPreconditionCheck, StepExecuting, StepVerificationPending:
		if lease.Empty() || lease.purpose != LeaseExecution {
			return Step{}, ErrInvalid
		}
	case StepCancelRequested:
		if s.DispatchCommitted && (lease.Empty() || lease.purpose != LeaseExecution) {
			return Step{}, ErrInvalid
		}
	case StepInterrupted:
		if lease.Empty() || lease.purpose != LeaseReconciliation ||
			!validOpaqueID(s.VerificationRef) || !validOpaqueID(s.OutcomeAuditEventID) ||
			(s.DispatchCommitted && (s.Attempt == 0 || !validOpaqueID(string(s.LastAttemptID)) || !validOpaqueID(s.IntentAuditEventID))) {
			return Step{}, ErrInvalid
		}
	case StepPending, StepBlocked, StepSucceeded, StepFailed, StepUnknown, StepRetryWait:
		if !lease.Empty() {
			return Step{}, ErrInvalid
		}
	}
	if (s.State == StepExecuting || s.State == StepVerificationPending || s.State == StepUnknown ||
		(s.State == StepInterrupted && s.DispatchCommitted) ||
		(s.State == StepCancelRequested && s.DispatchCommitted) || s.State == StepSucceeded ||
		(s.State == StepFailed && s.DispatchCommitted)) &&
		(!s.DispatchCommitted || !validOpaqueID(string(s.LastAttemptID)) || !validOpaqueID(s.IntentAuditEventID)) {
		return Step{}, ErrInvalid
	}
	if s.State == StepUnknown && (!validOpaqueID(s.UnknownReasonCode) ||
		!validOpaqueID(s.VerificationRef) || !validOpaqueID(s.OutcomeAuditEventID)) {
		return Step{}, ErrInvalid
	}
	if s.State.TerminalWithoutDispatch() && s.DispatchCommitted {
		return Step{}, ErrInvalid
	}
	if s.State == StepCancelRequested && !s.DispatchCommitted && (!lease.Empty() || s.FinishedAt.IsZero()) {
		return Step{}, ErrInvalid
	}
	if (s.State == StepSucceeded || s.State == StepFailed) && s.FinishedAt.IsZero() {
		return Step{}, ErrInvalid
	}
	if s.DispatchCommitted && s.StartedAt.IsZero() {
		return Step{}, ErrInvalid
	}
	if (s.State == StepSucceeded || s.State == StepFailed) &&
		(s.State == StepSucceeded || s.DispatchCommitted) &&
		(!validOpaqueID(s.VerificationRef) || !validOpaqueID(s.OutcomeAuditEventID)) {
		return Step{}, ErrInvalid
	}
	if !s.StartedAt.IsZero() && (s.StartedAt.Before(s.CreatedAt) || s.StartedAt.After(s.UpdatedAt)) {
		return Step{}, ErrInvalid
	}
	if !s.FinishedAt.IsZero() && (s.FinishedAt.Before(s.CreatedAt) || s.FinishedAt.After(s.UpdatedAt)) {
		return Step{}, ErrInvalid
	}
	if s.State == StepRetryWait && (s.NextAttemptAt.IsZero() || !s.NextAttemptAt.After(s.UpdatedAt)) {
		return Step{}, ErrInvalid
	}
	return Step{
		id: s.ID, owner: s.Owner, runID: s.RunID, ordinal: s.Ordinal, actionID: s.ActionID, actionVersion: s.ActionVersion,
		inputDigest: s.InputDigest, inputRef: s.InputRef, targetBindingRef: s.TargetBindingRef,
		targetBindingDigest: s.TargetBindingDigest, clusterID: s.ClusterID, rolloutBinding: s.RolloutBinding, identityBindingRef: s.IdentityBindingRef,
		identityBindingDigest: s.IdentityBindingDigest, state: s.State, version: s.Version, attempt: s.Attempt,
		createdAt: utc(s.CreatedAt), updatedAt: utc(s.UpdatedAt), startedAt: utc(s.StartedAt), finishedAt: utc(s.FinishedAt),
		nextAttemptAt: utc(s.NextAttemptAt), lease: lease, intentAuditEventID: s.IntentAuditEventID,
		outcomeAuditEventID: s.OutcomeAuditEventID, lastAttemptID: s.LastAttemptID, verificationRef: s.VerificationRef,
		resultCode: s.ResultCode, unknownReasonCode: s.UnknownReasonCode, dispatchCommitted: s.DispatchCommitted,
		lastFencingToken: s.LastFencingToken, lastLeaseRevision: s.LastLeaseRevision,
	}, nil
}

func (a Attempt) Snapshot() AttemptSnapshot {
	return AttemptSnapshot{ID: a.id, StepID: a.stepID, Number: a.number, ActionID: a.actionID, ActionVersion: a.actionVersion,
		InputDigest: a.inputDigest, WorkerID: a.workerID, FencingToken: a.fencingToken, IntentAt: a.intentAt,
		DispatchCommittedAt: a.dispatchCommittedAt, OutcomeRef: a.outcomeRef, VerificationRef: a.verificationRef, ResultCode: a.resultCode}
}

func RestoreAttempt(s AttemptSnapshot) (Attempt, error) {
	if !validOpaqueID(string(s.ID)) || !validOpaqueID(string(s.StepID)) || s.Number == 0 ||
		!validOpaqueID(s.ActionID) || s.ActionVersion == 0 || !validDigest(s.InputDigest) ||
		!validOpaqueID(string(s.WorkerID)) || s.FencingToken == 0 || s.IntentAt.IsZero() ||
		(s.OutcomeRef != "" && !validOpaqueID(s.OutcomeRef)) ||
		!s.DispatchCommittedAt.IsZero() && s.DispatchCommittedAt.Before(s.IntentAt) ||
		s.VerificationRef != "" && (!validOpaqueID(s.VerificationRef) || s.OutcomeRef == "") ||
		s.ResultCode != "" && (!validOpaqueID(s.ResultCode) || s.OutcomeRef == "") {
		return Attempt{}, ErrInvalid
	}
	return Attempt{id: s.ID, stepID: s.StepID, number: s.Number, actionID: s.ActionID, actionVersion: s.ActionVersion,
		inputDigest: s.InputDigest, workerID: s.WorkerID, fencingToken: s.FencingToken, intentAt: utc(s.IntentAt),
		dispatchCommittedAt: utc(s.DispatchCommittedAt), outcomeRef: s.OutcomeRef, verificationRef: s.VerificationRef,
		resultCode: s.ResultCode}, nil
}

func validRunState(s RunState) bool {
	switch s {
	case RunDraft, RunPlanned, RunAwaitingApproval, RunApproved, RunQueued, RunRunning, RunVerifying,
		RunSucceeded, RunPartiallySucceeded, RunFailed, RunBlocked, RunCancelRequested, RunCancelled,
		RunInterrupted, RunUnknown, RunExpired:
		return true
	default:
		return false
	}
}
func validStepState(s StepState) bool {
	switch s {
	case StepPending, StepClaimed, StepPreconditionCheck, StepExecuting, StepVerificationPending,
		StepSucceeded, StepFailed, StepBlocked, StepRetryWait, StepCancelRequested, StepInterrupted,
		StepUnknown, StepCompensating, StepCompensated, StepCompensationFailed:
		return true
	default:
		return false
	}
}
