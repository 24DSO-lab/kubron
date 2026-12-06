// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"encoding/json"
	"fmt"
	"time"
)

var runTransitions = map[RunState]map[RunState]bool{
	RunQueued:          {RunRunning: true, RunBlocked: true, RunExpired: true, RunCancelRequested: true},
	RunRunning:         {RunVerifying: true, RunBlocked: true, RunCancelRequested: true, RunInterrupted: true, RunUnknown: true},
	RunVerifying:       {RunSucceeded: true, RunPartiallySucceeded: true, RunFailed: true, RunUnknown: true, RunCancelRequested: true},
	RunBlocked:         {RunQueued: true},
	RunInterrupted:     {RunQueued: true, RunUnknown: true},
	RunUnknown:         {RunQueued: true, RunVerifying: true},
	RunCancelRequested: {RunCancelled: true, RunPartiallySucceeded: true, RunUnknown: true, RunVerifying: true, RunFailed: true},
}

var stepTransitions = map[StepState]map[StepState]bool{
	StepPending:             {StepClaimed: true, StepBlocked: true},
	StepRetryWait:           {StepClaimed: true, StepBlocked: true, StepPending: true},
	StepClaimed:             {StepPreconditionCheck: true, StepPending: true, StepBlocked: true, StepCancelRequested: true},
	StepPreconditionCheck:   {StepExecuting: true, StepBlocked: true, StepFailed: true, StepCancelRequested: true},
	StepExecuting:           {StepVerificationPending: true, StepFailed: true, StepUnknown: true, StepCancelRequested: true},
	StepVerificationPending: {StepSucceeded: true, StepFailed: true, StepRetryWait: true, StepUnknown: true, StepCancelRequested: true},
	StepBlocked:             {StepPending: true},
	StepUnknown:             {StepSucceeded: true, StepFailed: true, StepRetryWait: true, StepBlocked: true},
	StepInterrupted:         {StepUnknown: true, StepPending: true},
	StepCancelRequested:     {StepSucceeded: true, StepFailed: true, StepUnknown: true},
	// Compensation vocabulary is reserved; Phase 4 has no transition into or out of it.
}

func CanTransitionRun(from, to RunState) bool   { return runTransitions[from][to] }
func CanTransitionStep(from, to StepState) bool { return stepTransitions[from][to] }

type RunTransition struct {
	next                 RunState
	reasonCode           string
	at                   time.Time
	recoveryEvidenceRef  string
	recoveryAuditEventID string
	recoveryStepOutcomes []StepOutcome
}

func NewRunTransition(next RunState, reasonCode string, at time.Time) (RunTransition, error) {
	if next == "" || (reasonCode != "" && !validOpaqueID(reasonCode)) || at.IsZero() {
		return RunTransition{}, ErrInvalid
	}
	return RunTransition{next: next, reasonCode: reasonCode, at: utc(at)}, nil
}
func (t RunTransition) Target() RunState   { return t.next }
func (t RunTransition) ReasonCode() string { return t.reasonCode }
func (t RunTransition) At() time.Time      { return t.at }

// WithRecoveryEvidence marks an explicit, audited recovery/resume decision. It is
// required for blocked, interrupted and unknown Runs to re-enter execution/verification.
func (t RunTransition) WithRecoveryEvidence(evidenceRef, auditEventID string, stepOutcomes []StepOutcome) RunTransition {
	if validOpaqueID(evidenceRef) && validOpaqueID(auditEventID) {
		t.recoveryEvidenceRef = evidenceRef
		t.recoveryAuditEventID = auditEventID
		t.recoveryStepOutcomes = append([]StepOutcome(nil), stepOutcomes...)
	}
	return t
}
func (t RunTransition) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Target      RunState  `json:"target"`
		Reason      string    `json:"reason,omitempty"`
		At          time.Time `json:"at"`
		EvidenceRef string    `json:"recovery_evidence_ref,omitempty"`
		AuditID      string        `json:"recovery_audit_event_id,omitempty"`
		StepOutcomes []StepOutcome `json:"recovery_step_outcomes,omitempty"`
	}{t.next, t.reasonCode, t.at, t.recoveryEvidenceRef, t.recoveryAuditEventID, t.recoveryStepOutcomes})
}

