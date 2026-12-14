// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package plan

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
)

// CatalogAdapter delegates normalization and digesting to Lane A without duplicating its algorithm.
type CatalogAdapter struct{ Catalog *actioncatalog.Catalog }

// ActionFacts resolves the exact trusted Action contract referenced by an already-normalized operation.
// Historical catalogs are intentionally rejected: their incomplete metadata cannot authorize a new Plan.
func (a CatalogAdapter) ActionFacts(operation OperationRef, action ActionRef) (actioncatalog.ActionFacts, error) {
	if a.Catalog == nil || a.Catalog.IsHistorical() {
		return actioncatalog.ActionFacts{}, ErrUnavailable
	}
	facts, err := a.Catalog.ActionFacts(
		actioncatalog.Ref{ID: operation.ID, Version: operation.Version},
		actioncatalog.Ref{ID: action.ID, Version: action.Version},
	)
	if err != nil {
		return actioncatalog.ActionFacts{}, normalize(err)
	}
	if facts.Historical || facts.Operation.ID != operation.ID || facts.Operation.Version != operation.Version ||
		facts.Action.ID != action.ID || facts.Action.Version != action.Version {
		return actioncatalog.ActionFacts{}, ErrUnavailable
	}
	return facts, nil
}

func (a CatalogAdapter) NormalizeOperation(ctx context.Context, operation OperationRef, inputs []ActionInput) (OperationPayload, string, error) {
	if err := ctx.Err(); err != nil {
		return OperationPayload{}, "", err
	}
	if a.Catalog == nil {
		return OperationPayload{}, "", ErrUnavailable
	}
	if a.Catalog.IsHistorical() {
		return OperationPayload{}, "", actioncatalog.ErrHistoricalCatalog
	}
	ref := actioncatalog.Ref{ID: operation.ID, Version: operation.Version}
	op, err := a.Catalog.Operation(ref)
	if err != nil {
		return OperationPayload{}, "", err
	}
	if len(inputs) != len(op.ActionRefs) {
		return OperationPayload{}, "", ErrInvalid
	}
	out := OperationPayload{Operation: operation, Actions: make([]ActionInput, 0, len(inputs))}
	for i, ar := range op.ActionRefs {
		in := inputs[i] //nolint:gosec // G602: len(inputs) == len(op.ActionRefs) is checked above
		if in.Action.ID != ar.ID || in.Action.Version != ar.Version {
			return OperationPayload{}, "", fmt.Errorf("%w: operation action order", ErrInvalid)
		}
		def, err := a.Catalog.Action(ar)
		if err != nil {
			return OperationPayload{}, "", err
		}
		dec := json.NewDecoder(bytes.NewReader(in.CanonicalInputs))
		dec.UseNumber()
		var raw map[string]any
		if err := dec.Decode(&raw); err != nil {
			return OperationPayload{}, "", ErrInvalid
		}
		var extra any
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			return OperationPayload{}, "", ErrInvalid
		}
		// ValidateInput enforces the Action's cross-field rules (e.g. the Scale delta bound) at
		// Plan creation; schema normalization alone does not evaluate them.
		if _, err := a.Catalog.ValidateInput(ar, raw); err != nil {
			return OperationPayload{}, "", err
		}
		values, digest, err := actioncatalog.NormalizeAndDigest(def.InputSchema, raw)
		if err != nil {
			return OperationPayload{}, "", err
		}
		canonical, err := json.Marshal(values)
		if err != nil {
			return OperationPayload{}, "", ErrInvalid
		}
		out.Actions = append(out.Actions, ActionInput{Action: in.Action, SchemaVersion: def.InputSchema.Version, CanonicalInputs: canonical, InputDigest: digest})
	}
	version, err := a.Catalog.Version()
	if err != nil {
		return OperationPayload{}, "", err
	}
	return out, version, nil
}
