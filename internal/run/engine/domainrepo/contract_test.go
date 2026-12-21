// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	neturl "net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/filestore"
	"github.com/24DSO-lab/kubron/internal/secretbox"
	"github.com/24DSO-lab/kubron/internal/testsupport/planseed"
)

// ---- test-only doubles. None of these may be referenced from non-test code. ----

// envSeq makes every env create its own Run instead of replaying an earlier idempotent request.
var envSeq atomic.Int64

// planSeq keeps fixtures distinct when several environments share one backend.
// Reusing an audit event ID with a new timestamp/digest is a critical record conflict.
var planSeq atomic.Int64

type testPlans struct{ value plan.Plan }

func (p testPlans) GetPlan(_ context.Context, o run.OwnerScope, id string) (plan.Plan, error) {
	if p.value.ID != id || !p.value.Owner.Equal(o) {
		return plan.Plan{}, run.ErrNotFound
	}
	return p.value, nil
}
func (p testPlans) ListApprovals(context.Context, run.OwnerScope, string) ([]plan.ApprovalEvent, error) {
	return nil, nil
}
func (p testPlans) GetCommittedPlan(ctx context.Context, o plan.OwnerScope, id string) (plan.Plan, error) {
	return p.GetPlan(ctx, o, id)
}

type allowCreate struct{}

func (allowCreate) AuthorizeCreateRun(context.Context, plan.ActorRef, run.OwnerScope, string) error {
	return nil
}
func (allowCreate) ValidateAction(context.Context, string, plan.OperationRef, plan.ActionRef) error {
	return nil
}

type testCatalog struct{}

func (testCatalog) Resolve(_ context.Context, ref plan.ActionRef) (engine.ActionContract, error) {
	return engine.ActionContract{Action: ref, ReadOnly: true, SideEffectFree: true, Retry: engine.RetryNever, Timeout: 5 * time.Second}, nil
}

type testGate struct{ deny atomic.Bool }

func (g *testGate) Revalidate(_ context.Context, _ engine.SecurityRequest) (engine.SecurityDecision, error) {
	if g.deny.Load() {
		return engine.SecurityDecision{}, engine.ErrBlocked
	}
	now := time.Now().UTC()
	return engine.SecurityDecision{Allowed: true, DecisionRef: "decision-test", CheckedAt: now, ExpiresAt: now.Add(time.Minute)}, nil
}

// testAdapter is the deterministic Action adapter used only by lifecycle tests.
type testAdapter struct {
	dispatches    atomic.Int32
	delay         time.Duration
	dispatchErr   error
	failVerify    bool
	blockDispatch chan struct{} // closed-on-entry signal; Dispatch then waits for ctx cancellation
}

func (a *testAdapter) Observe(_ context.Context, c engine.ActionCall) (engine.Observation, error) {
	return engine.Observation{ObservedAt: time.Now().UTC(), TargetRevision: "1", SnapshotDigest: c.Target.SnapshotDigest, SafeCode: "observed"}, nil
}
func (a *testAdapter) Dispatch(ctx context.Context, _ engine.ActionCall) (engine.InvocationResult, error) {
	a.dispatches.Add(1)
	if a.blockDispatch != nil {
		close(a.blockDispatch)
		<-ctx.Done()
		return engine.InvocationResult{}, ctx.Err()
	}
	if a.delay > 0 {
		select {
		case <-time.After(a.delay):
		case <-ctx.Done():
			return engine.InvocationResult{}, ctx.Err()
		}
	}
	if a.dispatchErr != nil {
		return engine.InvocationResult{}, a.dispatchErr
	}
	return engine.InvocationResult{Completed: true, SafeCode: "done", ProviderRevision: "1"}, nil
}
func (a *testAdapter) VerifyFresh(_ context.Context, _ engine.ActionCall, o engine.Observation, _ engine.InvocationResult) (engine.Verification, error) {
	return engine.Verification{Verified: !a.failVerify, Definitive: true, ObservedAt: time.Now().UTC(), TargetRevision: o.TargetRevision, SafeCode: "verified"}, nil
}
func (a *testAdapter) ReconcileFresh(_ context.Context, _ engine.ActionCall) (engine.Verification, error) {
	return engine.Verification{Verified: true, Definitive: true, ObservedAt: time.Now().UTC(), TargetRevision: "1", SafeCode: "verified"}, nil
}

type failingIntentAudit struct{ audit.CriticalRecorder }

