// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package goal

import (
	"bytes"
	"context"
	"encoding/json"
	"time"

	"github.com/24DSO-lab/kubron/internal/actioncatalog"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
)

// VerificationRuns exposes existing durable execution records without dispatch
// or recovery capabilities. The caller must authorize the owner before reads.
type VerificationRuns interface {
	GetRun(context.Context, run.OwnerScope, run.RunID) (run.Run, error)
	GetStep(context.Context, run.OwnerScope, run.StepID) (run.Step, error)
	GetAttempt(context.Context, run.OwnerScope, run.StepID, run.AttemptID) (run.Attempt, error)
}

type CriterionResult string

const scaleObservationMaxAge = 30 * time.Second

const (
	ConditionMet     CriterionResult = "met"
	ConditionUnmet   CriterionResult = "unmet"
	ConditionUnknown CriterionResult = "unknown"
)

// VerificationDecision is retained in the Goal record on every evaluation.
// Evidence is a bounded projection of a trusted read, never caller evidence.
type VerificationDecision struct {
	RunID          run.RunID
	RunVersion     uint64
	RunState       run.RunState
	StepID         run.StepID
	StepVersion    uint64
	AttemptID      run.AttemptID
	StepFinishedAt time.Time
	CriterionID    string
	Postcondition  actioncatalog.ContractRef
	Result         CriterionResult
	ReasonCode     string
	DecidedAt      time.Time
	Evidence       *ScaleObservation `json:",omitempty"`
	EvidenceDigest string            `json:",omitempty"`
	Digest         string
}

func decisionDigest(d VerificationDecision) (string, error) {
	d.Digest = ""
	return digest(d)
}

// validateGraph checks the only supported graph before commit and again on
// verification. An extra edge, wave or action requires a new planner contract.
func validateGraph(g GoalInput, p Proposal) error {
	c := p.Candidate
	if validateInput(g) != nil || len(g.Criteria) != 1 || c.Wave != 1 ||
		len(c.Dependencies) != 0 || c.CriterionID != g.Criteria[0].ID ||
		c.Postcondition != g.Criteria[0].Postcondition ||
		c.Postcondition != (actioncatalog.ContractRef{ID: ScalePostcondition, Version: 1}) ||
		c.SnapshotRef != g.SnapshotRef || c.SnapshotDigest != p.Observation.SnapshotDigest ||
		c.Operation.Operation != (plan.OperationRef{ID: ScaleAction, Version: 1}) ||
		len(c.Operation.Actions) != 1 ||
		c.Operation.Actions[0].Action != (plan.ActionRef{ID: ScaleAction, Version: 1}) ||
		p.Observation.Target.Validate() != nil {
		return reject("dependency_graph_invalid")
	}
	return nil
}

// CheckGoalFeasibility revalidates the committed proposal immediately before
// an operator requests execution. The ordinary Run security gates remain
// mandatory and independently validate the Action preconditions at dispatch.
func (s *Service) CheckGoalFeasibility(ctx context.Context, actor plan.ActorRef, owner plan.OwnerScope, id string) error {
	if err := s.authorize(ctx, actor, owner, plan.ActionPlanRead); err != nil {
		return err
	}
	r, err := s.Records.Get(ctx, owner, id)
	if err != nil {
		return err
	}
	if r.Actor != actor || r.State != Ready {
		return ErrConflict
	}
	return s.revalidate(ctx, r)
}

