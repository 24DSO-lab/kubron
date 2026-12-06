// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"fmt"
	"time"
)

var runTransitions = map[RunState]map[RunState]bool{
	RunQueued: {RunRunning:true, RunBlocked:true, RunExpired:true, RunCancelRequested:true},
	RunRunning: {RunVerifying:true, RunBlocked:true, RunCancelRequested:true, RunInterrupted:true, RunUnknown:true},
	RunVerifying: {RunSucceeded:true, RunPartiallySucceeded:true, RunFailed:true, RunUnknown:true, RunCancelRequested:true},
	RunBlocked: {RunQueued:true},
	RunInterrupted: {RunQueued:true, RunUnknown:true},
	RunUnknown: {RunQueued:true, RunVerifying:true},
	RunCancelRequested: {RunCancelled:true, RunPartiallySucceeded:true, RunUnknown:true, RunVerifying:true, RunFailed:true},
}

var stepTransitions = map[StepState]map[StepState]bool{
	StepPending: {StepClaimed:true, StepBlocked:true, StepCancelRequested:true},
	StepRetryWait: {StepClaimed:true, StepBlocked:true, StepPending:true, StepCancelRequested:true},
	StepClaimed: {StepPreconditionCheck:true, StepPending:true, StepBlocked:true, StepCancelRequested:true},
	StepPreconditionCheck: {StepExecuting:true, StepBlocked:true, StepFailed:true, StepCancelRequested:true},
	StepExecuting: {StepVerificationPending:true, StepFailed:true, StepUnknown:true, StepCancelRequested:true},
	StepVerificationPending: {StepSucceeded:true, StepFailed:true, StepRetryWait:true, StepUnknown:true, StepCancelRequested:true},
	StepBlocked: {StepPending:true, StepCancelRequested:true},
	StepUnknown: {StepSucceeded:true, StepFailed:true, StepRetryWait:true, StepBlocked:true},
	StepInterrupted: {StepUnknown:true, StepPending:true, StepCancelRequested:true},
	StepCancelRequested: {StepSucceeded:true, StepFailed:true, StepUnknown:true},
	// Compensation vocabulary is reserved; Phase 4 has no transition into or out of it.
}

func CanTransitionRun(from, to RunState) bool { return runTransitions[from][to] }
func CanTransitionStep(from, to StepState) bool { return stepTransitions[from][to] }

type RunTransition struct {
	next RunState
	reasonCode string
	at time.Time
}
func NewRunTransition(next RunState, reasonCode string, at time.Time) (RunTransition, error) {
	if next == "" || (reasonCode != "" && !validOpaqueID(reasonCode)) || at.IsZero() {
		return RunTransition{}, ErrInvalid
	}
	return RunTransition{next:next, reasonCode:reasonCode, at:utc(at)}, nil
}
func (t RunTransition) Target() RunState { return t.next }
func (t RunTransition) ReasonCode() string { return t.reasonCode }
func (t RunTransition) At() time.Time { return t.at }

type StepTransition struct {
	next StepState
	reasonCode string
	at time.Time
	nextAttemptAt time.Time
	verificationRef string
	outcomeAuditEventID string
	dispatchCommitted bool
}
func NewStepTransition(next StepState, reasonCode string, at time.Time) (StepTransition, error) {
	if next == "" || (reasonCode != "" && !validOpaqueID(reasonCode)) || at.IsZero() {
		return StepTransition{}, ErrInvalid
	}
	return StepTransition{next:next, reasonCode:reasonCode, at:utc(at)}, nil
}
func (t StepTransition) Target() StepState { return t.next }
func (t StepTransition) ReasonCode() string { return t.reasonCode }
func (t StepTransition) At() time.Time { return t.at }

// Transition applies only a contract-listed transition and never exposes a state setter.
// The repository persists the returned immutable value with ExpectedVersion/CAS and command idempotency.
func (r Run) Transition(expected uint64, transition RunTransition) (Run, error) {
	if expected == 0 || r.version != expected { return Run{}, ErrVersionConflict }
	if !CanTransitionRun(r.state, transition.next) { return Run{}, ErrInvalidTransition }
	if transition.at.Before(r.updatedAt) { return Run{}, fmt.Errorf("%w: non-monotonic run timestamp", ErrInvalid) }
	next := r
	next.state, next.version, next.updatedAt = transition.next, r.version+1, transition.at
	if transition.next == RunRunning && next.startedAt.IsZero() { next.startedAt = transition.at }
	if transition.next.Terminal() { next.finishedAt = transition.at }
	if transition.reasonCode != "" { next.lastErrorCode = transition.reasonCode }
	return next, nil
}

func (s Step) Transition(expected uint64, transition StepTransition) (Step, error) {
	if expected == 0 || s.version != expected { return Step{}, ErrVersionConflict }
	if !CanTransitionStep(s.state, transition.next) { return Step{}, ErrInvalidTransition }
	if transition.at.Before(s.updatedAt) { return Step{}, fmt.Errorf("%w: non-monotonic step timestamp", ErrInvalid) }
	// A dispatched attempt cannot be reset to a pre-dispatch state. This is the key
	// guard preventing arbitrary state changes from hiding an uncertain external outcome.
	if s.dispatchCommitted && (transition.next == StepPending || transition.next == StepClaimed || transition.next == StepRetryWait) {
		return Step{}, ErrInvalidTransition
	}
	next := s
	next.state, next.version, next.updatedAt = transition.next, s.version+1, transition.at
	if transition.next == StepExecuting {
		if !transition.dispatchCommitted { return Step{}, fmt.Errorf("%w: dispatch marker required", ErrInvalid) }
		next.dispatchCommitted = true
		if next.startedAt.IsZero() { next.startedAt = transition.at }
	}
	if transition.next == StepSucceeded || transition.next == StepFailed {
		next.finishedAt = transition.at
	}
	if transition.next == StepRetryWait {
		if transition.nextAttemptAt.IsZero() || !transition.nextAttemptAt.After(transition.at) { return Step{}, ErrInvalid }
		next.nextAttemptAt = utc(transition.nextAttemptAt)
	}
	if transition.verificationRef != "" {
		if !validOpaqueID(transition.verificationRef) { return Step{}, ErrInvalid }
		next.verificationRef = transition.verificationRef
	}
	if transition.outcomeAuditEventID != "" {
		if !validOpaqueID(transition.outcomeAuditEventID) { return Step{}, ErrInvalid }
		next.outcomeAuditEventID = transition.outcomeAuditEventID
	}
	if transition.reasonCode != "" {
		if transition.next == StepUnknown { next.unknownReasonCode = transition.reasonCode } else { next.resultCode = transition.reasonCode }
	}
	if transition.next == StepPending || transition.next == StepBlocked || transition.next == StepCancelRequested {
		next.lease = Lease{}
	}
	return next, nil
}
