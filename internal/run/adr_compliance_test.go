// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package run

import (
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
)

func TestRunRecoveryTransitionsRequireEvidenceAndAudit(t *testing.T) {
	now := testTime()
	run := Run{id: "run-1", owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"},
		state: RunBlocked, version: 3, createdAt: now, updatedAt: now, stepIDs: []StepID{"step-1"}}
	transition, _ := NewRunTransition(RunQueued, "", now.Add(time.Second))
	if _, err := run.Transition(3, transition); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blocked Run resumed without fresh validation evidence: %v", err)
	}
	resumed, err := run.Transition(3, transition.WithRecoveryEvidence("validation-1", "audit-1", []StepOutcome{{StepID: "step-1", ExpectedVersion: 2, State: StepPending}}))
	if err != nil || resumed.State() != RunQueued {
		t.Fatalf("evidenced Run resume failed: state=%s err=%v", resumed.State(), err)
	}

	run.state = RunInterrupted
	run.outcome, _ = NewOutcomeSummary(0, 0, 0, 1)
	interrupted, _ := NewRunTransition(RunUnknown, "worker_lost", now.Add(time.Second))
	if _, err := run.Transition(3, interrupted); !errors.Is(err, ErrInvalid) {
		t.Fatalf("interrupted Run classified without reconciliation evidence: %v", err)
	}
	if _, err := run.Transition(3, interrupted.WithRecoveryEvidence("reconcile-1", "audit-2", []StepOutcome{{StepID: "step-1", ExpectedVersion: 3, State: StepUnknown}})); err != nil {
		t.Fatalf("evidenced interrupted classification failed: %v", err)
	}
}

func TestBlockedStepResumeRequiresFreshEvidence(t *testing.T) {
	now := testTime()
	step := Step{id: "step-1", owner: plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"},
		runID: "run-1", state: StepBlocked, version: 4, createdAt: now, updatedAt: now}
	transition, _ := NewStepTransition(StepPending, "", now.Add(time.Second))
	if _, err := step.Transition(4, transition); !errors.Is(err, ErrInvalid) {
		t.Fatalf("blocked Step resumed without fresh validation evidence: %v", err)
	}
	resumed, err := step.Transition(4, transition.WithVerification("validation-1", "audit-1"))
	if err != nil || resumed.State() != StepPending {
		t.Fatalf("evidenced Step resume failed: state=%s err=%v", resumed.State(), err)
	}
}

func TestDomainSnapshotsRoundTripAndRejectCorruption(t *testing.T) {
	now := testTime()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	run := Run{id: "run-1", owner: owner, planID: "plan-1", planDigest: digestValue("plan"),
		planSchemaVersion: 1, initiator: plan.ActorRef{Kind: "user", ID: "actor-1"},
		trigger:        plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "actor-1"}, TriggerKind: "manual", CreatedAt: now},
		requestedBy:    plan.ActorRef{Kind: "user", ID: "actor-1"},
		idempotencyKey: "launch-1", requestDigest: digestValue("request"),
		requestCanonicalizationVersion: CanonicalizationVersion, requestDigestAlgorithm: DigestAlgorithm,
		state: RunQueued, version: 1, createdAt: now, updatedAt: now, expiresAt: now.Add(time.Hour),
		stepIDs: []StepID{"step-1"}, manifestDigest: digestValue("manifest")}
	encodedRun, err := json.Marshal(run.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var persistedRun RunSnapshot
	if err := json.Unmarshal(encodedRun, &persistedRun); err != nil {
		t.Fatal(err)
	}
	restoredRun, err := RestoreRun(persistedRun)
	if err != nil || restoredRun.ID() != run.ID() || restoredRun.StepIDs()[0] != "step-1" {
		t.Fatalf("Run snapshot round trip failed: %+v %v", restoredRun, err)
	}
	badRun := run.Snapshot()
	badRun.StepIDs = append(badRun.StepIDs, "step-1")
	if _, err := RestoreRun(badRun); !errors.Is(err, ErrInvalid) {
		t.Fatalf("duplicate persisted Step ID accepted: %v", err)
	}

	step := Step{id: "step-1", owner: owner, runID: run.id, actionID: "action-1", actionVersion: 1,
		inputDigest: digestValue("input"), clusterID: "cluster-1", identityBindingRef: "identity-1", identityBindingDigest: digestValue("identity"), state: StepPending, version: 1, createdAt: now, updatedAt: now}
	encodedStep, err := json.Marshal(step.Snapshot())
	if err != nil {
		t.Fatal(err)
	}
	var persistedStep StepSnapshot
	if err := json.Unmarshal(encodedStep, &persistedStep); err != nil {
		t.Fatal(err)
	}
	restoredStep, err := RestoreStep(persistedStep)
	if err != nil || restoredStep.ID() != step.ID() || restoredStep.Owner().Equal(owner) == false {
		t.Fatalf("Step snapshot round trip failed: %+v %v", restoredStep, err)
	}
	badStep := step.Snapshot()
	badStep.Version = 0
	if _, err := RestoreStep(badStep); !errors.Is(err, ErrInvalid) {
		t.Fatalf("zero-version persisted Step accepted: %v", err)
	}

	attempt := Attempt{id: "attempt-1", stepID: step.id, number: 1, actionID: "action-1",
		actionVersion: 1, inputDigest: step.inputDigest, workerID: "worker-1", fencingToken: 1,
		intentAt: now, dispatchCommittedAt: now.Add(time.Second)}
	restoredAttempt, err := RestoreAttempt(attempt.Snapshot())
	if err != nil || restoredAttempt.ID() != attempt.ID() || !restoredAttempt.DispatchCommittedAt().Equal(attempt.dispatchCommittedAt) {
		t.Fatalf("Attempt snapshot round trip failed: %+v %v", restoredAttempt, err)
	}
}

