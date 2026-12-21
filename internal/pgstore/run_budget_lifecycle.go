// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// The functions below are the Lane D handoff for the Engine's Budget lifecycle. They add no ledger,
// table or accounting rule: every state change is performed by the existing Lane B reserve/settle
// code, in a transaction that reads its time from PostgreSQL so that clock skew between the
// application and the database can never reorder reservation transitions.

// ReserveAtDatabaseTime creates or replays the reservations of cmd in one transaction. The Budget
// window is derived from PostgreSQL clock_timestamp(); cmd.At is ignored.
func (r *BudgetRepositories) ReserveAtDatabaseTime(ctx context.Context, cmd guardrails.ReservationCommand) (guardrails.ReservationReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
	}
	var out guardrails.ReservationReceipt
	err := pgx.BeginFunc(ctx, r.s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = r.ReserveInTransactionAtDatabaseTime(ctx, tx, cmd)
		return err
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapBudgetError(err)
	}
	return out, nil
}

// SettleAtDatabaseTime applies one settlement in one transaction using the PostgreSQL clock.
// Settlement is idempotent per reservation: a replay returns Replayed and changes nothing.
func (r *BudgetRepositories) SettleAtDatabaseTime(ctx context.Context, cmd guardrails.SettlementCommand) (guardrails.ReservationReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
	}
	var out guardrails.ReservationReceipt
	err := pgx.BeginFunc(ctx, r.s.pool, func(tx pgx.Tx) error {
		now, err := ReadDatabaseTimeTx(ctx, tx)
		if err != nil {
			return err
		}
		cmd.At = now
		out, err = r.SettleInTransaction(ctx, tx, cmd)
		return err
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapBudgetError(err)
	}
	return out, nil
}

// RunReservationKeys lists the keys of every reservation durably bound to one Run: Attempt-bound
// Action-attempt reservations and Run-level held dimensions. The result is only a way to address
// rows that already exist; it grants nothing and never creates a reservation.
func (r *BudgetRepositories) RunReservationKeys(ctx context.Context, runOwner autonomy.OwnerScope, runID string) ([]guardrails.ReservationKey, error) {
	if r == nil || r.s == nil || r.s.pool == nil {
		return nil, guardrails.ErrUnavailable
	}
	if runOwner.Validate() != nil || runOwner.OrganizationID != r.s.orgID || runID == "" {
		return nil, guardrails.ErrInvalid
	}
	rows, err := r.s.pool.Query(ctx, `SELECT organization_id,owner_kind,owner_org_id,owner_team_id,plan_id,plan_digest,run_id,step_id,attempt_id,
		budget_id,budget_revision,dimension,action_id,action_version,target_digest
		FROM autonomy_budget_reservations WHERE organization_id=$1 AND run_owner_scope_key=$2 AND run_id=$3`,
		runOwner.OrganizationID, budgetOwnerKey(runOwner.Kind, runOwner.OrganizationID, runOwner.TeamID), runID)
	if err != nil {
		return nil, guardrails.ErrUnavailable
	}
	defer rows.Close()
	var keys []guardrails.ReservationKey
	for rows.Next() {
		var k guardrails.ReservationKey
		var ownerKind, dimension string
		var revision, actionVersion int64
		var actionID string
		if err := rows.Scan(&k.OrganizationID, &ownerKind, &k.Owner.OrganizationID, &k.Owner.TeamID, &k.PlanID, &k.PlanDigest, &k.RunID,
			&k.StepID, &k.AttemptID, &k.BudgetID, &revision, &dimension, &actionID, &actionVersion, &k.TargetDigest); err != nil || revision <= 0 {
			return nil, guardrails.ErrUnavailable
		}
		k.Owner.Kind = autonomy.OwnerKind(ownerKind)
		k.RunOwner = runOwner
		k.BudgetRevision = uint64(revision)
		k.Dimension = autonomy.BudgetDimension(dimension)
		if actionVersion > 0 {
			k.Action = autonomy.ActionRef{ID: actionID, Version: uint64(actionVersion)}
		}
		if k.Validate() != nil {
			return nil, guardrails.ErrUnavailable
		}
		keys = append(keys, k)
	}
	if rows.Err() != nil {
		return nil, guardrails.ErrUnavailable
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].Canonical() < keys[j].Canonical() })
	return keys, nil
}