func (failingIntentAudit) AppendIntent(context.Context, audit.CriticalIntent) error {
	return errors.New("audit unavailable")
}

func testPlan(t *testing.T, owner run.OwnerScope) plan.Plan {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Second)
	_, targetBinding, err := planseed.Target(owner, "cluster-1")
	if err != nil {
		t.Fatal(err)
	}
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "operation-1", Version: 1}, Actions: []plan.ActionInput{{
			Action: plan.ActionRef{ID: "action-1", Version: 1}, SchemaVersion: 1,
			CanonicalInputs: []byte(`{"cluster_id":"cluster-1","safe":true}`), InputDigest: plan.Digest([]byte("input")),
		}}},
		CatalogVersion: plan.Digest([]byte("catalog")),
		Target:         targetBinding,
		Identities:     []plan.IdentityBinding{{PrincipalRef: "principal-1", PrincipalRevision: 1, CredentialBindingRef: "credential-1", CredentialBindingRevision: 1, ClusterID: "cluster-1"}},
		Provenance:     plan.Provenance{Initiator: plan.ActorRef{Kind: "user", ID: "creator"}, TriggerKind: "manual", CreatedAt: now},
		Revisions:      plan.RevisionVector{FenceDomain: "organization", FenceRevision: 1, Items: []plan.Revision{{Domain: "target", Ref: "snapshot-1", Value: 1}}},
		Policy:         plan.PolicyDecision{PolicyRef: "policy-1", PolicyRevision: 1, Decision: string(autonomy.Assisted), Risk: 10},
		Expiry:         plan.ExpiryConstraints{CommitExpiresAt: now.Add(time.Hour)},
	}
	digest, err := plan.PayloadDigest(payload)
	if err != nil {
		t.Fatal(err)
	}
	id := planSeq.Add(1)
	p := plan.Plan{ID: fmt.Sprintf("plan-%d", id), Owner: owner, Digest: digest, Payload: payload, CommittedAt: now, AuditEventID: fmt.Sprintf("audit-plan-%d", id)}
	if err := p.Validate(); err != nil {
		t.Fatalf("invalid test Plan: %v", err)
	}
	return p
}

func TestContractPlanFixturesHaveDistinctIdentities(t *testing.T) {
	owner := run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}
	first, second := testPlan(t, owner), testPlan(t, owner)
	if first.ID == second.ID || first.AuditEventID == second.AuditEventID {
		t.Fatal("independent Plan fixtures must not reuse Plan or Critical Audit identities")
	}
}

// backend bundles one persistence implementation behind the domain ports.
type backend struct {
	name     string
	owner    run.OwnerScope
	dsn      string
	store    *pgstore.Store
	runs     run.RunRepository
	steps    run.StepRepository
	recovery run.RecoveryRepository
	audit    audit.CriticalRecorder
}

