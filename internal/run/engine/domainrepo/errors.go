// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo

import (
	"context"
	"errors"
	"fmt"

	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

// mapErr translates persistence/domain errors into the Engine vocabulary while keeping the
// original cause in the chain (both remain matchable with errors.Is). Anything that is not
// recognised is returned unchanged; it is never converted into success.
func mapErr(err error) error {
	if err == nil {
		return nil
	}
	var target error
	switch {
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, run.ErrNotFound):
		target = engine.ErrNotFound
	case errors.Is(err, run.ErrVersionConflict), errors.Is(err, run.ErrIdempotencyConflict), errors.Is(err, run.ErrNotClaimable):
		target = engine.ErrConflict
	case errors.Is(err, run.ErrLeaseLost):
		target = engine.ErrFenced
	case errors.Is(err, run.ErrRunNotDispatchable):
		target = engine.ErrBlocked
	case errors.Is(err, run.ErrOutcomeUnknown), errors.Is(err, run.ErrUnavailable), errors.Is(err, run.ErrAuditUnavailable):
		target = engine.ErrUnknown
	case errors.Is(err, run.ErrInvalid), errors.Is(err, run.ErrInvalidTransition), errors.Is(err, run.ErrPlanMismatch), errors.Is(err, run.ErrForbidden):
		target = engine.ErrIntegrity
	default:
		return err
	}
	if errors.Is(err, target) {
		return err
	}
	return fmt.Errorf("%w: %w", target, err)
}
