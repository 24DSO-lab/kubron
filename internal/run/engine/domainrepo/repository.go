// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package domainrepo implements engine.Repository on top of the Run domain repositories
// (File and PostgreSQL). It owns no business rules and no storage: every transition is a
// domain command executed atomically and fenced by the underlying repository, and the
// Run/Step state machine stays in internal/run.
package domainrepo

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
)

const pageSize = 100

// Config lists the persistence ports and the committed Plan reader. All fields are required.
type Config struct {
	Runs     run.RunRepository
	Steps    run.StepRepository
	Recovery run.RecoveryRepository
	Plans    engine.PlanReader
	Clock    engine.Clock
	// Boundary is the optional single atomic PostgreSQL dispatch boundary (Phase 6).
	Boundary run.AtomicDispatchBoundaryRepository
	// RunTerminal, when set, is called with every Run observed in a terminal state by AdvanceRun
	// (including repeated calls, which heal an earlier failed call). It releases Run-level held
	// Budget capacity. A Run is terminal only when no Step is Unknown, so the outcome is reliable.
	RunTerminal RunTerminalSettler
}

// TerminalEvidence is the durable proof, read from the Run's own Step records by settleTerminal,
// that every external outcome of the terminal Run is definitive. Definitive is true only if no Step
// that was dispatched is Unknown or still in flight and every dispatched Step that finished carries
// the Critical Audit intent its reconciliation or verification bound the outcome to. Without it a
// HeldUnknown reservation must never be released: a terminal Run alone is not that proof.
type TerminalEvidence struct {
	Definitive bool
}

// RunTerminalSettler settles Run-level Budget reservations of a terminal Run, idempotently.
type RunTerminalSettler interface {
	SettleTerminalRun(context.Context, engine.Run, TerminalEvidence) error
}

type Repository struct{ c Config }

var _ engine.Repository = (*Repository)(nil)
var _ engine.AtomicDispatcher = (*Repository)(nil)

func New(c Config) (*Repository, error) {
	if c.Runs == nil || c.Steps == nil || c.Recovery == nil || c.Plans == nil || c.Clock == nil {
		return nil, errors.New("run engine domain repository: incomplete configuration")
	}
	return &Repository{c: c}, nil
}

func (r *Repository) now() time.Time { return r.c.Clock().UTC().Round(0) }

func (r *Repository) GetRun(ctx context.Context, o plan.OwnerScope, id string) (engine.Run, error) {
	v, err := r.c.Runs.GetRun(ctx, o, run.RunID(id))
	if err != nil {
		return engine.Run{}, mapErr(err)
	}
	return toRun(v), nil
}

