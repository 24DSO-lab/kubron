// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/autonomy/controlfile"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	run "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	budgetfile "github.com/24DSO-lab/kubron/internal/run/guardrails/filestore"
)

type allowFileDispatchTrust struct{}

func (allowFileDispatchTrust) ValidateDispatch(_ context.Context, _ run.DispatchBoundaryCommand, _ time.Time, _ autonomy.RolloutStopState) (run.DispatchEvidence, error) {
	return run.DispatchEvidence{
		OrganizationFence: 1,
		ControlsProof: autonomy.ControlsProof{
			Switches:        []autonomy.ObservedRevision{{Key: "deployment/global", Revision: 0}},
			RolloutRevision: 1,
		},
	}, nil
}

func TestAtomicDispatchBoundaryPersistsRunAttemptBudgetReceiptAndReplays(t *testing.T) {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return base }
	runs, err := Open(root, coord, Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	p := committedPlan(t, owner)
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{
		Plans: planReader{p}, Authorizer: allowAuthorizer{}, Actions: allowActions{}, Runs: runs, Clock: clock,
	})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{
		Owner: owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance,
		RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "atomic-dispatch",
	})
	if err != nil {
		t.Fatal(err)
	}
	step := created.Steps()[0]
	claim := run.ClaimStepCommand{
		Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), WorkerID: "worker-1",
		ExpectedVersion: step.Version(), CommandID: "atomic-claim", LeaseDuration: time.Minute, Purpose: run.LeaseExecution,
	}
	claim.CommandDigest, err = run.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := runs.ClaimStep(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	pre, err := run.NewStepTransition(run.StepPreconditionCheck, "", base.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	preCmd := run.TransitionStepCommand{
		Owner: owner, StepID: step.ID(), ExpectedVersion: claimed.Step().Version(), CommandID: "atomic-precondition",
		WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(), Transition: pre,
	}
	preCmd.CommandDigest, err = run.TransitionStepCommandDigest(preCmd)
	if err != nil {
		t.Fatal(err)
	}
	preReceipt, err := runs.TransitionStep(context.Background(), preCmd)
	if err != nil {
		t.Fatal(err)
	}
	attempt, err := run.NewAttempt(preReceipt.Step(), "attempt-atomic", "worker-1", claimed.Lease().FencingToken(), base.Add(2*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	intent := run.RecordStepIntentCommand{
		Owner: owner, StepID: step.ID(), ExpectedVersion: preReceipt.Step().Version(), CommandID: "atomic-intent",
		WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(),
		Attempt: attempt, AuditEventID: "audit-atomic-intent", RecordedAt: base.Add(3 * time.Second),
	}
	intent.CommandDigest, err = run.RecordStepIntentCommandDigest(intent)
	if err != nil {
		t.Fatal(err)
	}
	intentReceipt, err := runs.RecordStepIntent(context.Background(), intent)
	if err != nil {
		t.Fatal(err)
	}
	budgets, err := budgetfile.Open(filepath.Join(root, "budgets"), coord, budgetfile.Options{JournalRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	controls, err := controlfile.Open(filepath.Join(root, "autonomy-controls"), coord)
	if err != nil {
		t.Fatal(err)
	}
	facts := autonomy.DispatchFacts{
		DeploymentID: "deployment-1", Organization: owner.OrganizationID, Cluster: "cluster-1",
		ActionID: step.ActionID(), ActionVersion: step.ActionVersion(), ProfileID: "profile-1", ProfileRevision: 1,
		Target: autonomy.TargetRef{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment",
			APIResource: "deployments", Namespace: "default", Name: "app", UID: "target-uid"},
	}
	targetIdentity := guardrails.TargetIdentity{ClusterID: facts.Target.ClusterID, APIGroup: facts.Target.APIGroup,
		APIVersion: facts.Target.APIVersion, Kind: facts.Target.Kind, APIResource: facts.Target.APIResource,
		Namespace: facts.Target.Namespace, Name: facts.Target.Name, UID: facts.Target.UID}
	targetDigest, err := targetIdentity.Digest()
	if err != nil {
		t.Fatal(err)
	}
	budgetOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID}
	provenance := autonomy.Provenance{CreatedByKind: "user", CreatedByID: "user-1", UpdatedByKind: "user",
		UpdatedByID: "user-1", CreatedAt: base, UpdatedAt: base}
	rule := autonomy.BudgetRule{
		SchemaVersion: 1, ID: "budget-attempts", Owner: budgetOwner,
		Scope:     autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: owner.OrganizationID},
		Dimension: autonomy.BudgetActionAttempts, Limit: 1,
		Window:   autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour},
		Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: provenance,
	}
	window, err := guardrails.ResolveBudgetWindow(rule, base)
	if err != nil {
		t.Fatal(err)
	}
	reservationCommand := guardrails.ReservationCommand{
		KeyBase: guardrails.ReservationKey{
			OrganizationID: owner.OrganizationID, Owner: budgetOwner,
			RunOwner: autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID},
			Action:   autonomy.ActionRef{ID: step.ActionID(), Version: step.ActionVersion()}, TargetDigest: targetDigest,
			PlanID: p.ID, PlanDigest: p.Digest, RunID: string(created.Run().ID()), StepID: string(step.ID()), AttemptID: string(attempt.ID()),
		},
		PlanDigest: p.Digest, Action: autonomy.ActionRef{ID: step.ActionID(), Version: step.ActionVersion()},
		Target: targetIdentity, PolicyRevision: 1, At: base,
		Charges: []guardrails.BudgetCharge{{Rule: rule, Amount: 1, Window: window}}, AuditRef: "audit-budget-reservation",
	}
	reserved, err := budgets.Reserve(context.Background(), reservationCommand)
	if err != nil || len(reserved.Reservations) != 1 {
		t.Fatalf("reserve Budget attempt: %+v %v", reserved, err)
	}
	rolloutScope := autonomy.RolloutScope{DeploymentID: facts.DeploymentID, OrganizationID: owner.OrganizationID, ClusterID: facts.Cluster}
	rolloutConfig := autonomy.RolloutConfig{
		Scope: rolloutScope, Stage: autonomy.RolloutCanary,
		Actions: []autonomy.ActionRef{{ID: facts.ActionID, Version: facts.ActionVersion}},
		Targets: []autonomy.TargetRef{facts.Target},
		Stop:    autonomy.StopCriteria{MaxFailedSteps: 1, MaxUnknownOutcomes: 1, WindowSeconds: 60},
	}
	if _, err := controls.RolloutStore().Apply(context.Background(), autonomy.RolloutCommand{
		Config: rolloutConfig, ExpectedRevision: 0, Actor: autonomy.Actor{Kind: autonomy.ActorUser, ID: "operator"},
		ReasonCode: "canary.approved", EventID: "rollout-dispatch-test",
	}); err != nil {
		t.Fatal(err)
	}
	if err := runs.SetRolloutStore(controls.RolloutStore()); err != nil {
		t.Fatal(err)
	}
	boundary, err := NewDispatchBoundaryRepository(runs, budgets, allowFileDispatchTrust{})
	if err != nil {
		t.Fatal(err)
	}
	command := run.DispatchBoundaryCommand{
		Owner: owner, RunID: created.Run().ID(), StepID: step.ID(), AttemptID: attempt.ID(),
		WorkerID: "worker-1", FencingToken: claimed.Lease().FencingToken(), LeaseRevision: claimed.Lease().Revision(),
		ExpectedStepVersion: intentReceipt.Step().Version(), CommandID: "atomic-dispatch-command",
		PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Facts: facts, IntentAuditEventID: "audit-atomic-intent",
		ExpectedControls: &autonomy.ControlsProof{Switches: []autonomy.ObservedRevision{{Key: "deployment/global", Revision: 0}}, RolloutRevision: 1},
		BudgetKeys:       []guardrails.ReservationKey{reserved.Reservations[0].Key}, RequireBudget: true,
	}
	first, err := boundary.CommitDispatchBoundary(context.Background(), command)
	if err != nil || first.Kind != run.DispatchBoundaryFresh || first.Step.State() != run.StepExecuting || !first.Step.DispatchCommitted() {
		t.Fatalf("fresh atomic boundary: result=%+v err=%v", first, err)
	}
	storedAttempt, err := runs.GetAttempt(context.Background(), owner, step.ID(), attempt.ID())
	if err != nil || storedAttempt.DispatchCommittedAt().IsZero() {
		t.Fatalf("Attempt dispatch marker not committed: %+v %v", storedAttempt, err)
	}
	charged, err := budgets.Get(context.Background(), []guardrails.ReservationKey{reserved.Reservations[0].Key})
	if err != nil || len(charged.Reservations) != 1 || charged.Reservations[0].State != guardrails.ReservationConsumed || !charged.Reservations[0].Charged {
		t.Fatalf("Budget was not consumed in the dispatch boundary: %+v %v", charged, err)
	}
	replay, err := boundary.CommitDispatchBoundary(context.Background(), command)
	if err != nil || replay.Kind != run.DispatchBoundaryReplay || replay.Evidence.CommandID != command.CommandID {
		t.Fatalf("boundary replay: result=%+v err=%v", replay, err)
	}
	if err := runs.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := Open(root, coord, Options{Clock: clock})
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	reopenedBudgets, err := budgetfile.Open(filepath.Join(root, "budgets"), coord, budgetfile.Options{JournalRoot: root})
	if err != nil {
		t.Fatal(err)
	}
	recoveredBoundary, err := NewDispatchBoundaryRepository(reopened, reopenedBudgets, allowFileDispatchTrust{})
	if err != nil {
		t.Fatal(err)
	}
	recovered, found, err := recoveredBoundary.ReadDispatchBoundary(context.Background(), owner, command.CommandID)
	if err != nil || !found || recovered.Kind != run.DispatchBoundaryReplay || recovered.Step.State() != run.StepExecuting {
		t.Fatalf("receipt recovery after reopen: result=%+v found=%v err=%v", recovered, found, err)
	}
	recoveredBudget, err := reopenedBudgets.Get(context.Background(), []guardrails.ReservationKey{reserved.Reservations[0].Key})
	if err != nil || len(recoveredBudget.Reservations) != 1 || recoveredBudget.Reservations[0].State != guardrails.ReservationConsumed || !recoveredBudget.Reservations[0].Charged {
		t.Fatalf("Budget recovery after reopen: %+v %v", recoveredBudget, err)
	}
}
