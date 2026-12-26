// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
)

const dispatchBoundaryCommandKind = "dispatch_boundary"

// DispatchBoundaryConfig is the trusted server composition of the atomic boundary.
type DispatchBoundaryConfig struct {
	// AuditTrust binds Global/server-owned Kill Switch audit to the deployment Organization.
	AuditTrust DispatchAuditTrust
	Plans      *PlanRepository
	Budgets    *BudgetRepositories
	// LockTimeout and StatementTimeout bound every wait inside the boundary transaction.
	LockTimeout      time.Duration
	StatementTimeout time.Duration
}

// DispatchBoundaryRepository implements runDomain.AtomicDispatchBoundaryRepository.
type DispatchBoundaryRepository struct {
	s   *Store
	cfg DispatchBoundaryConfig
	run *RunRepository
}

var _ runDomain.AtomicDispatchBoundaryRepository = (*DispatchBoundaryRepository)(nil)

// DispatchBoundaryRepository builds the boundary over this Store's pool and consistency domain.
func (s *Store) DispatchBoundaryRepository(cfg DispatchBoundaryConfig) (*DispatchBoundaryRepository, error) {
	runRepo, err := s.RunRepository()
	if err != nil || cfg.Plans == nil {
		return nil, ErrNotInitialized
	}
	if cfg.LockTimeout <= 0 {
		cfg.LockTimeout = 3 * time.Second
	}
	if cfg.StatementTimeout <= 0 {
		cfg.StatementTimeout = 15 * time.Second
	}
	return &DispatchBoundaryRepository{s: s, cfg: cfg, run: runRepo}, nil
}

type dispatchBoundaryReceipt struct {
	Step     runDomain.StepSnapshot     `json:"step"`
	Evidence runDomain.DispatchEvidence `json:"evidence"`
}

// dispatchCommandDigest binds every identifier and trusted input of the command, so a
// reused key with different content is a conflict rather than a replay.
func dispatchCommandDigest(c runDomain.DispatchBoundaryCommand) (runDomain.Digest, error) {
	raw, err := json.Marshal(struct {
		V       string
		Command runDomain.DispatchBoundaryCommand
	}{"kubron.run.dispatch-boundary.v1", c})
	if err != nil {
		return "", runDomain.ErrInvalid
	}
	sum := sha256.Sum256(raw)
	return runDomain.Digest("sha256:" + hex.EncodeToString(sum[:])), nil
}

func (r *DispatchBoundaryRepository) denied(err error) error {
	if err == nil {
		return runDomain.ErrDispatchDenied
	}
	if errors.Is(err, runDomain.ErrIdempotencyConflict) || errors.Is(err, runDomain.ErrLeaseLost) ||
		errors.Is(err, runDomain.ErrRunNotDispatchable) || errors.Is(err, runDomain.ErrVersionConflict) {
		return err
	}
	return fmt.Errorf("%w: %w", runDomain.ErrDispatchDenied, err)
}

// CommitDispatchBoundary performs the whole dispatch boundary in one PostgreSQL transaction.
// Lock/Check order (ADR-0074 contract for Lane D):
//
//	1 BEGIN + bounded lock/statement timeouts
//	2 GuardDispatchTx            (control advisory locks Global→Org→Cluster→Action→Rollout, no early StopCriteria read)
//	3 Organization fence FOR SHARE
//	4 committed Plan + tx-bound revision vector validation
//	5 Budget consume (caller-owned savepoint, no nested tx)
//	6 Run → Steps → Attempt row locks, authoritative re-read and CAS checks
//	7 clock_timestamp() after all decision locks
//	8 final StopCriteria + Time Window evaluation at that DB instant
//	9 Step CAS + Attempt boundary + durable receipt/evidence
//	10 COMMIT; an unestablished commit is ErrOutcomeUnknown, never Fresh.
func (r *DispatchBoundaryRepository) CommitDispatchBoundary(ctx context.Context, cmd runDomain.DispatchBoundaryCommand) (runDomain.DispatchBoundaryResult, error) {
	if r == nil || r.s == nil || r.s.pool == nil {
		return runDomain.DispatchBoundaryResult{}, runDomain.ErrUnavailable
	}
	if err := cmd.Validate(); err != nil {
		return runDomain.DispatchBoundaryResult{}, err
	}
	digest, err := dispatchCommandDigest(cmd)
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, err
	}
	// Lock-free replay pre-check. A replay is acknowledgement only.
	if res, ok, err := r.readReceipt(ctx, r.s.pool, cmd.Owner, cmd.CommandID, digest); err != nil {
		return runDomain.DispatchBoundaryResult{}, err
	} else if ok {
		return res, nil
	}
	res, err := r.commitOnce(ctx, cmd, digest)
	if err == nil || errors.Is(err, runDomain.ErrOutcomeUnknown) {
		if err != nil {
			// Only a readback by the same key can establish what happened.
			if rb, ok, rbErr := r.readReceipt(context.WithoutCancel(ctx), r.s.pool, cmd.Owner, cmd.CommandID, digest); rbErr == nil && ok {
				return rb, nil
			}
		}
		return res, err
	}
	// A concurrent identical command may have committed first: its receipt is a replay.
	if errors.Is(err, runDomain.ErrVersionConflict) || errors.Is(err, runDomain.ErrLeaseLost) || errors.Is(err, runDomain.ErrDispatchDenied) {
		if rb, ok, rbErr := r.readReceipt(context.WithoutCancel(ctx), r.s.pool, cmd.Owner, cmd.CommandID, digest); rbErr == nil && ok {
			return rb, nil
		}
	}
	return runDomain.DispatchBoundaryResult{}, err
}

