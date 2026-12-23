// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package webphase6

import (
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

// ResolveAutonomousActionMapping turns the accepted Source mapping into the one exact
// Operation and static ActionInput. It deliberately does not inspect the Trigger payload;
// CatalogAdapter remains responsible for complete schema, cross-field and digest validation.
func ResolveAutonomousActionMapping(processing trigger.ProcessingContext) (plan.OperationRef, []plan.ActionInput, error) {
	mapping, err := processing.StaticActionMapping()
	if err != nil {
		return plan.OperationRef{}, nil, err
	}
	inputs, err := mapping.StaticInputs()
	if err != nil {
		return plan.OperationRef{}, nil, err
	}
	return plan.OperationRef{ID: mapping.OperationID, Version: mapping.OperationVersion}, []plan.ActionInput{{
		Action:          plan.ActionRef{ID: mapping.CatalogID, Version: mapping.Version},
		CanonicalInputs: inputs,
	}}, nil
}