func fileBackend(t *testing.T) backend {
	root := t.TempDir()
	coord, err := revisioncoord.OpenFile(root)
	if err != nil {
		t.Fatal(err)
	}
	store, err := filestore.Open(filepath.Join(root, "runs"), coord, filestore.Options{Clock: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	rec, err := audit.OpenCriticalFile(filepath.Join(root, "audit"))
	if err != nil {
		t.Fatal(err)
	}
	return backend{name: "file", owner: run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}, runs: store, steps: store, recovery: store, audit: rec}
}

// postgresBackend never skips silently in CI: a missing database URL is a failure when
// KUBRON_REQUIRE_POSTGRES is set (the PostgreSQL CI job sets it).
func postgresBackend(t *testing.T) backend {
	url := os.Getenv("KUBRON_TEST_DATABASE_URL")
	if url == "" {
		if os.Getenv("KUBRON_REQUIRE_POSTGRES") != "" {
			t.Fatal("KUBRON_TEST_DATABASE_URL is required but not set")
		}
		t.Skip("KUBRON_TEST_DATABASE_URL is not set")
	}
	if !strings.Contains(url[strings.LastIndex(url, "/"):], "test") {
		t.Fatal(`the test database name must contain "test": the schema is dropped`)
	}
	raw := make([]byte, secretbox.KeySize)
	_, _ = rand.Read(raw)
	keys, err := secretbox.ParseKeyring("k1:" + base64.StdEncoding.EncodeToString(raw))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	url = isolatedDatabase(t, url)
	s, err := pgstore.Open(ctx, url, keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if _, err := s.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.Init(ctx); err != nil {
		t.Fatal(err)
	}
	repo, err := s.RunRepository()
	if err != nil {
		t.Fatal(err)
	}
	return backend{name: "postgres", dsn: url, store: s, owner: run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: s.OrgID()}, runs: repo, steps: repo, recovery: repo, audit: s.CriticalRecorder()}
}

// isolatedDatabase creates a private database on the same server and drops it when the test
// ends. Several test packages share one server in CI and run in parallel; each of them resets its
// schema, so tests that do must never share a database with another package.
func isolatedDatabase(t *testing.T, baseURL string) string {
	t.Helper()
	u, err := neturl.Parse(baseURL)
	if err != nil {
		t.Fatal(err)
	}
	suffix := make([]byte, 6)
	if _, err := rand.Read(suffix); err != nil {
		t.Fatal(err)
	}
	name := "kubron_test_" + hex.EncodeToString(suffix)
	ctx := context.Background()
	admin, err := pgx.Connect(ctx, baseURL)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := admin.Exec(ctx, "CREATE DATABASE "+name); err != nil {
		_ = admin.Close(ctx)
		t.Fatal(err)
	}
	_ = admin.Close(ctx)
	t.Cleanup(func() {
		c, err := pgx.Connect(context.Background(), baseURL)
		if err != nil {
			return
		}
		defer c.Close(context.Background())
		_, _ = c.Exec(context.Background(), "DROP DATABASE IF EXISTS "+name+" WITH (FORCE)")
	})
	u.Path = "/" + name
	return u.String()
}

type env struct {
	b       backend
	plan    plan.Plan
	repo    *domainrepo.Repository
	adapter *testAdapter
	gate    *testGate
	eng     *engine.Engine
	runID   string
}

func newEnv(t *testing.T, b backend, rec audit.CriticalRecorder, heartbeat time.Duration) *env {
	t.Helper()
	p := testPlan(t, b.owner)
	if b.store != nil {
		// Runs are validated against their committed Plan and TargetSnapshot: commit the
		// synthetic Plan into the PostgreSQL backend as production does.
		snapshot, _, err := planseed.Target(b.owner, "cluster-1")
		if err != nil {
			t.Fatal(err)
		}
		if err := planseed.Seed(context.Background(), b.dsn, b.store, p, snapshot); err != nil {
			t.Fatal(err)
		}
	}
	repo, err := domainrepo.New(domainrepo.Config{Runs: b.runs, Steps: b.steps, Recovery: b.recovery, Plans: testPlans{p}, Clock: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: testPlans{p}, Authorizer: allowCreate{}, Actions: allowCreate{}, Runs: b.runs, Clock: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: b.owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: run.IdempotencyKey(fmt.Sprintf("contract-key-%d", envSeq.Add(1)))})
	if err != nil {
		t.Fatal(err)
	}
	adapter, gate := &testAdapter{}, &testGate{}
	runner, err := engine.NewStaticRunner(adapter)
	if err != nil {
		t.Fatal(err)
	}
	if rec == nil {
		rec = b.audit
	}
	eng, err := engine.New(engine.Dependencies{Repository: repo, Plans: testPlans{p}, Security: gate, Catalog: testCatalog{}, Runner: runner, Audit: rec, Clock: func() time.Time { return time.Now().UTC() }, HeartbeatInterval: heartbeat})
	if err != nil {
		t.Fatal(err)
	}
	return &env{b: b, plan: p, repo: repo, adapter: adapter, gate: gate, eng: eng, runID: string(created.Run().ID())}
}

func (e *env) request(worker string) engine.Request {
	return engine.Request{Owner: e.b.owner, RunID: e.runID, WorkerID: worker, LeaseDuration: 30 * time.Second}
}

func (e *env) onlyStep(t *testing.T) engine.Step {
	t.Helper()
	r, err := e.repo.GetRun(context.Background(), e.b.owner, e.runID)
	if err != nil || len(r.StepIDs) != 1 {
		t.Fatalf("run: %+v %v", r, err)
	}
	s, err := e.repo.GetStep(context.Background(), e.b.owner, e.runID, r.StepIDs[0])
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func eachBackend(t *testing.T, f func(t *testing.T, b backend)) {
	t.Run("file", func(t *testing.T) { f(t, fileBackend(t)) })
	t.Run("postgres", func(t *testing.T) { f(t, postgresBackend(t)) })
}

// ---- contract scenarios, identical on File and PostgreSQL ----

func TestContractFullLifecycleSucceeds(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		res, err := e.eng.ExecuteNext(context.Background(), e.request("worker-1"))
		if err != nil {
			t.Fatal(err)
		}
		if !res.Dispatched || res.Step.State != engine.StepSucceeded || e.adapter.dispatches.Load() != 1 {
			t.Fatalf("lifecycle result %+v dispatches=%d", res.Step, e.adapter.dispatches.Load())
		}
		s := e.onlyStep(t)
		if s.State != engine.StepSucceeded || !s.DispatchStarted || s.IntentAuditEventID == "" || !s.Lease.ExpiresAt.IsZero() {
			t.Fatalf("durable step: %+v", s)
		}
		out, err := b.audit.GetOutcome(context.Background(), b.owner.OrganizationID, s.IntentAuditEventID)
		if err != nil || out.Result != audit.CriticalSucceeded {
			t.Fatalf("critical audit outcome: %+v %v", out, err)
		}
		if _, err := e.eng.ExecuteNext(context.Background(), e.request("worker-1")); err == nil {
			t.Fatal("a completed Run must have no further runnable Step")
		}
		if e.adapter.dispatches.Load() != 1 {
			t.Fatal("a completed Step must never be dispatched again")
		}
	})
}