type StepTransition struct {
	next                StepState
	reasonCode          string
	at                  time.Time
	nextAttemptAt       time.Time
	verificationRef     string
	outcomeAuditEventID string
	dispatchCommitted   bool
	attempt             *Attempt
	recoveryLease       *Lease
}

func NewStepTransition(next StepState, reasonCode string, at time.Time) (StepTransition, error) {
	if next == "" || (reasonCode != "" && !validOpaqueID(reasonCode)) || at.IsZero() {
		return StepTransition{}, ErrInvalid
	}
	return StepTransition{next: next, reasonCode: reasonCode, at: utc(at)}, nil
}
func (t StepTransition) WithDispatchBoundary(attempt Attempt) StepTransition {
	dispatched, err := attempt.MarkDispatchCommitted(t.at)
	if err == nil {
		t.dispatchCommitted = true
		t.attempt = &dispatched
	}
	return t
}
func (t StepTransition) WithAttemptProviderOutcome(attempt Attempt, outcomeRef, resultCode string) StepTransition {
	updated, err := attempt.WithOutcome(outcomeRef, "", resultCode)
	if err == nil {
		t.attempt = &updated
	}
	return t
}
func (t StepTransition) WithAttemptOutcome(attempt Attempt, outcomeRef, verificationRef, resultCode string) StepTransition {
	var updated Attempt
	var err error
	if attempt.outcomeRef == "" {
		updated, err = attempt.WithOutcome(outcomeRef, "", resultCode)
	} else if attempt.outcomeRef != outcomeRef || attempt.resultCode != resultCode {
		return t
	} else {
		updated = attempt
	}
	if err == nil {
		updated, err = updated.WithVerification(verificationRef)
	}
	if err == nil {
		t.attempt = &updated
	}
	return t
}
func (t StepTransition) Attempt() (Attempt, bool) {
	if t.attempt == nil {
		return Attempt{}, false
	}
	return *t.attempt, true
}
func (t StepTransition) WithRecoveryLease(lease Lease) StepTransition {
	t.recoveryLease = &lease
	return t
}
func (t StepTransition) WithRetryAt(at time.Time) StepTransition { t.nextAttemptAt = utc(at); return t }
func (t StepTransition) WithVerification(ref string, auditEventID string) StepTransition {
	t.verificationRef, t.outcomeAuditEventID = ref, auditEventID
	return t
}
func (t StepTransition) Target() StepState  { return t.next }
func (t StepTransition) ReasonCode() string { return t.reasonCode }
func (t StepTransition) At() time.Time      { return t.at }
func (t StepTransition) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		Target              StepState `json:"target"`
		Reason              string    `json:"reason,omitempty"`
		At                  time.Time `json:"at"`
		NextAttemptAt       time.Time `json:"next_attempt_at,omitempty"`
		VerificationRef     string    `json:"verification_ref,omitempty"`
		OutcomeAuditEventID string    `json:"outcome_audit_event_id,omitempty"`
		DispatchCommitted   bool      `json:"dispatch_committed"`
		Attempt             *Attempt  `json:"attempt,omitempty"`
		RecoveryLease       *Lease    `json:"recovery_lease,omitempty"`
	}{t.next, t.reasonCode, t.at, t.nextAttemptAt, t.verificationRef, t.outcomeAuditEventID, t.dispatchCommitted, t.attempt, t.recoveryLease})
}

