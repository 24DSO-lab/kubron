// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	neturl "net/url"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/pgstore"
	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/production"
)

// rrDBProxy is a TCP forwarder between one replica and PostgreSQL. Cut drops every open
// connection and refuses new ones, which is what a replica sees when the database server or the
// network to it is lost; Restore lets traffic through again. The control channel used by the
// assertions never goes through it.
type rrDBProxy struct {
	ln      net.Listener
	target  string
	mu      sync.Mutex
	up      bool
	conns   map[net.Conn]struct{}
	refused atomic.Int64
	wg      sync.WaitGroup
}

func newRRDBProxy(t *testing.T, dbURL string) *rrDBProxy {
	t.Helper()
	u, err := neturl.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	p := &rrDBProxy{ln: ln, target: u.Host, up: true, conns: map[net.Conn]struct{}{}}
	p.wg.Add(1)
	go p.serve()
	t.Cleanup(p.close)
	return p
}

// URL returns dbURL with the proxy as the server address.
func (p *rrDBProxy) URL(dbURL string) string {
	u, err := neturl.Parse(dbURL)
	if err != nil {
		panic(err)
	}
	u.Host = p.ln.Addr().String()
	return u.String()
}

// Refused counts connection attempts that were turned away while the proxy was cut.
func (p *rrDBProxy) Refused() int64 { return p.refused.Load() }

func (p *rrDBProxy) Cut() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.up = false
	for c := range p.conns {
		_ = c.Close()
	}
	p.conns = map[net.Conn]struct{}{}
}

func (p *rrDBProxy) Restore() {
	p.mu.Lock()
	p.up = true
	p.mu.Unlock()
}

func (p *rrDBProxy) close() {
	_ = p.ln.Close()
	p.Cut()
	p.wg.Wait()
}

// track registers a connection pair unless the proxy was cut in the meantime.
func (p *rrDBProxy) track(a, b net.Conn) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.up {
		return false
	}
	p.conns[a], p.conns[b] = struct{}{}, struct{}{}
	return true
}

func (p *rrDBProxy) untrack(a, b net.Conn) {
	p.mu.Lock()
	delete(p.conns, a)
	delete(p.conns, b)
	p.mu.Unlock()
}

func (p *rrDBProxy) serve() {
	defer p.wg.Done()
	for {
		client, err := p.ln.Accept()
		if err != nil {
			return
		}
		p.mu.Lock()
		up := p.up
		p.mu.Unlock()
		if !up {
			p.refused.Add(1)
			_ = client.Close()
			continue
		}
		server, err := net.Dial("tcp", p.target)
		if err != nil {
			_ = client.Close()
			continue
		}
		if !p.track(client, server) {
			p.refused.Add(1)
			_ = client.Close()
			_ = server.Close()
			continue
		}
		p.wg.Add(1)
		go func() {
			defer p.wg.Done()
			var half sync.WaitGroup
			half.Add(2)
			pipe := func(dst, src net.Conn) {
				defer half.Done()
				_, _ = io.Copy(dst, src)
				_ = dst.Close()
				_ = src.Close()
			}
			go pipe(server, client)
			go pipe(client, server)
			half.Wait()
			p.untrack(client, server)
		}()
	}
}

// rrOutageAdapter is the test Action adapter and owns the one-shot failure hooks used by the
// repository/audit decorators below. Its Dispatch invariant verifies that intent is durable.
type rrOutageAdapter struct {
	rrAdapter
	afterObserve            func() // once, during the first precondition Observe
	beforeClaim             func() // once, immediately before ClaimNextStep
	afterClaim              func() // once, after ClaimNextStep returns successfully
	afterLeaseRenewal       func() // once, after a successful lease renewal
	afterDispatchBoundary   func() // once, after MarkDispatchBoundary returns
	beforeFenceRecheck      func() // once, before ValidateFence before Runner
	afterDispatch           func() // once, after the Action has taken effect
	afterProvisionalOutcome func() // once, after RecordProvisionalOutcome returns
	afterAuditOutcome       func() // once, after Audit.AppendOutcome returns
	afterFinalizeStep       func() // once, after FinalizeStepOutcome returns
	afterReconcileStep      func() // once, after ReconcileStep returns
	checkIntent             func(context.Context) error

	observed   atomic.Int32
	dispatched atomic.Bool
	mu         sync.Mutex
	problems   []string
}

func (a *rrOutageAdapter) Observe(ctx context.Context, c engine.ActionCall) (engine.Observation, error) {
	if a.afterObserve != nil && a.observed.Add(1) == 1 {
		a.afterObserve()
	}
	return a.rrAdapter.Observe(ctx, c)
}

