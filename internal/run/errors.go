// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package run defines the tenant-scoped Run/Step execution domain.
// It owns state transitions and persistence ports, but no persistence adapter or runtime engine.
package run

import "errors"

var (
	ErrNotFound            = errors.New("run: not found")
	ErrForbidden           = errors.New("run: forbidden")
	ErrInvalid             = errors.New("run: invalid")
	ErrInvalidTransition   = errors.New("run: invalid transition")
	ErrVersionConflict     = errors.New("run: version conflict")
	ErrIdempotencyConflict = errors.New("run: idempotency conflict")
	ErrLeaseLost           = errors.New("run: lease lost")
	ErrNotClaimable        = errors.New("run: step not claimable")
	ErrRunNotDispatchable  = errors.New("run: run not dispatchable")
	ErrOutcomeUnknown      = errors.New("run: outcome unknown")
	ErrUnavailable         = errors.New("run: unavailable")
	ErrAuditUnavailable    = errors.New("run: audit unavailable")
	ErrPlanMismatch        = errors.New("run: committed plan mismatch")
)
