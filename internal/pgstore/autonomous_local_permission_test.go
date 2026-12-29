// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

// PostgreSQL evidence for ADR-0077 Autonomous local-permission enforcement and approval handoff.

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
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

func TestPostgresLocalPermissionGrantLifecycleAndScopeUniqueness(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t, keyString("local-permission-backend"))
	p, owner, _ := pgPlanFixture(t, s, "local-permission-backend", "audit-plan-local-permission-backend")
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	principal, err := resolvePlanPrincipalRef(ctx, tx, p.Payload.Identities[0].PrincipalRef, owner, p.Payload.Identities[0].PrincipalRevision)
	_ = tx.Rollback(ctx)
	if err != nil || principal.Kind != identity.PrincipalService {
		t.Fatalf("fixture principal: %+v %v", principal, err)
	}
	var teamID string
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(team_id,'') FROM clusters WHERE id='cluster-1'`).Scan(&teamID); err != nil {
		t.Fatal(err)
	}
	mutationID, eventID := "local-mutation-"+p.ID, "audit-local-"+p.ID
	digest := plan.Digest([]byte(mutationID))
	if err := s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{EventID: eventID, MutationID: mutationID, RequestDigest: digest,
		ActorKind: string(identity.ActorUser), ActorID: "initiator", PrincipalKind: string(principal.Kind), PrincipalID: principal.ID,
		OrgID: owner.OrganizationID, TeamID: teamID, ClusterID: "cluster-1", Action: "local-permission.create",
		ResourceType: "local-permission-grant", ResourceID: "local-permission-" + p.ID, OccurredAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	grant := authorization.LocalPermissionGrant{ID: "local-permission-" + p.ID, Principal: principal, PrincipalRevision: p.Payload.Identities[0].PrincipalRevision,
		Permission: auth.PermOperate, ClusterID: "cluster-1", TeamID: teamID, State: authorization.LocalPermissionActive,
		ExpiresAt: time.Now().UTC().Add(24 * time.Hour), CreatedBy: identity.ActorRef{Kind: identity.ActorUser, ID: "initiator"}, LastMutationID: mutationID, LastAuditEventID: eventID}
	backend := s.AuthorizationBackend()
	created, err := backend.CreateLocalPermissionGrant(ctx, grant)
	if err != nil || created.Revision != 1 {
		t.Fatalf("create LocalPermissionGrant: %+v %v", created, err)
	}
	if replay, err := backend.CreateLocalPermissionGrant(ctx, grant); err != nil || replay.ID != created.ID || replay.Revision != created.Revision {
		t.Fatalf("same MutationID replay was not idempotent: %+v %v", replay, err)
	}
	duplicate := grant
	duplicate.ID, duplicate.LastMutationID, duplicate.LastAuditEventID = "local-permission-duplicate-"+p.ID, "local-duplicate-"+p.ID, "audit-duplicate-"+p.ID
	if _, err := backend.CreateLocalPermissionGrant(ctx, duplicate); !errors.Is(err, authorization.ErrConflict) {
		t.Fatalf("second active grant for one principal/permission/cluster = %v", err)
	}
	if _, err := s.pool.Exec(ctx, `DELETE FROM local_permission_grants WHERE grant_id=$1`, grant.ID); pgCode(err) != "23514" {
		t.Fatalf("physical delete should be rejected, got %v", err)
	}
	listed, err := backend.ListLocalPermissionGrants(ctx, principal)
	if err != nil || len(listed) != 1 || listed[0].ID != grant.ID {
		t.Fatalf("list LocalPermissionGrant: %+v %v", listed, err)
	}

	ownerScopeReader, ok := backend.(authorization.LocalPermissionGrantOwnerScopeReader)
	if !ok {
		t.Fatal("PostgreSQL authorization backend does not implement owner-scope reader")
	}
	ownerScoped, err := ownerScopeReader.ListLocalPermissionGrantsByOwnerScope(ctx, principal.OrgID, teamID)
	if err != nil || len(ownerScoped) != 1 || ownerScoped[0].ID != grant.ID {
		t.Fatalf("list current owner-scoped LocalPermissionGrant: %+v %v", ownerScoped, err)
	}
	revoked, err := backend.RevokeLocalPermissionGrant(ctx, grant.ID, 1, "local-revoke-"+p.ID, "audit-revoke-"+p.ID)
	if err != nil || revoked.State != authorization.LocalPermissionRevoked || revoked.Revision != 2 {
		t.Fatalf("revoke LocalPermissionGrant: %+v %v", revoked, err)
	}
	got, err := backend.GetLocalPermissionGrant(ctx, grant.ID)
	if err != nil || got.State != authorization.LocalPermissionRevoked {
		t.Fatalf("read revoked LocalPermissionGrant: %+v %v", got, err)
	}
}

func TestAutonomousPlanRevisionVectorAcceptsAuditedLocalPermission(t *testing.T) {
	t.Parallel()
	e := newAutoEnv(t, "local-perm-vector")
	ctx := context.Background()
	if err := e.s.SetPlanActionPermissions(requireOperate); err != nil {
		t.Fatal(err)
	}
	e.repo.actionPermissions = requireOperate

	principal := e.source.Principal
	var teamID string
	if err := e.s.pool.QueryRow(ctx, `SELECT COALESCE(team_id,'') FROM clusters WHERE id='cluster-1'`).Scan(&teamID); err != nil {
		t.Fatal(err)
	}
	grantID := "local-permission-revision-vector"
	eventID := "audit-local-permission-revision-vector"
	mutationID := "mutation-local-permission-revision-vector"
	if err := e.s.CriticalRecorder().AppendIntent(ctx, audit.CriticalIntent{
		EventID: eventID, MutationID: mutationID, RequestDigest: plan.Digest([]byte(mutationID)),
		ActorKind: string(identity.ActorUser), ActorID: "local-permission-admin", OrgID: e.owner.OrganizationID,
		TeamID: teamID, ClusterID: "cluster-1", Action: "local-permission.create",
		ResourceType: "local-permission-grant", ResourceID: grantID, OccurredAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.s.CriticalRecorder().AppendOutcome(ctx, audit.CriticalOutcome{
		EventID: eventID, Result: audit.CriticalSucceeded, ResourceRevision: 1, CompletedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	grant, err := e.s.AuthorizationBackend().CreateLocalPermissionGrant(ctx, authorization.LocalPermissionGrant{
		ID: grantID, Principal: principal, PrincipalRevision: 1, Permission: auth.PermOperate, ClusterID: "cluster-1", TeamID: teamID,
		State: authorization.LocalPermissionActive, ExpiresAt: time.Now().UTC().Add(time.Hour),
		CreatedBy:      identity.ActorRef{Kind: identity.ActorUser, ID: "local-permission-admin"},
		LastMutationID: mutationID, LastAuditEventID: eventID,
	})
	if err != nil {
		t.Fatalf("create LocalPermissionGrant through PostgreSQL backend: %v", err)
	}
	e.facts.base.Revisions.Items = append(e.facts.base.Revisions.Items,
		plan.Revision{Domain: "local-permission", Ref: grant.ID, Value: grant.Revision})

	committed, err := e.svc.CreateAutonomousPlan(ctx, e.command)
	if err != nil {
		t.Fatalf("commit Autonomous Plan with audited local permission: %v", err)
	}
	if err := e.repo.ValidateForExecution(ctx, e.owner, committed); err != nil {
		t.Fatalf("production Plan revision validator rejected the exact local permission vector: %v", err)
	}
	found := false
	for _, revision := range committed.Payload.Revisions.Items {
		if revision.Domain == "local-permission" && revision.Ref == grant.ID && revision.Value == grant.Revision {
			found = true
		}
	}
	if !found {
		t.Fatalf("committed Plan did not pin LocalPermissionGrant revision %d", grant.Revision)
	}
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

// Pending approval leaves the durable Plan available for retry on the same receipt. Once approved,
// the same immutable Plan creates one idempotent Run.
func TestAutonomousHandoffRetriesPendingApprovalAndReplaysSameRun(t *testing.T) {
	t.Parallel()
	e := newAutonomousHandoffEnv(t, "handoff-unapproved")
	if e.committed.Payload.Approvals.Quorum == 0 {
		t.Fatal("fixture must require an approval")
	}
	_, err := e.processor.ProcessReceipt(context.Background(), e.processing)
	var permanent *trigger.PermanentError
	if !errors.Is(err, runDomain.ErrApprovalPending) || errors.As(err, &permanent) {
		t.Fatalf("unapproved Plan: want retryable pending approval, got %v", err)
	}
	e.assertNoRunRows(t)
	e.approve(t, "handoff-unapproved")
	first, err := e.processor.ProcessReceipt(context.Background(), e.processing)
	if err != nil || first.PlanID != e.committed.ID || first.PlanDigest != e.committed.Digest || first.RunID == "" {
		t.Fatalf("approved replay did not use the committed Plan: handoff=%+v err=%v", first, err)
	}
	second, err := e.processor.ProcessReceipt(context.Background(), e.processing)
	if err != nil || second != first {
		t.Fatalf("repeat handoff did not return the same Run: first=%+v second=%+v err=%v", first, second, err)
	}
	var runs int
	if err := e.s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_runs`).Scan(&runs); err != nil || runs != 1 {
		t.Fatalf("expected exactly one Run after approved replay, got %d err=%v", runs, err)
	}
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