func (r *Repository) GetStep(ctx context.Context, o plan.OwnerScope, runID, stepID string) (engine.Step, error) {
	v, err := r.c.Steps.GetStep(ctx, o, run.StepID(stepID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	if string(v.RunID()) != runID {
		return engine.Step{}, engine.ErrNotFound
	}
	return r.toStep(ctx, v)
}

func (r *Repository) listSteps(ctx context.Context, o plan.OwnerScope, id run.RunID) ([]run.Step, error) {
	var all []run.Step
	var cursor run.PageCursor
	for {
		page, next, err := r.c.Steps.ListSteps(ctx, o, id, cursor, pageSize)
		if err != nil {
			return nil, mapErr(err)
		}
		all = append(all, page...)
		if next == (run.PageCursor{}) || len(page) == 0 {
			break
		}
		cursor = next
	}
	sort.Slice(all, func(i, j int) bool { return all[i].Ordinal() < all[j].Ordinal() })
	return all, nil
}

// ClaimNextStep claims the first non-succeeded Step in manifest order. A Step is never
// claimed out of order, and nothing is claimed for a Run that has a cancellation request.
func (r *Repository) ClaimNextStep(ctx context.Context, req engine.ClaimRequest) (engine.Claim, error) {
	if req.Owner.Validate() != nil || req.RunID == "" || req.WorkerID == "" {
		return engine.Claim{}, engine.ErrIntegrity
	}
	rn, err := r.c.Runs.GetRun(ctx, req.Owner, run.RunID(req.RunID))
	if err != nil {
		return engine.Claim{}, mapErr(err)
	}
	if !rn.CancelRequestedAt().IsZero() || rn.State() == run.RunCancelRequested {
		return engine.Claim{}, engine.ErrCancelled
	}
	if rn.State() != run.RunQueued && rn.State() != run.RunRunning {
		return engine.Claim{}, fmt.Errorf("%w: run state %s", engine.ErrBlocked, rn.State())
	}
	steps, err := r.listSteps(ctx, req.Owner, rn.ID())
	if err != nil {
		return engine.Claim{}, err
	}
	var st run.Step
	found := false
	for _, s := range steps {
		if s.State() != run.StepSucceeded {
			st, found = s, true
			break
		}
	}
	if !found {
		return engine.Claim{}, fmt.Errorf("%w: no runnable step", engine.ErrConflict)
	}
	now := r.now()
	switch st.State() {
	case run.StepPending:
	case run.StepRetryWait:
		if st.NextAttemptAt().After(now) {
			return engine.Claim{}, fmt.Errorf("%w: retry not due", engine.ErrConflict)
		}
	case run.StepBlocked, run.StepFailed, run.StepUnknown, run.StepInterrupted:
		return engine.Claim{}, fmt.Errorf("%w: step state %s", engine.ErrBlocked, st.State())
	default:
		return engine.Claim{}, fmt.Errorf("%w: step state %s", engine.ErrConflict, st.State())
	}
	duration := req.LeaseUntil.Sub(now).Round(time.Millisecond)
	if duration <= 0 || duration > run.MaxLeaseDuration {
		return engine.Claim{}, engine.ErrIntegrity
	}
	cmd := run.ClaimStepCommand{
		Owner: req.Owner, RunID: rn.ID(), StepID: st.ID(), WorkerID: run.WorkerID(req.WorkerID),
		ExpectedVersion: st.Version(), CommandID: commandID("claim", string(st.ID()), fmt.Sprint(st.Version()), req.WorkerID, duration.String()),
		LeaseDuration: duration, Purpose: run.LeaseExecution,
	}
	if cmd.CommandDigest, err = run.ClaimStepCommandDigest(cmd); err != nil {
		return engine.Claim{}, mapErr(err)
	}
	receipt, err := r.c.Steps.ClaimStep(ctx, cmd)
	if err != nil {
		return engine.Claim{}, mapErr(err)
	}
	return r.claimView(ctx, req.Owner, rn.ID(), receipt.Step())
}

func (r *Repository) claimView(ctx context.Context, o plan.OwnerScope, id run.RunID, step run.Step) (engine.Claim, error) {
	rn, err := r.c.Runs.GetRun(ctx, o, id)
	if err != nil {
		return engine.Claim{}, mapErr(err)
	}
	committed, err := r.c.Plans.GetCommittedPlan(ctx, o, rn.PlanID())
	if err != nil {
		return engine.Claim{}, err
	}
	es, err := r.toStep(ctx, step)
	if err != nil {
		return engine.Claim{}, err
	}
	return engine.Claim{Run: toRun(rn), Step: es, Plan: committed}, nil
}

func (r *Repository) RenewLease(ctx context.Context, req engine.LeaseRenewalRequest) (engine.Lease, error) {
	cmd := run.RenewLeaseCommand{
		Owner: req.Owner, StepID: run.StepID(req.StepID), WorkerID: run.WorkerID(req.WorkerID), FencingToken: req.FencingToken,
		ExpectedLeaseRevision: req.LeaseRevision, CommandID: commandID("renew", req.CommandID, req.StepID),
		LeaseDuration: req.LeaseDuration,
	}
	var err error
	if cmd.CommandDigest, err = run.RenewLeaseCommandDigest(cmd); err != nil {
		return engine.Lease{}, mapErr(err)
	}
	receipt, err := r.c.Steps.RenewLease(ctx, cmd)
	if err != nil {
		return engine.Lease{}, mapErr(err)
	}
	return toLease(receipt.Lease()), nil
}

func (r *Repository) transition(ctx context.Context, o plan.OwnerScope, step run.Step, expected uint64, worker string, token, leaseRevision uint64, kind string, tr run.StepTransition, extra ...string) (run.Step, error) {
	cmd := run.TransitionStepCommand{
		Owner: o, StepID: step.ID(), ExpectedVersion: expected,
		CommandID: commandID(kind, append([]string{string(step.ID()), fmt.Sprint(expected)}, extra...)...),
		WorkerID:  run.WorkerID(worker), FencingToken: token, LeaseRevision: leaseRevision, Transition: tr,
	}
	var err error
	if cmd.CommandDigest, err = run.TransitionStepCommandDigest(cmd); err != nil {
		return run.Step{}, mapErr(err)
	}
	receipt, err := r.c.Steps.TransitionStep(ctx, cmd)
	if err != nil {
		return run.Step{}, err
	}
	return receipt.Step(), nil
}

// BeginStepIntent performs claimed -> precondition_check and records the durable Attempt
// intent marker. It does not dispatch anything: the caller must append the Critical Audit
// intent before MarkDispatchBoundary.
func (r *Repository) BeginStepIntent(ctx context.Context, req engine.IntentRequest) (engine.Step, engine.Attempt, error) {
	cur, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return engine.Step{}, engine.Attempt{}, mapErr(err)
	}
	at := notBefore(req.At, cur.UpdatedAt())
	pre, err := run.NewStepTransition(run.StepPreconditionCheck, "", at)
	if err != nil {
		return engine.Step{}, engine.Attempt{}, mapErr(err)
	}
	checked, err := r.transition(ctx, req.Owner, cur, req.ExpectedVersion, req.WorkerID, req.FencingToken, req.LeaseRevision, "precondition", pre)
	if err != nil {
		return engine.Step{}, engine.Attempt{}, mapErr(err)
	}
	attempt, err := run.NewAttempt(checked, run.AttemptID(req.AttemptID), run.WorkerID(req.WorkerID), req.FencingToken, at)
	if err != nil {
		return engine.Step{}, engine.Attempt{}, mapErr(err)
	}
	cmd := run.RecordStepIntentCommand{
		Owner: req.Owner, StepID: checked.ID(), ExpectedVersion: checked.Version(),
		CommandID: commandID("intent", string(checked.ID()), fmt.Sprint(checked.Version()), req.AttemptID),
		WorkerID:  run.WorkerID(req.WorkerID), FencingToken: req.FencingToken, LeaseRevision: req.LeaseRevision,
		Attempt: attempt, AuditEventID: req.AuditEventID, RecordedAt: at,
	}
	if cmd.CommandDigest, err = run.RecordStepIntentCommandDigest(cmd); err != nil {
		return engine.Step{}, engine.Attempt{}, mapErr(err)
	}
	receipt, err := r.c.Steps.RecordStepIntent(ctx, cmd)
	if err != nil {
		return engine.Step{}, engine.Attempt{}, mapErr(err)
	}
	es, err := r.toStep(ctx, receipt.Step())
	if err != nil {
		return engine.Step{}, engine.Attempt{}, err
	}
	return es, toAttempt(attempt), nil
}

// MarkDispatchBoundary is the fenced durable dispatch boundary. If a cancellation request
// won the race it reports ErrCancelled and nothing may be dispatched.
func (r *Repository) MarkDispatchBoundary(ctx context.Context, req engine.DispatchRequest) (engine.Step, error) {
	cur, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	attempt, err := r.c.Steps.GetAttempt(ctx, req.Owner, cur.ID(), run.AttemptID(req.AttemptID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	at := notBefore(req.At, cur.UpdatedAt(), attempt.IntentAt())
	tr, err := run.NewStepTransition(run.StepExecuting, "", at)
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	tr = tr.WithDispatchBoundary(attempt)
	if a, ok := tr.Attempt(); !ok || a.DispatchCommittedAt().IsZero() {
		return engine.Step{}, engine.ErrIntegrity // the domain silently ignored the boundary
	}
	next, err := r.transition(ctx, req.Owner, cur, req.ExpectedVersion, req.WorkerID, req.FencingToken, req.LeaseRevision, "dispatch", tr, req.AttemptID)
	if err != nil {
		if errors.Is(err, run.ErrInvalidTransition) || errors.Is(err, run.ErrRunNotDispatchable) {
			if r.cancelWon(ctx, req.Owner, req.RunID, cur.ID()) {
				return engine.Step{}, engine.ErrCancelled
			}
		}
		return engine.Step{}, mapErr(err)
	}
	return r.toStep(ctx, next)
}

func (r *Repository) cancelWon(ctx context.Context, o plan.OwnerScope, runID string, stepID run.StepID) bool {
	if s, err := r.c.Steps.GetStep(ctx, o, stepID); err == nil && s.State() == run.StepCancelRequested {
		return true
	}
	if rn, err := r.c.Runs.GetRun(ctx, o, run.RunID(runID)); err == nil && (!rn.CancelRequestedAt().IsZero() || rn.State() == run.RunCancelRequested) {
		return true
	}
	return false
}

// ValidateFence is a read-side fast check immediately before dispatch. Authoritative lease
// decisions (using the repository clock) are made by every fenced write that follows.
func (r *Repository) ValidateFence(ctx context.Context, o plan.OwnerScope, runID, stepID, worker string, token, revision uint64) error {
	s, err := r.c.Steps.GetStep(ctx, o, run.StepID(stepID))
	if err != nil {
		return mapErr(err)
	}
	if string(s.RunID()) != runID {
		return engine.ErrNotFound
	}
	l := s.Lease()
	if s.State() == run.StepUnknown && l.Empty() { // virtual reconciliation claim, see ClaimReconciliation
		if string(run.WorkerID(worker)) != "" && token == s.LastFencingToken()+1 && revision == s.LeaseRevision()+1 {
			return nil
		}
		return engine.ErrFenced
	}
	if l.Empty() || string(l.Owner()) != worker || l.FencingToken() != token || l.Revision() != revision || !r.now().Before(l.ExpiresAt()) {
		return engine.ErrFenced
	}
	return nil
}

func (r *Repository) RecordProvisionalOutcome(ctx context.Context, req engine.ProvisionalRequest) (engine.Step, error) {
	cur, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	if cur.IntentAuditEventID() == "" || cur.IntentAuditEventID() != req.AuditEventID || string(cur.LastAttemptID()) != req.AttemptID {
		return engine.Step{}, engine.ErrIntegrity
	}
	attempt, err := r.c.Steps.GetAttempt(ctx, req.Owner, cur.ID(), run.AttemptID(req.AttemptID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	ref, err := encodeProvisional(req.Outcome)
	if err != nil {
		return engine.Step{}, err
	}
	at := notBefore(r.now(), cur.UpdatedAt(), attempt.DispatchCommittedAt())
	tr, err := run.NewStepTransition(run.StepVerificationPending, "", at)
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	tr = tr.WithAttemptProviderOutcome(attempt, ref, string(req.Outcome.Result))
	if a, ok := tr.Attempt(); !ok || a.OutcomeRef() != ref {
		return engine.Step{}, engine.ErrIntegrity
	}
	next, err := r.transition(ctx, req.Owner, cur, req.ExpectedVersion, req.WorkerID, req.FencingToken, req.LeaseRevision, "provisional", tr, req.AttemptID)
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	return r.toStep(ctx, next)
}

func (r *Repository) FinalizeStepOutcome(ctx context.Context, req engine.FinalizeRequest) (engine.Step, error) {
	cur, attempt, outcome, err := r.provisionalFor(ctx, req)
	if err != nil {
		return engine.Step{}, err
	}
	tr, err := finalTransition(cur, attempt, outcome, req.AuditEventID, notBefore(r.now(), cur.UpdatedAt()))
	if err != nil {
		return engine.Step{}, err
	}
	next, err := r.transition(ctx, req.Owner, cur, req.ExpectedVersion, req.WorkerID, req.FencingToken, req.LeaseRevision, "finalize", tr, req.AttemptID)
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	return r.toStep(ctx, next)
}

func (r *Repository) provisionalFor(ctx context.Context, req engine.FinalizeRequest) (run.Step, run.Attempt, engine.VerifiedOutcome, error) {
	cur, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return run.Step{}, run.Attempt{}, engine.VerifiedOutcome{}, mapErr(err)
	}
	if cur.IntentAuditEventID() == "" || cur.IntentAuditEventID() != req.AuditEventID || string(cur.LastAttemptID()) != req.AttemptID {
		return run.Step{}, run.Attempt{}, engine.VerifiedOutcome{}, engine.ErrIntegrity
	}
	attempt, err := r.c.Steps.GetAttempt(ctx, req.Owner, cur.ID(), run.AttemptID(req.AttemptID))
	if err != nil {
		return run.Step{}, run.Attempt{}, engine.VerifiedOutcome{}, mapErr(err)
	}
	outcome, ok, err := decodeProvisional(attempt.OutcomeRef())
	if err != nil || !ok || attempt.ResultCode() != string(outcome.Result) {
		return run.Step{}, run.Attempt{}, engine.VerifiedOutcome{}, engine.ErrIntegrity
	}
	return cur, attempt, outcome, nil
}

func finalTransition(cur run.Step, attempt run.Attempt, outcome engine.VerifiedOutcome, auditEventID string, at time.Time) (run.StepTransition, error) {
	target, reason := run.StepSucceeded, ""
	if outcome.Result != "succeeded" {
		target, reason = run.StepFailed, outcome.ReasonCode
	}
	tr, err := run.NewStepTransition(target, reason, at)
	if err != nil {
		return run.StepTransition{}, mapErr(err)
	}
	verification := opaque("verification", string(attempt.ID()))
	tr = tr.WithVerification(verification, auditEventID).WithAttemptOutcome(attempt, attempt.OutcomeRef(), verification, attempt.ResultCode())
	if a, ok := tr.Attempt(); !ok || a.VerificationRef() != verification {
		return run.StepTransition{}, engine.ErrIntegrity
	}
	return tr, nil
}

func (r *Repository) BlockUndispatchedStep(ctx context.Context, req engine.BlockRequest) (engine.Step, error) {
	cur, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	if cur.DispatchCommitted() {
		return engine.Step{}, engine.ErrIntegrity // a dispatched Step is never "blocked": it is unknown
	}
	tr, err := run.NewStepTransition(run.StepBlocked, req.ReasonCode, notBefore(r.now(), cur.UpdatedAt()))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	next, err := r.transition(ctx, req.Owner, cur, req.ExpectedVersion, req.WorkerID, req.FencingToken, req.LeaseRevision, "block", tr, req.ReasonCode)
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	return r.toStep(ctx, next)
}

func (r *Repository) MarkStepUnknown(ctx context.Context, req engine.UnknownRequest) (engine.Step, error) {
	cur, err := r.c.Steps.GetStep(ctx, req.Owner, run.StepID(req.StepID))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	tr, err := run.NewStepTransition(run.StepUnknown, req.ReasonCode, notBefore(r.now(), cur.UpdatedAt()))
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	// The domain requires durable evidence and the audit event that is still pending for an
	// unknown Step; recovery later reads the Critical Audit outcome by this event ID.
	auditEventID := cur.IntentAuditEventID()
	if auditEventID == "" {
		auditEventID = opaque("unknown-audit", string(cur.ID()), req.ReasonCode)
	}
	tr = tr.WithVerification(opaque("unknown-evidence", string(cur.ID()), fmt.Sprint(cur.Version()), req.ReasonCode), auditEventID)
	next, err := r.transition(ctx, req.Owner, cur, req.ExpectedVersion, req.WorkerID, req.FencingToken, req.LeaseRevision, "unknown", tr, req.ReasonCode)
	if err != nil {
		return engine.Step{}, mapErr(err)
	}
	return r.toStep(ctx, next)
}

// RequestCancel records the durable cooperative cancellation request on the Run.
func (r *Repository) RequestCancel(ctx context.Context, req engine.CancelRequest) (engine.Run, error) {
	cmd := run.CancelRunCommand{
		Owner: req.Owner, RunID: run.RunID(req.RunID), ExpectedVersion: req.ExpectedVersion,
		CommandID: commandID("cancel", req.CommandID, req.RunID), ReasonCode: req.ReasonCode, RequestedAt: r.now(),
	}
	var err error
	if cmd.CommandDigest, err = run.CancelRunCommandDigest(cmd); err != nil {
		return engine.Run{}, mapErr(err)
	}
	receipt, err := r.c.Runs.RequestCancel(ctx, cmd)
	if err != nil {
		return engine.Run{}, mapErr(err)
	}
	return toRun(receipt.Run()), nil
}

// CommitDispatch adapts the atomic dispatch boundary to the Engine vocabulary. A denial is
// reported as ErrBlocked (nothing committed); an unestablished commit as ErrUnknown. Neither is
// ever turned into a fresh result.
func (r *Repository) CommitDispatch(ctx context.Context, req engine.AtomicDispatchRequest) (engine.AtomicDispatchResult, error) {
	if r.c.Boundary == nil {
		return engine.AtomicDispatchResult{}, fmt.Errorf("%w: atomic dispatch boundary not configured", engine.ErrBlocked)
	}
	cmd := run.DispatchBoundaryCommand{
		Owner: req.Owner, RunID: run.RunID(req.RunID), StepID: run.StepID(req.StepID), AttemptID: run.AttemptID(req.AttemptID),
		WorkerID: req.WorkerID, FencingToken: req.FencingToken, LeaseRevision: req.LeaseRevision, ExpectedStepVersion: req.ExpectedVersion,
		CommandID: run.CommandID(req.CommandID), PlanID: req.PlanID, PlanDigest: run.Digest(req.PlanDigest),
		Facts: req.Trust.Facts, ExpectedControls: req.Trust.ExpectedControls, BudgetKeys: req.Trust.BudgetKeys,
		Autonomous: req.Trust.Autonomous, RequireBudget: req.Trust.Autonomous,
		IntentAuditEventID: req.IntentAuditEventID,
	}
	res, err := r.c.Boundary.CommitDispatchBoundary(ctx, cmd)
	if err != nil {
		switch {
		case errors.Is(err, run.ErrOutcomeUnknown):
			return engine.AtomicDispatchResult{}, fmt.Errorf("%w: %w", engine.ErrUnknown, err)
		case errors.Is(err, run.ErrDispatchDenied):
			if errors.Is(err, run.ErrRunNotDispatchable) {
				return engine.AtomicDispatchResult{}, fmt.Errorf("%w: %w", engine.ErrCancelled, err)
			}
			return engine.AtomicDispatchResult{}, fmt.Errorf("%w: %w", engine.ErrBlocked, err)
		case errors.Is(err, run.ErrRunNotDispatchable):
			return engine.AtomicDispatchResult{}, fmt.Errorf("%w: %w", engine.ErrCancelled, err)
		}
		return engine.AtomicDispatchResult{}, mapErr(err)
	}
	step, err := r.toStep(ctx, res.Step)
	if err != nil {
		return engine.AtomicDispatchResult{}, err
	}
	kind := engine.AtomicBoundaryReplay
	if res.AuthorizesRunner() {
		kind = engine.AtomicBoundaryFresh
	}
	return engine.AtomicDispatchResult{Kind: kind, Step: step}, nil
}