func TestContractLeaseRenewalDuringActionKeepsFencingValid(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 40*time.Millisecond)
		e.adapter.delay = 300 * time.Millisecond
		req := e.request("worker-1")
		req.LeaseDuration = 600 * time.Millisecond
		res, err := e.eng.ExecuteNext(context.Background(), req)
		if err != nil || res.Step.State != engine.StepSucceeded {
			t.Fatalf("renewing worker must finish: %+v %v", res.Step, err)
		}
	})
}

func TestContractCancellationBeforeDispatchPreventsAction(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		r, err := e.repo.GetRun(context.Background(), b.owner, e.runID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := e.repo.RequestCancel(context.Background(), engine.CancelRequest{Owner: b.owner, RunID: e.runID, ExpectedVersion: r.Version, CommandID: "cancel-1", ReasonCode: "user_requested"}); err != nil {
			t.Fatal(err)
		}
		if _, err := e.eng.ExecuteNext(context.Background(), e.request("worker-1")); !errors.Is(err, engine.ErrCancelled) {
			t.Fatalf("want ErrCancelled, got %v", err)
		}
		if e.adapter.dispatches.Load() != 0 {
			t.Fatal("cancelled Run dispatched an Action")
		}
	})
}

func TestContractAuditIntentFailureBlocksDispatch(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, failingIntentAudit{b.audit}, 0)
		if _, err := e.eng.ExecuteNext(context.Background(), e.request("worker-1")); !errors.Is(err, engine.ErrBlocked) {
			t.Fatalf("want ErrBlocked, got %v", err)
		}
		if e.adapter.dispatches.Load() != 0 {
			t.Fatal("Action dispatched without a durable Critical Audit intent")
		}
		if s := e.onlyStep(t); s.State != engine.StepBlocked || s.DispatchStarted {
			t.Fatalf("step must be blocked and undispatched: %+v", s)
		}
	})
}

func TestContractAmbiguousDispatchBecomesUnknownAndIsNeverRepeated(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		e.adapter.dispatchErr = errors.New("connection reset after send")
		res, err := e.eng.ExecuteNext(context.Background(), e.request("worker-1"))
		if err == nil || !res.Unknown {
			t.Fatalf("ambiguous dispatch must be reported unknown: %+v %v", res, err)
		}
		if s := e.onlyStep(t); s.State != engine.StepUnknown || !s.DispatchStarted {
			t.Fatalf("durable state: %+v", s)
		}
		e.adapter.dispatchErr = nil
		if _, err := e.eng.ExecuteNext(context.Background(), e.request("worker-2")); err == nil {
			t.Fatal("an unknown Step must not be claimable for execution")
		}
		if e.adapter.dispatches.Load() != 1 {
			t.Fatalf("blind re-dispatch: %d dispatches", e.adapter.dispatches.Load())
		}
	})
}

func TestContractSecurityDenialBlocksBeforeIntent(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		e.gate.deny.Store(true)
		if _, err := e.eng.ExecuteNext(context.Background(), e.request("worker-1")); err == nil {
			t.Fatal("denied revalidation must not execute")
		}
		s := e.onlyStep(t)
		if s.State != engine.StepBlocked || s.IntentAuditEventID != "" || e.adapter.dispatches.Load() != 0 {
			t.Fatalf("step %+v dispatches=%d", s, e.adapter.dispatches.Load())
		}
	})
}

