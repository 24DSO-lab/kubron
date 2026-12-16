// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

// BudgetRepositories is the PostgreSQL/Web authoritative budget ledger. It reuses
// Store.pool and never advances the Organization Plan revision fence for usage writes.
type BudgetRepositories struct{ s *Store }

func (s *Store) BudgetRepositories() *BudgetRepositories { return &BudgetRepositories{s: s} }

func (r *BudgetRepositories) Reserve(ctx context.Context, cmd guardrails.ReservationCommand) (guardrails.ReservationReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
	}
	var out guardrails.ReservationReceipt
	err := pgx.BeginFunc(ctx, r.s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = r.ReserveInTransaction(ctx, tx, cmd)
		return err
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapBudgetError(err)
	}
	return out, nil
}

// ReserveInTransaction participates in a caller-owned transaction. Lane D uses it
// in the same transaction that creates the durable Run and Step manifest; it never
// commits or rolls back the caller's transaction and never opens another connection.
//
// Every call runs inside its own SAVEPOINT. If any statement fails, returns an
// error or does not change exactly the expected row, the savepoint is rolled back,
// so a caller that ignores the error and still commits cannot persist a partially
// applied reservation (reservation rows, transitions, or counters).
func (r *BudgetRepositories) ReserveInTransaction(ctx context.Context, tx pgx.Tx, cmd guardrails.ReservationCommand) (guardrails.ReservationReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || tx == nil || cmd.Validate() != nil || cmd.KeyBase.Owner.OrganizationID != r.s.orgID {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	var out guardrails.ReservationReceipt
	if err := inSavepoint(ctx, tx, func(sp pgx.Tx) error {
		var err error
		out, err = r.reserve(ctx, sp, cmd)
		return err
	}); err != nil {
		return guardrails.ReservationReceipt{}, err
	}
	return out, nil
}

func (r *BudgetRepositories) reserve(ctx context.Context, tx pgx.Tx, cmd guardrails.ReservationCommand) (guardrails.ReservationReceipt, error) {
	runOwner := cmd.KeyBase.Owner
	runScopeKey := budgetOwnerKey(runOwner.Kind, runOwner.OrganizationID, runOwner.TeamID)
	targetDigest, err := cmd.Target.Digest()
	if err != nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	charges := append([]guardrails.BudgetCharge(nil), cmd.Charges...)
	sort.Slice(charges, func(i, j int) bool { return budgetChargeKey(charges[i]) < budgetChargeKey(charges[j]) })
	out := guardrails.ReservationReceipt{}
	keys := make([]guardrails.ReservationKey, len(charges))
	existing := 0
	for i, c := range charges {
		keys[i] = reservationKey(cmd.KeyBase, c.Rule)
		var row guardrails.Reservation
		found, e := loadBudgetReservation(ctx, tx, keys[i], true, &row)
		if e != nil && !errors.Is(e, guardrails.ErrNotFound) {
			return guardrails.ReservationReceipt{}, e
		}
		if found {
			existing++
			if row.Action != cmd.Action || row.PolicyRevision != cmd.PolicyRevision || row.Amount != c.Amount || row.TargetDigest != targetDigest || row.Rule != c.Rule || !row.Window.StartUTC.Equal(c.Window.StartUTC) || !row.Window.EndUTC.Equal(c.Window.EndUTC) {
				return guardrails.ReservationReceipt{}, guardrails.ErrConflict
			}
			out.Reservations = append(out.Reservations, row)
		}
	}
	if existing > 0 {
		if existing != len(keys) {
			return guardrails.ReservationReceipt{}, guardrails.ErrConflict
		}
		out.Replayed = true
		guardrails.SortReservations(out.Reservations)
		return out, nil
	}
	conflicts := 0
	for i, c := range charges {
		key := keys[i]
		ownerKey := budgetOwnerKey(c.Rule.Owner.Kind, c.Rule.Owner.OrganizationID, c.Rule.Owner.TeamID)
		window := c.Window
		if c.Rule.Window.Kind == autonomy.BudgetWindowNone {
			window = guardrails.WindowIdentity{StartUTC: time.Time{}.UTC(), EndUTC: time.Time{}.UTC()}
		}
		state := guardrails.ReservationReserved
		charged := c.Rule.Dimension != autonomy.BudgetConcurrentRuns && c.Rule.Dimension != autonomy.BudgetActionAttempts
		if charged {
			state = guardrails.ReservationConsumed
		}
		id, e := budgetID()
		if e != nil {
			return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
		}
		ruleJSON, e := json.Marshal(c.Rule)
		if e != nil {
			return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
		}
		var insertedID string
		e = tx.QueryRow(ctx, `INSERT INTO autonomy_budget_reservations(reservation_id,reservation_key,organization_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,run_owner_kind,run_owner_org_id,run_owner_team_id,run_owner_scope_key,plan_id,plan_digest,run_id,step_id,attempt_id,budget_id,budget_revision,dimension,action_id,action_version,target_digest,policy_revision,amount,window_start,window_end,window_timezone,window_tzdata_id,state,charged,rule_snapshot,audit_ref,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31::jsonb,$32,$33,$33) ON CONFLICT (reservation_key) DO NOTHING RETURNING reservation_id`, id, key.Digest(), cmd.KeyBase.OrganizationID, string(c.Rule.Owner.Kind), c.Rule.Owner.OrganizationID, c.Rule.Owner.TeamID, ownerKey, string(runOwner.Kind), runOwner.OrganizationID, runOwner.TeamID, runScopeKey, cmd.KeyBase.PlanID, cmd.PlanDigest, cmd.KeyBase.RunID, cmd.KeyBase.StepID, cmd.KeyBase.AttemptID, c.Rule.ID, int64(c.Rule.Revision), string(c.Rule.Dimension), cmd.Action.ID, int64(cmd.Action.Version), targetDigest, int64(cmd.PolicyRevision), int64(c.Amount), window.StartUTC, window.EndUTC, window.TimeZone, window.TzdataID, string(state), charged, string(ruleJSON), cmd.AuditRef, cmd.At.UTC()).Scan(&insertedID)
		if errors.Is(e, pgx.ErrNoRows) {
			conflicts++
			var prior guardrails.Reservation
			found, readErr := loadBudgetReservation(ctx, tx, key, true, &prior)
			if readErr != nil || !found || prior.Rule != c.Rule || prior.Action != cmd.Action || prior.PolicyRevision != cmd.PolicyRevision || prior.Amount != c.Amount || prior.TargetDigest != targetDigest || !prior.Window.StartUTC.Equal(window.StartUTC) || !prior.Window.EndUTC.Equal(window.EndUTC) || prior.Window.TimeZone != window.TimeZone || prior.Window.TzdataID != window.TzdataID {
				return guardrails.ReservationReceipt{}, guardrails.ErrConflict
			}
			out.Reservations = append(out.Reservations, prior)
			continue
		}
		if e != nil {
			return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
		}
		if e = exactlyOneInsert(tx.Exec(ctx, `INSERT INTO autonomy_budget_transitions(reservation_id,from_state,to_state,occurred_at,evidence_ref,reason_code) VALUES($1,'',$2,$3,$4,'budget_reserved')`, id, string(state), cmd.At.UTC(), cmd.AuditRef)); e != nil {
			return guardrails.ReservationReceipt{}, e
		}
		if e = reserveBudgetCharge(ctx, tx, c, key, id, ownerKey, window, cmd.At.UTC()); e != nil {
			return guardrails.ReservationReceipt{}, e
		}
		out.Reservations = append(out.Reservations, guardrails.Reservation{ID: id, Key: key, Rule: c.Rule, Action: cmd.Action, TargetDigest: targetDigest, PolicyRevision: cmd.PolicyRevision, Amount: c.Amount, Window: window, State: state, Charged: charged, CreatedAt: cmd.At.UTC(), UpdatedAt: cmd.At.UTC(), AuditRef: cmd.AuditRef})
	}
	if conflicts > 0 {
		if conflicts != len(charges) {
			return guardrails.ReservationReceipt{}, guardrails.ErrConflict
		}
		out.Replayed = true
	}
	guardrails.SortReservations(out.Reservations)
	return out, nil
}

// SettleInTransaction applies append-only reservation transitions in a caller-owned
// transaction. Dispatch-boundary callers must acquire all scope/security locks first.
//
// Like ReserveInTransaction it runs inside its own SAVEPOINT: a failed or
// unexpectedly-shaped counter, state or transition write undoes every earlier write
// of the same call, so reservation state and usage counters never diverge.
func (r *BudgetRepositories) SettleInTransaction(ctx context.Context, tx pgx.Tx, cmd guardrails.SettlementCommand) (guardrails.ReservationReceipt, error) {
	if r == nil || r.s == nil || tx == nil || cmd.Validate() != nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	var out guardrails.ReservationReceipt
	if err := inSavepoint(ctx, tx, func(sp pgx.Tx) error {
		var err error
		out, err = r.settle(ctx, sp, cmd)
		return err
	}); err != nil {
		return guardrails.ReservationReceipt{}, err
	}
	return out, nil
}

func (r *BudgetRepositories) settle(ctx context.Context, tx pgx.Tx, cmd guardrails.SettlementCommand) (guardrails.ReservationReceipt, error) {
	keys := append([]guardrails.ReservationKey(nil), cmd.Keys...)
	sort.Slice(keys, func(i, j int) bool { return keys[i].Canonical() < keys[j].Canonical() })
	out := guardrails.ReservationReceipt{}
	rows := make([]guardrails.Reservation, len(keys))
	for i, key := range keys {
		if key.Validate() != nil || key.OrganizationID != r.s.orgID {
			return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
		}
		found, e := loadBudgetReservation(ctx, tx, key, true, &rows[i])
		if e != nil {
			return guardrails.ReservationReceipt{}, e
		}
		if !found {
			return guardrails.ReservationReceipt{}, guardrails.ErrNotFound
		}
	}
	for _, row := range rows {
		if cmd.At.Before(row.UpdatedAt) {
			return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
		}
		next, change := budgetNextState(row, cmd)
		if !change {
			out.Reservations = append(out.Reservations, row)
			continue
		}
		if e := settleBudgetUsage(ctx, tx, row, next, cmd); e != nil {
			return guardrails.ReservationReceipt{}, e
		}
		if e := exactlyOneUpdate(tx.Exec(ctx, `UPDATE autonomy_budget_reservations SET state=$2,charged=$3,updated_at=$4 WHERE reservation_key=$1 AND state=$5`, row.Key.Digest(), string(next), nextCharged(row, cmd), cmd.At.UTC(), string(row.State))); e != nil {
			return guardrails.ReservationReceipt{}, e
		}
		if e := exactlyOneInsert(tx.Exec(ctx, `INSERT INTO autonomy_budget_transitions(reservation_id,from_state,to_state,occurred_at,evidence_ref,reason_code) VALUES($1,$2,$3,$4,$5,$6)`, row.ID, string(row.State), string(next), cmd.At.UTC(), cmd.EvidenceRef, string(cmd.Kind))); e != nil {
			return guardrails.ReservationReceipt{}, e
		}
		row.State = next
		row.Charged = nextCharged(row, cmd)
		row.UpdatedAt = cmd.At.UTC()
		out.Reservations = append(out.Reservations, row)
	}
	guardrails.SortReservations(out.Reservations)
	return out, nil
}

// ConsumeAttemptInTransaction is the narrow Lane D dispatch-boundary handoff. The
// caller samples trusted DB time after its Kill Switch/security/budget locks and passes
// that instant; this method consumes only exact Action-attempt reservations.
func (r *BudgetRepositories) ConsumeAttemptInTransaction(ctx context.Context, tx pgx.Tx, keys []guardrails.ReservationKey, at time.Time, evidenceRef string) error {
	if len(keys) == 0 || at.IsZero() || evidenceRef == "" {
		return guardrails.ErrInvalid
	}
	for _, key := range keys {
		if key.Dimension != autonomy.BudgetActionAttempts {
			return guardrails.ErrInvalid
		}
	}
	_, err := r.SettleInTransaction(ctx, tx, guardrails.SettlementCommand{Keys: keys, Kind: guardrails.SettlementDispatchCommitted, At: at, EvidenceRef: evidenceRef})
	return err
}

func (r *BudgetRepositories) Get(ctx context.Context, keys []guardrails.ReservationKey) (guardrails.ReservationReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || len(keys) == 0 {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	out := guardrails.ReservationReceipt{}
	err := pgx.BeginFunc(ctx, r.s.pool, func(tx pgx.Tx) error {
		for _, key := range keys {
			if key.Validate() != nil || key.OrganizationID != r.s.orgID {
				return guardrails.ErrInvalid
			}
			var row guardrails.Reservation
			found, e := loadBudgetReservation(ctx, tx, key, false, &row)
			if e != nil {
				return e
			}
			if !found {
				return guardrails.ErrNotFound
			}
			out.Reservations = append(out.Reservations, row)
		}
		return nil
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapBudgetError(err)
	}
	guardrails.SortReservations(out.Reservations)
	return out, nil
}

func (r *BudgetRepositories) Settle(ctx context.Context, cmd guardrails.SettlementCommand) (guardrails.ReservationReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
	}
	var out guardrails.ReservationReceipt
	err := pgx.BeginFunc(ctx, r.s.pool, func(tx pgx.Tx) error {
		var err error
		out, err = r.SettleInTransaction(ctx, tx, cmd)
		return err
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapBudgetError(err)
	}
	return out, nil
}

// usageRowPredicate addresses exactly one autonomy_budget_usage row (its primary key).
const usageRowPredicate = `owner_scope_key=$1 AND budget_id=$2 AND budget_revision=$3 AND dimension=$4 AND window_start=$5 AND window_end=$6`

// reserveBudgetCharge applies one charge to the durable ledger. Every counter write
// is a conditional UPDATE that must change exactly one row: the capacity predicate
// travels inside the statement itself, and a zero- or multi-row result is a storage
// anomaly that fails the whole transaction instead of being treated as success.
func reserveBudgetCharge(ctx context.Context, tx pgx.Tx, c guardrails.BudgetCharge, key guardrails.ReservationKey, reservationID, ownerKey string, w guardrails.WindowIdentity, at time.Time) error {
	dimension := key.Dimension
	if dimension == autonomy.BudgetBlastRadius {
		if c.Amount > c.Rule.Limit {
			return guardrails.ErrExhausted
		}
		return nil
	}
	if dimension == autonomy.BudgetMinimumInterval {
		ct, err := tx.Exec(ctx, `INSERT INTO autonomy_budget_frequency(owner_scope_key,budget_id,budget_revision,frequency_key,last_admitted_at) VALUES($1,$2,$3,$4,$5) ON CONFLICT(owner_scope_key,budget_id,budget_revision,frequency_key) DO UPDATE SET last_admitted_at=EXCLUDED.last_admitted_at WHERE autonomy_budget_frequency.last_admitted_at <= EXCLUDED.last_admitted_at - make_interval(secs => $6::double precision)`, ownerKey, c.Rule.ID, int64(c.Rule.Revision), c.Frequency.Key(), at, c.Rule.Window.Duration.Seconds())
		if err != nil {
			return guardrails.ErrUnavailable
		}
		switch ct.RowsAffected() {
		case 1:
			return nil
		case 0: // the conditional upsert was refused: the minimum interval has not elapsed
			return guardrails.ErrExhausted
		default:
			return guardrails.ErrUnavailable
		}
	}
	// Creating the window row is idempotent: 0 (already there) or 1 (created) are both fine.
	ct, err := tx.Exec(ctx, `INSERT INTO autonomy_budget_usage(owner_scope_key,budget_id,budget_revision,dimension,window_start,window_end,limit_value,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, ownerKey, c.Rule.ID, int64(c.Rule.Revision), string(dimension), w.StartUTC, w.EndUTC, int64(c.Rule.Limit), at)
	if err != nil || !ct.Insert() || ct.RowsAffected() > 1 {
		return guardrails.ErrUnavailable
	}
	var limit, used, reserved int64
	err = tx.QueryRow(ctx, `SELECT limit_value,used_amount,reserved_amount FROM autonomy_budget_usage WHERE `+usageRowPredicate+` FOR UPDATE`, ownerKey, c.Rule.ID, int64(c.Rule.Revision), string(dimension), w.StartUTC, w.EndUTC).Scan(&limit, &used, &reserved)
	if err != nil {
		return guardrails.ErrUnavailable // includes a usage row that is missing after the insert
	}
	if uint64(limit) != c.Rule.Limit {
		return guardrails.ErrConflict
	}
	if dimension == autonomy.BudgetUniqueTargets {
		ct, e := tx.Exec(ctx, `INSERT INTO autonomy_budget_targets(owner_scope_key,budget_id,budget_revision,window_start,target_digest,first_reservation_id,admitted_at) VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT DO NOTHING`, ownerKey, c.Rule.ID, int64(c.Rule.Revision), w.StartUTC, c.TargetDigest, reservationID, at)
		if e != nil || !ct.Insert() {
			return guardrails.ErrUnavailable
		}
		switch ct.RowsAffected() {
		case 0: // this exact target is already admitted in the window: nothing to count
			return nil
		case 1:
		default:
			return guardrails.ErrUnavailable
		}
		if uint64(used)+1 > c.Rule.Limit {
			return guardrails.ErrExhausted
		}
		return exactlyOneUpdate(tx.Exec(ctx, `UPDATE autonomy_budget_usage SET used_amount=used_amount+1,updated_at=$7 WHERE `+usageRowPredicate+` AND limit_value=$8 AND used_amount+1 <= limit_value`, ownerKey, c.Rule.ID, int64(c.Rule.Revision), string(dimension), w.StartUTC, w.EndUTC, at, int64(c.Rule.Limit)))
	}
	amount := int64(c.Amount)
	if used+reserved+amount > limit {
		return guardrails.ErrExhausted
	}
	column := "used_amount"
	if dimension == autonomy.BudgetActionAttempts || dimension == autonomy.BudgetConcurrentRuns {
		column = "reserved_amount"
	}
	return exactlyOneUpdate(tx.Exec(ctx, `UPDATE autonomy_budget_usage SET `+column+`=`+column+`+$7,updated_at=$8 WHERE `+usageRowPredicate+` AND limit_value=$9 AND used_amount+reserved_amount+$7 <= limit_value`, ownerKey, c.Rule.ID, int64(c.Rule.Revision), string(dimension), w.StartUTC, w.EndUTC, amount, at, int64(c.Rule.Limit)))
}

// settleBudgetUsage moves counters for one reservation transition. Each counter
// write is guarded by a predicate that protects against underflow and must change
// exactly one row; a missing usage row, a counter that no longer covers the amount,
// or an unexpected row count fails the transition instead of silently skipping it.
func settleBudgetUsage(ctx context.Context, tx pgx.Tx, row guardrails.Reservation, next guardrails.ReservationState, cmd guardrails.SettlementCommand) error {
	d := row.Key.Dimension
	if d != autonomy.BudgetActionAttempts && d != autonomy.BudgetConcurrentRuns {
		return nil
	}
	ownerKey := budgetOwnerKey(row.Key.Owner.Kind, row.Key.Owner.OrganizationID, row.Key.Owner.TeamID)
	if d == autonomy.BudgetConcurrentRuns && next != guardrails.ReservationReleased {
		return nil
	}
	if d == autonomy.BudgetActionAttempts && row.State == guardrails.ReservationHeldUnknown {
		return nil
	} // the boundary already consumed the attempt
	release := func() error {
		return exactlyOneUpdate(tx.Exec(ctx, `UPDATE autonomy_budget_usage SET reserved_amount=reserved_amount-$7,updated_at=$8 WHERE `+usageRowPredicate+` AND reserved_amount >= $7`, ownerKey, row.Key.BudgetID, int64(row.Key.BudgetRevision), string(d), row.Window.StartUTC, row.Window.EndUTC, int64(row.Amount), cmd.At.UTC()))
	}
	if d == autonomy.BudgetConcurrentRuns && next == guardrails.ReservationReleased {
		return release()
	}
	if row.State != guardrails.ReservationReserved {
		return nil
	}
	if d == autonomy.BudgetActionAttempts {
		switch next {
		case guardrails.ReservationConsumed, guardrails.ReservationHeldUnknown:
			return exactlyOneUpdate(tx.Exec(ctx, `UPDATE autonomy_budget_usage SET reserved_amount=reserved_amount-$7,used_amount=used_amount+$7,updated_at=$8 WHERE `+usageRowPredicate+` AND reserved_amount >= $7`, ownerKey, row.Key.BudgetID, int64(row.Key.BudgetRevision), string(d), row.Window.StartUTC, row.Window.EndUTC, int64(row.Amount), cmd.At.UTC()))
		case guardrails.ReservationReleased:
			return release()
		}
	}
	return nil
}

// inSavepoint runs fn in a pseudo-nested transaction (SAVEPOINT). A failure rolls
// back only this call's writes and leaves the caller's transaction usable; the
// caller still owns commit and rollback of everything else.
func inSavepoint(ctx context.Context, tx pgx.Tx, fn func(pgx.Tx) error) error {
	sp, err := tx.Begin(ctx)
	if err != nil {
		return guardrails.ErrUnavailable
	}
	if err := fn(sp); err != nil {
		if rbErr := sp.Rollback(ctx); rbErr != nil && !errors.Is(rbErr, pgx.ErrTxClosed) {
			return guardrails.ErrUnavailable // the savepoint could not be undone: state is unknown
		}
		return err
	}
	if err := sp.Commit(ctx); err != nil {
		return guardrails.ErrUnavailable
	}
	return nil
}

// exactlyOneUpdate and exactlyOneInsert turn an Exec result into success only when
// the statement ran without error, was the expected command, and changed exactly one
// row. Anything else (zero rows, several rows, another command tag) is treated as an
// unknown storage state and fails closed.
func exactlyOneUpdate(ct pgconn.CommandTag, err error) error {
	if err != nil || !ct.Update() || ct.RowsAffected() != 1 {
		return guardrails.ErrUnavailable
	}
	return nil
}
func exactlyOneInsert(ct pgconn.CommandTag, err error) error {
	if err != nil || !ct.Insert() || ct.RowsAffected() != 1 {
		return guardrails.ErrUnavailable
	}
	return nil
}

func nextCharged(row guardrails.Reservation, cmd guardrails.SettlementCommand) bool {
	charged := row.Charged
	if row.Key.Dimension == autonomy.BudgetActionAttempts && (cmd.Kind == guardrails.SettlementDispatchCommitted || cmd.Kind == guardrails.SettlementUnknown || cmd.Kind == guardrails.SettlementReconciledDispatched || cmd.Kind == guardrails.SettlementReconciledNotDispatched) {
		charged = true
	}
	if row.Key.Dimension == autonomy.BudgetConcurrentRuns && cmd.Kind == guardrails.SettlementRunTerminal {
		charged = false
	}
	return charged
}

func budgetNextState(row guardrails.Reservation, cmd guardrails.SettlementCommand) (guardrails.ReservationState, bool) {
	switch cmd.Kind {
	case guardrails.SettlementDispatchCommitted:
		if row.State == guardrails.ReservationReserved && row.Key.Dimension == autonomy.BudgetActionAttempts {
			return guardrails.ReservationConsumed, true
		}
	case guardrails.SettlementPreDispatchBlocked:
		if row.State == guardrails.ReservationReserved && row.Key.Dimension == autonomy.BudgetActionAttempts {
			return guardrails.ReservationReleased, true
		}
	case guardrails.SettlementUnknown:
		// A committed dispatch consumes an Action attempt even when the external
		// outcome is unknown. HeldUnknown is reserved for dimensions whose
		// capacity must remain held until reconciliation (for example Run slots).
		if row.State == guardrails.ReservationReserved && row.Key.Dimension == autonomy.BudgetActionAttempts {
			return guardrails.ReservationConsumed, true
		}
		if row.State == guardrails.ReservationReserved && row.Key.Dimension == autonomy.BudgetConcurrentRuns {
			return guardrails.ReservationHeldUnknown, true
		}
	case guardrails.SettlementReconciledDispatched:
		if row.State == guardrails.ReservationHeldUnknown {
			return guardrails.ReservationConsumed, true
		}
	case guardrails.SettlementReconciledNotDispatched:
		if row.State == guardrails.ReservationHeldUnknown && row.Key.Dimension == autonomy.BudgetActionAttempts {
			return guardrails.ReservationReleased, true
		}
	case guardrails.SettlementRunTerminal:
		if (row.State == guardrails.ReservationReserved || row.State == guardrails.ReservationHeldUnknown || row.State == guardrails.ReservationConsumed) && row.Key.Dimension == autonomy.BudgetConcurrentRuns {
			return guardrails.ReservationReleased, true
		}
	}
	return row.State, false
}

func loadBudgetReservation(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, key guardrails.ReservationKey, lock bool, out *guardrails.Reservation) (bool, error) {
	query := `SELECT reservation_id,action_id,action_version,target_digest,policy_revision,amount,window_start,window_end,window_timezone,window_tzdata_id,state,charged,audit_ref,created_at,updated_at,rule_snapshot FROM autonomy_budget_reservations WHERE reservation_key=$1`
	if lock {
		query += " FOR UPDATE"
	}
	var ruleJSON []byte
	err := q.QueryRow(ctx, query, key.Digest()).Scan(&out.ID, &out.Action.ID, &out.Action.Version, &out.TargetDigest, &out.PolicyRevision, &out.Amount, &out.Window.StartUTC, &out.Window.EndUTC, &out.Window.TimeZone, &out.Window.TzdataID, &out.State, &out.Charged, &out.AuditRef, &out.CreatedAt, &out.UpdatedAt, &ruleJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, guardrails.ErrNotFound
	}
	if err != nil {
		return false, guardrails.ErrUnavailable
	}
	out.Key = key
	if json.Unmarshal(ruleJSON, &out.Rule) != nil || out.Rule.Validate() != nil {
		return false, guardrails.ErrUnavailable
	}
	out.Window.StartUTC = out.Window.StartUTC.UTC()
	out.Window.EndUTC = out.Window.EndUTC.UTC()
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	return true, nil
}
func reservationKey(base guardrails.ReservationKey, rule autonomy.BudgetRule) guardrails.ReservationKey {
	base.Owner = rule.Owner
	base.BudgetID = rule.ID
	base.BudgetRevision = rule.Revision
	base.Dimension = rule.Dimension
	return base
}
func budgetChargeKey(c guardrails.BudgetCharge) string {
	return c.Rule.Owner.OrganizationID + "/" + c.Rule.Owner.TeamID + "/" + c.Rule.ID + "/" + fmt.Sprint(c.Rule.Revision) + "/" + string(c.Rule.Dimension)
}
func budgetOwnerKey(kind autonomy.OwnerKind, org, team string) string {
	if kind == autonomy.OwnerOrganization {
		return "organization|" + org
	}
	return "team|" + org + "|" + team
}
func budgetID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
func mapBudgetError(err error) error {
	switch {
	case errors.Is(err, guardrails.ErrInvalid):
		return guardrails.ErrInvalid
	case errors.Is(err, guardrails.ErrExhausted):
		return guardrails.ErrExhausted
	case errors.Is(err, guardrails.ErrConflict):
		return guardrails.ErrConflict
	case errors.Is(err, guardrails.ErrNotFound):
		return guardrails.ErrNotFound
	default:
		return guardrails.ErrUnavailable
	}
}

var _ guardrails.BudgetRepository = (*BudgetRepositories)(nil)
