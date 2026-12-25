// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

// Evidence for ADR-0077: what each Autonomous enforcement point does today. These tests pin the
// fail-closed behaviour; none of them models a way to satisfy a local permission.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/phase6handoff"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

type autonomousHandoffEnv struct {
	s          *Store
	committed  plan.Plan
	owner      plan.OwnerScope
	processing trigger.ProcessingContext
	processor  *phase6handoff.Processor
}

// newAutonomousHandoffEnv composes the real receipt processor and Run service over PostgreSQL.
// The fixture Plan is already committed, so ProcessReceipt obtains it as an idempotent replay.
func newAutonomousHandoffEnv(t *testing.T, id string) autonomousHandoffEnv {
	t.Helper()
	s := newControlsStore(t)
	restore := setPlanFixture(s, func(o *planFixtureOptions) { o.triggerKind = plan.TriggerKindAutonomous })
	t.Cleanup(restore)
	applyBudgetProposal(t, s)
	committed, owner, _, plans, processing := insertAutonomousRunPlanFixtureWithService(t, s, id)
	auto := committed.Payload.Autonomous
	verifier, err := phase6handoff.NewProcessingVerifier(s.TriggerBackend(), s.TriggerBackend(),
		pgPhase6IdentityReader{backend: s.IdentityBackend()}, s.CriticalRecorder(),
		map[string]string{owner.OrganizationID: auto.ProcessorPrincipal.ID})
	if err != nil {
		t.Fatal(err)
	}
	runs, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	runService, err := runDomain.NewAutonomousRunService(runDomain.AutonomousRunServiceDeps{
		Plans: mustPlanRepository(t, s), Actions: pgBudgetActionCatalog{}, Runs: runs, Verifier: verifier,
		ProcessingAuthorization: allowProcessingEvaluator{},
		ProcessorPrincipals:     map[string]string{owner.OrganizationID: auto.ProcessorPrincipal.ID},
	})
	if err != nil {
		t.Fatal(err)
	}
	processor, err := phase6handoff.New(plans, runService, verifier)
	if err != nil {
		t.Fatal(err)
	}
	return autonomousHandoffEnv{s: s, committed: committed, owner: owner, processing: processing, processor: processor}
}

func (e autonomousHandoffEnv) approve(t *testing.T, id string) {
	t.Helper()
	approval := approvalFixture(e.committed, e.owner, "approval-"+id, "audit-approval-"+id,
		plan.DecisionApprove, "", time.Now().UTC().Truncate(time.Microsecond))
	approval.PolicyRef, approval.PolicyRevision = "", 0
	approval.PolicyDecisionVersion = plan.PolicyDecisionVersion
	var err error
	if approval.PolicyDecisionDigest, err = plan.PolicyDecisionDigest(e.committed.Payload.Policy); err != nil {
		t.Fatal(err)
	}
	digest := plan.Digest([]byte("approve-" + id))
	appendApprovalIntent(t, e.s, approval, digest)
	if _, err := mustPlanRepository(t, e.s).AppendApproval(context.Background(), e.owner, "approval-key-"+id, digest, approval); err != nil {
		t.Fatal(err)
	}
}

func (e autonomousHandoffEnv) assertNoRunRows(t *testing.T) {
	t.Helper()
	var written int
	if err := e.s.pool.QueryRow(context.Background(), `SELECT (SELECT count(*) FROM durable_runs)+
		(SELECT count(*) FROM durable_steps)+(SELECT count(*) FROM autonomy_budget_reservations)`).Scan(&written); err != nil || written != 0 {
		t.Fatalf("refused Run left durable rows: %d %v", written, err)
	}
}