func (e *env) runState(t *testing.T) engine.RunState {
	t.Helper()
	r, err := e.repo.GetRun(context.Background(), e.b.owner, e.runID)
	if err != nil {
		t.Fatal(err)
	}
	return r.State
}

func (e *env) advance(t *testing.T) engine.Run {
	t.Helper()
	r, err := e.repo.AdvanceRun(context.Background(), e.b.owner, e.runID)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestContractRunAggregateSucceeds(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		if got := e.advance(t); got.State != engine.RunRunning && got.State != engine.RunQueued {
			t.Fatalf("a Run with an unstarted Step must not advance: %s", got.State)
		}
		if _, err := e.eng.ExecuteNext(context.Background(), e.request("worker-1")); err != nil {
			t.Fatal(err)
		}
		if got := e.advance(t); got.State != engine.RunSucceeded {
			t.Fatalf("run state %s, want succeeded", got.State)
		}
		if got := e.advance(t); got.State != engine.RunSucceeded {
			t.Fatalf("AdvanceRun must be idempotent, got %s", got.State)
		}
	})
}

func TestContractRunAggregateFailedVerificationBlocksTheRun(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		e.adapter.failVerify = true
		_, _ = e.eng.ExecuteNext(context.Background(), e.request("worker-1"))
		s := e.onlyStep(t)
		if s.State != engine.StepFailed {
			t.Fatalf("step state %s, want failed", s.State)
		}
		if got := e.advance(t); got.State != engine.RunFailed {
			t.Fatalf("run state %s, want failed", got.State)
		}
	})
}

func TestContractRunAggregateCancelledBeforeStartIsCancelled(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		r, _ := e.repo.GetRun(context.Background(), b.owner, e.runID)
		if _, err := e.repo.RequestCancel(context.Background(), engine.CancelRequest{Owner: b.owner, RunID: e.runID, ExpectedVersion: r.Version, CommandID: "cancel-1", ReasonCode: "user_requested"}); err != nil {
			t.Fatal(err)
		}
		if got := e.advance(t); got.State != engine.RunCancelled {
			t.Fatalf("run state %s, want cancelled", got.State)
		}
		if s := e.onlyStep(t); s.State != engine.StepBlocked || e.adapter.dispatches.Load() != 0 {
			t.Fatalf("step %s dispatches=%d", s.State, e.adapter.dispatches.Load())
		}
	})
}

func TestContractRunAggregateUnknownStepMakesRunUnknown(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		e.adapter.dispatchErr = errors.New("connection reset after send")
		_, _ = e.eng.ExecuteNext(context.Background(), e.request("worker-1"))
		if got := e.advance(t); got.State != engine.RunUnknown {
			t.Fatalf("run state %s, want unknown", got.State)
		}
	})
}

// crashAfterDispatch simulates a worker losing its Action call after the durable dispatch
// boundary. The ambiguous result must be persisted as StepUnknown without redispatch.
func (e *env) crashAfterDispatch(t *testing.T, worker string, lease time.Duration) {
	t.Helper()
	e.adapter.blockDispatch = make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		req := e.request(worker)
		req.LeaseDuration = lease
		_, err := e.eng.ExecuteNext(ctx, req)
		done <- err
	}()
	select {
	case <-e.adapter.blockDispatch:
	case err := <-done:
		cancel()
		t.Fatalf("worker exited before dispatch: %v", err)
	case <-time.After(30 * time.Second):
		cancel()
		select {
		case err := <-done:
			t.Fatalf("worker did not reach dispatch before timeout: %v", err)
		case <-time.After(5 * time.Second):
			t.Fatal("worker did not stop after dispatch wait was cancelled")
		}
	}
	cancel()
	<-done
	e.adapter.blockDispatch = nil

	step := e.onlyStep(t)
	if !step.DispatchStarted || step.State != engine.StepUnknown ||
		step.UnknownReasonCode != "dispatch_outcome_ambiguous" || step.Lease.Owner != "" ||
		step.Lease.FencingToken != 0 || step.Lease.Revision != 0 || !step.Lease.ExpiresAt.IsZero() {
		t.Fatalf("ambiguous dispatch was not durably recorded as unknown without an active lease: %+v", step)
	}
	if got := e.adapter.dispatches.Load(); got != 1 {
		t.Fatalf("ambiguous Action was dispatched %d times, want exactly once", got)
	}
}