func (a *rrOutageAdapter) Dispatch(ctx context.Context, c engine.ActionCall) (engine.InvocationResult, error) {
	if a.checkIntent != nil {
		if err := a.checkIntent(ctx); err != nil {
			a.mu.Lock()
			a.problems = append(a.problems, err.Error())
			a.mu.Unlock()
		}
	}
	res, err := a.rrAdapter.Dispatch(ctx, c)
	if a.afterDispatch != nil && a.dispatched.CompareAndSwap(false, true) {
		a.afterDispatch()
	}
	return res, err
}

func (a *rrOutageAdapter) intentProblems() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]string(nil), a.problems...)
}

// rrOutageRepository injects failures at the Engine's semantic persistence boundaries. Keeping
// these hooks in a test decorator avoids adding mutable failure switches to production code.
type rrOutageRepository struct {
	engine.Repository
	adapter *rrOutageAdapter
	once    [8]sync.Once
}

func (r *rrOutageRepository) fire(index int, hook func()) {
	if hook != nil {
		r.once[index].Do(hook)
	}
}

func (r *rrOutageRepository) ClaimNextStep(ctx context.Context, req engine.ClaimRequest) (engine.Claim, error) {
	r.fire(0, r.adapter.beforeClaim)
	claim, err := r.Repository.ClaimNextStep(ctx, req)
	if err == nil {
		r.fire(1, r.adapter.afterClaim)
	}
	return claim, err
}
func (r *rrOutageRepository) RenewLease(ctx context.Context, req engine.LeaseRenewalRequest) (engine.Lease, error) {
	lease, err := r.Repository.RenewLease(ctx, req)
	if err == nil {
		r.fire(2, r.adapter.afterLeaseRenewal)
	}
	return lease, err
}
func (r *rrOutageRepository) MarkDispatchBoundary(ctx context.Context, req engine.DispatchRequest) (engine.Step, error) {
	step, err := r.Repository.MarkDispatchBoundary(ctx, req)
	if err == nil {
		r.fire(3, r.adapter.afterDispatchBoundary)
	}
	return step, err
}
func (r *rrOutageRepository) ValidateFence(ctx context.Context, owner plan.OwnerScope, runID, stepID, worker string, token, revision uint64) error {
	r.fire(4, r.adapter.beforeFenceRecheck)
	return r.Repository.ValidateFence(ctx, owner, runID, stepID, worker, token, revision)
}
func (r *rrOutageRepository) RecordProvisionalOutcome(ctx context.Context, req engine.ProvisionalRequest) (engine.Step, error) {
	step, err := r.Repository.RecordProvisionalOutcome(ctx, req)
	if err == nil {
		r.fire(5, r.adapter.afterProvisionalOutcome)
	}
	return step, err
}
func (r *rrOutageRepository) FinalizeStepOutcome(ctx context.Context, req engine.FinalizeRequest) (engine.Step, error) {
	step, err := r.Repository.FinalizeStepOutcome(ctx, req)
	if err == nil {
		r.fire(6, r.adapter.afterFinalizeStep)
	}
	return step, err
}
func (r *rrOutageRepository) ClaimReconciliation(ctx context.Context, req engine.ReconcileClaimRequest) (engine.Claim, error) {
	claim, err := r.Repository.ClaimReconciliation(ctx, req)
	if err == nil {
		r.fire(7, r.adapter.afterReconcileStep)
	}
	return claim, err
}

type rrOutageAudit struct {
	audit.CriticalRecorder
	adapter *rrOutageAdapter
	once    sync.Once
}

func (r *rrOutageAudit) AppendOutcome(ctx context.Context, out audit.CriticalOutcome) error {
	err := r.CriticalRecorder.AppendOutcome(ctx, out)
	if err == nil && r.adapter.afterAuditOutcome != nil {
		r.once.Do(r.adapter.afterAuditOutcome)
	}
	return err
}
func (r *rrOutageAudit) GetIntent(ctx context.Context, orgID, eventID string) (audit.CriticalIntent, error) {
	reader, ok := r.CriticalRecorder.(audit.CriticalIntentReader)
	if !ok {
		return audit.CriticalIntent{}, errors.New("critical recorder does not support intent reads")
	}
	return reader.GetIntent(ctx, orgID, eventID)
}

var _ engine.Repository = (*rrOutageRepository)(nil)
var _ audit.CriticalRecorder = (*rrOutageAudit)(nil)
var _ audit.CriticalIntentReader = (*rrOutageAudit)(nil)

const rrOutageLease = time.Second

