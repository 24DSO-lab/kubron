// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package run defines the tenant-scoped Run/Step execution domain.
// It owns state transitions and persistence ports, but no persistence adapter or runtime engine.
package run

import (
	"errors"

	"github.com/24DSO-lab/kubron/internal/apierr"
)

var (
	ErrNotFound            = errors.New("run engine: record not found")
	ErrForbidden           = errors.New("plan: scope forbidden")
	ErrInvalid             = errors.New("plan: invalid")
	ErrInvalidTransition   = errors.New("run engine: integrity validation failed")
	ErrVersionConflict     = errors.New("run engine: concurrent state change")
	ErrIdempotencyConflict = errors.New("plan: conflict")
	ErrLeaseLost           = errors.New("run engine: worker lease fenced")
	ErrNotClaimable        = errors.New("run engine: execution blocked")
	ErrRunNotDispatchable  = errors.New("run engine: run cancellation requested")
	ErrOutcomeUnknown      = apierr.WithCode(apierr.AutonomyUnknownOutcome, errors.New("run engine: outcome unknown"))
	ErrUnavailable         = errors.New("plan: dependency unavailable")
	ErrAuditUnavailable    = errors.New("the critical audit is unavailable")
	ErrPlanMismatch        = errors.New("plan: invalid")
	ErrApprovalPending     = errors.New("plan: approval pending")
)