func TestContractRecoveryAfterDispatchNeverRepeatsTheAction(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		e.crashAfterDispatch(t, "worker-dead", 10*time.Second)
		if s := e.onlyStep(t); !s.DispatchStarted {
			t.Fatalf("dispatch boundary must be durable before the crash: %+v", s)
		}
		step, err := e.eng.ReconcileStep(context.Background(), b.owner, e.runID, e.onlyStep(t).ID, "worker-recovery", 30*time.Second)
		if err != nil {
			t.Fatalf("recovery: %v", err)
		}
		if step.State != engine.StepSucceeded {
			t.Fatalf("recovered step state %s, want succeeded", step.State)
		}
		if n := e.adapter.dispatches.Load(); n != 1 {
			t.Fatalf("recovery repeated the Action: %d dispatches", n)
		}
		out, err := b.audit.GetOutcome(context.Background(), b.owner.OrganizationID, e.onlyStep(t).IntentAuditEventID)
		if err != nil || out.Result != audit.CriticalSucceeded {
			t.Fatalf("critical audit outcome after recovery: %+v %v", out, err)
		}
		if got := e.advance(t); got.State != engine.RunSucceeded {
			t.Fatalf("run state %s, want succeeded", got.State)
		}
	})
}

func TestContractLiveLeaseCannotBeReconciledByAnotherWorker(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		e.adapter.blockDispatch = make(chan struct{})
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); _, _ = e.eng.ExecuteNext(ctx, e.request("worker-live")) }()
		<-e.adapter.blockDispatch
		stepID := e.onlyStep(t).ID
		if _, err := e.eng.ReconcileStep(context.Background(), b.owner, e.runID, stepID, "worker-thief", 30*time.Second); err == nil {
			t.Fatal("a worker must not take over a step whose lease is still valid")
		}
		cancel()
		<-done
		if e.adapter.dispatches.Load() != 1 {
			t.Fatal("the Action must have been dispatched exactly once")
		}
	})
}

func TestContractRecoveryBeforeDispatchReturnsStepToPending(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		claim, err := e.repo.ClaimNextStep(context.Background(), engine.ClaimRequest{Owner: b.owner, RunID: e.runID, WorkerID: "worker-dead", LeaseUntil: time.Now().Add(time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(1200 * time.Millisecond)
		c, err := e.repo.ClaimReconciliation(context.Background(), engine.ReconcileClaimRequest{Owner: b.owner, RunID: e.runID, StepID: claim.Step.ID, WorkerID: "worker-recovery", LeaseUntil: time.Now().Add(30 * time.Second)})
		if err != nil || c.Step.State != engine.StepPending {
			t.Fatalf("an undispatched, abandoned step must return to pending: %+v %v", c.Step.State, err)
		}
		res, err := e.eng.ExecuteNext(context.Background(), e.request("worker-2"))
		if err != nil || res.Step.State != engine.StepSucceeded || e.adapter.dispatches.Load() != 1 {
			t.Fatalf("a new worker must complete the step: %+v %v", res.Step, err)
		}
	})
}

func TestContractStaleWorkerCannotWriteAfterLeaseLoss(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		claim, err := e.repo.ClaimNextStep(context.Background(), engine.ClaimRequest{Owner: b.owner, RunID: e.runID, WorkerID: "worker-old", LeaseUntil: time.Now().Add(time.Second)})
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(1200 * time.Millisecond)
		if _, err := e.repo.ClaimReconciliation(context.Background(), engine.ReconcileClaimRequest{Owner: b.owner, RunID: e.runID, StepID: claim.Step.ID, WorkerID: "worker-new", LeaseUntil: time.Now().Add(30 * time.Second)}); err != nil {
			t.Fatal(err)
		}
		l := claim.Step.Lease
		if _, _, err := e.repo.BeginStepIntent(context.Background(), engine.IntentRequest{Owner: b.owner, RunID: e.runID, StepID: claim.Step.ID, ExpectedVersion: claim.Step.Version, WorkerID: "worker-old", FencingToken: l.FencingToken, LeaseRevision: l.Revision, AttemptID: "attempt-stale", AuditEventID: "audit-stale", At: time.Now().UTC()}); !errors.Is(err, engine.ErrFenced) && !errors.Is(err, engine.ErrConflict) {
			t.Fatalf("a worker that lost its lease must be fenced, got %v", err)
		}
		if err := e.repo.ValidateFence(context.Background(), b.owner, e.runID, claim.Step.ID, "worker-old", l.FencingToken, l.Revision); !errors.Is(err, engine.ErrFenced) {
			t.Fatalf("ValidateFence for a stale worker = %v", err)
		}
		if _, err := e.repo.RenewLease(context.Background(), engine.LeaseRenewalRequest{Owner: b.owner, RunID: e.runID, StepID: claim.Step.ID, WorkerID: "worker-old", FencingToken: l.FencingToken, LeaseRevision: l.Revision, LeaseDuration: time.Minute, CommandID: "renew-stale"}); !errors.Is(err, engine.ErrFenced) {
			t.Fatalf("an expired/stale lease must not be renewable, got %v", err)
		}
		if e.adapter.dispatches.Load() != 0 {
			t.Fatal("stale worker dispatched")
		}
	})
}