// Transition applies only a contract-listed transition and never exposes a state setter.
// The repository persists the returned immutable value with ExpectedVersion/CAS and command idempotency.
func (r Run) Transition(expected uint64, transition RunTransition) (Run, error) {
	if expected == 0 || r.version != expected {
		return Run{}, ErrVersionConflict
	}
	if transition.next == RunCancelRequested {
		return Run{}, ErrInvalidTransition
	}
	if !CanTransitionRun(r.state, transition.next) {
		return Run{}, ErrInvalidTransition
	}
	recoveryRequired := (r.state == RunBlocked && transition.next == RunQueued) ||
		(r.state == RunInterrupted && (transition.next == RunQueued || transition.next == RunUnknown)) ||
		(r.state == RunUnknown && (transition.next == RunQueued || transition.next == RunVerifying))
	if recoveryRequired && (!validOpaqueID(transition.recoveryEvidenceRef) ||
		!validOpaqueID(transition.recoveryAuditEventID) ||
		validateRunRecoveryStepProjection(r.stepIDs, transition.next, transition.recoveryStepOutcomes) != nil ||
		!outcomeSummaryMatchesSteps(r.outcome, transition.recoveryStepOutcomes)) {
		return Run{}, fmt.Errorf("%w: resume requires complete Step projection, fresh validation/reconciliation evidence and audit receipt", ErrInvalid)
	}
	if !recoveryRequired && (transition.recoveryEvidenceRef != "" || transition.recoveryAuditEventID != "" || len(transition.recoveryStepOutcomes) != 0) {
		return Run{}, ErrInvalid
	}
	if transition.at.IsZero() || transition.at.Before(r.updatedAt) {
		return Run{}, fmt.Errorf("%w: non-monotonic run timestamp", ErrInvalid)
	}
	switch transition.next {
	case RunBlocked, RunCancelRequested, RunInterrupted, RunUnknown:
		if transition.reasonCode == "" {
			return Run{}, ErrInvalid
		}
	case RunExpired:
		if transition.at.Before(r.expiresAt) {
			return Run{}, ErrInvalidTransition
		}
	}
	next := r
	next.state, next.version, next.updatedAt = transition.next, r.version+1, transition.at
	if transition.next == RunRunning && next.startedAt.IsZero() {
		next.startedAt = transition.at
	}
	if transition.next.Terminal() {
		next.finishedAt = transition.at
	}
	if transition.next == RunCancelRequested {
		next.cancelRequestedAt = transition.at
		next.cancelReasonCode = transition.reasonCode
	}
	if transition.reasonCode != "" {
		next.lastErrorCode = transition.reasonCode
	}
	if err := validateRunOutcomeTransition(next, transition.next); err != nil {
		return Run{}, err
	}
	return next, nil
}

func (r Run) RequestCancel(expected uint64, reasonCode string, at time.Time) (Run, error) {
	at = utc(at)
	if expected == 0 || r.version != expected {
		return Run{}, ErrVersionConflict
	}
	if !validOpaqueID(reasonCode) || at.IsZero() || at.Before(r.updatedAt) ||
		!CanTransitionRun(r.state, RunCancelRequested) {
		return Run{}, ErrInvalidTransition
	}
	next := r
	next.state = RunCancelRequested
	next.version++
	next.updatedAt = at
	next.cancelRequestedAt = at
	next.cancelReasonCode = reasonCode
	return next, nil
}

func (r Run) UpdateOutcomeSummary(expected uint64, summary OutcomeSummary, at time.Time) (Run, error) {
	if expected == 0 || r.version != expected {
		return Run{}, ErrVersionConflict
	}
	switch r.state {
	case RunRunning, RunVerifying, RunCancelRequested, RunBlocked, RunInterrupted, RunUnknown:
	default:
		return Run{}, ErrInvalid
	}
	if summary.Total() > len(r.stepIDs) || summary.hasUnknown != (summary.unknown > 0) || at.IsZero() || utc(at).Before(r.updatedAt) {
		return Run{}, ErrInvalid
	}
	next := r
	next.outcome = summary
	next.version++
	next.updatedAt = utc(at)
	return next, nil
}

// UpdateOutcomeSummaryFromSteps derives aggregate counts from the exact immutable Step
// projection. It rejects duplicate, missing, foreign or mismatched Step records.
func (r Run) UpdateOutcomeSummaryFromSteps(expected uint64, steps []Step, at time.Time) (Run, error) {
	if len(steps) != len(r.stepIDs) {
		return Run{}, ErrInvalid
	}
	expectedIDs := make(map[StepID]struct{}, len(r.stepIDs))
	for _, id := range r.stepIDs {
		expectedIDs[id] = struct{}{}
	}
	seen := make(map[StepID]struct{}, len(steps))
	counts := map[StepState]int{}
	for _, step := range steps {
		if step.runID != r.id || !step.owner.Equal(r.owner) || step.version == 0 {
			return Run{}, ErrInvalid
		}
		if _, ok := expectedIDs[step.id]; !ok {
			return Run{}, ErrInvalid
		}
		if _, ok := seen[step.id]; ok {
			return Run{}, ErrInvalid
		}
		seen[step.id] = struct{}{}
		if !validStepState(step.state) {
			return Run{}, ErrInvalid
		}
		counts[step.state]++
	}
	summary, err := NewOutcomeSummary(counts[StepSucceeded], counts[StepFailed], counts[StepBlocked], counts[StepUnknown])
	if err != nil {
		return Run{}, err
	}
	return r.UpdateOutcomeSummary(expected, summary, at)
}

