// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/plan"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

func insertAutonomousRunPlanFixture(t *testing.T, s *Store, fixtureID string, withRunBudgets ...bool) (plan.Plan, plan.OwnerScope, string) {
	committed, owner, requestDigest, _, _ := insertAutonomousRunPlanFixtureWithService(t, s, fixtureID, withRunBudgets...)
	return committed, owner, requestDigest
}

func insertAutonomousRunPlanFixtureWithService(t *testing.T, s *Store, fixtureID string,
	withRunBudgets ...bool) (plan.Plan, plan.OwnerScope, string, *plan.AutonomousService, trigger.ProcessingContext) {
	t.Helper()
	ctx := context.Background()
	id := "plan-" + fixtureID
	// Build the ordinary base payload first; AutonomousService below upgrades it with
	// the verified trigger context and complete immutable AutonomousProvenance.
	restore := setPlanFixture(s, func(o *planFixtureOptions) { o.triggerKind = "manual" })
	base, owner, _ := pgPlanFixture(t, s, id, "audit-"+id)
	restore()
	exactTarget := pgExactTarget(t, s, base.Payload.Target.SnapshotRef)
	source, actor := pgTriggerSource(t, s, "src-"+fixtureID, 10)
	source.TargetBindings = map[string]trigger.TargetBinding{"production": {SnapshotRef: exactTarget.SnapshotRef}}
	source = pgPutTriggerSource(t, s, source, 0, actor)
	backend := s.TriggerBackend()
	event := pgTriggerEvent(source, "trg-"+fixtureID, "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	event.TargetReference.Reference = "production"
	if _, err := backend.Accept(ctx, event); err != nil {
		t.Fatalf("accept autonomous run fixture trigger: %v", err)
	}
	claimed, err := backend.Claim(ctx, source.OrganizationID, source.ID, event.TriggerID, "worker-run-fixture", time.Minute)
	if err != nil {
		t.Fatalf("claim autonomous run fixture trigger: %v", err)
	}
	processing, err := (&trigger.Ingress{Registry: backend, Inbox: backend}).ProcessingContext(ctx, claimed)
	if err != nil {
		t.Fatalf("build autonomous run fixture processing context: %v", err)
	}
	orgOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID}
	policyCreatedAt := time.Now().UTC().Truncate(time.Microsecond)
	constraints := autonomy.Constraints{ModeCeiling: autonomy.Autonomous}
	budgeted := strings.Contains(fixtureID, "budget")
	if len(withRunBudgets) > 0 {
		budgeted = withRunBudgets[0]
	}
	if budgeted {
		scope := pgPlanActionScope(owner, "uid-"+id)
		provenance := pgPlanAutonomyProvenance(policyCreatedAt)
		constraints.BudgetRules = []autonomy.BudgetRule{
			{SchemaVersion: 1, ID: "concurrent-runs", Owner: orgOwner, Scope: scope, Dimension: autonomy.BudgetConcurrentRuns,
				Limit: 1, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowNone}, Revision: 1,
				PolicyRef: base.Payload.Policy.PolicyRef, PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: provenance},
			{SchemaVersion: 1, ID: "minimum-interval", Owner: orgOwner, Scope: scope, Dimension: autonomy.BudgetMinimumInterval,
				Limit: 1, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: 5 * time.Minute}, Revision: 1,
				PolicyRef: base.Payload.Policy.PolicyRef, PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: provenance},
			{SchemaVersion: 1, ID: "runs-per-window", Owner: orgOwner, Scope: scope, Dimension: autonomy.BudgetRunsPerWindow,
				Limit: 10, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, Revision: 1,
				PolicyRef: base.Payload.Policy.PolicyRef, PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: provenance},
			{SchemaVersion: 1, ID: "unique-targets", Owner: orgOwner, Scope: scope, Dimension: autonomy.BudgetUniqueTargets,
				Limit: 10, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, Revision: 1,
				PolicyRef: base.Payload.Policy.PolicyRef, PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: provenance},
		}
	}
	insertPGAutonomyRevision(t, s, "policy", orgOwner, base.Payload.Policy.PolicyRef, "", 1, autonomy.Active, autonomy.Policy{
		ID: base.Payload.Policy.PolicyRef, Owner: orgOwner, Scope: pgPlanActionScope(owner, "uid-"+id),
		Constraints: constraints, Revision: 1, Lifecycle: autonomy.Active,
		Provenance: pgPlanAutonomyProvenance(policyCreatedAt),
	})
	facts := &autoFacts{s: s, base: base.Payload, owner: owner, uid: "uid-" + id,
		execution:   pgSeedSourceExecution(t, s, source.Principal),
		budgetRules: append([]autonomy.BudgetRule(nil), constraints.BudgetRules...)}
	drafts, err := s.PlanDraftRepository()
	if err != nil {
		t.Fatalf("open autonomous run fixture drafts: %v", err)
	}
	repo := mustPlanRepository(t, s)
	svc, err := plan.NewAutonomousService(plan.AutonomousServiceDeps{
		Drafts: drafts, Commits: repo, AutonomousCommits: repo,
		Catalog: autoCatalog{version: base.Payload.CatalogVersion}, Targets: autoTargetResolver{exact: exactTarget},
		Facts: facts, ProcessingAuthorization: allowProcessingEvaluator{},
		ProcessorPrincipals: map[string]string{owner.OrganizationID: "service-processor-" + fixtureID}, Audit: s.CriticalRecorder(),
	})
	if err != nil {
		t.Fatalf("build autonomous run fixture service: %v", err)
	}
	processor, processorActor := pgTechnicalIdentity(t, s, identity.PrincipalService, "service-processor-"+fixtureID)
	pgRecordIdentityCreateOutcome(t, s, processor, processorActor)
	pgCreateProcessingAuthorization(t, s, processor, processorActor, exactTarget)
	cmd := plan.AutonomousPlanCommand{
		Owner: owner, Processing: processing,
		Processor: plan.PrincipalProvenance{Kind: string(identity.PrincipalService), ID: processor.Ref.ID, Revision: processor.Revision},
	}
	committed, err := svc.CreateAutonomousPlan(ctx, cmd)
	if err != nil {
		t.Fatalf("commit autonomous run fixture Plan: %v", err)
	}
	var requestDigest string
	if err := s.pool.QueryRow(ctx, `SELECT request_digest FROM plan_idempotency WHERE plan_id=$1`, committed.ID).Scan(&requestDigest); err != nil {
		t.Fatalf("read autonomous run fixture request digest: %v", err)
	}
	return committed, owner, requestDigest, svc, processing
}

