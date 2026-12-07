// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package domainrepo_test

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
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
)

// ---- test-only doubles. None of these may be referenced from non-test code. ----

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
func (allowCreate) ValidatePhase4Action(context.Context, string, plan.ActionRef) error { return nil }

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
	dispatches  atomic.Int32
	delay       time.Duration
	dispatchErr error
}

func (a *testAdapter) Observe(_ context.Context, c engine.ActionCall) (engine.Observation, error) {
	return engine.Observation{ObservedAt: time.Now().UTC(), TargetRevision: "1", SnapshotDigest: c.Target.SnapshotDigest, SafeCode: "observed"}, nil
}
func (a *testAdapter) Dispatch(ctx context.Context, _ engine.ActionCall) (engine.InvocationResult, error) {
	a.dispatches.Add(1)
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
	return engine.Verification{Verified: true, Definitive: true, ObservedAt: time.Now().UTC(), TargetRevision: o.TargetRevision, SafeCode: "verified"}, nil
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
	payload := plan.Payload{
		CanonicalizationVersion: plan.CanonicalizationVersion,
		Operation: plan.OperationPayload{Operation: plan.OperationRef{ID: "operation-1", Version: 1}, Actions: []plan.ActionInput{{
			Action: plan.ActionRef{ID: "action-1", Version: 1}, SchemaVersion: 1,
			CanonicalInputs: []byte(`{"cluster_id":"cluster-1","safe":true}`), InputDigest: plan.Digest([]byte("input")),
		}}},
		CatalogVersion: plan.Digest([]byte("catalog")),
		Target:         plan.TargetBinding{SnapshotRef: "snapshot-1", SnapshotDigest: plan.Digest([]byte("snapshot"))},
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
	p := plan.Plan{ID: "plan-1", Owner: owner, Digest: digest, Payload: payload, CommittedAt: now, AuditEventID: "audit-plan-1"}
	if err := p.Validate(); err != nil {
		t.Fatalf("invalid test Plan: %v", err)
	}
	return p
}

// backend bundles one persistence implementation behind the domain ports.
type backend struct {
	name     string
	owner    run.OwnerScope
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
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `DROP SCHEMA public CASCADE; CREATE SCHEMA public`); err != nil {
		t.Fatal(err)
	}
	_ = conn.Close(ctx)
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
	return backend{name: "postgres", owner: run.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: s.OrgID()}, runs: repo, steps: repo, recovery: repo, audit: s.CriticalRecorder()}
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
	repo, err := domainrepo.New(domainrepo.Config{Runs: b.runs, Steps: b.steps, Recovery: b.recovery, Plans: testPlans{p}, Clock: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	svc, err := run.NewCreateRunService(run.CreateRunServiceDeps{Plans: testPlans{p}, Authorizer: allowCreate{}, Actions: allowCreate{}, Runs: b.runs, Clock: func() time.Time { return time.Now().UTC() }})
	if err != nil {
		t.Fatal(err)
	}
	created, err := svc.CreateRun(context.Background(), run.CreateRunCommand{Owner: b.owner, PlanID: p.ID, PlanDigest: run.Digest(p.Digest), Provenance: p.Payload.Provenance, RequestedBy: plan.ActorRef{Kind: "user", ID: "operator"}, IdempotencyKey: "contract-key"})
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