// rrOutage is one Web replica whose only route to PostgreSQL is a proxy that the test can cut.
// direct is a second connection pool on the same database for assertions.
type rrOutage struct {
	direct  *pgstore.Store
	proxy   *rrDBProxy
	owner   plan.OwnerScope
	plan    plan.Plan
	runs    run.RunRepository
	runID   string
	adapter *rrOutageAdapter
	rt      *RunRuntime
}

func rrOutageSetup(t *testing.T) *rrOutage {
	t.Helper()
	direct, dbURL, keys := rrPostgresDB(t)
	proxy := newRRDBProxy(t, dbURL)
	ctx := context.Background()
	replica, err := pgstore.Open(ctx, proxy.URL(dbURL), keys)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(replica.Close)
	if err := replica.Init(ctx); err != nil {
		t.Fatal(err)
	}
	if replica.OrgID() != direct.OrgID() {
		t.Fatalf("the replica sees organization %q, the control channel %q", replica.OrgID(), direct.OrgID())
	}
	owner := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: direct.OrgID()}
	p := rrPlan(t, owner)
	runs, runID := rrCreateRun(t, direct, p)

	o := &rrOutage{direct: direct, proxy: proxy, owner: owner, plan: p, runs: runs, runID: runID, adapter: &rrOutageAdapter{}}
	o.adapter.checkIntent = o.confirmedIntent
	registry, err := production.NewRegistry(production.Entry{Action: rrAction, Adapter: o.adapter})
	if err != nil {
		t.Fatal(err)
	}
	o.rt = rrReplica(t, replica, rrCatalog(t), p, registry, RunRuntimeTuning{PollInterval: 30 * time.Millisecond, LeaseDuration: rrOutageLease}, o.adapter)
	t.Cleanup(func() {
		stop, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = o.rt.Stop(stop)
	})
	return o
}

// confirmedIntent is the dispatch invariant, read over the control channel: the single Step is
// executing past the durable dispatch boundary and its critical audit intent is stored.
func (o *rrOutage) confirmedIntent(ctx context.Context) error {
	steps, ok := o.runs.(run.StepRepository)
	if !ok {
		return errors.New("store must also be a StepRepository")
	}
	list, _, err := steps.ListSteps(ctx, o.owner, run.RunID(o.runID), run.PageCursor{}, 10)
	if err != nil {
		return err
	}
	if len(list) != 1 {
		return fmt.Errorf("want 1 Step, have %d", len(list))
	}
	step := list[0]
	if step.State() != run.StepExecuting {
		return fmt.Errorf("the Action was dispatched while the Step is %s", step.State())
	}
	id := step.IntentAuditEventID()
	if id == "" {
		return errors.New("the Action was dispatched without an intent reference on the Step")
	}
	pending, err := o.direct.CriticalRecorder().ListPending(ctx, o.owner.OrganizationID, audit.CriticalMaxPending)
	if err != nil {
		return err
	}
	for _, in := range pending {
		if in.EventID == id {
			return nil
		}
	}
	return errors.New("the Action was dispatched without a durable critical audit intent")
}

func (o *rrOutage) state(t *testing.T) run.RunState {
	t.Helper()
	return rrRunState(t, o.runs, o.owner, o.runID)
}

func (o *rrOutage) pendingIntents(t *testing.T) int {
	t.Helper()
	pending, err := o.direct.CriticalRecorder().ListPending(context.Background(), o.owner.OrganizationID, audit.CriticalMaxPending)
	if err != nil {
		t.Fatal(err)
	}
	return len(pending)
}

func (o *rrOutage) step(t *testing.T) run.Step {
	t.Helper()
	steps, ok := o.runs.(run.StepRepository)
	if !ok {
		t.Fatal("store must also be a StepRepository")
	}
	list, _, err := steps.ListSteps(context.Background(), o.owner, run.RunID(o.runID), run.PageCursor{}, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("steps: %v %v", list, err)
	}
	return list[0]
}

// waitDownFor holds the outage for at least d and until the workers have demonstrably kept
// trying to reach the database, so that leases lapse while it is gone.
func (o *rrOutage) waitDownFor(t *testing.T, d time.Duration) {
	t.Helper()
	start, base := time.Now(), o.proxy.Refused()
	rrEventually(t, "the workers to keep probing the lost database", func() bool {
		return o.proxy.Refused() >= base+5 && time.Since(start) >= d
	})
}