// VerifyGoal rechecks an explicitly selected existing Run. It cannot create a
// Run, retry an Action, or perform a Kubernetes mutation. Unresolved decisions
// remain in Verifying and may be checked again after reconciliation or restart.
func (s *Service) VerifyGoal(ctx context.Context, actor plan.ActorRef, owner plan.OwnerScope, id string, runID run.RunID) (Record, error) {
	if err := s.authorize(ctx, actor, owner, plan.ActionPlanRead); err != nil {
		return Record{}, err
	}
	if s.VerificationRuns == nil || s.Planner.Observer == nil || s.Planner.Catalog == nil || !validID(string(runID)) {
		return Record{}, dependency("verification_dependencies_unavailable")
	}
	r, err := s.Records.Get(ctx, owner, id)
	if err != nil {
		return Record{}, err
	}
	if r.Actor != actor || (r.State != Ready && r.State != Verifying) ||
		r.Proposal == nil || validateGraph(r.Input, *r.Proposal) != nil {
		return r, ErrConflict
	}
	if len(r.Verification) > 0 && r.Verification[0].RunID != runID {
		return r, ErrConflict
	}
	c := r.Input.Criteria[0]
	// Input validation bounds timeouts to time.Duration through the Goal deadline.
	checkCtx, cancel := context.WithTimeout(ctx, time.Duration(c.TimeoutMillis)*time.Millisecond)
	defer cancel()
	d := VerificationDecision{RunID: runID, CriterionID: c.ID, Postcondition: c.Postcondition,
		Result: ConditionUnknown, ReasonCode: "run_unavailable"}
	rn, readErr := s.VerificationRuns.GetRun(checkCtx, owner, runID)
	if readErr != nil && len(r.Verification) == 0 {
		// An unverified selector must not permanently bind the Goal to a Run.
		return r, dependency("run_unavailable")
	}
	if readErr == nil {
		d.RunVersion, d.RunState = rn.Version(), rn.State()
		if rn.ID() != runID || rn.Owner() != owner || rn.PlanID() != r.PlanID || string(rn.PlanDigest()) != r.PlanDigest {
			return r, reject("run_binding_mismatch")
		}
		d = s.verifyRun(checkCtx, r, rn, d)
	}
	d.DecidedAt = s.Planner.now()
	if d.Evidence != nil && (d.Evidence.ObservedAt.After(d.DecidedAt) ||
		d.DecidedAt.Sub(d.Evidence.ObservedAt) > scaleObservationMaxAge ||
		uint64(d.DecidedAt.Sub(d.Evidence.ObservedAt)/time.Millisecond) > c.MaxAgeMillis) {
		d.Result, d.ReasonCode = ConditionUnknown, "observation_unproven"
		d.Evidence, d.EvidenceDigest = nil, ""
	}
	d.Digest, err = decisionDigest(d)
	if err != nil {
		return r, dependency("verification_digest_unavailable")
	}
	next := nextRecord(r, Verifying)
	next.Verification = append(append([]VerificationDecision(nil), r.Verification...), d)
	switch d.Result {
	case ConditionMet:
		if d.RunState == run.RunSucceeded {
			next.State = Succeeded
		} else {
			next.State = PartiallySucceeded
		}
	case ConditionUnmet:
		next.State = Failed
	}
	next.ReasonCode = d.ReasonCode
	if err := s.Records.Swap(ctx, r.Version, next); err != nil {
		return r, err
	}
	return next, nil
}