func TestContractListWorkIsCrossTenantIdentifiersOnlyAndDropsTerminalRuns(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		src, ok := b.runs.(run.WorkSource)
		if !ok {
			t.Fatal("backend must implement run.WorkSource")
		}
		refs, next, err := src.ListWork(context.Background(), run.WorkCursor{}, 10)
		if err != nil || len(refs) != 1 || string(refs[0].RunID) != e.runID || !refs[0].Owner.Equal(b.owner) {
			t.Fatalf("queued run must be listed: %+v %v", refs, err)
		}
		again, _, err := src.ListWork(context.Background(), next, 10)
		if err != nil || len(again) != 0 {
			t.Fatalf("cursor must advance past the page: %+v %v", again, err)
		}
		if _, err := e.eng.ExecuteNext(context.Background(), e.request("worker-1")); err != nil {
			t.Fatal(err)
		}
		e.advance(t)
		refs, _, err = src.ListWork(context.Background(), run.WorkCursor{}, 10)
		if err != nil || len(refs) != 0 {
			t.Fatalf("terminal run must not be listed: %+v %v", refs, err)
		}
		if _, _, err := src.ListWork(context.Background(), run.WorkCursor{}, 0); err == nil {
			t.Fatal("limit 0 must be rejected")
		}
	})
}

func TestContractInspectDecidesWorkFromDurableState(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		ctx := context.Background()
		w, err := e.repo.Inspect(ctx, b.owner, e.runID)
		if err != nil || !w.Execute || len(w.Recover) != 0 {
			t.Fatalf("fresh run: %+v %v", w, err)
		}
		// Inspection identifies pending work but does not make the security decision.
		// Even an empty execution allowlist must let the Engine record a durable blocked Step.
		if w, _ := e.repo.Inspect(ctx, b.owner, e.runID); !w.Execute {
			t.Fatal("pending Step was silently hidden from the Engine")
		}

		e.crashAfterDispatch(t, "worker-dead", 10*time.Second)
		w, err = e.repo.Inspect(ctx, b.owner, e.runID)
		if err != nil || w.Execute || len(w.Recover) != 1 {
			t.Fatalf("a dispatched, abandoned step needs recovery and no execution: %+v %v", w, err)
		}
	})
}

func TestContractInspectDoesNotTouchALiveLease(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		e := newEnv(t, b, nil, 0)
		ctx := context.Background()
		if _, err := e.repo.ClaimNextStep(ctx, engine.ClaimRequest{Owner: b.owner, RunID: e.runID, WorkerID: "worker-live", LeaseUntil: time.Now().Add(time.Minute)}); err != nil {
			t.Fatal(err)
		}
		w, err := e.repo.Inspect(ctx, b.owner, e.runID)
		if err != nil || w.Execute || len(w.Recover) != 0 {
			t.Fatalf("a live lease is not anyone else's work: %+v %v", w, err)
		}
	})
}

type failingOutcomeAudit struct {
	audit.CriticalRecorder
	fail atomic.Bool
}

// GetIntent keeps the wrapped recorder's reader capability visible to the Engine, which
// requires it (and fails closed with an unknown outcome when it is hidden).
func (f *failingOutcomeAudit) GetIntent(ctx context.Context, org, eventID string) (audit.CriticalIntent, error) {
	return f.CriticalRecorder.(audit.CriticalIntentReader).GetIntent(ctx, org, eventID)
}

func (f *failingOutcomeAudit) AppendOutcome(ctx context.Context, o audit.CriticalOutcome) error {
	if f.fail.Load() {
		return errors.New("audit unavailable")
	}
	return f.CriticalRecorder.AppendOutcome(ctx, o)
}