func insertRunFixture(t *testing.T, s *Store) (plan.OwnerScope, runDomain.RunID, runDomain.StepID) {
	return insertRunFixtureNamed(t, s, "pg-fixture")
}

func insertRunFixtureNamed(t *testing.T, s *Store, fixtureID string, withRunBudgets ...bool) (plan.OwnerScope, runDomain.RunID, runDomain.StepID) {
	t.Helper()
	ctx := context.Background()
	planID, runName, stepName := "plan-"+fixtureID, "run-"+fixtureID, "step-"+fixtureID
	var committed plan.Plan
	var owner plan.OwnerScope
	var requestDigest string
	if planFixture(s).triggerKind == plan.TriggerKindAutonomous {
		committed, owner, requestDigest = insertAutonomousRunPlanFixture(t, s, fixtureID, withRunBudgets...)
	} else {
		committed, owner, requestDigest = pgPlanFixture(t, s, planID, "audit-plan-"+fixtureID)
		commitPGPlan(t, s, committed, owner, requestDigest, "plan-fixture-key-"+fixtureID)
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	runID, stepID := runDomain.RunID(runName), runDomain.StepID(stepName)
	actor := committed.Payload.Provenance.Initiator
	provenance := committed.Payload.Provenance
	action := committed.Payload.Operation.Actions[0]
	identity := committed.Payload.Identities[0]
	identityRaw, err := json.Marshal(identity)
	if err != nil {
		t.Fatal(err)
	}
	identitySum := sha256.Sum256(identityRaw)
	identityDigest := runDomain.Digest("sha256:" + hex.EncodeToString(identitySum[:]))
	stepSnap := runDomain.StepSnapshot{
		ID: stepID, Owner: owner, RunID: runID, Ordinal: 0, ActionID: action.Action.ID, ActionVersion: action.Action.Version,
		InputDigest: runDomain.Digest(action.InputDigest), TargetBindingRef: committed.Payload.Target.SnapshotRef,
		TargetBindingDigest: runDomain.Digest(committed.Payload.Target.SnapshotDigest), ClusterID: identity.ClusterID,
		IdentityBindingRef: identity.CredentialBindingRef, IdentityBindingDigest: identityDigest,
		State: runDomain.StepPending, Version: 1, CreatedAt: now, UpdatedAt: now,
	}
	manifestBody, err := json.Marshal([]struct {
		ID             string
		Ordinal        uint32
		ActionID       string
		ActionVersion  uint64
		InputDigest    runDomain.Digest
		TargetRef      string
		TargetDigest   runDomain.Digest
		ClusterID      string
		IdentityRef    string
		IdentityDigest runDomain.Digest
	}{{
		ID: string(stepSnap.ID), Ordinal: stepSnap.Ordinal, ActionID: stepSnap.ActionID, ActionVersion: stepSnap.ActionVersion,
		InputDigest: stepSnap.InputDigest, TargetRef: stepSnap.TargetBindingRef, TargetDigest: stepSnap.TargetBindingDigest,
		ClusterID: stepSnap.ClusterID, IdentityRef: stepSnap.IdentityBindingRef, IdentityDigest: stepSnap.IdentityBindingDigest,
	}})
	if err != nil {
		t.Fatal(err)
	}
	manifestSum := sha256.Sum256(append([]byte("kubron.run.step-manifest.v2\x00"), manifestBody...))
	runSnap := runDomain.RunSnapshot{
		ID: runID, Owner: owner, PlanID: committed.ID, PlanDigest: runDomain.Digest(committed.Digest),
		PlanSchemaVersion: committed.Payload.CanonicalizationVersion, Initiator: actor, Trigger: provenance, RequestedBy: actor,
		IdempotencyKey: runDomain.IdempotencyKey("fixture-key-" + fixtureID), RequestDigest: runDomain.Digest(requestDigest),
		RequestCanonicalizationVersion: runDomain.CanonicalizationVersion, RequestDigestAlgorithm: runDomain.DigestAlgorithm,
		State: runDomain.RunQueued, Version: 1, CreatedAt: now, UpdatedAt: now, ExpiresAt: now.Add(time.Hour),
		StepIDs: []runDomain.StepID{stepID}, ManifestDigest: runDomain.Digest("sha256:" + hex.EncodeToString(manifestSum[:])),
	}
	runRaw, err := json.Marshal(runSnap)
	if err != nil {
		t.Fatal(err)
	}
	stepRaw, err := json.Marshal(stepSnap)
	if err != nil {
		t.Fatal(err)
	}
	kind, org, team, key := runOwnerArgs(owner)
	if _, err := s.pool.Exec(ctx, `INSERT INTO durable_runs(run_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,plan_id,idempotency_key,request_digest,state,version,created_at,updated_at,snapshot) VALUES($1,$2,$3,NULLIF($4,''),$5,$6,$7,$8,$9,$10,$11,$12,$13)`,
		string(runID), kind, org, team, key, runSnap.PlanID, string(runSnap.IdempotencyKey), string(runSnap.RequestDigest), string(runSnap.State), runSnap.Version, now, now, runRaw); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO durable_steps(step_id,run_id,owner_kind,owner_org_id,owner_team_id,owner_scope_key,ordinal,state,version,attempt,updated_at,snapshot) VALUES($1,$2,$3,$4,NULLIF($5,''),$6,0,$7,1,0,$8,$9)`,
		string(stepID), string(runID), kind, org, team, key, string(stepSnap.State), now, stepRaw); err != nil {
		t.Fatal(err)
	}
	return owner, runID, stepID
}

func TestPostgresRunClaimIsAtomicAndIdempotent(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("run-test"))
	owner, runID, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	cmd := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "worker-a", ExpectedVersion: 1, CommandID: "claim-command-a", LeaseDuration: 30 * time.Second, Purpose: runDomain.LeaseExecution}
	cmd.CommandDigest, err = runDomain.ClaimStepCommandDigest(cmd)
	if err != nil {
		t.Fatal(err)
	}
	first, err := repo.ClaimStep(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if first.Step().Version() != 2 || first.Lease().FencingToken() != 1 || first.AttemptNumber() != 1 {
		t.Fatalf("unexpected claim: %+v", first)
	}
	startedRun, err := repo.GetRun(context.Background(), owner, runID)
	if err != nil || startedRun.State() != runDomain.RunRunning || startedRun.Version() != 2 {
		t.Fatalf("first claim did not atomically start Run: state=%s version=%d err=%v", startedRun.State(), startedRun.Version(), err)
	}
	var reservations int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_attempt_reservations WHERE step_id=$1 AND attempt_number=1 AND status='reserved'`, string(stepID)).Scan(&reservations); err != nil {
		t.Fatal(err)
	}
	if reservations != 1 {
		t.Fatalf("claim must durably reserve exactly one attempt, got %d", reservations)
	}
	renew := runDomain.RenewLeaseCommand{Owner: owner, StepID: stepID, WorkerID: first.Lease().Owner(), FencingToken: first.Lease().FencingToken(), ExpectedLeaseRevision: first.Lease().Revision(), CommandID: "claim-renew", LeaseDuration: 30 * time.Second}
	renew.CommandDigest, err = runDomain.RenewLeaseCommandDigest(renew)
	if err != nil {
		t.Fatal(err)
	}
	renewed, err := repo.RenewLease(context.Background(), renew)
	if err != nil {
		t.Fatalf("valid PostgreSQL lease renewal: %v", err)
	}
	if renewed.Lease().FencingToken() != first.Lease().FencingToken() || renewed.Lease().Revision() != first.Lease().Revision()+1 || !renewed.Lease().ExpiresAt().After(first.Lease().ExpiresAt()) {
		t.Fatalf("PostgreSQL renewal changed fence or failed to advance revision/expiry: before=%+v after=%+v", first.Lease(), renewed.Lease())
	}
	for _, tc := range []struct {
		name   string
		worker runDomain.WorkerID
		token  uint64
	}{
		{name: "stale-owner", worker: "other-worker", token: renewed.Lease().FencingToken()},
		{name: "wrong-fencing-token", worker: renewed.Lease().Owner(), token: renewed.Lease().FencingToken() + 1},
	} {
		bad := runDomain.RenewLeaseCommand{Owner: owner, StepID: stepID, WorkerID: tc.worker, FencingToken: tc.token, ExpectedLeaseRevision: renewed.Lease().Revision(), CommandID: runDomain.CommandID("claim-renew-negative-" + tc.name), LeaseDuration: 30 * time.Second}
		bad.CommandDigest, err = runDomain.RenewLeaseCommandDigest(bad)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := repo.RenewLease(context.Background(), bad); !errors.Is(err, runDomain.ErrLeaseLost) {
			t.Fatalf("%s renewal was not rejected: %v", tc.name, err)
		}
	}

	replayed, err := repo.ClaimStep(context.Background(), cmd)
	if err != nil {
		t.Fatal(err)
	}
	if !replayed.Replayed() || replayed.Step().Version() != first.Step().Version() || replayed.Lease().FencingToken() != first.Lease().FencingToken() {
		t.Fatalf("unstable replay: first=%+v replay=%+v", first, replayed)
	}
	conflict := cmd
	conflict.WorkerID = "worker-b"
	conflict.CommandDigest, err = runDomain.ClaimStepCommandDigest(conflict)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.ClaimStep(context.Background(), conflict); !errors.Is(err, runDomain.ErrIdempotencyConflict) {
		t.Fatalf("reused command ID with a different digest must conflict, got %v", err)
	}
	transitionAt := time.Now().UTC()
	transition, err := runDomain.NewStepTransition(runDomain.StepPreconditionCheck, "", transitionAt)
	if err != nil {
		t.Fatal(err)
	}
	// Regression for the original CI failure: after RenewLease advanced the lease
	// revision, a command still carrying the pre-renewal revision is stale and must
	// be fenced. The fence is intentionally strict; the fixture must use the
	// renewed lease for every later command.
	staleTransition := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: first.Step().Version(), CommandID: "step-precondition-stale-revision", WorkerID: first.Lease().Owner(), FencingToken: first.Lease().FencingToken(), LeaseRevision: first.Lease().Revision(), Transition: transition}
	staleTransition.CommandDigest, err = runDomain.TransitionStepCommandDigest(staleTransition)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.TransitionStep(context.Background(), staleTransition); !errors.Is(err, runDomain.ErrLeaseLost) {
		t.Fatalf("transition with a pre-renewal lease revision must be fenced, got %v", err)
	}
	transitionCommand := runDomain.TransitionStepCommand{Owner: owner, StepID: stepID, ExpectedVersion: first.Step().Version(), CommandID: "step-precondition", WorkerID: renewed.Lease().Owner(), FencingToken: renewed.Lease().FencingToken(), LeaseRevision: renewed.Lease().Revision(), Transition: transition}
	transitionCommand.CommandDigest, err = runDomain.TransitionStepCommandDigest(transitionCommand)
	if err != nil {
		t.Fatal(err)
	}
	precondition, err := repo.TransitionStep(context.Background(), transitionCommand)
	if err != nil {
		t.Fatal(err)
	}
	intentAt := time.Now().UTC()
	attempt, err := runDomain.NewAttempt(precondition.Step(), "attempt-pg-fixture", renewed.Lease().Owner(), renewed.Lease().FencingToken(), intentAt)
	if err != nil {
		t.Fatal(err)
	}
	staleIntent := runDomain.RecordStepIntentCommand{Owner: owner, StepID: stepID, ExpectedVersion: precondition.Step().Version(), CommandID: "step-intent-stale-revision", WorkerID: first.Lease().Owner(), FencingToken: first.Lease().FencingToken(), LeaseRevision: first.Lease().Revision(), Attempt: attempt, AuditEventID: "audit-step-fixture", RecordedAt: intentAt.Add(time.Second)}
	staleIntent.CommandDigest, err = runDomain.RecordStepIntentCommandDigest(staleIntent)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := repo.RecordStepIntent(context.Background(), staleIntent); !errors.Is(err, runDomain.ErrLeaseLost) {
		t.Fatalf("intent with a pre-renewal lease revision must be fenced, got %v", err)
	}
	intentCommand := runDomain.RecordStepIntentCommand{Owner: owner, StepID: stepID, ExpectedVersion: precondition.Step().Version(), CommandID: "step-intent", WorkerID: renewed.Lease().Owner(), FencingToken: renewed.Lease().FencingToken(), LeaseRevision: renewed.Lease().Revision(), Attempt: attempt, AuditEventID: "audit-step-fixture", RecordedAt: intentAt.Add(time.Second)}
	intentCommand.CommandDigest, err = runDomain.RecordStepIntentCommandDigest(intentCommand)
	if err != nil {
		t.Fatal(err)
	}
	intentReceipt, err := repo.RecordStepIntent(context.Background(), intentCommand)
	if err != nil {
		t.Fatal(err)
	}
	if intentReceipt.Step().State() != runDomain.StepPreconditionCheck || intentReceipt.Step().Version() != precondition.Step().Version()+1 {
		t.Fatalf("intent did not advance Step atomically: %+v", intentReceipt.Step())
	}
	var recorded int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_attempt_reservations WHERE step_id=$1 AND attempt_number=1 AND status='recorded' AND attempt_id=$2`, string(stepID), string(attempt.ID())).Scan(&recorded); err != nil {
		t.Fatal(err)
	}
	if recorded != 1 {
		t.Fatalf("intent must consume the durable reservation, got %d", recorded)
	}
	loadedAttempt, err := repo.GetAttempt(context.Background(), owner, stepID, attempt.ID())
	if err != nil || loadedAttempt.ID() != attempt.ID() || loadedAttempt.FencingToken() != attempt.FencingToken() {
		t.Fatalf("tenant-scoped GetAttempt = %+v, %v", loadedAttempt, err)
	}
	if _, err := repo.GetAttempt(context.Background(), runDomain.OwnerScope{Kind: "organization", OrganizationID: "other-org"}, stepID, attempt.ID()); !errors.Is(err, runDomain.ErrNotFound) {
		t.Fatalf("cross-tenant GetAttempt must be indistinguishable from missing: %v", err)
	}
}

func TestPostgresRunClaimSerializesIndependentConnections(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("run-race"))
	owner, runID, stepID := insertRunFixture(t, s)
	second, err := Open(context.Background(), mustTestDatabaseURL(s), s.keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	r1, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	r2, err := second.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	commands := make([]runDomain.ClaimStepCommand, 2)
	for i := range commands {
		commands[i] = runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: runDomain.WorkerID([]string{"worker-a", "worker-b"}[i]), ExpectedVersion: 1, CommandID: runDomain.CommandID([]string{"claim-a", "claim-b"}[i]), LeaseDuration: 30 * time.Second, Purpose: runDomain.LeaseExecution}
		commands[i].CommandDigest, err = runDomain.ClaimStepCommandDigest(commands[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	wg.Add(2)
	errs := make([]error, 2)
	go func() { defer wg.Done(); _, errs[0] = r1.ClaimStep(context.Background(), commands[0]) }()
	go func() { defer wg.Done(); _, errs[1] = r2.ClaimStep(context.Background(), commands[1]) }()
	wg.Wait()
	successes := 0
	for _, e := range errs {
		if e == nil {
			successes++
		} else if !errors.Is(e, runDomain.ErrVersionConflict) && !errors.Is(e, runDomain.ErrNotClaimable) {
			t.Fatalf("unexpected claim error: %v", e)
		}
	}
	if successes != 1 {
		t.Fatalf("expected exactly one claimant, got %d: %v", successes, errs)
	}
}

func TestPostgresRunReadsAreTenantScoped(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("run-scope"))
	owner, _, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	other := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-not-the-owner"}
	if _, err := repo.GetStep(context.Background(), other, stepID); !errors.Is(err, runDomain.ErrNotFound) {
		t.Fatalf("cross-tenant read must look absent, got %v (owner %v)", err, owner)
	}
}

func mustTestDatabaseURL(s *Store) string {
	return s.dsn
}

func TestRunStepMigrationIsRegisteredAndReversible(t *testing.T) {
	t.Parallel()
	migrations, err := Migrations()
	if err != nil {
		t.Fatal(err)
	}
	if len(migrations) != 43 || migrations[len(migrations)-1].Version != 43 || migrations[len(migrations)-1].Name != "critical_audit_owner_pagination" {
		t.Fatalf("expected active migrations 0001..0043 ending in critical audit owner pagination, got %d migrations", len(migrations))
	}
	var runName, runUp, runDown string
	var organizationClusterName, organizationClusterUp, organizationClusterDown string
	var authorizationRevisionName, authorizationRevisionUp, authorizationRevisionDown string
	for _, migration := range migrations {
		switch migration.Version {
		case 29:
			runName, runUp, runDown = migration.Name, migration.Up, migration.Down
		case 30:
			organizationClusterName, organizationClusterUp, organizationClusterDown =
				migration.Name, migration.Up, migration.Down
		case 31:
			authorizationRevisionName, authorizationRevisionUp, authorizationRevisionDown =
				migration.Name, migration.Up, migration.Down
		}
	}
	if runName != "run_step" || runUp == "" || runDown == "" {
		t.Fatalf("unexpected Run/Step migration: name=%q up=%t down=%t", runName, runUp != "", runDown != "")
	}
	for _, required := range []string{"durable_runs", "durable_steps", "durable_attempts", "durable_attempt_reservations", "durable_run_commands", "clock_timestamp()"} {
		if !strings.Contains(runUp, required) {
			t.Errorf("migration 0029 is missing required contract element %q", required)
		}
	}
	if authorizationRevisionName != "authorization_principal_revision" || authorizationRevisionUp == "" || authorizationRevisionDown == "" {
		t.Fatalf("unexpected authorization principal revision migration: name=%q up=%t down=%t",
			authorizationRevisionName, authorizationRevisionUp != "", authorizationRevisionDown != "")
	}
	if organizationClusterName != "organization_owned_clusters" || organizationClusterUp == "" || organizationClusterDown == "" {
		t.Fatalf("unexpected Organization-owned Cluster migration: name=%q up=%t down=%t",
			organizationClusterName, organizationClusterUp != "", organizationClusterDown != "")
	}
}

type pgRunTestAuthorizer struct{}

type pgRunDenyAuthorizer struct{}

func (pgRunDenyAuthorizer) AuthorizeCreateRun(context.Context, plan.ActorRef, plan.OwnerScope, string) error {
	return runDomain.ErrForbidden
}

func (pgRunTestAuthorizer) AuthorizeCreateRun(context.Context, plan.ActorRef, plan.OwnerScope, string) error {
	return nil
}

type pgRunTestActionValidator struct{}

func (pgRunTestActionValidator) ValidateAction(context.Context, string, plan.OperationRef, plan.ActionRef) error {
	return nil
}

func createPGRunService(t *testing.T, s *Store) (*runDomain.CreateRunService, plan.Plan, plan.OwnerScope) {
	t.Helper()
	p, owner, requestDigest := pgPlanFixture(t, s, "plan-run-idempotency", "audit-plan-run-idempotency")
	planRepo := commitPGPlan(t, s, p, owner, requestDigest, "plan-run-commit")
	approval := approvalFixture(p, owner, "approval-run-idempotency", "audit-approval-run-idempotency", plan.DecisionApprove, "", time.Now().UTC().Truncate(time.Microsecond))
	approvalDigest := plan.Digest([]byte("approval-run-idempotency"))
	appendApprovalIntent(t, s, approval, approvalDigest)
	if _, err := planRepo.AppendApproval(context.Background(), owner, "approval-run-key", approvalDigest, approval); err != nil {
		t.Fatal(err)
	}
	runRepo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	service, err := runDomain.NewCreateRunService(runDomain.CreateRunServiceDeps{Plans: planRepo, Authorizer: pgRunTestAuthorizer{}, Actions: pgRunTestActionValidator{}, Runs: runRepo})
	if err != nil {
		t.Fatal(err)
	}
	return service, p, owner
}

func TestPostgresFindCreatedRunRecoversAuthorizedReceipt(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("find-created-run"))
	svc, p, owner := createPGRunService(t, s)
	ctx := context.Background()
	cmd := runDomain.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: runDomain.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "find-created"}
	if _, err := svc.FindCreatedRun(ctx, cmd); !errors.Is(err, runDomain.ErrNotFound) {
		t.Fatalf("missing run: %v", err)
	}
	created, err := svc.CreateRun(ctx, cmd)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := svc.FindCreatedRun(ctx, cmd)
	if err != nil || !recovered.Replayed() || recovered.Run().ID() != created.Run().ID() || recovered.Steps()[0].ID() != created.Steps()[0].ID() {
		t.Fatalf("recovery: %v", err)
	}
	changed := cmd
	changed.PlanDigest = runDomain.Digest(plan.Digest([]byte("different")))
	if _, err = svc.FindCreatedRun(ctx, changed); !errors.Is(err, runDomain.ErrIdempotencyConflict) {
		t.Fatalf("digest conflict: %v", err)
	}
	plans, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	runs, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	denied, err := runDomain.NewCreateRunService(runDomain.CreateRunServiceDeps{Plans: plans, Authorizer: pgRunDenyAuthorizer{}, Actions: pgRunTestActionValidator{}, Runs: runs})
	if err != nil {
		t.Fatal(err)
	}
	if _, err = denied.FindCreatedRun(ctx, cmd); !errors.Is(err, runDomain.ErrForbidden) {
		t.Fatalf("unauthorized lookup: %v", err)
	}
}

func TestPostgresCreateRunIdempotencyIsAtomicAcrossConnections(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("run-create-race"))
	service1, p, owner := createPGRunService(t, s)
	secondStore, err := Open(context.Background(), mustTestDatabaseURL(s), s.keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(secondStore.Close)
	secondStore.orgID = s.orgID
	planRepo2, err := secondStore.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	runRepo2, err := secondStore.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	service2, err := runDomain.NewCreateRunService(runDomain.CreateRunServiceDeps{Plans: planRepo2, Authorizer: pgRunTestAuthorizer{}, Actions: pgRunTestActionValidator{}, Runs: runRepo2})
	if err != nil {
		t.Fatal(err)
	}
	command := runDomain.CreateRunCommand{Owner: owner, PlanID: p.ID, PlanDigest: runDomain.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "same-launch-key"}
	services := []*runDomain.CreateRunService{service1, service2}
	var wg sync.WaitGroup
	wg.Add(2)
	receipts := make([]runDomain.CreateRunReceipt, 2)
	errs := make([]error, 2)
	for i := range services {
		go func(i int) {
			defer wg.Done()
			receipts[i], errs[i] = services[i].CreateRun(context.Background(), command)
		}(i)
	}
	wg.Wait()
	for _, e := range errs {
		if e != nil {
			t.Fatalf("concurrent CreateRun: %v", e)
		}
	}
	if receipts[0].Run().ID() != receipts[1].Run().ID() || len(receipts[0].Steps()) != 1 || len(receipts[1].Steps()) != 1 {
		t.Fatalf("same idempotency key created divergent runs: %+v %+v", receipts[0], receipts[1])
	}
	var runs, steps int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_runs WHERE owner_scope_key=$1`, runOwnerKey(owner)).Scan(&runs); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM durable_steps WHERE owner_scope_key=$1`, runOwnerKey(owner)).Scan(&steps); err != nil {
		t.Fatal(err)
	}
	if runs != 1 || steps != 1 {
		t.Fatalf("atomic idempotency produced runs=%d steps=%d", runs, steps)
	}
	changed := command
	changed.RequestedBy.ID = "different-requester"
	if _, err := service1.CreateRun(context.Background(), changed); !errors.Is(err, runDomain.ErrIdempotencyConflict) {
		t.Fatalf("same key/different digest = %v", err)
	}
	otherKey := command
	otherKey.IdempotencyKey = "different-launch-key"
	other, err := service1.CreateRun(context.Background(), otherKey)
	if err != nil {
		t.Fatal(err)
	}
	if other.Run().ID() == receipts[0].Run().ID() {
		t.Fatal("different idempotency keys for the same Plan must create distinct Runs")
	}
}

func TestPostgresCancelAndClaimShareRunSerializationBoundary(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("run-cancel-race"))
	owner, runID, stepID := insertRunFixture(t, s)
	second, err := Open(context.Background(), mustTestDatabaseURL(s), s.keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(second.Close)
	r1, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	r2, err := second.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	claim := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "cancel-race-worker", ExpectedVersion: 1, CommandID: "cancel-race-claim", LeaseDuration: time.Minute, Purpose: runDomain.LeaseExecution}
	claim.CommandDigest, err = runDomain.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	cancel := runDomain.CancelRunCommand{Owner: owner, RunID: runID, ExpectedVersion: 1, CommandID: "cancel-race-command", ReasonCode: "user_requested", RequestedAt: time.Now().UTC()}
	cancel.CommandDigest, err = runDomain.CancelRunCommandDigest(cancel)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	var claimErr, cancelErr error
	go func() { defer wg.Done(); _, claimErr = r2.ClaimStep(context.Background(), claim) }()
	go func() { defer wg.Done(); _, cancelErr = r1.RequestCancel(context.Background(), cancel) }()
	wg.Wait()
	if (errors.Is(cancelErr, runDomain.ErrVersionConflict) || errors.Is(cancelErr, runDomain.ErrInvalidTransition)) && claimErr == nil {
		// ClaimStep may win the Run row lock and advance UpdatedAt after this test
		// constructed the cancellation command. Retry with a fresh version and
		// timestamp so the test exercises the serialized cancellation outcome,
		// rather than submitting a stale command timestamp.
		currentRun, getErr := r1.GetRun(context.Background(), owner, runID)
		if getErr != nil {
			t.Fatal(getErr)
		}
		cancel.ExpectedVersion = currentRun.Version()
		cancel.RequestedAt = time.Now().UTC()
		cancel.CommandID = "cancel-run-after-start"
		cancel.CommandDigest, err = runDomain.CancelRunCommandDigest(cancel)
		if err != nil {
			t.Fatal(err)
		}
		_, cancelErr = r1.RequestCancel(context.Background(), cancel)
	}
	if cancelErr != nil {
		t.Fatalf("cancel request failed: %v", cancelErr)
	}
	if claimErr != nil && !errors.Is(claimErr, runDomain.ErrRunNotDispatchable) {
		t.Fatalf("unexpected claim/cancel race result: %v", claimErr)
	}
	step, err := r1.GetStep(context.Background(), owner, stepID)
	if err != nil {
		t.Fatal(err)
	}
	postCancel := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "late-worker", ExpectedVersion: step.Version(), CommandID: "claim-after-cancel", LeaseDuration: time.Minute, Purpose: runDomain.LeaseExecution}
	postCancel.CommandDigest, err = runDomain.ClaimStepCommandDigest(postCancel)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r1.ClaimStep(context.Background(), postCancel); !errors.Is(err, runDomain.ErrRunNotDispatchable) {
		t.Fatalf("claim after durable cancellation = %v, want ErrRunNotDispatchable", err)
	}
}

func TestPostgresExpiredUndispatchedLeaseRecoversBeforeReclaim(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("run-expiry-recovery"))
	owner, runID, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	first := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "expired-worker", ExpectedVersion: 1, CommandID: "expired-claim", LeaseDuration: time.Millisecond, Purpose: runDomain.LeaseExecution}
	first.CommandDigest, err = runDomain.ClaimStepCommandDigest(first)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.ClaimStep(context.Background(), first)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(5 * time.Millisecond)
	reconcile := runDomain.ReconcileCommand{Owner: owner, RunID: runID, StepID: stepID, ExpectedRunVersion: 2, ExpectedStepVersion: claimed.Step().Version(), LeaseRevision: 2, CommandID: "classify-expired-claim", WorkerID: "reconciler", FencingToken: 2, EvidenceRef: "no-dispatch-evidence", AuditEventID: "audit-recovery", Outcome: runDomain.StepInterrupted, ReasonCode: "worker_lost", ReconciledAt: time.Now().UTC()}
	reconcile.CommandDigest, err = runDomain.ReconcileCommandDigest(reconcile)
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := repo.ReconcileInterrupted(context.Background(), reconcile)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted.Step().State() != runDomain.StepInterrupted || !interrupted.Step().Lease().Empty() && interrupted.Step().Lease().Purpose() != runDomain.LeaseReconciliation || interrupted.Step().LastFencingToken() != 2 {
		t.Fatalf("interrupted classification was not durable: %+v", interrupted.Step())
	}
	settle := runDomain.ReconcileCommand{Owner: owner, RunID: runID, StepID: stepID, ExpectedRunVersion: 2, ExpectedStepVersion: interrupted.Step().Version(), LeaseRevision: interrupted.Step().Lease().Revision(), CommandID: "settle-expired-claim", WorkerID: "reconciler", FencingToken: interrupted.Step().Lease().FencingToken(), EvidenceRef: "no-dispatch-confirmed", AuditEventID: "audit-settle", Outcome: runDomain.StepPending, ReconciledAt: time.Now().UTC()}
	settle.CommandDigest, err = runDomain.ReconcileCommandDigest(settle)
	if err != nil {
		t.Fatal(err)
	}
	recovered, err := repo.ReconcileInterrupted(context.Background(), settle)
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Step().State() != runDomain.StepPending || !recovered.Step().Lease().Empty() || recovered.Step().LastFencingToken() != 2 {
		t.Fatalf("unexpected recovery result: %+v", recovered.Step())
	}
	next := runDomain.ClaimStepCommand{Owner: owner, RunID: runID, StepID: stepID, WorkerID: "next-worker", ExpectedVersion: recovered.Step().Version(), CommandID: "claim-after-recovery", LeaseDuration: time.Minute, Purpose: runDomain.LeaseExecution}
	next.CommandDigest, err = runDomain.ClaimStepCommandDigest(next)
	if err != nil {
		t.Fatal(err)
	}
	reclaimed, err := repo.ClaimStep(context.Background(), next)
	if err != nil {
		t.Fatal(err)
	}
	if reclaimed.Lease().FencingToken() != 3 || reclaimed.AttemptNumber() != 2 {
		t.Fatalf("reclaim did not advance attempt/fence: %+v", reclaimed)
	}
}

func TestPostgresExpiredDispatchedLeaseBecomesUnknownNotPending(t *testing.T) {
	t.Parallel()
	s := newControlsStore(t)
	ctx := context.Background()
	owner, runID, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}

	var runRaw, stepRaw []byte
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(runID)).Scan(&runRaw); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1`, string(stepID)).Scan(&stepRaw); err != nil {
		t.Fatal(err)
	}
	var runSnap runDomain.RunSnapshot
	var stepSnap runDomain.StepSnapshot
	if json.Unmarshal(runRaw, &runSnap) != nil || json.Unmarshal(stepRaw, &stepSnap) != nil {
		t.Fatal("decode committed Run/Step fixture")
	}

	startedAt := runSnap.CreatedAt.Add(time.Millisecond)
	firstReconciledAt := time.Now().UTC().Truncate(time.Microsecond)
	runSnap.State, runSnap.Version, runSnap.StartedAt, runSnap.UpdatedAt = runDomain.RunRunning, 2, startedAt, firstReconciledAt
	stepSnap.State, stepSnap.Version, stepSnap.Attempt = runDomain.StepExecuting, 3, 1
	stepSnap.StartedAt, stepSnap.UpdatedAt = startedAt, firstReconciledAt
	stepSnap.Lease = runDomain.LeaseSnapshot{Owner: "old-worker", ExpiresAt: firstReconciledAt.Add(-time.Second),
		FencingToken: 1, Revision: 1, Purpose: runDomain.LeaseExecution}
	stepSnap.IntentAuditEventID, stepSnap.LastAttemptID = "audit-intent-fixture", "attempt-dispatch-fixture"
	stepSnap.DispatchCommitted, stepSnap.LastFencingToken, stepSnap.LastLeaseRevision = true, 1, 1
	runRaw, err = json.Marshal(runSnap)
	if err != nil {
		t.Fatal(err)
	}
	stepRaw, err = json.Marshal(stepSnap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE durable_runs SET state=$2,version=2,updated_at=$3,snapshot=$4::jsonb WHERE run_id=$1`,
		string(runID), string(runSnap.State), runSnap.UpdatedAt, string(runRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE durable_steps SET state=$2,version=3,attempt=1,lease_owner=$3,lease_expires_at=$4,fencing_token=1,lease_revision=1,updated_at=$5,snapshot=$6::jsonb WHERE step_id=$1`,
		string(stepID), string(stepSnap.State), string(stepSnap.Lease.Owner), stepSnap.Lease.ExpiresAt, stepSnap.UpdatedAt, string(stepRaw)); err != nil {
		t.Fatal(err)
	}

	attemptID := runDomain.AttemptID("attempt-dispatch-fixture")
	attemptSnap := runDomain.AttemptSnapshot{ID: attemptID, StepID: stepID, Number: 1, ActionID: stepSnap.ActionID,
		ActionVersion: stepSnap.ActionVersion, InputDigest: stepSnap.InputDigest, WorkerID: "old-worker", FencingToken: 1,
		IntentAt: startedAt, DispatchCommittedAt: startedAt.Add(time.Millisecond)}
	attemptRaw, err := json.Marshal(attemptSnap)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO durable_attempts(attempt_id,step_id,attempt_number,fencing_token,intent_at,snapshot) VALUES($1,$2,1,1,$3,$4)`,
		string(attemptID), string(stepID), attemptSnap.IntentAt, string(attemptRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO durable_attempt_reservations(step_id,attempt_number,worker_id,fencing_token,lease_revision,attempt_id,status) VALUES($1,1,'old-worker',1,1,$2,'recorded')`,
		string(stepID), string(attemptID)); err != nil {
		t.Fatal(err)
	}

	facts := rolloutFactsForFixture(s)
	rollout := setCanary(t, s, facts, 0)
	binding := bindRunFixtureToRollout(t, s, owner, runID, stepID, rollout.Revision)
	// Recovery-аренда должна быть жива на момент перехода Executing -> Interrupted
	// (проверка transition.at.Before(recoveryLease.expiresAt) в домене). Буфер в 200 мс
	// от момента фиксации фикстуры не выдерживается на загруженном CI: до первого
	// вызова ReconcileInterruptedWithRollout выполняется несколько SQL-операций.
	// Берем expiresAt от текущего момента с запасом в 5 секунд (лимит команды — 5 минут).
	firstLeaseUntil := time.Now().UTC().Add(5 * time.Second)
	command := runDomain.ReconcileCommand{Owner: owner, RunID: runID, StepID: stepID, ExpectedRunVersion: 2,
		ExpectedStepVersion: 3, LeaseRevision: 2, CommandID: "classify-dispatched-interrupted", WorkerID: "recovery-worker",
		FencingToken: 2, EvidenceRef: "fresh-observation", AuditEventID: "audit-reconcile",
		Outcome: runDomain.StepInterrupted, ReasonCode: "worker_lost_after_dispatch",
		LeaseUntil: firstLeaseUntil, ReconciledAt: firstReconciledAt}
	command.CommandDigest, err = runDomain.ReconcileCommandDigest(command)
	if err != nil {
		t.Fatal(err)
	}
	interrupted, err := repo.ReconcileInterruptedWithRollout(ctx, command, binding)
	if err != nil {
		t.Fatal(err)
	}
	if interrupted.Step().State() != runDomain.StepInterrupted || !interrupted.Step().DispatchCommitted() ||
		interrupted.Step().Lease().Purpose() != runDomain.LeaseReconciliation ||
		interrupted.Step().Lease().Owner() != "recovery-worker" || interrupted.Step().LastFencingToken() != 2 {
		t.Fatalf("dispatched interruption was not preserved: %+v", interrupted.Step())
	}

	expiry := time.Until(interrupted.Step().Lease().ExpiresAt()) + 100*time.Millisecond
	if expiry > 0 {
		timer := time.NewTimer(expiry)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			t.Fatal(ctx.Err())
		}
	}
	takeoverAt := time.Now().UTC()
	settle := runDomain.ReconcileCommand{Owner: owner, RunID: runID, StepID: stepID, ExpectedRunVersion: 2,
		ExpectedStepVersion: interrupted.Step().Version(), LeaseRevision: interrupted.Step().LeaseRevision() + 1,
		CommandID: "settle-dispatched-unknown", WorkerID: "recovery-worker-2",
		FencingToken: interrupted.Step().LastFencingToken() + 1, EvidenceRef: "still-unknown",
		AuditEventID: "audit-unknown", Outcome: runDomain.StepUnknown, ReasonCode: "external_outcome_unknown",
		LeaseUntil: takeoverAt.Add(time.Minute), ReconciledAt: takeoverAt}
	settle.CommandDigest, err = runDomain.ReconcileCommandDigest(settle)
	if err != nil {
		t.Fatal(err)
	}
	reconcileTx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := repo.ReconcileInterruptedWithRolloutTx(ctx, reconcileTx, settle, binding)
	if err != nil {
		_ = reconcileTx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := reconcileTx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if receipt.Step().State() != runDomain.StepUnknown || !receipt.Step().DispatchCommitted() ||
		!receipt.Step().Lease().Empty() || receipt.Step().LastFencingToken() != 3 ||
		receipt.Step().LeaseRevision() != 3 {
		t.Fatalf("expired dispatched work was not taken over with a higher fence: %+v", receipt.Step())
	}
	var stopped int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM autonomy_rollout_stop_state WHERE scope_key=$1 AND rollout_revision=$2 AND stopped=true AND reason_code='max_unknown_outcomes'`, binding.Scope.Key(), int64(binding.Revision)).Scan(&stopped); err != nil {
		t.Fatal(err)
	}
	if stopped != 1 {
		t.Fatalf("reconciled Unknown Step did not persist rollout stop latch: got %d rows", stopped)
	}
}

func TestPostgresTransitionStepRequiresActiveLeaseFence(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("run-transition-fence"))
	owner, runID, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	claim := runDomain.ClaimStepCommand{
		Owner: owner, RunID: runID, StepID: stepID, WorkerID: "fenced-worker",
		ExpectedVersion: 1, CommandID: "fence-claim", LeaseDuration: time.Minute,
		Purpose: runDomain.LeaseExecution,
	}
	claim.CommandDigest, err = runDomain.ClaimStepCommandDigest(claim)
	if err != nil {
		t.Fatal(err)
	}
	claimed, err := repo.ClaimStep(context.Background(), claim)
	if err != nil {
		t.Fatal(err)
	}
	transition, err := runDomain.NewStepTransition(runDomain.StepBlocked, "policy_blocked", time.Now().UTC().Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	makeCommand := func(id string, worker runDomain.WorkerID, fence, revision uint64) runDomain.TransitionStepCommand {
		cmd := runDomain.TransitionStepCommand{
			Owner: owner, StepID: stepID, ExpectedVersion: claimed.Step().Version(),
			CommandID: runDomain.CommandID(id), WorkerID: worker, FencingToken: fence,
			LeaseRevision: revision, Transition: transition,
		}
		cmd.CommandDigest, err = runDomain.TransitionStepCommandDigest(cmd)
		if err != nil {
			t.Fatal(err)
		}
		return cmd
	}
	if _, err := repo.TransitionStep(context.Background(), makeCommand("fence-missing-worker", "", 0, 0)); !errors.Is(err, runDomain.ErrLeaseLost) {
		t.Fatalf("transition without lease owner must fail closed, got %v", err)
	}
	if _, err := repo.TransitionStep(context.Background(), makeCommand("fence-wrong-worker", "other-worker", claimed.Lease().FencingToken(), claimed.Lease().Revision())); !errors.Is(err, runDomain.ErrLeaseLost) {
		t.Fatalf("transition by another worker must fail, got %v", err)
	}
	valid := makeCommand("fence-valid-worker", claimed.Lease().Owner(), claimed.Lease().FencingToken(), claimed.Lease().Revision())
	if _, err := repo.TransitionStep(context.Background(), valid); err != nil {
		t.Fatalf("transition by current lease owner should succeed: %v", err)
	}
}

func TestPostgresListRunsRejectsBrokenStepManifest(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("run-list-integrity"))
	owner, _, stepID := insertRunFixture(t, s)
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	withUserTriggersDisabled(t, s, "durable_steps", func() {
		if _, err := s.pool.Exec(context.Background(), `DELETE FROM durable_steps WHERE step_id=$1`, string(stepID)); err != nil {
			t.Fatal(err)
		}
	})
	if _, _, err := repo.ListRuns(context.Background(), owner, runDomain.RunFilter{}, runDomain.PageCursor{}, 20); !errors.Is(err, runDomain.ErrUnavailable) {
		t.Fatalf("ListRuns must reject a Run with a broken Step manifest, got %v", err)
	}
}
