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
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/target"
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

// ReserveInTransactionAtDatabaseTime ignores caller time and derives the budget
// window from PostgreSQL clock_timestamp(). It re-reads the clock after budget row
// locks are acquired; if a fixed/calendar window boundary was crossed, the savepoint
// is rolled back and the caller must retry. Lane D must still perform its final
// time-window check with ReadDatabaseTimeTx after Run/Step locks.
func (r *BudgetRepositories) ReserveInTransactionAtDatabaseTime(ctx context.Context, tx pgx.Tx, cmd guardrails.ReservationCommand) (guardrails.ReservationReceipt, error) {
	if r == nil || r.s == nil || r.s.pool == nil || tx == nil || cmd.KeyBase.Owner.OrganizationID != r.s.orgID {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
	}
	cmd.At = now.UTC()
	for i := range cmd.Charges {
		window, err := guardrails.ResolveBudgetWindow(cmd.Charges[i].Rule, cmd.At)
		if err != nil {
			return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
		}
		cmd.Charges[i].Window = window
	}
	if cmd.Validate() != nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	var out guardrails.ReservationReceipt
	err := inSavepoint(ctx, tx, func(sp pgx.Tx) error {
		var err error
		out, err = r.reserve(ctx, sp, cmd)
		if err != nil {
			return err
		}
		var after time.Time
		if err := sp.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&after); err != nil {
			return guardrails.ErrUnavailable
		}
		if after.Before(cmd.At) {
			return guardrails.ErrConflict
		}
		for _, charge := range cmd.Charges {
			window, err := guardrails.ResolveBudgetWindow(charge.Rule, after.UTC())
			if err != nil || window != charge.Window {
				return guardrails.ErrConflict
			}
			if charge.Impact != nil && charge.Impact.Validate(charge.Rule, after.UTC()) != nil {
				return guardrails.ErrInvalid
			}
		}
		return nil
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapBudgetError(err)
	}
	return out, nil
}