func outcomeSummaryMatchesSteps(summary OutcomeSummary, outcomes []StepOutcome) bool {
	counts := map[StepState]int{}
	for _, outcome := range outcomes {
		counts[outcome.State]++
	}
	return summary.Succeeded() == counts[StepSucceeded] && summary.Failed() == counts[StepFailed] &&
		summary.Blocked() == counts[StepBlocked] && summary.Unknown() == counts[StepUnknown]
}

func validateRunRecoveryStepProjection(stepIDs []StepID, target RunState, outcomes []StepOutcome) error {
	if len(stepIDs) == 0 || len(outcomes) != len(stepIDs) {
		return ErrInvalid
	}
	expected := make(map[StepID]struct{}, len(stepIDs))
	for _, id := range stepIDs {
		expected[id] = struct{}{}
	}
	seen := make(map[StepID]struct{}, len(outcomes))
	unknown := 0
	for _, outcome := range outcomes {
		if _, ok := expected[outcome.StepID]; !ok || outcome.ExpectedVersion == 0 || !validStepState(outcome.State) {
			return ErrInvalid
		}
		if _, ok := seen[outcome.StepID]; ok {
			return ErrInvalid
		}
		seen[outcome.StepID] = struct{}{}
		if outcome.State == StepUnknown {
			unknown++
		}
		switch target {
		case RunQueued:
			switch outcome.State {
			case StepPending, StepBlocked, StepSucceeded, StepFailed:
			default:
				return ErrInvalid
			}
		case RunVerifying:
			switch outcome.State {
			case StepSucceeded, StepFailed, StepBlocked:
			default:
				return ErrInvalid
			}
		case RunUnknown:
			switch outcome.State {
			case StepPending, StepBlocked, StepSucceeded, StepFailed, StepRetryWait, StepUnknown:
			default:
				return ErrInvalid
			}
		default:
			return ErrInvalid
		}
	}
	if target == RunUnknown && unknown == 0 {
		return ErrInvalid
	}
	return nil
}

func validateRunOutcomeTransition(r Run, target RunState) error {
	total := len(r.stepIDs)
	s := r.outcome
	cancelled := !r.cancelRequestedAt.IsZero()
	switch target {
	case RunSucceeded:
		if s.succeeded != total || s.failed+s.blocked+s.unknown != 0 {
			return ErrInvalidTransition
		}
	case RunPartiallySucceeded:
		if s.succeeded == 0 || s.unknown != 0 {
			return ErrInvalidTransition
		}
		if cancelled {
			if s.Total() > total {
				return ErrInvalidTransition
			}
		} else if s.failed+s.blocked == 0 || s.Total() != total {
			return ErrInvalidTransition
		}
	case RunFailed:
		if s.succeeded != 0 || s.failed == 0 || s.unknown != 0 {
			return ErrInvalidTransition
		}
		if cancelled {
			if s.Total() > total {
				return ErrInvalidTransition
			}
		} else if s.blocked != 0 || s.failed != total {
			return ErrInvalidTransition
		}
	case RunCancelled:
		if r.state != RunCancelRequested || s.succeeded+s.failed+s.unknown != 0 {
			return ErrInvalidTransition
		}
	case RunUnknown:
		if s.unknown == 0 {
			return ErrInvalidTransition
		}
	case RunVerifying:
		if s.unknown != 0 || s.Total() > total {
			return ErrInvalidTransition
		}
	case RunQueued:
		if s.unknown != 0 {
			return ErrInvalidTransition
		}
	}
	return nil
}

