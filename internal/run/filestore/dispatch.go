// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"time"

	run "github.com/24DSO-lab/kubron/internal/run"
	budgetfile "github.com/24DSO-lab/kubron/internal/run/guardrails/filestore"
	"github.com/24DSO-lab/kubron/internal/store/filejournal"
)

// DispatchTrust revalidates the committed Plan, current controls, policy/revision vector,
// target identity, rollout stop criteria and time-window evidence from trusted local sources.
// A missing implementation is a hard deny; callers must never construct one from RPC facts.
type DispatchTrust interface {
	ValidateDispatch(context.Context, run.DispatchBoundaryCommand, time.Time, bool) (run.DispatchEvidence, error)
}

type dispatchBoundaryRecord struct {
	Step     run.StepSnapshot     `json:"step"`
	Evidence run.DispatchEvidence `json:"evidence"`
}

// DispatchBoundaryRepository is the single-process Desktop implementation of the common
// Run boundary. The Run ledger, Budget ledger and receipt are applied as one recoverable
// multi-file filejournal transaction under the shared Revision Coordinator.
type DispatchBoundaryRepository struct {
	runs    *Store
	budgets *budgetfile.Store
	trust   DispatchTrust
}

var _ run.AtomicDispatchBoundaryRepository = (*DispatchBoundaryRepository)(nil)

func NewDispatchBoundaryRepository(runs *Store, budgets *budgetfile.Store, trust DispatchTrust) (*DispatchBoundaryRepository, error) {
	if runs == nil || runs.coord == nil || runs.journal == nil || budgets == nil || trust == nil {
		return nil, run.ErrUnavailable
	}
	runRoot, runErr := filepath.Abs(runs.root)
	budgetRoot, budgetErr := filepath.Abs(budgets.JournalRoot())
	if runErr != nil || budgetErr != nil || filepath.Clean(runRoot) != filepath.Clean(budgetRoot) {
		return nil, run.ErrUnavailable
	}
	return &DispatchBoundaryRepository{runs: runs, budgets: budgets, trust: trust}, nil
}

func fileDispatchDigest(c run.DispatchBoundaryCommand) (run.Digest, error) {
	raw, err := json.Marshal(struct {
		Version string
		Command run.DispatchBoundaryCommand
	}{"kubron.run.dispatch-boundary.v1", c})
	if err != nil {
		return "", run.ErrInvalid
	}
	sum := sha256.Sum256(raw)
	return run.Digest("sha256:" + hex.EncodeToString(sum[:])), nil
}