// finish waits for the Run to succeed after the database came back, stops the replica and checks
// what must hold in every scenario: the Action ran exactly once and left a succeeded audit outcome
// behind its confirmed intent.
func (o *rrOutage) finish(t *testing.T, expectedDispatches ...int) {
	t.Helper()
	wantDispatches := 1
	if len(expectedDispatches) > 0 {
		wantDispatches = expectedDispatches[0]
	}
	rrEventually(t, "the Run to succeed after the database returned", func() bool { return o.state(t) == run.RunSucceeded })
	rrStop(t, o.rt)
	if n := int(o.adapter.dispatches.Load()); n != wantDispatches {
		t.Fatalf("the Action was dispatched %d times across the outage, want %d", n, wantDispatches)
	}
	if p := o.adapter.intentProblems(); len(p) != 0 {
		t.Fatalf("dispatch without a confirmed intent: %v", p)
	}
	outcome, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, rrIntentEvent(t, o.runs, o.owner, o.runID))
	if err != nil || outcome.Result != audit.CriticalSucceeded {
		t.Fatalf("critical audit outcome: %+v %v", outcome, err)
	}
	if n := o.pendingIntents(t); n != 0 {
		t.Fatalf("%d critical audit intents were left without an outcome", n)
	}
}

func TestRunWorkerStaysIdleWhileTheDatabaseIsDownAndResumesWithoutRepeatingWork(t *testing.T) {
	o := rrOutageSetup(t)
	o.proxy.Cut() // the database is already gone when the workers start
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times without a reachable database", n)
	}
	if got := o.state(t); got != run.RunQueued {
		t.Fatalf("the Run must stay queued while the database is down, got %s", got)
	}
	o.proxy.Restore()
	o.finish(t)
}

func TestRunWorkerNeverDispatchesWhenTheDatabaseIsLostBeforeTheIntentIsConfirmed(t *testing.T) {
	o := rrOutageSetup(t)
	// The Step is claimed and preconditions are observed, then the database goes away before
	// the intent can be written.
	o.adapter.afterObserve = o.proxy.Cut
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times without a confirmed intent", n)
	}
	if got := o.state(t); got == run.RunSucceeded || got.Terminal() {
		t.Fatalf("a Run whose intent was never confirmed must not look finished, got %s", got)
	}
	if n := o.pendingIntents(t); n != 0 {
		t.Fatalf("no intent may exist before the database accepted it, found %d", n)
	}
	o.proxy.Restore()
	o.finish(t)
}

func TestRunWorkerDoesNotDeclareSuccessOrRepeatTheActionWhenTheDatabaseIsLostAfterDispatch(t *testing.T) {
	o := rrOutageSetup(t)
	// The Action takes effect and the database goes away before the outcome can be stored.
	o.adapter.afterDispatch = o.proxy.Cut
	rrStart(t, o.rt)
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 1 {
		t.Fatalf("during the outage the Action was dispatched %d times, want exactly 1", n)
	}
	if got := o.state(t); got == run.RunSucceeded || got.Terminal() {
		t.Fatalf("success must not be declared while its outcome cannot be stored, got %s", got)
	}
	steps := o.runs.(run.StepRepository)
	list, _, err := steps.ListSteps(context.Background(), o.owner, run.RunID(o.runID), run.PageCursor{}, 10)
	if err != nil || len(list) != 1 {
		t.Fatalf("steps: %v %v", list, err)
	}
	if _, err := o.direct.CriticalRecorder().GetOutcome(context.Background(), o.owner.OrganizationID, list[0].IntentAuditEventID()); !errors.Is(err, audit.ErrCriticalNotFound) {
		t.Fatalf("no outcome may exist while the database was unreachable, got %v", err)
	}
	o.proxy.Restore()
	o.finish(t) // recovery reconciles the interrupted Step; a second dispatch fails finish()
}

// TestRunWorkerClaimFailsWhenDatabaseLostDuringClaim verifies that a connection loss during
// ClaimNextStep does not result in a successful claim.
func TestRunWorkerClaimFailsWhenDatabaseLostDuringClaim(t *testing.T) {
	o := rrOutageSetup(t)
	claimCh := make(chan struct{})
	o.adapter.beforeClaim = func() {
		close(claimCh)
		o.proxy.Cut()
	}
	rrStart(t, o.rt)
	select {
	case <-claimCh:
	case <-time.After(10 * time.Second):
		t.Fatal("claim hook was not triggered")
	}
	o.waitDownFor(t, 2*rrOutageLease)
	if n := o.adapter.dispatches.Load(); n != 0 {
		t.Fatalf("the Action was dispatched %d times without a successful claim", n)
	}
	if got := o.state(t); got != run.RunQueued {
		t.Fatalf("the Run must stay queued when claim fails, got %s", got)
	}
	o.proxy.Restore()
	o.finish(t)
}
