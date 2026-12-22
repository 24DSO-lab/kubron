// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package authorization

import (
	"context"
	"errors"

	"github.com/24DSO-lab/kubron/internal/identity"
)

// EvaluatePhase6ProcessingGrant authorizes only the internal permission to process an accepted
// Trigger receipt and create its Autonomous Plan/Run handoff. It deliberately accepts only an
// Organization-owned ServicePrincipal; Source principals, Team principals and users cannot be
// substituted. The normal Evaluator still enforces current identity state, Organization ownership,
// Grant scope/expiry/constraints, Team Delegation where applicable, and Critical Audit.
func EvaluatePhase6ProcessingGrant(ctx context.Context, evaluator Evaluator, principal identity.PrincipalRef,
	organizationID string, target TargetRef) (GrantDecision, error) {
	if evaluator == nil || !identity.ValidID(organizationID) || principal.Validate() != nil ||
		principal.Kind != identity.PrincipalService || principal.OrgID != organizationID || principal.TeamID != "" ||
		target.Validate() != nil {
		return GrantDecision{}, ErrInvalid
	}
	decision, err := evaluator.EvaluateKubronGrant(ctx, GrantRequest{
		Principal: principal, OperationID: ProcessingOperationID, ActionID: ProcessingActionID, Target: target,
	})
	if err != nil {
		return GrantDecision{}, errors.Join(ErrUnavailable, err)
	}
	if !decision.Granted {
		return decision, ErrForbidden
	}
	return decision, nil
}
