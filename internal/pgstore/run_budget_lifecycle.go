// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"sort"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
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

// reserveAutonomousRunBudgetTx binds Run-creation Budget dimensions to the immutable Plan
// (runs_per_window, concurrent_runs, unique_targets and minimum_interval) and writes them in
// the same PostgreSQL transaction as the Run and Step manifest. A failure
// aborts Run creation; no post-commit reservation window is permitted.
func reserveAutonomousRunBudgetTx(ctx context.Context, tx pgx.Tx, req runDomain.CreateRunRequest, ledger *BudgetRepositories) error {
	p := req.Plan
	auto := p.Payload.Autonomous
	if auto == nil {
		if req.Autonomous != nil {
			return runDomain.ErrPlanMismatch
		}
		return nil
	}
	binding := req.Autonomous
	if binding == nil || !p.Owner.Equal(req.Run.Owner()) || req.Run.PlanID() != p.ID || req.Run.PlanDigest() != runDomain.Digest(p.Digest) ||
		binding.SourceID != auto.Source.ID || binding.SourceRevision != auto.Source.Revision ||
		binding.MappingDigest != auto.Source.MappingDigest || binding.ReceiptID != auto.Receipt.ID ||
		binding.ReceiptDigest != auto.Receipt.Digest || binding.FencingEpoch != auto.Receipt.FencingEpoch ||
		binding.Processor != auto.ProcessorPrincipal || p.Payload.Policy.Effective == nil {
		return runDomain.ErrPlanMismatch
	}
	if ledger == nil {
		return runDomain.ErrUnavailable
	}
	if len(p.Payload.Operation.Actions) != 1 {
		return runDomain.ErrPlanMismatch
	}
	owner := autonomy.OwnerScope{Kind: autonomy.OwnerKind(p.Owner.Kind), OrganizationID: p.Owner.OrganizationID, TeamID: p.Owner.TeamID}
	if owner.Validate() != nil {
		return runDomain.ErrPlanMismatch
	}
	target := guardrails.TargetIdentity{ClusterID: auto.Target.ClusterID, APIGroup: auto.Target.APIGroup, APIVersion: auto.Target.APIVersion,
		Kind: auto.Target.Kind, APIResource: auto.Target.APIResource, Namespace: auto.Target.Namespace, Name: auto.Target.Name, UID: auto.Target.UID}
	if target.Validate() != nil {
		return runDomain.ErrPlanMismatch
	}
	action := p.Payload.Operation.Actions[0].Action
	actionRef := autonomy.ActionRef{ID: action.ID, Version: action.Version}
	if actionRef.Validate() != nil {
		return runDomain.ErrPlanMismatch
	}
	bySourceRevision := make(map[uint64][]guardrails.BudgetCharge)
	targetDigest, err := target.Digest()
	if err != nil {
		return runDomain.ErrPlanMismatch
	}
	for _, rule := range p.Payload.Policy.Effective.BudgetRules {
		switch rule.Dimension {
		case autonomy.BudgetRunsPerWindow, autonomy.BudgetConcurrentRuns, autonomy.BudgetUniqueTargets, autonomy.BudgetMinimumInterval:
		case autonomy.BudgetActionAttempts:
			continue // Reserved at the exact Attempt dispatch boundary.
		case autonomy.BudgetBlastRadius:
			return runDomain.ErrUnavailable // Requires fresh, Action-specific ImpactEvidence.
		default:
			return runDomain.ErrPlanMismatch
		}
		if rule.Validate() != nil || rule.Scope.Kind == autonomy.ScopeTargetGroup {
			return runDomain.ErrPlanMismatch
		}
		// ReservationCommand has one revision slot. Pin the rule's source revision here;
		// the immutable Rule snapshot retains the full Policy/Profile references.
		sourceRevision := rule.PolicyRevision
		if sourceRevision == 0 {
			sourceRevision = rule.ProfileRevision
		}
		if sourceRevision == 0 {
			return runDomain.ErrPlanMismatch
		}
		charge := guardrails.BudgetCharge{Rule: rule, Amount: 1}
		switch rule.Dimension {
		case autonomy.BudgetUniqueTargets:
			charge.TargetDigest = targetDigest
		case autonomy.BudgetMinimumInterval:
			charge.Frequency = guardrails.FrequencyIdentity{SourceID: auto.Source.ID, Owner: rule.Owner, Action: actionRef}
		}
		bySourceRevision[sourceRevision] = append(bySourceRevision[sourceRevision], charge)
	}
	if len(bySourceRevision) == 0 {
		return nil
	}
	revisions := make([]uint64, 0, len(bySourceRevision))
	for revision := range bySourceRevision {
		revisions = append(revisions, revision)
	}
	sort.Slice(revisions, func(i, j int) bool { return revisions[i] < revisions[j] })
	for _, revision := range revisions {
		cmd := guardrails.ReservationCommand{
			KeyBase: guardrails.ReservationKey{OrganizationID: owner.OrganizationID, Owner: owner, RunOwner: owner,
				PlanID: p.ID, PlanDigest: p.Digest, RunID: string(req.Run.ID())},
			PlanDigest: p.Digest, Action: actionRef, Target: target, PolicyRevision: revision,
			Charges: bySourceRevision[revision], AuditRef: binding.ReceiptID,
		}
		if _, err := ledger.ReserveInTransactionAtDatabaseTime(ctx, tx, cmd); err != nil {
			return mapAutonomousRunBudgetError(err)
		}
	}
	return nil
}

func mapAutonomousRunBudgetError(err error) error {
	switch {
	case errors.Is(err, guardrails.ErrExhausted):
		return runDomain.ErrNotClaimable
	case errors.Is(err, guardrails.ErrConflict):
		// Budget conflicts include a DB-window boundary crossing; let the caller retry
		// the same idempotency key after the readback path rather than mislabeling it.
		return runDomain.ErrUnavailable
	case errors.Is(err, guardrails.ErrInvalid), errors.Is(err, guardrails.ErrNotFound):
		return runDomain.ErrPlanMismatch
	default:
		return runDomain.ErrUnavailable
	}
}

// RunReservationKeys lists the keys of every reservation durably bound to one Run: Attempt-bound
// Action-attempt reservations and Run-level reservations. Only concurrent_runs is held;
// runs_per_window is consumed at creation and never refunded. The result addresses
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
