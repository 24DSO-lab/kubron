// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package orchestration

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

// ChildCanceller delegates to the ordinary Run Engine's cooperative cancellation.
type ChildCanceller interface {
	CancelChild(context.Context, run.Run, Cancellation) error
}

type CancelEngine interface {
	Cancel(context.Context, engine.CancelCommand) (engine.Run, error)
}

type EngineChildCanceller struct{ Engine CancelEngine }

func (c EngineChildCanceller) CancelChild(ctx context.Context, child run.Run, request Cancellation) error {
	if c.Engine == nil || request.Actor.Validate() != nil || request.AuditEventID == "" {
		return ErrInvalid
	}
	sum := sha256.Sum256([]byte(request.AuditEventID + "\x00" + string(child.ID())))
	_, err := c.Engine.Cancel(ctx, engine.CancelCommand{
		Owner: child.Owner(), RunID: string(child.ID()), ExpectedVersion: child.Version(),
		Actor: request.Actor, CommandID: "parent-child-cancel-" + hex.EncodeToString(sum[:]), ReasonCode: "parent_cancelled",
	})
	return err
}