func (s Step) RequestCancel(expected uint64, worker WorkerID, fencingToken, leaseRevision uint64, at time.Time) (Step, error) {
	at = utc(at)
	if expected == 0 || s.version != expected {
		return Step{}, ErrVersionConflict
	}
	if at.IsZero() || at.Before(s.updatedAt) || !CanTransitionStep(s.state, StepCancelRequested) {
		return Step{}, ErrInvalidTransition
	}
	requiresLease := s.state == StepClaimed || s.state == StepPreconditionCheck ||
		s.state == StepExecuting || s.state == StepVerificationPending
	if requiresLease {
		if s.lease.Empty() || worker != s.lease.owner || fencingToken != s.lease.fencing ||
			leaseRevision != s.lease.revision || !at.Before(s.lease.expiresAt) {
			return Step{}, ErrLeaseLost
		}
	} else if worker != "" || fencingToken != 0 || leaseRevision != 0 {
		return Step{}, ErrInvalid
	}
	next := s
	next.state = StepCancelRequested
	next.version++
	next.updatedAt = at
	if !next.dispatchCommitted {
		next.lease = Lease{}
		next.finishedAt = at
	}
	return next, nil
}

func (s Step) Transition(expected uint64, transition StepTransition) (Step, error) {
	if expected == 0 || s.version != expected {
		return Step{}, ErrVersionConflict
	}
	if transition.next == StepCancelRequested || transition.next == StepClaimed {
		return Step{}, ErrInvalidTransition
	}
	if s.state == StepCancelRequested && !s.dispatchCommitted {
		return Step{}, ErrInvalidTransition
	}
	if !CanTransitionStep(s.state, transition.next) {
		return Step{}, ErrInvalidTransition
	}
	recoveredCancellation := false
	if s.lease.purpose == LeaseExecution {
		switch transition.next {
		case StepPreconditionCheck, StepBlocked, StepFailed, StepVerificationPending, StepSucceeded, StepUnknown, StepRetryWait:
			expiredCancelReconciliation := s.state == StepCancelRequested && s.dispatchCommitted &&
				(transition.next == StepSucceeded || transition.next == StepFailed || transition.next == StepUnknown) &&
				!transition.at.Before(s.lease.expiresAt) && transition.recoveryLease != nil
			if !transition.at.Before(s.lease.expiresAt) && !expiredCancelReconciliation {
				return Step{}, ErrLeaseLost
			}
		}
	}
	if s.state == StepCancelRequested && s.dispatchCommitted &&
		(transition.next == StepSucceeded || transition.next == StepFailed || transition.next == StepUnknown) {
		if !s.lease.Empty() && transition.at.Before(s.lease.expiresAt) {
			if transition.recoveryLease != nil {
				return Step{}, ErrInvalid
			}
		} else if transition.recoveryLease == nil || transition.recoveryLease.purpose != LeaseReconciliation ||
			!validOpaqueID(string(transition.recoveryLease.owner)) || !transition.at.Before(transition.recoveryLease.expiresAt) ||
			transition.recoveryLease.fencing <= s.lastFencingToken || transition.recoveryLease.revision <= s.lastLeaseRevision {
			return Step{}, ErrLeaseLost
		} else {
			recoveredCancellation = true
		}
	}
	if transition.at.IsZero() || transition.at.Before(s.updatedAt) {
		return Step{}, fmt.Errorf("%w: non-monotonic step timestamp", ErrInvalid)
	}
	switch transition.next {
	case StepFailed, StepBlocked, StepRetryWait, StepCancelRequested, StepUnknown, StepInterrupted:
		if transition.reasonCode == "" {
			return Step{}, ErrInvalid
		}
	}
	if s.dispatchCommitted && (transition.next == StepPending || transition.next == StepClaimed) {
		return Step{}, ErrInvalidTransition
	}
	if s.state == StepClaimed && transition.next == StepPending {
		if s.lease.Empty() || transition.at.Before(s.lease.expiresAt) || s.dispatchCommitted {
			return Step{}, ErrLeaseLost
		}
	}
	if s.state == StepRetryWait && transition.next == StepPending {
		if s.nextAttemptAt.IsZero() || transition.at.Before(s.nextAttemptAt) {
			return Step{}, ErrNotClaimable
		}
	}
	if (s.dispatchCommitted || s.state == StepUnknown) && transition.next == StepRetryWait &&
		(transition.attempt == nil || transition.attempt.id != s.lastAttemptID ||
			transition.attempt.dispatchCommittedAt.IsZero() || !validOpaqueID(transition.attempt.outcomeRef) ||
			!validOpaqueID(transition.attempt.verificationRef) ||
			!validOpaqueID(transition.verificationRef) || !validOpaqueID(transition.outcomeAuditEventID)) {
		return Step{}, fmt.Errorf("%w: retry requires reconciliation evidence and audit receipt", ErrInvalid)
	}
	if transition.next == StepInterrupted {
		if !validOpaqueID(transition.verificationRef) || !validOpaqueID(transition.outcomeAuditEventID) {
			return Step{}, fmt.Errorf("%w: interrupted classification requires evidence and audit receipt", ErrInvalid)
		}
		if s.lease.Empty() || s.lease.purpose != LeaseExecution || transition.at.Before(s.lease.expiresAt) {
			return Step{}, ErrLeaseLost
		}
		if transition.recoveryLease == nil || transition.recoveryLease.purpose != LeaseReconciliation ||
			!validOpaqueID(string(transition.recoveryLease.owner)) || !transition.at.Before(transition.recoveryLease.expiresAt) ||
			transition.recoveryLease.fencing <= s.lastFencingToken || transition.recoveryLease.revision <= s.lastLeaseRevision {
			return Step{}, ErrLeaseLost
		}
	}
	if s.state == StepBlocked && transition.next == StepPending &&
		(!validOpaqueID(transition.verificationRef) || !validOpaqueID(transition.outcomeAuditEventID)) {
		return Step{}, fmt.Errorf("%w: blocked resume requires fresh validation evidence and audit receipt", ErrInvalid)
	}
	if s.state == StepInterrupted {
		if s.lease.purpose != LeaseReconciliation || !transition.at.Before(s.lease.expiresAt) {
			return Step{}, ErrLeaseLost
		}
		if transition.next == StepPending && s.dispatchCommitted {
			return Step{}, ErrInvalidTransition
		}
		if transition.next == StepPending &&
			(!validOpaqueID(transition.verificationRef) || !validOpaqueID(transition.outcomeAuditEventID)) {
			return Step{}, fmt.Errorf("%w: pending recovery requires evidence and audit receipt", ErrInvalid)
		}
		if transition.next == StepUnknown && !s.dispatchCommitted {
			return Step{}, ErrInvalidTransition
		}
	}
	if s.state == StepUnknown {
		switch transition.next {
		case StepBlocked, StepSucceeded, StepFailed, StepRetryWait:
			if transition.recoveryLease == nil || transition.recoveryLease.purpose != LeaseReconciliation ||
				!validOpaqueID(string(transition.recoveryLease.owner)) ||
				!transition.at.Before(transition.recoveryLease.expiresAt) ||
				transition.recoveryLease.fencing <= s.lastFencingToken ||
				transition.recoveryLease.revision <= s.lastLeaseRevision {
				return Step{}, ErrLeaseLost
			}
		}
	}
	if transition.next == StepExecuting && (!transition.dispatchCommitted || transition.attempt == nil ||
		transition.attempt.id != s.lastAttemptID || transition.attempt.stepID != s.id ||
		transition.attempt.workerID != s.lease.owner || transition.attempt.fencingToken != s.lease.fencing ||
		s.lease.purpose != LeaseExecution || !transition.attempt.dispatchCommittedAt.Equal(transition.at) ||
		!transition.at.Before(s.lease.expiresAt) || !validOpaqueID(s.intentAuditEventID) ||
		!validOpaqueID(string(s.lastAttemptID))) {
		return Step{}, fmt.Errorf("%w: durable intent and dispatch marker required", ErrInvalid)
	}
	if transition.next == StepVerificationPending && s.dispatchCommitted &&
		(transition.attempt == nil || transition.attempt.id != s.lastAttemptID ||
			transition.attempt.dispatchCommittedAt.IsZero() || !validOpaqueID(transition.attempt.outcomeRef) ||
			transition.attempt.verificationRef != "") {
		return Step{}, fmt.Errorf("%w: provider outcome reference required", ErrInvalid)
	}
	if (transition.next == StepSucceeded || transition.next == StepFailed) && (s.dispatchCommitted || s.state == StepUnknown) {
		if transition.attempt == nil || transition.attempt.id != s.lastAttemptID ||
			transition.attempt.dispatchCommittedAt.IsZero() || !validOpaqueID(transition.attempt.outcomeRef) ||
			!validOpaqueID(transition.verificationRef) || transition.attempt.verificationRef != transition.verificationRef ||
			!validOpaqueID(transition.outcomeAuditEventID) {
			return Step{}, fmt.Errorf("%w: verified outcome and audit receipt required", ErrInvalid)
		}
	}
	if s.state == StepCancelRequested && !s.dispatchCommitted &&
		(transition.next == StepSucceeded || transition.next == StepFailed || transition.next == StepUnknown) {
		return Step{}, ErrInvalidTransition
	}
	if s.state == StepUnknown && transition.next == StepBlocked &&
		(!validOpaqueID(transition.verificationRef) || !validOpaqueID(transition.outcomeAuditEventID)) {
		return Step{}, fmt.Errorf("%w: blocking unknown requires reconciliation evidence", ErrInvalid)
	}
	next := s
	next.state, next.version, next.updatedAt = transition.next, s.version+1, transition.at
	if transition.next == StepUnknown {
		if transition.reasonCode == "" || !validOpaqueID(transition.verificationRef) ||
			!validOpaqueID(transition.outcomeAuditEventID) {
			return Step{}, fmt.Errorf("%w: unknown outcome requires reconciliation evidence and audit receipt", ErrInvalid)
		}
	}
	if transition.attempt != nil && transition.next != StepExecuting {
		attempt := transition.attempt
		if attempt.id != s.lastAttemptID || attempt.stepID != s.id ||
			attempt.number != s.attempt || attempt.actionID != s.actionID ||
			attempt.actionVersion != s.actionVersion || attempt.inputDigest != s.inputDigest ||
			attempt.fencingToken == 0 || attempt.dispatchCommittedAt.IsZero() {
			return Step{}, ErrInvalid
		}
		// Once a Step is classified unknown, its execution lease is deliberately cleared.
		// The immutable Attempt still proves the original execution fence; the repository
		// separately validates the current reconciliation lease on the command.
		if !s.lease.Empty() && (attempt.workerID != s.lease.owner || attempt.fencingToken != s.lease.fencing) {
			return Step{}, ErrLeaseLost
		}
	}
	if transition.next == StepInterrupted {
		next.lease = *transition.recoveryLease
		next.lastFencingToken = transition.recoveryLease.fencing
		next.lastLeaseRevision = transition.recoveryLease.revision
	}
	if s.state == StepUnknown && transition.recoveryLease != nil {
		next.lastFencingToken = transition.recoveryLease.fencing
		next.lastLeaseRevision = transition.recoveryLease.revision
	}
	if recoveredCancellation {
		next.lastFencingToken = transition.recoveryLease.fencing
		next.lastLeaseRevision = transition.recoveryLease.revision
	}
	if transition.next == StepExecuting {
		next.dispatchCommitted = true
		if next.startedAt.IsZero() {
			next.startedAt = transition.at
		}
	}
	if transition.next == StepSucceeded || transition.next == StepFailed {
		next.finishedAt = transition.at
	}
	if transition.next == StepRetryWait {
		if transition.nextAttemptAt.IsZero() || !transition.nextAttemptAt.After(transition.at) {
			return Step{}, ErrInvalid
		}
		next.nextAttemptAt = utc(transition.nextAttemptAt)
		next.dispatchCommitted = false
	}
	if s.state == StepUnknown && transition.next == StepBlocked {
		next.dispatchCommitted = false
	}
	if transition.next == StepBlocked && s.state == StepUnknown {
		next.dispatchCommitted = false
	}
	if transition.verificationRef != "" {
		next.verificationRef = transition.verificationRef
	}
	if transition.outcomeAuditEventID != "" {
		next.outcomeAuditEventID = transition.outcomeAuditEventID
	}
	if transition.reasonCode != "" {
		if transition.next == StepUnknown {
			next.unknownReasonCode = transition.reasonCode
		} else {
			next.resultCode = transition.reasonCode
		}
	}
	switch transition.next {
	case StepPending, StepBlocked, StepSucceeded, StepFailed, StepUnknown, StepRetryWait:
		next.lease = Lease{}
	case StepCancelRequested:
		if !next.dispatchCommitted {
			next.lease = Lease{}
		}
	}
	return next, nil
}