func (s *Service) verifyRun(ctx context.Context, r Record, rn run.Run, d VerificationDecision) VerificationDecision {
	unknown := func(code string) VerificationDecision { d.ReasonCode = code; return d }
	// No final decision while any dispatch or dependency is unresolved.
	switch rn.State() {
	case run.RunSucceeded, run.RunPartiallySucceeded, run.RunFailed, run.RunCancelled, run.RunExpired:
	default:
		return unknown("run_unresolved")
	}
	if rn.FinishedAt().IsZero() || rn.FinishedAt().After(s.Planner.now()) ||
		rn.Outcome().HasUnknownOutcome() || len(rn.StepIDs()) != 1 {
		return unknown("run_outcome_unresolved")
	}
	d.StepID = rn.StepIDs()[0]
	step, err := s.VerificationRuns.GetStep(ctx, r.Input.Owner, d.StepID)
	if err != nil {
		return unknown("step_unavailable")
	}
	d.StepVersion, d.AttemptID, d.StepFinishedAt = step.Version(), step.LastAttemptID(), step.FinishedAt()
	a := r.Proposal.Candidate.Operation.Actions[0]
	if step.ID() != d.StepID || step.RunID() != rn.ID() || step.Owner() != r.Input.Owner ||
		step.Ordinal() != 0 || step.ActionID() != a.Action.ID || step.ActionVersion() != a.Action.Version ||
		string(step.InputDigest()) != a.InputDigest || step.TargetBindingRef() != r.Input.SnapshotRef ||
		string(step.TargetBindingDigest()) != r.Proposal.Candidate.SnapshotDigest ||
		step.ClusterID() != r.Proposal.Observation.Target.ClusterID {
		return unknown("step_binding_mismatch")
	}
	switch step.State() {
	case run.StepSucceeded, run.StepFailed, run.StepBlocked:
	default:
		return unknown("step_unresolved")
	}
	if step.FinishedAt().IsZero() || step.FinishedAt().After(rn.FinishedAt()) {
		return unknown("step_outcome_unresolved")
	}
	if step.DispatchCommitted() {
		attempt, err := s.VerificationRuns.GetAttempt(ctx, r.Input.Owner, step.ID(), step.LastAttemptID())
		if err != nil || attempt.ID() != step.LastAttemptID() || attempt.StepID() != step.ID() ||
			attempt.ActionID() != a.Action.ID || attempt.ActionVersion() != a.Action.Version ||
			string(attempt.InputDigest()) != a.InputDigest || attempt.DispatchCommittedAt().IsZero() ||
			attempt.DispatchCommittedAt().After(step.FinishedAt()) || attempt.OutcomeRef() == "" ||
			attempt.VerificationRef() == "" || attempt.VerificationRef() != step.VerificationRef() {
			return unknown("attempt_unresolved")
		}
	} else if step.State() == run.StepSucceeded {
		return unknown("dispatch_unproven")
	}
	if step.State() == run.StepSucceeded && step.VerificationRef() == "" {
		return unknown("action_verification_missing")
	}
	if rn.State() == run.RunSucceeded && (step.State() != run.StepSucceeded ||
		rn.Outcome().Succeeded() != 1 || rn.Outcome().Total() != 1) {
		return unknown("run_outcome_inconsistent")
	}
	version, err := s.Planner.Catalog.Version()
	if err != nil || version != r.Proposal.Candidate.CatalogVersion {
		return unknown("catalog_unavailable")
	}
	def, err := s.Planner.Catalog.Action(actioncatalog.Ref{ID: a.Action.ID, Version: a.Action.Version})
	if err != nil || len(def.Postconditions) != 1 || def.Postconditions[0] != d.Postcondition ||
		def.Verification == nil || *def.Verification != (actioncatalog.ContractRef{ID: "deployment.scale.verify", Version: 1}) {
		return unknown("verifier_unavailable")
	}
	// Verify the exact typed input that the committed action was meant to use.
	raw := map[string]any{"expectedReplicas": r.Proposal.Observation.Replicas, "replicas": r.Input.Outcome.Replicas}
	normalized, inputDigest, err := actioncatalog.NormalizeAndDigest(def.InputSchema, raw)
	if err != nil || inputDigest != a.InputDigest {
		return unknown("action_input_mismatch")
	}
	canonical, err := json.Marshal(normalized)
	if err != nil || !bytes.Equal(canonical, a.CanonicalInputs) {
		return unknown("action_input_mismatch")
	}
	obs, err := s.Planner.Observer.ObserveScale(ctx, r.Input.Owner, r.Actor, r.PrincipalSelector, r.Input.SnapshotRef)
	if err != nil || ctx.Err() != nil {
		return unknown("observation_unavailable")
	}
	now := s.Planner.now()
	if obs.Target != r.Proposal.Observation.Target || obs.SnapshotRef != r.Input.SnapshotRef ||
		obs.SnapshotDigest != r.Proposal.Candidate.SnapshotDigest ||
		obs.SourceRef != r.Proposal.Observation.SourceRef || obs.SourceVersion != r.Proposal.Observation.SourceVersion ||
		!validID(obs.SourceRef) || !validID(obs.SourceVersion) || obs.ResourceVersion == "" ||
		obs.ObservedAt.IsZero() || obs.ObservedAt.Before(step.FinishedAt()) || obs.ObservedAt.After(now) ||
		now.Sub(obs.ObservedAt) > scaleObservationMaxAge ||
		uint64(now.Sub(obs.ObservedAt)/time.Millisecond) > r.Input.Criteria[0].MaxAgeMillis ||
		obs.Deleting || !obs.HPAListComplete || obs.MatchingHPA {
		return unknown("observation_unproven")
	}
	// Re-read the execution record to guard against a concurrent reconciliation.
	again, err := s.VerificationRuns.GetRun(ctx, r.Input.Owner, rn.ID())
	if err != nil || ctx.Err() != nil || again.Version() != rn.Version() || again.State() != rn.State() {
		return unknown("run_changed")
	}
	ed, err := digest(obs)
	if err != nil {
		return unknown("evidence_digest_unavailable")
	}
	d.Evidence, d.EvidenceDigest = &obs, ed
	if obs.Replicas != r.Input.Outcome.Replicas {
		d.Result, d.ReasonCode = ConditionUnmet, "replicas_mismatch"
	} else {
		d.Result, d.ReasonCode = ConditionMet, "replicas_verified"
	}
	return d
}