// ReadDatabaseTimeTx returns PostgreSQL's UTC wall clock inside the caller-owned
// transaction. Call it only after all decision-relevant advisory, revision-fence,
// budget, Run, Step and Attempt locks have been acquired.
func ReadDatabaseTimeTx(ctx context.Context, tx pgx.Tx) (time.Time, error) {
	if tx == nil {
		return time.Time{}, guardrails.ErrInvalid
	}
	var now time.Time
	if err := tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return time.Time{}, guardrails.ErrUnavailable
	}
	return now.UTC(), nil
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
	targetDigest, err := cmd.Target.Digest()
	if err != nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	charges := append([]guardrails.BudgetCharge(nil), cmd.Charges...)
	sort.Slice(charges, func(i, j int) bool { return budgetChargeKey(charges[i]) < budgetChargeKey(charges[j]) })
	out := guardrails.ReservationReceipt{}
	runOwner, ownerErr := durableBudgetRunOwner(ctx, tx, cmd.KeyBase.OrganizationID, cmd.KeyBase.RunID)
	if ownerErr != nil {
		return guardrails.ReservationReceipt{}, ownerErr
	}
	runScopeKey := budgetOwnerKey(runOwner.Kind, runOwner.OrganizationID, runOwner.TeamID)
	if cmd.KeyBase.RunOwner != (autonomy.OwnerScope{}) && cmd.KeyBase.RunOwner != runOwner {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	baseKey := cmd.KeyBase
	baseKey.RunOwner = runOwner
	keys := make([]guardrails.ReservationKey, len(charges))
	existing := 0
	for i, c := range charges {
		keys[i] = reservationKey(baseKey, c.Rule, cmd.Action, targetDigest)
		// The durable idempotency key excludes Action and target so reusing the
		// same logical Attempt with changed request facts is rejected, not treated
		// as a second independent reservation.
		var priorKey string
		idempotencyErr := tx.QueryRow(ctx, `SELECT reservation_key FROM autonomy_budget_reservations WHERE idempotency_key=$1 FOR UPDATE`, keys[i].IdempotencyDigest()).Scan(&priorKey)
		if idempotencyErr == nil && priorKey != keys[i].Digest() {
			return guardrails.ReservationReceipt{}, guardrails.ErrConflict
		}
		if idempotencyErr != nil && !errors.Is(idempotencyErr, pgx.ErrNoRows) {
			return guardrails.ReservationReceipt{}, guardrails.ErrUnavailable
		}
		var row guardrails.Reservation
		found, e := loadBudgetReservation(ctx, tx, keys[i], true, &row)
		if e != nil && !errors.Is(e, guardrails.ErrNotFound) {
			return guardrails.ReservationReceipt{}, e
		}
		if found {
			if row.Action != cmd.Action || row.PolicyRevision != cmd.PolicyRevision || row.Amount != c.Amount || row.TargetDigest != targetDigest || row.Rule != c.Rule ||
				!row.Window.StartUTC.Equal(c.Window.StartUTC) || !row.Window.EndUTC.Equal(c.Window.EndUTC) || row.Window.TimeZone != c.Window.TimeZone || row.Window.TzdataID != c.Window.TzdataID {
				return guardrails.ReservationReceipt{}, guardrails.ErrConflict
			}
			if c.Rule.Dimension == autonomy.BudgetActionAttempts {
				if err := validateDurableAttemptIdentity(ctx, tx, keys[i], cmd.Target); err != nil {
					return guardrails.ReservationReceipt{}, err
				}
			}
			existing++
			out.Reservations = append(out.Reservations, row)
		} else if c.Rule.Dimension == autonomy.BudgetActionAttempts {
			if err := validateDurableAttemptIdentity(ctx, tx, keys[i], cmd.Target); err != nil {
				return guardrails.ReservationReceipt{}, err
			}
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
		e = tx.QueryRow(ctx, `INSERT INTO autonomy_budget_reservations(reservation_id,reservation_key,idempotency_key,organization_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,run_owner_kind,run_owner_org_id,run_owner_team_id,run_owner_scope_key,plan_id,plan_digest,run_id,step_id,attempt_id,budget_id,budget_revision,dimension,action_id,action_version,target_digest,policy_revision,amount,window_start,window_end,window_timezone,window_tzdata_id,state,charged,rule_snapshot,audit_ref,created_at,updated_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14,$15,$16,$17,$18,$19,$20,$21,$22,$23,$24,$25,$26,$27,$28,$29,$30,$31,$32::jsonb,$33,$34,$34) ON CONFLICT DO NOTHING RETURNING reservation_id`, id, key.Digest(), key.IdempotencyDigest(), cmd.KeyBase.OrganizationID, string(c.Rule.Owner.Kind), c.Rule.Owner.OrganizationID, c.Rule.Owner.TeamID, ownerKey, string(runOwner.Kind), runOwner.OrganizationID, runOwner.TeamID, runScopeKey, cmd.KeyBase.PlanID, cmd.PlanDigest, cmd.KeyBase.RunID, cmd.KeyBase.StepID, cmd.KeyBase.AttemptID, c.Rule.ID, int64(c.Rule.Revision), string(c.Rule.Dimension), cmd.Action.ID, int64(cmd.Action.Version), targetDigest, int64(cmd.PolicyRevision), int64(c.Amount), window.StartUTC, window.EndUTC, window.TimeZone, window.TzdataID, string(state), charged, string(ruleJSON), cmd.AuditRef, cmd.At.UTC()).Scan(&insertedID)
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
	changedCount := 0
	for _, row := range rows {
		if cmd.At.Before(row.UpdatedAt) {
			return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
		}
		next, change := budgetNextState(row, cmd)
		if !change {
			out.Reservations = append(out.Reservations, row)
			continue
		}
		changedCount++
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
	// Replayed is true only when every requested reservation was already in the
	// requested terminal/intermediate state. A mixed command is a fresh transition.
	out.Replayed = changedCount == 0
	return out, nil
}

// AttemptConsumptionOutcome describes the transaction-local result of consuming
// Action-attempt reservations. Unknown is reserved for a caller whose transaction
// commit acknowledgement is ambiguous; it must never be treated as Fresh.
type AttemptConsumptionOutcome uint8

const (
	AttemptConsumptionFresh AttemptConsumptionOutcome = iota + 1
	AttemptConsumptionReplay
	AttemptConsumptionUnknown
)

// ConsumeAttemptInTransaction is the narrow Lane D dispatch-boundary handoff. The
// returned outcome describes the settlement inside tx, not its eventual commit.
// The caller MUST commit before Runner.Invoke; a failed/ambiguous commit is Unknown,
// never Fresh. Replay is acknowledgement only and MUST NOT dispatch again.
func (r *BudgetRepositories) ConsumeAttemptInTransaction(ctx context.Context, tx pgx.Tx, keys []guardrails.ReservationKey, at time.Time, evidenceRef string) (AttemptConsumptionOutcome, error) {
	if len(keys) == 0 || at.IsZero() || evidenceRef == "" {
		return 0, guardrails.ErrInvalid
	}
	for _, key := range keys {
		if key.Dimension != autonomy.BudgetActionAttempts {
			return 0, guardrails.ErrInvalid
		}
	}
	receipt, err := r.SettleInTransaction(ctx, tx, guardrails.SettlementCommand{Keys: keys, Kind: guardrails.SettlementDispatchCommitted, At: at, EvidenceRef: evidenceRef})
	if err != nil {
		return 0, err
	}
	if receipt.Replayed {
		return AttemptConsumptionReplay, nil
	}
	return AttemptConsumptionFresh, nil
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

// validateDurableAttemptIdentity prevents reservations against a future/guessed
// Attempt ID. The Attempt row is immutable and must already exist in the caller's
// transaction; the read is deliberately non-locking so Budget -> Run -> Step ->
// Attempt remains the global lock order.
func validateDurableAttemptIdentity(ctx context.Context, tx pgx.Tx, key guardrails.ReservationKey, requested guardrails.TargetIdentity) error {
	if tx == nil || key.RunOwner.Validate() != nil || requested.Validate() != nil ||
		key.OrganizationID != key.RunOwner.OrganizationID || key.PlanDigest == "" {
		return guardrails.ErrInvalid
	}
	var existingReservation bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM autonomy_budget_reservations WHERE reservation_key=$1)`, key.Digest()).Scan(&existingReservation); err != nil {
		return guardrails.ErrUnavailable
	}
	kind, team := string(key.RunOwner.Kind), key.RunOwner.TeamID
	var planRaw []byte
	err := tx.QueryRow(ctx, `SELECT document FROM committed_plans
		WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4`,
		key.RunOwner.OrganizationID, kind, team, key.PlanID).Scan(&planRaw)
	if err != nil {
		return guardrails.ErrInvalid
	}
	committed, err := decodePlan(planRaw)
	if err != nil || !committed.Owner.Equal(plan.OwnerScope{Kind: plan.OwnerKind(key.RunOwner.Kind), OrganizationID: key.RunOwner.OrganizationID, TeamID: key.RunOwner.TeamID}) ||
		committed.Owner.OrganizationID != key.OrganizationID || committed.ID != key.PlanID || committed.Digest != key.PlanDigest {
		return guardrails.ErrInvalid
	}

	scopeKey := budgetOwnerKey(key.RunOwner.Kind, key.RunOwner.OrganizationID, key.RunOwner.TeamID)
	var runRaw, stepRaw, attemptRaw []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2`, scopeKey, key.RunID).Scan(&runRaw); err != nil {
		return guardrails.ErrInvalid
	}
	var runSnapshot runDomain.RunSnapshot
	if json.Unmarshal(runRaw, &runSnapshot) != nil {
		return guardrails.ErrInvalid
	}
	run, err := runDomain.RestoreRun(runSnapshot)
	if err != nil || !run.Owner().Equal(plan.OwnerScope{Kind: plan.OwnerKind(key.RunOwner.Kind), OrganizationID: key.RunOwner.OrganizationID, TeamID: key.RunOwner.TeamID}) || run.ID() != runDomain.RunID(key.RunID) ||
		run.PlanID() != key.PlanID || string(run.PlanDigest()) != key.PlanDigest ||
		!containsRunStep(run.StepIDs(), runDomain.StepID(key.StepID)) {
		return guardrails.ErrInvalid
	}
	rows, err := tx.Query(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 ORDER BY ordinal`, scopeKey, key.RunID)
	if err != nil {
		return guardrails.ErrInvalid
	}
	var allSteps []runDomain.Step
	for rows.Next() {
		var raw []byte
		if rows.Scan(&raw) != nil {
			rows.Close()
			return guardrails.ErrInvalid
		}
		decoded, decodeErr := decodeStep(raw)
		if decodeErr != nil {
			rows.Close()
			return guardrails.ErrInvalid
		}
		allSteps = append(allSteps, decoded)
	}
	rows.Close()
	// Full Run validation (manifest, committed Plan, TargetSnapshot, every Step/Action and,
	// for rollout-bound Runs, the complete Rollout Binding) before any reservation.
	if rows.Err() != nil || validateRunSnapshots(ctx, tx, run, allSteps) != nil {
		return guardrails.ErrInvalid
	}
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE owner_scope_key=$1 AND run_id=$2 AND step_id=$3`,
		scopeKey, key.RunID, key.StepID).Scan(&stepRaw); err != nil {
		return guardrails.ErrInvalid
	}
	var stepSnapshot runDomain.StepSnapshot
	if json.Unmarshal(stepRaw, &stepSnapshot) != nil {
		return guardrails.ErrInvalid
	}
	step, err := runDomain.RestoreStep(stepSnapshot)
	if err != nil || !step.Owner().Equal(plan.OwnerScope{Kind: plan.OwnerKind(key.RunOwner.Kind), OrganizationID: key.RunOwner.OrganizationID, TeamID: key.RunOwner.TeamID}) || step.RunID() != run.ID() ||
		step.ID() != runDomain.StepID(key.StepID) || step.Ordinal() >= uint32(len(committed.Payload.Operation.Actions)) {
		return guardrails.ErrInvalid
	}
	action := committed.Payload.Operation.Actions[step.Ordinal()]
	if action.Action.ID != key.Action.ID || action.Action.Version != key.Action.Version ||
		step.ActionID() != action.Action.ID || step.ActionVersion() != action.Action.Version ||
		step.InputDigest() != runDomain.Digest(action.InputDigest) {
		return guardrails.ErrInvalid
	}
	if !actionTargetFieldsMatch(action, requested.ClusterID, requested.APIGroup, requested.APIVersion,
		requested.Kind, requested.APIResource, requested.Namespace, requested.Name, requested.UID) {
		return guardrails.ErrInvalid
	}
	if validateCommittedStepIdentity(committed, action, step) != nil {
		return guardrails.ErrInvalid
	}
	if _, bindingErr := validateDurableRolloutBinding(ctx, tx, run, allSteps, step.ID()); bindingErr != nil {
		return guardrails.ErrInvalid
	}
	if step.TargetBindingRef() != committed.Payload.Target.SnapshotRef ||
		string(step.TargetBindingDigest()) != committed.Payload.Target.SnapshotDigest ||
		step.ClusterID() != requested.ClusterID {
		return guardrails.ErrInvalid
	}

	// Resolve the exact immutable TargetSnapshot named by the committed Plan. A digest
	// match is necessary but never substitutes for comparing all eight identity fields.
	var snapshotRaw []byte
	var snapshotID, groupID, ownerKind, ownerOrg, ownerTeam string
	var groupRevision int64
	if err := tx.QueryRow(ctx, `SELECT id,group_id,group_revision,owner_kind,owner_org_id,owner_team_id,doc FROM target_snapshots WHERE id=$1`,
		committed.Payload.Target.SnapshotRef).Scan(&snapshotID, &groupID, &groupRevision, &ownerKind, &ownerOrg, &ownerTeam, &snapshotRaw); err != nil {
		return guardrails.ErrInvalid
	}
	var snapshot target.TargetSnapshot
	if !strictJSON(snapshotRaw, &snapshot) || snapshot.Validate() != nil ||
		snapshot.ID != snapshotID || snapshot.ID != committed.Payload.Target.SnapshotRef || snapshot.GroupID != groupID || int64(snapshot.GroupRevision) != groupRevision ||
		snapshot.GroupID != committed.Payload.Target.TargetGroupID || snapshot.GroupRevision != committed.Payload.Target.TargetGroupRevision ||
		string(snapshot.Owner.Kind) != ownerKind || snapshot.Owner.OrgID != ownerOrg || snapshot.Owner.TeamID != ownerTeam ||
		snapshot.Owner.OrgID != key.RunOwner.OrganizationID || string(snapshot.Owner.Kind) != string(key.RunOwner.Kind) ||
		snapshot.Owner.TeamID != key.RunOwner.TeamID {
		return guardrails.ErrInvalid
	}
	canonical, err := json.Marshal(snapshot.Canonical())
	if err != nil || plan.Digest(canonical) != committed.Payload.Target.SnapshotDigest {
		return guardrails.ErrInvalid
	}
	matches, selectedMatches := 0, 0
	for _, resolved := range snapshot.Targets {
		identity := resolved.Identity
		if identity.ClusterID == step.ClusterID() && actionTargetFieldsMatch(action, identity.ClusterID, identity.Group, identity.Version,
			identity.Kind, identity.Resource, identity.Namespace, identity.Name, identity.UID) {
			selectedMatches++
			if identity.ClusterID == requested.ClusterID && identity.Group == requested.APIGroup &&
				identity.Version == requested.APIVersion && identity.Kind == requested.Kind &&
				identity.Resource == requested.APIResource && identity.Namespace == requested.Namespace &&
				identity.Name == requested.Name && identity.UID == requested.UID {
				matches++
			}
		}
	}
	if matches != 1 || selectedMatches != 1 {
		return guardrails.ErrInvalid
	}
	targetDigest, err := requested.Digest()
	if err != nil || targetDigest != key.TargetDigest {
		return guardrails.ErrInvalid
	}

	// The durable Attempt and its recorded lease reservation must agree on every
	// identity-bearing field before the first budget reservation is inserted.
	var attemptNumber, attemptFence, reservedNumber, reservedFence, reservedLeaseRevision int64
	var attemptIntentAt time.Time
	var reservationStatus, reservedWorker string
	err = tx.QueryRow(ctx, `SELECT a.snapshot,a.attempt_number,a.fencing_token,ar.attempt_number,ar.fencing_token,ar.lease_revision,ar.status,ar.worker_id,a.intent_at
		FROM durable_attempts a
		JOIN durable_attempt_reservations ar ON ar.step_id=a.step_id AND ar.attempt_id=a.attempt_id
		WHERE a.attempt_id=$1 AND a.step_id=$2`, key.AttemptID, key.StepID).
		Scan(&attemptRaw, &attemptNumber, &attemptFence, &reservedNumber, &reservedFence, &reservedLeaseRevision, &reservationStatus, &reservedWorker, &attemptIntentAt)
	if err != nil {
		return guardrails.ErrInvalid
	}
	var attemptSnapshot runDomain.AttemptSnapshot
	if json.Unmarshal(attemptRaw, &attemptSnapshot) != nil {
		return guardrails.ErrInvalid
	}
	attempt, err := runDomain.RestoreAttempt(attemptSnapshot)
	if err != nil || attempt.ID() != runDomain.AttemptID(key.AttemptID) ||
		attempt.StepID() != step.ID() || int64(attempt.Number()) != attemptNumber ||
		attempt.ActionID() != action.Action.ID || attempt.ActionVersion() != action.Action.Version ||
		attempt.InputDigest() != step.InputDigest() || int64(attempt.FencingToken()) != attemptFence ||
		attemptNumber != reservedNumber || attemptFence != reservedFence || reservationStatus != "recorded" ||
		reservedWorker != string(attempt.WorkerID()) || !attempt.IntentAt().Truncate(time.Microsecond).Equal(attemptIntentAt.Truncate(time.Microsecond)) {
		// PostgreSQL stores microseconds; the Attempt snapshot keeps the Engine clock's precision.
		return guardrails.ErrInvalid
	}
	if existingReservation {
		if attempt.Number() > step.Attempt() {
			return guardrails.ErrInvalid
		}
	} else if attempt.Number() != step.Attempt() || string(stepSnapshot.LastAttemptID) != key.AttemptID ||
		step.State() != runDomain.StepPreconditionCheck || step.Lease().Owner() != attempt.WorkerID() ||
		step.Lease().FencingToken() != attempt.FencingToken() || int64(step.Lease().Revision()) != reservedLeaseRevision ||
		attemptFence != int64(step.Lease().FencingToken()) || !attempt.DispatchCommittedAt().IsZero() ||
		attempt.OutcomeRef() != "" || attempt.VerificationRef() != "" || attempt.ResultCode() != "" {
		return guardrails.ErrInvalid
	}
	return nil
}

func containsRunStep(ids []runDomain.StepID, wanted runDomain.StepID) bool {
	for _, id := range ids {
		if id == wanted {
			return true
		}
	}
	return false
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
		// The committed dispatch boundary consumes an Action attempt even if the
		// external outcome is unknown. Only held capacity (for example a Run slot)
		// remains HeldUnknown until terminal reconciliation.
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
		// Once the dispatch transaction committed, an Action attempt is charged
		// regardless of a later provider reconciliation. Never refund it here.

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
	query := `SELECT reservation_id,organization_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,
		run_owner_kind,run_owner_org_id,run_owner_team_id,run_owner_scope_key,plan_id,plan_digest,run_id,step_id,attempt_id,
		budget_id,budget_revision,dimension,action_id,action_version,target_digest,policy_revision,amount,
		window_start,window_end,window_timezone,window_tzdata_id,state,charged,audit_ref,created_at,updated_at,rule_snapshot
		FROM autonomy_budget_reservations WHERE reservation_key=$1`
	if lock {
		query += " FOR UPDATE"
	}
	var ruleJSON []byte
	var organizationID, ownerKind, ownerOrg, ownerTeam, ownerScope, runOwnerKind, runOwnerOrg, runOwnerTeam, runOwnerScope string
	var planID, planDigest, runID, stepID, attemptID, budgetID, dimension, actionID string
	var budgetRevision, actionVersion int64
	err := q.QueryRow(ctx, query, key.Digest()).Scan(&out.ID, &organizationID, &ownerKind, &ownerOrg, &ownerTeam, &ownerScope,
		&runOwnerKind, &runOwnerOrg, &runOwnerTeam, &runOwnerScope, &planID, &planDigest, &runID, &stepID, &attemptID,
		&budgetID, &budgetRevision, &dimension, &actionID, &actionVersion, &out.TargetDigest, &out.PolicyRevision, &out.Amount,
		&out.Window.StartUTC, &out.Window.EndUTC, &out.Window.TimeZone, &out.Window.TzdataID, &out.State, &out.Charged, &out.AuditRef, &out.CreatedAt, &out.UpdatedAt, &ruleJSON)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, guardrails.ErrNotFound
	}
	if err != nil {
		return false, guardrails.ErrUnavailable
	}
	out.Key = key
	if actionVersion > 0 {
		out.Action = autonomy.ActionRef{ID: actionID, Version: uint64(actionVersion)}
	}
	switch out.State {
	case guardrails.ReservationReserved, guardrails.ReservationConsumed, guardrails.ReservationReleased, guardrails.ReservationHeldUnknown:
	default:
		return false, guardrails.ErrUnavailable
	}
	if organizationID != key.OrganizationID || ownerKind != string(key.Owner.Kind) || ownerOrg != key.Owner.OrganizationID || ownerTeam != key.Owner.TeamID || ownerScope != budgetOwnerKey(key.Owner.Kind, key.Owner.OrganizationID, key.Owner.TeamID) ||
		runOwnerKind != string(key.RunOwner.Kind) || runOwnerOrg != key.RunOwner.OrganizationID || runOwnerTeam != key.RunOwner.TeamID || runOwnerScope != budgetOwnerKey(key.RunOwner.Kind, key.RunOwner.OrganizationID, key.RunOwner.TeamID) ||
		planID != key.PlanID || planDigest != key.PlanDigest || runID != key.RunID || stepID != key.StepID || attemptID != key.AttemptID ||
		budgetID != key.BudgetID || budgetRevision <= 0 || uint64(budgetRevision) != key.BudgetRevision || dimension != string(key.Dimension) ||
		actionID != key.Action.ID || actionVersion <= 0 || uint64(actionVersion) != key.Action.Version || out.TargetDigest != key.TargetDigest {
		return false, guardrails.ErrUnavailable
	}
	if json.Unmarshal(ruleJSON, &out.Rule) != nil || out.Rule.Validate() != nil || out.Rule.ID != key.BudgetID ||
		out.Rule.Revision != key.BudgetRevision || out.Rule.Dimension != key.Dimension || out.Rule.Owner != key.Owner ||
		out.Action != key.Action || out.Amount <= 0 || uint64(out.Amount) > out.Rule.Limit || out.PolicyRevision == 0 ||
		!identity.ValidID(out.ID) || !identity.ValidID(out.AuditRef) || out.CreatedAt.IsZero() || out.UpdatedAt.Before(out.CreatedAt) {
		return false, guardrails.ErrUnavailable
	}
	out.Window.StartUTC = out.Window.StartUTC.UTC()
	out.Window.EndUTC = out.Window.EndUTC.UTC()
	out.CreatedAt = out.CreatedAt.UTC()
	out.UpdatedAt = out.UpdatedAt.UTC()
	resolvedWindow, windowErr := guardrails.ResolveBudgetWindow(out.Rule, out.CreatedAt)
	if windowErr != nil || resolvedWindow != out.Window {
		return false, guardrails.ErrUnavailable
	}
	return true, nil
}
func durableBudgetRunOwner(ctx context.Context, tx pgx.Tx, organizationID, runID string) (autonomy.OwnerScope, error) {
	if tx == nil || organizationID == "" || runID == "" {
		return autonomy.OwnerScope{}, guardrails.ErrInvalid
	}
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, runID).Scan(&raw); err != nil {
		return autonomy.OwnerScope{}, guardrails.ErrInvalid
	}
	var snapshot runDomain.RunSnapshot
	if json.Unmarshal(raw, &snapshot) != nil {
		return autonomy.OwnerScope{}, guardrails.ErrInvalid
	}
	run, err := runDomain.RestoreRun(snapshot)
	if err != nil || run.ID() != runDomain.RunID(runID) || run.Owner().OrganizationID != organizationID {
		return autonomy.OwnerScope{}, guardrails.ErrInvalid
	}
	steps, loadErr := loadRunStepsFrom(ctx, tx, run.Owner(), run.ID())
	if loadErr != nil || validateRunSnapshots(ctx, tx, run, steps) != nil {
		return autonomy.OwnerScope{}, guardrails.ErrInvalid
	}
	return autonomy.OwnerScope{Kind: autonomy.OwnerKind(run.Owner().Kind), OrganizationID: run.Owner().OrganizationID, TeamID: run.Owner().TeamID}, nil
}

func reservationKey(base guardrails.ReservationKey, rule autonomy.BudgetRule, action autonomy.ActionRef, targetDigest string) guardrails.ReservationKey {
	base.Owner = rule.Owner
	base.Action = action
	base.TargetDigest = targetDigest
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
