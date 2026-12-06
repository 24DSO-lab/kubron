// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"fmt"
	"time"
)

// Claim is the domain-side validation for an atomic repository ClaimStep operation.
// A claim reserves a new append-only attempt and advances the per-Step fencing token.
func (s Step) Claim(expectedVersion uint64, worker WorkerID, expiresAt, now time.Time, runState RunState, purpose LeasePurpose) (Step, error) {
	now = utc(now)
	if now.IsZero() {
		return Step{}, ErrInvalid
	}
	if expectedVersion == 0 || s.version != expectedVersion {
		return Step{}, ErrVersionConflict
	}
	if runState != RunQueued && runState != RunRunning {
		return Step{}, ErrRunNotDispatchable
	}
	if !validOpaqueID(string(worker)) || expiresAt.IsZero() || !utc(expiresAt).After(now) ||
		purpose != LeaseExecution {
		return Step{}, ErrInvalid
	}
	if s.state != StepPending && s.state != StepRetryWait {
		return Step{}, ErrNotClaimable
	}
	if s.dispatchCommitted {
		return Step{}, ErrNotClaimable
	}
	if !s.lease.Empty() && now.Before(s.lease.expiresAt) {
		return Step{}, ErrNotClaimable
	}
	if s.state == StepRetryWait && (s.nextAttemptAt.IsZero() || now.Before(s.nextAttemptAt)) {
		return Step{}, ErrNotClaimable
	}
	if purpose == LeaseExecution && (s.state == StepUnknown || s.state == StepInterrupted) {
		return Step{}, ErrNotClaimable
	}
	next := s
	token := s.lastFencingToken + 1
	revision := s.lastLeaseRevision + 1
	lease, err := NewLease(worker, expiresAt, token, revision, purpose)
	if err != nil {
		return Step{}, err
	}
	next.lease = lease
	next.lastFencingToken = token
	next.lastLeaseRevision = revision
	next.state = StepClaimed
	next.version++
	next.attempt++
	next.updatedAt = now
	next.nextAttemptAt = time.Time{}
	next.dispatchCommitted = false
	next.intentAuditEventID = ""
	next.outcomeAuditEventID = ""
	next.lastAttemptID = ""
	next.verificationRef = ""
	next.resultCode = ""
	next.unknownReasonCode = ""
	next.verificationRef = ""
	next.resultCode = ""
	return next, nil
}

// RenewLease changes lease metadata only. It never revives an expired lease and never
// changes the Step domain version or fencing token.
func (s Step) RenewLease(worker WorkerID, fencingToken, expectedLeaseRevision uint64, expiresAt, now time.Time) (Step, error) {
	now = utc(now)
	if now.IsZero() { return Step{},ErrInvalid }
	if s.lease.Empty() || s.lease.owner != worker || s.lease.fencing != fencingToken ||
		s.lease.revision != expectedLeaseRevision || !now.Before(s.lease.expiresAt) {
		return Step{}, ErrLeaseLost
	}
	if expiresAt.IsZero() || !utc(expiresAt).After(now) || !utc(expiresAt).After(s.lease.expiresAt) {
		return Step{}, ErrInvalid
	}
	next := s
	next.lease.expiresAt = utc(expiresAt)
	next.lease.revision++
	next.lastLeaseRevision = next.lease.revision
	return next, nil
}

// NewAttempt creates the immutable intent record for the attempt reserved by Claim.
// The repository appends it atomically with the Step intent marker.
func NewAttempt(step Step, id AttemptID, worker WorkerID, fencingToken uint64, intentAt time.Time) (Attempt, error) {
	intentAt = utc(intentAt)
	if intentAt.IsZero() {
		return Attempt{}, ErrInvalid
	}
	if step.state != StepPreconditionCheck || step.attempt == 0 || !validOpaqueID(string(id)) ||
		!validOpaqueID(string(worker)) || step.lease.Empty() || step.lease.owner != worker ||
		step.lease.fencing != fencingToken || step.lease.purpose != LeaseExecution ||
		!intentAt.Before(step.lease.expiresAt) || intentAt.Before(step.updatedAt) {
		return Attempt{}, ErrLeaseLost
	}
	return Attempt{id: id, stepID: step.id, number: step.attempt, actionID: step.actionID,
		actionVersion: step.actionVersion, inputDigest: step.inputDigest, workerID: worker,
		fencingToken: fencingToken, intentAt: intentAt}, nil
}

// RecordIntent binds a claimed Step to its append-only Attempt and durable Critical Audit intent.
// It is a versioned mutation, separate from the later executing/dispatch-boundary transition.
func (s Step) RecordIntent(expectedVersion uint64, attempt Attempt, auditEventID string, now time.Time) (Step, error) {
	now = utc(now)
	if now.IsZero() { return Step{},ErrInvalid }
	if expectedVersion == 0 || s.version != expectedVersion {
		return Step{}, ErrVersionConflict
	}
	if s.state != StepPreconditionCheck || s.lease.Empty() || !now.Before(s.lease.expiresAt) ||
		attempt.stepID != s.id || attempt.number != s.attempt || attempt.actionID != s.actionID ||
		attempt.actionVersion != s.actionVersion || attempt.inputDigest != s.inputDigest ||
		attempt.workerID != s.lease.owner || attempt.fencingToken != s.lease.fencing ||
		!attempt.dispatchCommittedAt.IsZero() || attempt.intentAt.After(now) || attempt.intentAt.Before(s.updatedAt) ||
		!validOpaqueID(string(attempt.id)) || !validOpaqueID(auditEventID) || !now.Before(s.lease.expiresAt) || now.Before(s.updatedAt) {
		return Step{}, fmt.Errorf("%w: step intent binding", ErrInvalid)
	}
	if s.intentAuditEventID != "" || s.lastAttemptID != "" {
		return Step{}, ErrInvalidTransition
	}
	next := s
	next.intentAuditEventID = auditEventID
	next.lastAttemptID = attempt.id
	next.version++
	next.updatedAt = now
	return next, nil
}