func (r *DispatchBoundaryRepository) CommitDispatchBoundary(ctx context.Context, cmd run.DispatchBoundaryCommand) (run.DispatchBoundaryResult, error) {
	if r == nil || r.runs == nil || r.trust == nil || ctx == nil {
		return run.DispatchBoundaryResult{}, run.ErrUnavailable
	}
	if err := cmd.Validate(); err != nil {
		return run.DispatchBoundaryResult{}, err
	}
	digest, err := fileDispatchDigest(cmd)
	if err != nil {
		return run.DispatchBoundaryResult{}, err
	}
	var out run.DispatchBoundaryResult
	err = r.runs.coord.WithExclusive(ctx, func(locked context.Context) error {
		s := r.runs
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closeMu.Lock()
		closed := s.closed
		s.closeMu.Unlock()
		if closed || s.poisoned || s.journal == nil {
			return run.ErrUnavailable
		}
		doc, readErr := s.read()
		if readErr != nil || validateDoc(doc) != nil {
			return run.ErrUnavailable
		}
		if rec := findCommand(&doc, cmd.Owner, "dispatch_boundary", cmd.CommandID); rec != nil {
			if err := replayCheck(rec, digest); err != nil {
				return err
			}
			if rec.Dispatch == nil {
				return run.ErrUnavailable
			}
			step, err := run.RestoreStep(rec.Dispatch.Step)
			if err != nil {
				return run.ErrUnavailable
			}
			out = run.DispatchBoundaryResult{Kind: run.DispatchBoundaryReplay, Step: step, Evidence: rec.Dispatch.Evidence}
			return nil
		}
		_, parent, err := findRun(&doc, cmd.Owner, cmd.RunID)
		if err != nil {
			return err
		}
		if parent.PlanID() != cmd.PlanID || parent.PlanDigest() != cmd.PlanDigest {
			return run.ErrPlanMismatch
		}
		if (parent.State() != run.RunQueued && parent.State() != run.RunRunning) || !parent.CancelRequestedAt().IsZero() {
			return run.ErrRunNotDispatchable
		}
		stepIndex, step, err := findStep(&doc, cmd.Owner, cmd.StepID)
		if err != nil {
			return err
		}
		if step.RunID() != cmd.RunID || step.State() != run.StepPreconditionCheck ||
			step.Version() != cmd.ExpectedStepVersion || step.ActionID() != cmd.Facts.ActionID ||
			step.ActionVersion() != cmd.Facts.ActionVersion || step.ClusterID() != cmd.Facts.Cluster ||
			step.LastAttemptID() != cmd.AttemptID || step.IntentAuditEventID() != cmd.IntentAuditEventID {
			return run.ErrVersionConflict
		}
		lease := step.Lease()
		if lease.Empty() || lease.Owner() != run.WorkerID(cmd.WorkerID) ||
			lease.FencingToken() != cmd.FencingToken || lease.Revision() != cmd.LeaseRevision {
			return run.ErrLeaseLost
		}
		var attempt run.Attempt
		attemptIndex := -1
		for i, snapshot := range doc.Attempts {
			if snapshot.ID == cmd.AttemptID && snapshot.StepID == cmd.StepID {
				attempt, err = run.RestoreAttempt(snapshot)
				attemptIndex = i
				break
			}
		}
		if err != nil || attemptIndex < 0 || attempt.Number() != step.Attempt() ||
			attempt.ActionID() != step.ActionID() || attempt.ActionVersion() != step.ActionVersion() ||
			attempt.InputDigest() != step.InputDigest() || attempt.WorkerID() != run.WorkerID(cmd.WorkerID) ||
			attempt.FencingToken() != cmd.FencingToken || !attempt.DispatchCommittedAt().IsZero() {
			return run.ErrInvalidTransition
		}
		// The clock is sampled only after the shared coordinator and Run repository locks.
		now := s.now().UTC().Round(0)
		if now.IsZero() || !now.Before(lease.ExpiresAt()) {
			return run.ErrLeaseLost
		}
		if now.Before(step.UpdatedAt()) {
			now = step.UpdatedAt()
		}
		if now.Before(attempt.IntentAt()) {
			now = attempt.IntentAt()
		}
		if !now.Before(lease.ExpiresAt()) {
			return run.ErrLeaseLost
		}
		stopped := false
		if binding, hasBinding := step.RolloutBinding(); hasBinding {
			if binding.Validate() != nil || binding.Scope.DeploymentID != cmd.Facts.DeploymentID ||
				binding.Scope.OrganizationID != cmd.Facts.Organization || binding.Scope.ClusterID != cmd.Facts.Cluster ||
				binding.Action.ID != cmd.Facts.ActionID || binding.Action.Version != cmd.Facts.ActionVersion ||
				binding.Target != cmd.Facts.Target || binding.PlanDigest != string(cmd.PlanDigest) ||
				binding.StepID != string(step.ID()) || cmd.ExpectedControls == nil ||
				cmd.ExpectedControls.RolloutRevision != binding.Revision || s.stopReader == nil {
				return run.ErrDispatchDenied
			}
			var stopErr error
			stopped, stopErr = s.stopReader.IsStopped(locked, binding.Scope.DeploymentID,
				binding.Scope.OrganizationID, binding.Scope.ClusterID, binding.Revision)
			if stopErr != nil || stopped {
				return run.ErrDispatchDenied
			}
		} else if cmd.Autonomous {
			return run.ErrDispatchDenied
		}
		evidence, err := r.trust.ValidateDispatch(locked, cmd, now, stopped)
		if err != nil {
			return errors.Join(run.ErrDispatchDenied, err)
		}
		if evidence.OrganizationFence == 0 {
			return run.ErrDispatchDenied
		}
		if cmd.ExpectedControls != nil {
			if (cmd.Autonomous && evidence.ControlsProof.RolloutRevision == 0) ||
			(!cmd.Autonomous && evidence.ControlsProof.RolloutRevision != 0) || len(evidence.ControlsProof.Switches) == 0 {
				return run.ErrDispatchDenied
			}
			seenControlScopes := make(map[string]bool, len(evidence.ControlsProof.Switches))
			for _, observed := range evidence.ControlsProof.Switches {
				if observed.Key == "" || seenControlScopes[observed.Key] {
					return run.ErrDispatchDenied
				}
				seenControlScopes[observed.Key] = true
			}
		}
		transition, err := run.NewStepTransition(run.StepExecuting, "", now)
		if err != nil {
			return err
		}
		transition = transition.WithDispatchBoundary(attempt)
		next, err := step.Transition(cmd.ExpectedStepVersion, transition)
		if err != nil {
			return err
		}
		updatedAttempt, ok := transition.Attempt()
		if !ok || updatedAttempt.DispatchCommittedAt().IsZero() {
			return run.ErrInvalidTransition
		}
		doc.Steps[stepIndex] = next.Snapshot()
		doc.Attempts[attemptIndex] = updatedAttempt.Snapshot()

		var changes []filejournal.Change
		budgetRefs := []string(nil)
		if len(cmd.BudgetKeys) > 0 {
			if r.budgets == nil {
				return run.ErrDispatchDenied
			}
			budgetChange, refs, prepareErr := r.budgets.PrepareDispatchConsume(locked, cmd.BudgetKeys, now, string(cmd.CommandID))
			if prepareErr != nil {
				return errors.Join(run.ErrDispatchDenied, prepareErr)
			}
			changes = append(changes, budgetChange)
			budgetRefs = refs
		} else if cmd.Autonomous || cmd.RequireBudget {
			return run.ErrDispatchDenied
		}
		evidence.CommandID = cmd.CommandID
		evidence.AttemptID = cmd.AttemptID
		evidence.PlanID = cmd.PlanID
		evidence.PlanDigest = cmd.PlanDigest
		evidence.RunID = cmd.RunID
		evidence.StepID = cmd.StepID
		evidence.ActionID = cmd.Facts.ActionID
		evidence.ActionVersion = cmd.Facts.ActionVersion
		evidence.Target = cmd.Facts.Target
		evidence.BudgetReservations = budgetRefs
		evidence.BudgetOutcome = ""
		if len(budgetRefs) > 0 {
			evidence.BudgetOutcome = "consumed"
		}
		evidence.BoundaryAt = now
		evidence.WorkerID = cmd.WorkerID
		evidence.FencingToken = cmd.FencingToken
		evidence.StepVersion = next.Version()
		evidence.IntentAuditEventID = cmd.IntentAuditEventID
		receipt := &dispatchBoundaryRecord{Step: next.Snapshot(), Evidence: evidence}
		doc.Commands = append(doc.Commands, commandRecord{Owner: cmd.Owner, Kind: "dispatch_boundary", ID: cmd.CommandID, Digest: digest, Dispatch: receipt})
		if validateDoc(doc) != nil {
			return run.ErrUnavailable
		}
		raw, err := json.Marshal(doc)
		if err != nil || len(raw) > maxStateSize {
			return run.ErrUnavailable
		}
		if _, err := s.coord.Advance(locked); err != nil {
			s.poisoned = true
			return run.ErrUnavailable
		}
		changes = append(changes, filejournal.Change{Path: stateFile, Data: raw, Mode: 0o600})
		if err := s.journal.Apply(changes); err != nil {
			s.poisoned = true
			return run.ErrOutcomeUnknown
		}
		out = run.DispatchBoundaryResult{Kind: run.DispatchBoundaryFresh, Step: next, Evidence: evidence}
		return nil
	})
	if err != nil {
		return run.DispatchBoundaryResult{}, err
	}
	return out, nil
}

func (r *DispatchBoundaryRepository) ReadDispatchBoundary(ctx context.Context, owner run.OwnerScope, id run.CommandID) (run.DispatchBoundaryResult, bool, error) {
	if r == nil || r.runs == nil || owner.Validate() != nil || id == "" {
		return run.DispatchBoundaryResult{}, false, run.ErrInvalid
	}
	var out run.DispatchBoundaryResult
	found := false
	_, err := transact(r.runs, ctx, func(doc *stateDoc) (struct{}, bool, error) {
		rec := findCommand(doc, owner, "dispatch_boundary", id)
		if rec == nil {
			return struct{}{}, false, nil
		}
		if rec.Dispatch == nil {
			return struct{}{}, false, run.ErrUnavailable
		}
		step, err := run.RestoreStep(rec.Dispatch.Step)
		if err != nil {
			return struct{}{}, false, run.ErrUnavailable
		}
		out = run.DispatchBoundaryResult{Kind: run.DispatchBoundaryReplay, Step: step, Evidence: rec.Dispatch.Evidence}
		found = true
		return struct{}{}, false, nil
	})
	if err != nil && !errors.Is(err, run.ErrNotFound) {
		return run.DispatchBoundaryResult{}, false, err
	}
	return out, found, nil
}
