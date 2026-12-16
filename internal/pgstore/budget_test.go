// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	runDomain "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
)

func applyBudgetProposal(t *testing.T, s *Store) {
	t.Helper()
	raw, err := os.ReadFile("migrations/proposals/budget_ledger.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	tx, err := s.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	for _, statement := range strings.Split(string(raw), ";") {
		statement = strings.TrimSpace(statement)
		if statement == "" {
			continue
		}
		if _, err := tx.Exec(context.Background(), statement); err != nil {
			t.Fatalf("apply budget schema proposal: %v\n%s", err, statement)
		}
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestPostgresBudgetAttemptReservationsAreAtomicAndUnknownIsNotRefunded(t *testing.T) {
	s := newTestStore(t, keyString("budget-test"))
	applyBudgetProposal(t, s)
	ownerA, runA, stepA := insertRunFixtureNamed(t, s, "budget-a")
	ownerB, runB, stepB := insertRunFixtureNamed(t, s, "budget-b")
	now := time.Now().UTC().Truncate(time.Microsecond)
	cmdA := pgBudgetAttemptCommand(t, s, ownerA, runA, stepA, "attempt-a", now)
	cmdB := pgBudgetAttemptCommand(t, s, ownerB, runB, stepB, "attempt-b", now)
	repo := s.BudgetRepositories()

	// Distinct current Attempts on distinct durable Steps race through independent
	// pool connections. Exactly one can reserve the single remaining unit.
	commands := []guardrails.ReservationCommand{cmdA, cmdB}
	var wg sync.WaitGroup
	var mu sync.Mutex
	success, exhausted := 0, 0
	var accepted guardrails.ReservationReceipt
	for i := range commands {
		wg.Add(1)
		go func(command guardrails.ReservationCommand) {
			defer wg.Done()
			receipt, err := repo.Reserve(context.Background(), command)
			mu.Lock()
			defer mu.Unlock()
			if err == nil {
				success++
				accepted = receipt
			} else if errors.Is(err, guardrails.ErrExhausted) {
				exhausted++
			} else {
				t.Errorf("reserve: %v", err)
			}
		}(commands[i])
	}
	wg.Wait()
	if success != 1 || exhausted != 1 || len(accepted.Reservations) != 1 {
		t.Fatalf("success=%d exhausted=%d receipt=%+v", success, exhausted, accepted)
	}

	// The exact same command replays the original reservation, not a second charge.
	acceptedKey := accepted.Reservations[0].Key
	replayed, err := repo.Get(context.Background(), []guardrails.ReservationKey{acceptedKey})
	if err != nil || len(replayed.Reservations) != 1 {
		t.Fatalf("read reservation: %+v %v", replayed, err)
	}
	acceptedCommand := commands[0]
	if accepted.Reservations[0].Key.AttemptID == "attempt-b" {
		acceptedCommand = commands[1]
	}
	replay, err := repo.Reserve(context.Background(), acceptedCommand)
	if err != nil || !replay.Replayed {
		t.Fatalf("idempotent replay: %+v %v", replay, err)
	}

	if _, err = repo.Settle(context.Background(), guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{acceptedKey}, Kind: guardrails.SettlementUnknown, At: now.Add(time.Second)}); err != nil {
		t.Fatal(err)
	}
	if _, err = repo.Settle(context.Background(), guardrails.SettlementCommand{Keys: []guardrails.ReservationKey{acceptedKey}, Kind: guardrails.SettlementReconciledNotDispatched, At: now.Add(2 * time.Second), EvidenceRef: "action-specific-not-dispatched", ProvesNotDispatched: true}); err != nil {
		t.Fatal(err)
	}
	denied := acceptedCommand
	denied.KeyBase.AttemptID = "attempt-c"
	ensureBudgetAttemptFixture(t, s, runDomain.RunID(denied.KeyBase.RunID), runDomain.StepID(denied.KeyBase.StepID), "attempt-c")
	if _, err = repo.Reserve(context.Background(), denied); !errors.Is(err, guardrails.ErrExhausted) {
		t.Fatalf("attempt after dispatch boundary was refunded: %v", err)
	}
}

// ensureBudgetAttemptFixture models the already-durable Attempt identity required
// before an Action-attempt budget reservation may be created.
func ensureBudgetAttemptFixture(t *testing.T, s *Store, runID runDomain.RunID, stepID runDomain.StepID, attemptID string) {
	t.Helper()
	ctx := context.Background()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var storedRun string
	if err := tx.QueryRow(ctx, `SELECT run_id FROM durable_steps WHERE step_id=$1 FOR UPDATE`, string(stepID)).Scan(&storedRun); err != nil || storedRun != string(runID) {
		t.Fatalf("fixture Step/Run identity missing: run=%q err=%v", storedRun, err)
	}
	var oldStep string
	err = tx.QueryRow(ctx, `SELECT step_id FROM durable_attempts WHERE attempt_id=$1`, attemptID).Scan(&oldStep)
	if err == nil {
		if oldStep != string(stepID) {
			t.Fatalf("attempt ID %q already belongs to another Step", attemptID)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		return
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	var next int
	if err := tx.QueryRow(ctx, `SELECT COALESCE(max(attempt_number),0)+1 FROM durable_attempts WHERE step_id=$1`, string(stepID)).Scan(&next); err != nil {
		t.Fatal(err)
	}
	var stepRaw []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_steps WHERE step_id=$1 FOR UPDATE`, string(stepID)).Scan(&stepRaw); err != nil {
		t.Fatal(err)
	}
	var step runDomain.StepSnapshot
	if json.Unmarshal(stepRaw, &step) != nil {
		t.Fatal("decode durable Step fixture")
	}
	intentAt := time.Now().UTC().Truncate(time.Microsecond)
	step.Attempt = uint32(next)
	step.State = runDomain.StepPreconditionCheck
	step.Version++
	step.StartedAt = intentAt
	step.UpdatedAt = intentAt
	step.Lease = runDomain.LeaseSnapshot{Owner: "budget-fixture-worker", ExpiresAt: intentAt.Add(5 * time.Minute),
		FencingToken: uint64(next), Revision: uint64(next), Purpose: runDomain.LeaseExecution}
	step.LastFencingToken = uint64(next)
	step.LastLeaseRevision = uint64(next)
	step.LastAttemptID = runDomain.AttemptID(attemptID)
	step.IntentAuditEventID = "audit-intent-" + attemptID
	step.OutcomeAuditEventID = ""
	step.DispatchCommitted = false
	step.VerificationRef = ""
	step.ResultCode = ""
	stepRaw, err = json.Marshal(step)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE durable_steps SET state=$2,version=$3,attempt=$4,updated_at=$5,snapshot=$6::jsonb WHERE step_id=$1`,
		string(stepID), string(step.State), step.Version, next, intentAt, string(stepRaw)); err != nil {
		t.Fatal(err)
	}
	var runRaw []byte
	if err := tx.QueryRow(ctx, `SELECT snapshot FROM durable_runs WHERE run_id=$1 FOR UPDATE`, string(runID)).Scan(&runRaw); err != nil {
		t.Fatal(err)
	}
	var runSnapshot runDomain.RunSnapshot
	if json.Unmarshal(runRaw, &runSnapshot) != nil {
		t.Fatal("decode Run snapshot for Attempt fixture")
	}
	if runSnapshot.State == runDomain.RunQueued {
		runSnapshot.State = runDomain.RunRunning
		runSnapshot.Version++
	}
	if runSnapshot.StartedAt.IsZero() {
		runSnapshot.StartedAt = intentAt
	}
	runSnapshot.UpdatedAt = intentAt
	runRaw, err = json.Marshal(runSnapshot)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE durable_runs SET state=$2,version=$3,updated_at=$4,snapshot=$5::jsonb WHERE run_id=$1`,
		string(runID), string(runSnapshot.State), runSnapshot.Version, intentAt, string(runRaw)); err != nil {
		t.Fatal(err)
	}
	attempt := runDomain.AttemptSnapshot{ID: runDomain.AttemptID(attemptID), StepID: stepID, Number: uint32(next),
		ActionID: step.ActionID, ActionVersion: step.ActionVersion, InputDigest: step.InputDigest,
		WorkerID: "budget-fixture-worker", FencingToken: uint64(next), IntentAt: intentAt}
	attemptRaw, err := json.Marshal(attempt)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO durable_attempts(attempt_id,step_id,attempt_number,fencing_token,intent_at,snapshot) VALUES($1,$2,$3::integer,$3::bigint,$4,$5::jsonb)`, attemptID, string(stepID), next, attempt.IntentAt, string(attemptRaw)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO durable_attempt_reservations(step_id,attempt_number,worker_id,fencing_token,lease_revision,status,attempt_id)
		VALUES($1,$2::integer,'budget-fixture-worker',$2::bigint,$2::bigint,'recorded',$3)`, string(stepID), next, attemptID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func pgBudgetAttemptCommand(t *testing.T, s *Store, owner runDomain.OwnerScope, runID runDomain.RunID, stepID runDomain.StepID, attemptID string, at time.Time) guardrails.ReservationCommand {
	t.Helper()
	ensureBudgetAttemptFixture(t, s, runID, stepID, attemptID)
	budgetOwner := autonomy.OwnerScope{Kind: autonomy.OwnerOrganization, OrganizationID: owner.OrganizationID}
	var runRaw []byte
	if err := s.pool.QueryRow(context.Background(), `SELECT snapshot FROM durable_runs WHERE run_id=$1`, string(runID)).Scan(&runRaw); err != nil {
		t.Fatal(err)
	}
	var runSnapshot runDomain.RunSnapshot
	if json.Unmarshal(runRaw, &runSnapshot) != nil {
		t.Fatal("decode durable Run fixture")
	}
	planDigest := string(runSnapshot.PlanDigest)
	rule := autonomy.BudgetRule{SchemaVersion: 1, ID: "action-attempts", Owner: budgetOwner, Scope: autonomy.ScopeRef{Kind: autonomy.ScopeOrganization, OrganizationID: owner.OrganizationID}, Dimension: autonomy.BudgetActionAttempts, Limit: 1, Window: autonomy.BudgetWindow{Kind: autonomy.BudgetWindowFixed, Duration: time.Hour}, Revision: 1, PolicyRef: "policy-1", PolicyRevision: 1, Lifecycle: autonomy.Active, Provenance: autonomy.Provenance{CreatedByKind: "user", CreatedByID: "user-1", UpdatedByKind: "user", UpdatedByID: "user-1", CreatedAt: at, UpdatedAt: at}}
	window, err := guardrails.ResolveBudgetWindow(rule, at)
	if err != nil {
		t.Fatal(err)
	}
	return guardrails.ReservationCommand{
		KeyBase:    guardrails.ReservationKey{OrganizationID: owner.OrganizationID, Owner: budgetOwner, PlanID: runSnapshot.PlanID, PlanDigest: planDigest, RunID: string(runID), StepID: string(stepID), AttemptID: attemptID},
		PlanDigest: planDigest, Action: autonomy.ActionRef{ID: "action.test", Version: 1},
		Target:         guardrails.TargetIdentity{ClusterID: "cluster-1", APIGroup: "apps", APIVersion: "v1", Kind: "Deployment", APIResource: "deployments", Namespace: "default", Name: "workload", UID: "uid-" + runSnapshot.PlanID},
		PolicyRevision: 1, At: at, Charges: []guardrails.BudgetCharge{{Rule: rule, Amount: 1, Window: window}}, AuditRef: "audit-budget-test",
	}
}

// TestPostgresConsumeAttemptReportsFreshAndReplay verifies the settlement receipt is
// surfaced to the dispatch boundary: only Fresh may cross Runner.Invoke; Replay is
// acknowledgement-only and cannot authorize a second invocation.
func TestPostgresConsumeAttemptReportsFreshAndReplay(t *testing.T) {
	s := newTestStore(t, keyString("budget-consume-replay"))
	applyBudgetProposal(t, s)
	owner, runID, stepID := insertRunFixture(t, s)
	now := time.Now().UTC().Truncate(time.Microsecond)
	cmd := pgBudgetAttemptCommand(t, s, owner, runID, stepID, "attempt-consume-replay", now)
	repo := s.BudgetRepositories()
	reserved, err := repo.Reserve(context.Background(), cmd)
	if err != nil || len(reserved.Reservations) != 1 {
		t.Fatalf("reserve Action attempt: %+v %v", reserved, err)
	}
	key := reserved.Reservations[0].Key

	firstTx, err := s.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	first, err := repo.ConsumeAttemptInTransaction(context.Background(), firstTx, []guardrails.ReservationKey{key}, now.Add(time.Second), "dispatch-evidence")
	if err != nil {
		_ = firstTx.Rollback(context.Background())
		t.Fatal(err)
	}
	if first != AttemptConsumptionFresh {
		_ = firstTx.Rollback(context.Background())
		t.Fatalf("first consume outcome = %v, want Fresh", first)
	}
	if err := firstTx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}

	secondTx, err := s.pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	second, err := repo.ConsumeAttemptInTransaction(context.Background(), secondTx, []guardrails.ReservationKey{key}, now.Add(2*time.Second), "dispatch-evidence")
	if err != nil {
		_ = secondTx.Rollback(context.Background())
		t.Fatal(err)
	}
	if second != AttemptConsumptionReplay {
		_ = secondTx.Rollback(context.Background())
		t.Fatalf("second consume outcome = %v, want Replay", second)
	}
	if err := secondTx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}

	var transitions int
	if err := s.pool.QueryRow(context.Background(), `SELECT count(*) FROM autonomy_budget_transitions WHERE reservation_id=$1 AND to_state='consumed'`, reserved.Reservations[0].ID).Scan(&transitions); err != nil {
		t.Fatal(err)
	}
	if transitions != 1 {
		t.Fatalf("consumed transitions = %d, want exactly one", transitions)
	}
}