// The Source Action Grant stays live; only the Catalog requirement changes between Plan commit
// and Run creation. Removing the requirement lets the same receipt succeed, so it is the only cause.
func TestAutonomousRunCreationDeniesLocalPermissionDespiteActionGrant(t *testing.T) {
	t.Parallel()
	e := newAutonomousHandoffEnv(t, "run-local-permission")
	e.approve(t, "run-local-permission")

	if err := e.s.SetPlanActionPermissions(requireOperate); err != nil {
		t.Fatal(err)
	}
	if _, err := e.processor.ProcessReceipt(context.Background(), e.processing); !errors.Is(err, runDomain.ErrPlanMismatch) {
		t.Fatalf("Run creation must deny a required local permission: %v", err)
	}
	e.assertNoRunRows(t)

	if err := e.s.SetPlanActionPermissions(func(string, uint64, string, uint64) ([]string, error) { return nil, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := e.processor.ProcessReceipt(context.Background(), e.processing); err != nil {
		t.Fatalf("control: the same receipt without the requirement must create a Run: %v", err)
	}
}

// A mutating Action needs a distinct human approval, but the processor creates the Run right after
// committing the Plan and classifies the missing approval as permanent. ADR-0077 records this as a
// second, independent blocker of the positive path (ADR-0072 §6.5 expects a blocked Run).
func TestAutonomousHandoffCreatesNoRunWithoutApproval(t *testing.T) {
	t.Parallel()
	e := newAutonomousHandoffEnv(t, "handoff-unapproved")
	if e.committed.Payload.Approvals.Quorum == 0 {
		t.Fatal("fixture must require an approval")
	}
	_, err := e.processor.ProcessReceipt(context.Background(), e.processing)
	var permanent *trigger.PermanentError
	if !errors.Is(err, runDomain.ErrPlanMismatch) || !errors.As(err, &permanent) {
		t.Fatalf("unapproved Plan: want a permanent ErrPlanMismatch rejection, got %v", err)
	}
	e.assertNoRunRows(t)
}

// The dispatch boundary denies the same requirement inside its own transaction.
func TestDispatchBoundaryDeniesAutonomousLocalPermissionDespiteActionGrant(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newControlsStore(t)
	restore := setPlanFixture(s, func(o *planFixtureOptions) { o.triggerKind = plan.TriggerKindAutonomous })
	t.Cleanup(restore)
	applyBudgetProposal(t, s)
	facts := rolloutFactsForFixture(s)
	facts.ProfileID, facts.ProfileRevision = "prof-1", 1
	setCanary(t, s, facts, 0)
	committed, owner, _ := insertAutonomousRunPlanFixture(t, s, "boundary-local-permission")

	if err := s.SetPlanActionPermissions(requireOperate); err != nil {
		t.Fatal(err)
	}
	plans := mustPlanRepository(t, s)
	boundary, err := s.DispatchBoundaryRepository(DispatchBoundaryConfig{AuditTrust: ctlAuditTrust, Plans: plans})
	if err != nil {
		t.Fatal(err)
	}
	// Run/Step identifiers are never reached: the Plan is revalidated before they are locked.
	res, err := boundary.CommitDispatchBoundary(ctx, runDomain.DispatchBoundaryCommand{
		Owner: owner,
		RunID: "run-boundary-permission", StepID: "step-boundary-permission", AttemptID: "attempt-boundary-permission",
		WorkerID: "worker-boundary-permission", FencingToken: 1, LeaseRevision: 1, ExpectedStepVersion: 1,
		CommandID: "dispatch-boundary-permission", PlanID: committed.ID, PlanDigest: runDomain.Digest(committed.Digest),
		Facts: facts, IntentAuditEventID: "audit-intent-boundary-permission",
	})
	if !errors.Is(err, runDomain.ErrDispatchDenied) || !errors.Is(err, plan.ErrForbidden) || res.AuthorizesRunner() {
		t.Fatalf("boundary must deny a required local permission: kind=%d err=%v", res.Kind, err)
	}
}

// Without a trustworthy source of Catalog requirements the answer is "unavailable", never "none".
func TestAutonomousPlanCommitFailsClosedWithoutLocalPermissionSource(t *testing.T) {
	t.Parallel()
	for name, source := range map[string]PlanActionPermissions{
		"missing": nil,
		"failing": func(string, uint64, string, uint64) ([]string, error) { return nil, errors.New("catalog unavailable") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newAutoEnv(t, "permission-source-"+name)
			e.repo.actionPermissions = source
			if err := validateAutonomousLocalPermissions(plan.Plan{Payload: e.facts.base}, source); !errors.Is(err, plan.ErrUnavailable) {
				t.Fatalf("want ErrUnavailable, got %v", err)
			}
			// The service cannot prove what the repository did and reports an unknown outcome.
			if _, err := e.svc.CreateAutonomousPlan(context.Background(), e.command); !errors.Is(err, audit.ErrOutcomeUnknown) {
				t.Fatalf("want ErrOutcomeUnknown, got %v", err)
			}
			if committedPlanCount(t, e.s) != 0 {
				t.Fatal("a Plan was committed without a local-permission source")
			}
		})
	}
}
