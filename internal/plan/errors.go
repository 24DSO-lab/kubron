// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package plan defines immutable planning and append-only approval domain contracts.
// It deliberately has no persistence, transport, Kubernetes, or execution dependencies.
package plan

import "errors"

var (
	ErrInvalid      = errors.New("plan: invalid")
	ErrNotFound     = errors.New("plan: not found")
	ErrConflict     = errors.New("plan: conflict")
	ErrUnavailable  = errors.New("plan: dependency unavailable")
	ErrForbidden    = errors.New("plan: scope forbidden")
	ErrNotCommitted = errors.New("plan: draft is not committed")
	ErrImmutable    = errors.New("plan: committed payload is immutable")
	ErrApproval     = errors.New("plan: approval is not applicable")
)