func TestInterruptedSnapshotRoundTripsPostDispatchMarker(t *testing.T) {
	now := testTime()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	snapshot := StepSnapshot{ID: "step-1", Owner: owner, RunID: "run-1", ActionID: "action-1", ActionVersion: 1,
		InputDigest: digestValue("input"), TargetBindingRef: "target-1", TargetBindingDigest: digestValue("target"),
		ClusterID: "cluster-1", IdentityBindingRef: "credential-1", IdentityBindingDigest: digestValue("identity"),
		State: StepInterrupted, Version: 5, Attempt: 1, CreatedAt: now, UpdatedAt: now, StartedAt: now,
		Lease:              LeaseSnapshot{Owner: "recovery-1", ExpiresAt: now.Add(time.Minute), FencingToken: 3, Revision: 4, Purpose: LeaseReconciliation},
		IntentAuditEventID: "intent-audit", LastAttemptID: "attempt-1", VerificationRef: "recovery-evidence",
		OutcomeAuditEventID: "recovery-audit", DispatchCommitted: true, LastFencingToken: 3, LastLeaseRevision: 4}
	restored, err := RestoreStep(snapshot)
	if err != nil {
		t.Fatalf("restore dispatched interrupted Step: %v", err)
	}
	if restored.State() != StepInterrupted || !restored.DispatchCommitted() || restored.LastAttemptID() != "attempt-1" {
		t.Fatalf("snapshot lost durable dispatch uncertainty: %+v", restored)
	}
}

func TestRunOutcomeSummaryIsDerivedFromExactStepSet(t *testing.T) {
	now := testTime()
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	run := Run{id: "run-1", owner: owner, state: RunRunning, version: 2, createdAt: now, updatedAt: now,
		stepIDs: []StepID{"step-1", "step-2"}}
	steps := []Step{
		{id: "step-1", owner: owner, runID: run.id, state: StepSucceeded, version: 1},
		{id: "step-2", owner: owner, runID: run.id, state: StepFailed, version: 1},
	}
	updated, err := run.UpdateOutcomeSummaryFromSteps(2, steps, now.Add(time.Second))
	if err != nil || updated.Outcome().Succeeded() != 1 || updated.Outcome().Failed() != 1 {
		t.Fatalf("aggregate derivation failed: %+v %v", updated.Outcome(), err)
	}
	steps[1].id = "foreign-step"
	if _, err := run.UpdateOutcomeSummaryFromSteps(2, steps, now.Add(time.Second)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign Step accepted into Run aggregate: %v", err)
	}
}

func TestUpdateOutcomeSummaryCommandBindsCompleteStepProjection(t *testing.T) {
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	summary, _ := NewOutcomeSummary(1, 1, 0, 0)
	command := UpdateOutcomeSummaryCommand{
		Owner: owner, RunID: "run-1", ExpectedVersion: 2, CommandID: "aggregate-1",
		Summary: summary, StepOutcomes: []StepOutcome{
			{StepID: "step-1", ExpectedVersion: 3, State: StepSucceeded},
			{StepID: "step-2", ExpectedVersion: 4, State: StepFailed},
			{StepID: "step-3", ExpectedVersion: 1, State: StepPending},
		}, UpdatedAt: testTime(),
	}
	digest, err := UpdateOutcomeSummaryCommandDigest(command)
	if err != nil {
		t.Fatal(err)
	}
	command.CommandDigest = digest
	if err := command.Validate(); err != nil {
		t.Fatalf("valid complete Step projection rejected: %v", err)
	}
	command.StepOutcomes[2].State = StepSucceeded
	if err := command.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("mismatched aggregate accepted: %v", err)
	}
}

func TestADR0046AllowsCancellationOfEveryUndispatchedStepState(t *testing.T) {
	now := testTime()
	cases := []struct {
		name string
		step Step
	}{
		{name: "pending", step: Step{id: "step-pending", state: StepPending, version: 1, createdAt: now, updatedAt: now}},
		{name: "retry_wait", step: Step{id: "step-retry", state: StepRetryWait, version: 1, createdAt: now, updatedAt: now, nextAttemptAt: now.Add(time.Minute)}},
		{name: "blocked", step: Step{id: "step-blocked", state: StepBlocked, version: 1, createdAt: now, updatedAt: now}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.step.RequestCancel(1, "", 0, 0, now.Add(time.Second))
			if err != nil {
				t.Fatalf("ADR-listed pre-dispatch cancellation rejected: %v", err)
			}
			if got.State() != StepCancelRequested || !got.State().TerminalWithoutDispatch() ||
				!got.Lease().Empty() || !got.FinishedAt().Equal(now.Add(time.Second)) {
				t.Fatalf("pre-dispatch cancellation did not settle safely: %+v", got.Snapshot())
			}
		})
	}
}

func TestADR0046AllowsInterruptedRecoveryFromEveryInFlightState(t *testing.T) {
	for _, state := range []StepState{StepClaimed, StepPreconditionCheck, StepExecuting, StepVerificationPending} {
		t.Run(string(state), func(t *testing.T) {
			if !CanTransitionStep(state, StepInterrupted) {
				t.Fatalf("ADR-listed recovery transition %s -> interrupted is missing", state)
			}
		})
	}
}
