// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"time"

	"github.com/24DSO-lab/kubron/internal/parentfence"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/jackc/pgx/v5"
)

// lockParentChildFence holds a shared parent lock through child dispatch.
// Cancellation takes the exclusive parent lock in the same database.
func lockParentChildFence(ctx context.Context, tx pgx.Tx, owner run.OwnerScope, key run.IdempotencyKey) error {
	return lockParentFence(ctx, tx, owner, key, false)
}

func lockParentChildCreationFence(ctx context.Context, tx pgx.Tx, owner run.OwnerScope, key run.IdempotencyKey) error {
	return lockParentFence(ctx, tx, owner, key, true)
}

func lockParentFence(ctx context.Context, tx pgx.Tx, owner run.OwnerScope, key run.IdempotencyKey, creating bool) error {
	if !parentfence.IsChild(key) {
		return nil
	}
	filter, err := json.Marshal([]map[string]string{{"key": string(key)}})
	if err != nil {
		return run.ErrUnavailable
	}
	rows, err := tx.Query(ctx, `SELECT snapshot FROM durable_parent_runs WHERE snapshot->'child_intents' @> $1::jsonb FOR SHARE`, filter)
	if err != nil {
		return run.ErrUnavailable
	}
	var snapshots [][]byte
	for rows.Next() {
		var raw []byte
		if rows.Scan(&raw) != nil {
			rows.Close()
			return run.ErrUnavailable
		}
		snapshots = append(snapshots, raw)
	}
	rows.Close()
	if rows.Err() != nil {
		return run.ErrUnavailable
	}
	if len(snapshots) != 1 {
		return run.ErrRunNotDispatchable
	}
	if creating {
		var now time.Time
		if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
			return run.ErrUnavailable
		}
		return parentfence.CheckCreation(ctx, snapshots[0], owner, key, now)
	}
	return parentfence.Check(snapshots[0], owner, key)
}