// A failed or unknown Critical Audit outcome must never become a successful Step, and the
// durable verified result must let recovery finish the audit without invoking the Action again.
func TestContractAuditOutcomeFailureIsNeverSuccessAndRecoversWithoutRedispatch(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		rec := &failingOutcomeAudit{CriticalRecorder: b.audit}
		rec.fail.Store(true)
		// Keep the lease alive during the operation even under -race; it must
		// expire only after ExecuteNext returns so recovery can be exercised.
		e := newEnv(t, b, rec, 100*time.Millisecond)
		req := e.request("worker-1")
		req.LeaseDuration = time.Second
		res, err := e.eng.ExecuteNext(context.Background(), req)
		if err == nil || res.Step.State == engine.StepSucceeded {
			t.Fatalf("an audit outcome failure must not look like success: %+v %v", res.Step.State, err)
		}
		s := e.onlyStep(t)
		if s.State == engine.StepSucceeded || s.State == engine.StepFailed || !s.DispatchStarted {
			t.Fatalf("durable state after audit failure: %+v", s)
		}
		if got := e.advance(t).State; got == engine.RunSucceeded {
			t.Fatalf("the Run must not succeed while the audit outcome is missing, got %s", got)
		}
		if _, err := b.audit.GetOutcome(context.Background(), b.owner.OrganizationID, s.IntentAuditEventID); err == nil {
			t.Fatal("no audit outcome may exist yet")
		}

		rec.fail.Store(false)
		time.Sleep(1200 * time.Millisecond) // the worker's lease expires
		step, err := e.eng.ReconcileStep(context.Background(), b.owner, e.runID, s.ID, "worker-recovery", 30*time.Second)
		if err != nil || step.State != engine.StepSucceeded {
			t.Fatalf("recovery must finish the audit and the Step: %+v %v", step.State, err)
		}
		if n := e.adapter.dispatches.Load(); n != 1 {
			t.Fatalf("recovery re-dispatched the Action: %d dispatches", n)
		}
		if out, err := b.audit.GetOutcome(context.Background(), b.owner.OrganizationID, s.IntentAuditEventID); err != nil || out.Result != audit.CriticalSucceeded {
			t.Fatalf("audit outcome after recovery: %+v %v", out, err)
		}
	})
}

// Cancellation races with dispatch. Whatever the interleaving, the outcome is linear: an
// Action is dispatched if and only if the durable dispatch boundary was committed first.
func TestContractCancelDispatchRaceIsLinear(t *testing.T) {
	eachBackend(t, func(t *testing.T, b backend) {
		rounds := 12
		if b.name == "postgres" {
			rounds = 6
		}
		for i := 0; i < rounds; i++ {
			e := newEnv(t, b, nil, 0)
			r, err := e.repo.GetRun(context.Background(), b.owner, e.runID)
			if err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			go func(delay time.Duration) {
				defer close(done)
				time.Sleep(delay)
				_, _ = e.repo.RequestCancel(context.Background(), engine.CancelRequest{Owner: b.owner, RunID: e.runID, ExpectedVersion: r.Version, CommandID: fmt.Sprintf("cancel-race-%d", i), ReasonCode: "user_requested"})
			}(time.Duration(i) * 700 * time.Microsecond)
			_, _ = e.eng.ExecuteNext(context.Background(), e.request("worker-1"))
			<-done
			s := e.onlyStep(t)
			dispatched := e.adapter.dispatches.Load()
			switch {
			case dispatched == 0 && s.DispatchStarted:
				t.Fatalf("round %d: boundary committed, nothing dispatched, state=%s unknown=%q lease=%v", i, s.State, s.UnknownReasonCode, s.Lease.Owner)
			case dispatched == 1 && !s.DispatchStarted:
				t.Fatalf("round %d: the Action was dispatched without a durable dispatch boundary: %+v", i, s)
			case dispatched > 1:
				t.Fatalf("round %d: the Action was dispatched %d times", i, dispatched)
			}
			e.advance(t) // the aggregate must settle consistently after the race
			if st := e.runState(t); st != engine.RunSucceeded && st != engine.RunCancelled && st != engine.RunPartiallySucceeded && st != engine.RunUnknown && st != engine.RunCancelRequested {
				t.Fatalf("round %d: unexpected Run state %s", i, st)
			}
		}
	})
}