func (r *DispatchBoundaryRepository) commitOnce(ctx context.Context, cmd runDomain.DispatchBoundaryCommand, digest runDomain.Digest) (runDomain.DispatchBoundaryResult, error) {
	tx, err := r.s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, mapRunDBError(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	if _, err = tx.Exec(ctx, fmt.Sprintf(`SET LOCAL lock_timeout = '%dms'`, r.cfg.LockTimeout.Milliseconds())); err != nil {
		return runDomain.DispatchBoundaryResult{}, mapRunDBError(err)
	}
	if _, err = tx.Exec(ctx, fmt.Sprintf(`SET LOCAL statement_timeout = '%dms'`, r.cfg.StatementTimeout.Milliseconds())); err != nil {
		return runDomain.DispatchBoundaryResult{}, mapRunDBError(err)
	}

	// 2. Controls: first lock class.
	proof, err := guardDispatchTx(ctx, tx, cmd.Facts, cmd.ExpectedControls, r.cfg.AuditTrust, false)
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	// 3. Organization revision fence.
	if err = LockOrganizationRevisionFenceTx(ctx, tx, cmd.Owner.OrganizationID, RevisionFenceShare); err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	var fenceRevision int64
	if err = tx.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, cmd.Owner.OrganizationID).Scan(&fenceRevision); err != nil || fenceRevision <= 0 {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	// 4. Committed Plan + tx-bound revision vector (no nested transaction).
	committed, err := r.loadCommittedPlanTx(ctx, tx, cmd)
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	if committed.Payload.Revisions.FenceDomain != "organization" ||
		committed.Payload.Revisions.FenceRevision == 0 || uint64(fenceRevision) != committed.Payload.Revisions.FenceRevision {
		return runDomain.DispatchBoundaryResult{}, r.denied(plan.ErrConflict)
	}
	if err = r.cfg.Plans.ValidateForExecutionTx(ctx, tx, planOwner(cmd.Owner), committed); err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	// 5. Budget consume, caller-owned. Replay of a consume inside a fresh boundary is a deny.
	var budgetRefs []string
	budgetOutcome := ""
	if len(cmd.BudgetKeys) > 0 {
		if r.cfg.Budgets == nil {
			return runDomain.DispatchBoundaryResult{}, r.denied(runDomain.ErrUnavailable)
		}
		budgetAt, clockErr := ReadDatabaseTimeTx(ctx, tx)
		if clockErr != nil {
			return runDomain.DispatchBoundaryResult{}, r.denied(clockErr)
		}
		outcome, consumeErr := r.cfg.Budgets.ConsumeAttemptInTransaction(ctx, tx, cmd.BudgetKeys, budgetAt, string(cmd.CommandID))
		if consumeErr != nil {
			return runDomain.DispatchBoundaryResult{}, r.denied(consumeErr)
		}
		if outcome != AttemptConsumptionFresh {
			return runDomain.DispatchBoundaryResult{}, r.denied(errors.New("budget attempt already consumed"))
		}
		budgetOutcome = "consumed"
		for _, key := range cmd.BudgetKeys {
			budgetRefs = append(budgetRefs, key.BudgetID+"@"+fmt.Sprint(key.BudgetRevision)+"/"+string(key.Dimension))
		}
	}
	// 6. Run → Steps → Attempt, authoritative re-read under locks.
	locked, err := r.lockAndVerifyTx(ctx, tx, cmd, committed)
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	// 7. DB instant after every decision-relevant lock.
	var now time.Time
	if err = tx.QueryRow(ctx, `SELECT clock_timestamp()`).Scan(&now); err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	now = now.UTC().Round(0)
	if err = r.cfg.Plans.RevalidateTimeBoundAuthorizationTx(ctx, tx, planOwner(cmd.Owner), committed, now); err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	// 8. Final rollout and Time Window checks happen only after controls, Organization,
	// Plan, Budget, Run, Step and Attempt locks are held. The rollout advisory lock acquired
	// by GuardDispatchTx keeps the observed revision and stop latch stable through commit.
	rolloutScope := autonomy.RolloutScope{DeploymentID: cmd.Facts.DeploymentID, OrganizationID: cmd.Facts.Organization, ClusterID: cmd.Facts.Cluster}
	if err = CheckRolloutStopCriteriaTx(ctx, tx, rolloutScope, proof.RolloutRevision); err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	// Time Window at the same DB instant (fail closed on missing facts for Autonomous).
	if err = checkPlanTimeWindows(committed, plan.ActionRef{ID: locked.step.ActionID(), Version: locked.step.ActionVersion()}, now, cmd.Autonomous); err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	// 9. Build the transition from LOCKED records only.
	at := now
	for _, floor := range []time.Time{locked.step.UpdatedAt(), locked.attempt.IntentAt()} {
		if floor.After(at) {
			at = floor.UTC()
		}
	}
	tr, err := runDomain.NewStepTransition(runDomain.StepExecuting, "", at)
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	tr = tr.WithDispatchBoundary(locked.attempt)
	if a, ok := tr.Attempt(); !ok || a.DispatchCommittedAt().IsZero() {
		return runDomain.DispatchBoundaryResult{}, r.denied(runDomain.ErrInvalidTransition)
	}
	next, err := r.run.applyLockedStepTransitionTx(ctx, tx, lockedStepTransition{
		Owner: cmd.Owner, Run: locked.run, Step: locked.step, Binding: locked.binding,
		ExpectedVersion: cmd.ExpectedStepVersion, WorkerID: runDomain.WorkerID(cmd.WorkerID),
		FencingToken: cmd.FencingToken, LeaseRevision: cmd.LeaseRevision, Transition: tr, AllowRolloutDispatch: true,
	})
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	evidence := runDomain.DispatchEvidence{
		CommandID: cmd.CommandID, AttemptID: cmd.AttemptID, PlanID: cmd.PlanID, PlanDigest: cmd.PlanDigest,
		RunID: cmd.RunID, StepID: cmd.StepID, ActionID: cmd.Facts.ActionID, ActionVersion: cmd.Facts.ActionVersion,
		Target: cmd.Facts.Target, ControlsProof: proof, OrganizationFence: uint64(fenceRevision),
		BudgetReservations: budgetRefs, BudgetOutcome: budgetOutcome, BoundaryAt: at, WorkerID: cmd.WorkerID,
		FencingToken: cmd.FencingToken, StepVersion: next.Version(), IntentAuditEventID: cmd.IntentAuditEventID,
	}
	if err = saveCommand(ctx, tx, cmd.Owner, cmd.CommandID, dispatchBoundaryCommandKind, digest,
		dispatchBoundaryReceipt{Step: next.Snapshot(), Evidence: evidence}); err != nil {
		return runDomain.DispatchBoundaryResult{}, r.denied(err)
	}
	// 10. Commit. Any failure here is ambiguous, never Fresh.
	if err = tx.Commit(ctx); err != nil {
		return runDomain.DispatchBoundaryResult{}, runDomain.ErrOutcomeUnknown
	}
	return runDomain.DispatchBoundaryResult{Kind: runDomain.DispatchBoundaryFresh, Step: next, Evidence: evidence}, nil
}

type lockedDispatchRecords struct {
	run     runDomain.Run
	step    runDomain.Step
	attempt runDomain.Attempt
	binding *autonomy.RolloutBinding
}

func planOwner(o runDomain.OwnerScope) plan.OwnerScope {
	return plan.OwnerScope{Kind: plan.OwnerKind(o.Kind), OrganizationID: o.OrganizationID, TeamID: o.TeamID}
}

func (r *DispatchBoundaryRepository) loadCommittedPlanTx(ctx context.Context, tx pgx.Tx, cmd runDomain.DispatchBoundaryCommand) (plan.Plan, error) {
	var raw []byte
	if err := tx.QueryRow(ctx, `SELECT document FROM committed_plans WHERE organization_id=$1 AND owner_kind=$2 AND team_id=$3 AND plan_id=$4`,
		cmd.Owner.OrganizationID, string(cmd.Owner.Kind), cmd.Owner.TeamID, cmd.PlanID).Scan(&raw); err != nil {
		return plan.Plan{}, runDomain.ErrUnavailable
	}
	p, err := decodePlan(raw)
	if err != nil || p.Validate() != nil || p.ID != cmd.PlanID || p.Digest != string(cmd.PlanDigest) || !p.Owner.Equal(planOwner(cmd.Owner)) {
		return plan.Plan{}, runDomain.ErrPlanMismatch
	}
	return p, nil
}

// lockAndVerifyTx takes Run → every Step → Attempt row locks and re-verifies every fact the
// boundary depends on from those locked records. Nothing is taken from a pre-read.
func (r *DispatchBoundaryRepository) lockAndVerifyTx(ctx context.Context, tx pgx.Tx, cmd runDomain.DispatchBoundaryCommand, committed plan.Plan) (lockedDispatchRecords, error) {
	var out lockedDispatchRecords
	key := runOwnerKey(cmd.Owner)
	var runRaw []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE owner_scope_key=$1 AND run_id=$2 FOR UPDATE`, key, string(cmd.RunID)).Scan(&runRaw); err != nil {
		return out, mapRunDBError(err)
	}
	parent, err := decodeRun(runRaw)
	if err != nil {
		return out, err
	}
	if err = checkRunScope(parent, cmd.Owner, cmd.RunID); err != nil {
		return out, err
	}
	if parent.PlanID() != cmd.PlanID || parent.PlanDigest() != cmd.PlanDigest {
		return out, runDomain.ErrPlanMismatch
	}
	if parent.State() != runDomain.RunQueued && parent.State() != runDomain.RunRunning {
		return out, runDomain.ErrRunNotDispatchable
	}
	if !parent.CancelRequestedAt().IsZero() {
		return out, runDomain.ErrRunNotDispatchable
	}
	steps, err := r.run.loadRunStepsForUpdate(ctx, tx, cmd.Owner, cmd.RunID)
	if err != nil {
		return out, err
	}
	binding, err := validateDurableRolloutBinding(ctx, tx, parent, steps, cmd.StepID)
	if err != nil {
		return out, runDomain.ErrUnavailable
	}
	var step runDomain.Step
	found := false
	for _, candidate := range steps {
		if candidate.ID() == cmd.StepID {
			step, found = candidate, true
			break
		}
	}
	if !found {
		return out, runDomain.ErrUnavailable
	}
	if step.State() != runDomain.StepPreconditionCheck {
		return out, runDomain.ErrInvalidTransition
	}
	if step.Version() != cmd.ExpectedStepVersion {
		return out, runDomain.ErrVersionConflict
	}
	if step.ActionID() != cmd.Facts.ActionID || step.ActionVersion() != cmd.Facts.ActionVersion || step.ClusterID() != cmd.Facts.Cluster ||
		step.LastAttemptID() != cmd.AttemptID || step.IntentAuditEventID() != cmd.IntentAuditEventID {
		return out, runDomain.ErrInvalidTransition
	}
	if int(step.Ordinal()) >= len(committed.Payload.Operation.Actions) {
		return out, runDomain.ErrPlanMismatch
	}
	if err = validateCommittedStepIdentity(committed, committed.Payload.Operation.Actions[step.Ordinal()], step); err != nil {
		return out, err
	}
	// Exact target binding: the Facts target must equal the durable rollout binding when
	// present, otherwise the immutable Plan target the Step identity was verified against.
	if binding != nil && binding.Target != cmd.Facts.Target {
		return out, runDomain.ErrPlanMismatch
	}
	var attemptRaw []byte
	var number, fencing int64
	if err = tx.QueryRow(ctx, `SELECT attempt_number,fencing_token,snapshot FROM durable_attempts WHERE step_id=$1 AND attempt_id=$2 FOR UPDATE`,
		string(cmd.StepID), string(cmd.AttemptID)).Scan(&number, &fencing, &attemptRaw); err != nil {
		return out, mapRunDBError(err)
	}
	var snapshot runDomain.AttemptSnapshot
	if err = json.Unmarshal(attemptRaw, &snapshot); err != nil || snapshot.StepID != cmd.StepID || snapshot.ID != cmd.AttemptID {
		return out, runDomain.ErrUnavailable
	}
	attempt, err := runDomain.RestoreAttempt(snapshot)
	if err != nil {
		return out, err
	}
	if number < 1 || uint64(number) != uint64(attempt.Number()) || uint64(fencing) != attempt.FencingToken() ||
		attempt.Number() != step.Attempt() || !attempt.DispatchCommittedAt().IsZero() ||
		string(attempt.WorkerID()) != cmd.WorkerID || attempt.FencingToken() != cmd.FencingToken ||
		attempt.ActionID() != step.ActionID() || attempt.ActionVersion() != step.ActionVersion() || attempt.InputDigest() != step.InputDigest() {
		return out, runDomain.ErrInvalidTransition
	}
	lease := step.Lease()
	if lease.Empty() || string(lease.Owner()) != cmd.WorkerID || lease.FencingToken() != cmd.FencingToken || lease.Revision() != cmd.LeaseRevision {
		return out, runDomain.ErrLeaseLost
	}
	return lockedDispatchRecords{run: parent, step: step, attempt: attempt, binding: binding}, nil
}

// checkPlanTimeWindows evaluates the effective Time Windows of the exact Action decision at
// the supplied PostgreSQL instant. Legacy windows are UTC minute-of-day; rule sets use the
// Lane B evaluator with the pinned tzdata. An Autonomous boundary without a decision,
// without constraints, or with an evaluation error is denied.
func checkPlanTimeWindows(p plan.Plan, action plan.ActionRef, at time.Time, autonomous bool) error {
	var effective *autonomy.EffectiveConstraints
	for _, d := range p.Payload.Policy.ActionDecisions {
		if d.Action == action {
			effective = d.Effective
			break
		}
	}
	if effective == nil {
		if autonomous {
			return errors.New("autonomous action decision missing")
		}
		return nil
	}
	if autonomous && effective.Mode != autonomy.Autonomous {
		return errors.New("plan decision is not autonomous")
	}
	if len(effective.AllowedTimeWindows) > 0 {
		minute := at.Hour()*60 + at.Minute()
		ok := false
		for _, w := range effective.AllowedTimeWindows {
			if minute < w.StartMinute || minute >= w.EndMinute {
				continue
			}
			if len(w.Days) == 0 {
				ok = true
				break
			}
			for _, day := range w.Days {
				if day == at.Weekday() {
					ok = true
				}
			}
		}
		if !ok {
			return errors.New("outside allowed time window")
		}
	}
	for _, set := range effective.TimeWindowSets {
		matched := false
		for _, rule := range set {
			result, err := autonomy.EvaluateTimeWindow(at, rule, autonomy.PinnedTimeZoneDatabaseID)
			if err != nil {
				return err
			}
			if result.Allowed {
				matched = true
				break
			}
		}
		if !matched {
			return errors.New("outside time window rule set")
		}
	}
	return nil
}

type receiptQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

func (r *DispatchBoundaryRepository) readReceipt(ctx context.Context, q receiptQuerier, owner runDomain.OwnerScope, id runDomain.CommandID, digest runDomain.Digest) (runDomain.DispatchBoundaryResult, bool, error) {
	var storedKind, storedDigest string
	var raw []byte
	err := q.QueryRow(ctx, `SELECT command_kind,command_digest,receipt FROM durable_run_commands WHERE owner_scope_key=$1 AND command_id=$2`,
		runOwnerKey(owner), string(id)).Scan(&storedKind, &storedDigest, &raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return runDomain.DispatchBoundaryResult{}, false, nil
	}
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, false, runDomain.ErrUnavailable
	}
	if storedKind != dispatchBoundaryCommandKind || (digest != "" && storedDigest != string(digest)) {
		return runDomain.DispatchBoundaryResult{}, false, runDomain.ErrIdempotencyConflict
	}
	var receipt dispatchBoundaryReceipt
	if err = json.Unmarshal(raw, &receipt); err != nil {
		return runDomain.DispatchBoundaryResult{}, false, runDomain.ErrUnavailable
	}
	step, err := runDomain.RestoreStep(receipt.Step)
	if err != nil {
		return runDomain.DispatchBoundaryResult{}, false, err
	}
	return runDomain.DispatchBoundaryResult{Kind: runDomain.DispatchBoundaryReplay, Step: step, Evidence: receipt.Evidence}, true, nil
}

// ReadDispatchBoundary is readback by key on the authoritative primary. Never authorization.
func (r *DispatchBoundaryRepository) ReadDispatchBoundary(ctx context.Context, owner runDomain.OwnerScope, id runDomain.CommandID) (runDomain.DispatchBoundaryResult, bool, error) {
	if r == nil || r.s == nil || r.s.pool == nil || owner.Validate() != nil || id == "" {
		return runDomain.DispatchBoundaryResult{}, false, runDomain.ErrInvalid
	}
	return r.readReceipt(ctx, r.s.pool, owner, id, "")
}
