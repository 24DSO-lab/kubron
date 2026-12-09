// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package worker_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
	"github.com/24DSO-lab/kubron/internal/run/worker"
)

var owner = plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: "org-1"}

type source struct {
	mu   sync.Mutex
	refs []run.WorkRef
	err  error
}

func (s *source) set(refs ...run.WorkRef) { s.mu.Lock(); s.refs = refs; s.mu.Unlock() }
func (s *source) ListWork(_ context.Context, _ run.WorkCursor, _ int) ([]run.WorkRef, run.WorkCursor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]run.WorkRef(nil), s.refs...), run.WorkCursor{}, s.err
}

type fakeEngine struct {
	mu        sync.Mutex
	calls     []string
	executeFn func(ctx context.Context) (engine.Result, error)
	reconcile func(ctx context.Context) (engine.Step, error)
	active    atomic.Int32
	maxActive atomic.Int32
}

func (f *fakeEngine) record(c string) { f.mu.Lock(); f.calls = append(f.calls, c); f.mu.Unlock() }
func (f *fakeEngine) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}
func (f *fakeEngine) ExecuteNext(ctx context.Context, _ engine.Request) (engine.Result, error) {
	f.record("execute")
	n := f.active.Add(1)
	defer f.active.Add(-1)
	for {
		m := f.maxActive.Load()
		if n <= m || f.maxActive.CompareAndSwap(m, n) {
			break
		}
	}
	if f.executeFn != nil {
		return f.executeFn(ctx)
	}
	return engine.Result{Dispatched: true, Step: engine.Step{ID: "s"}}, nil
}
func (f *fakeEngine) ReconcileStep(ctx context.Context, _ plan.OwnerScope, _, _, _ string, _ time.Duration) (engine.Step, error) {
	f.record("reconcile")
	if f.reconcile != nil {
		return f.reconcile(ctx)
	}
	return engine.Step{ID: "s"}, nil
}

type fakeInspector struct {
	fakeEng *fakeEngine
	plans   func(n int) domainrepo.WorkPlan
	n       atomic.Int32
	adv     atomic.Int32
}

func (f *fakeInspector) Inspect(_ context.Context, _ plan.OwnerScope, _ string, allowed func(plan.ActionRef) bool) (domainrepo.WorkPlan, error) {
	w := f.plans(int(f.n.Add(1)))
	if w.Execute && (allowed == nil || !allowed(plan.ActionRef{ID: "a", Version: 1})) {
		w.Execute = false
	}
	return w, nil
}
func (f *fakeInspector) AdvanceRun(context.Context, plan.OwnerScope, string) (engine.Run, error) {
	f.adv.Add(1)
	f.fakeEng.record("advance")
	return engine.Run{}, nil
}

func ref(id string) run.WorkRef { return run.WorkRef{Owner: owner, RunID: run.RunID(id)} }

func newSup(t *testing.T, e *fakeEngine, i *fakeInspector, src *source, allowed bool, mutate func(*worker.Config)) *worker.Supervisor {
	t.Helper()
	cfg := worker.Config{Executor: e, Inspector: i, Source: src, WorkerID: "worker-test", Concurrency: 2, PollInterval: 20 * time.Millisecond}
	if allowed {
		cfg.Allowed = func(plan.ActionRef) bool { return true }
	}
	if mutate != nil {
		mutate(&cfg)
	}
	s, err := worker.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

func stop(t *testing.T, s *worker.Supervisor) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil {
		t.Fatalf("stop: %v", err)
	}
}

func TestNewValidatesConfig(t *testing.T) {
	ok := worker.Config{Executor: &fakeEngine{}, Inspector: &fakeInspector{}, Source: &source{}, WorkerID: "w"}
	for name, mutate := range map[string]func(*worker.Config){
		"executor":    func(c *worker.Config) { c.Executor = nil },
		"inspector":   func(c *worker.Config) { c.Inspector = nil },
		"source":      func(c *worker.Config) { c.Source = nil },
		"worker id":   func(c *worker.Config) { c.WorkerID = "" },
		"concurrency": func(c *worker.Config) { c.Concurrency = 99 },
		"poll":        func(c *worker.Config) { c.PollInterval = time.Millisecond },
		"page":        func(c *worker.Config) { c.PageSize = 9999 },
	} {
		c := ok
		mutate(&c)
		if s, err := worker.New(c); err == nil || s != nil {
			t.Fatalf("%s: invalid configuration was accepted", name)
		}
	}
	if _, err := worker.New(ok); err != nil {
		t.Fatal(err)
	}
	a, _ := worker.NewWorkerID("web")
	b, _ := worker.NewWorkerID("web")
	if a == b || len(a) < 10 {
		t.Fatalf("worker ids must be unique: %q %q", a, b)
	}
}

func TestLifecycleIsDeterministic(t *testing.T) {
	e := &fakeEngine{}
	i := &fakeInspector{fakeEng: e, plans: func(int) domainrepo.WorkPlan { return domainrepo.WorkPlan{} }}
	s := newSup(t, e, i, &source{}, true, nil)
	stop(t, s) // Stop before Start is a no-op and closes the supervisor
	if err := s.Start(context.Background()); err == nil {
		t.Fatal("a stopped supervisor must not start")
	}

	s = newSup(t, e, i, &source{}, true, nil)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Start(cancelled); err == nil {
		t.Fatal("a cancelled caller must start nothing")
	}
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(context.Background()); err == nil {
		t.Fatal("double start must fail")
	}
	stop(t, s)
	stop(t, s) // idempotent
	if err := s.Start(context.Background()); err == nil {
		t.Fatal("restart must fail")
	}
}

func TestWorkersDoNotDependOnTheCallersContext(t *testing.T) {
	e := &fakeEngine{}
	var visits atomic.Int32
	i := &fakeInspector{fakeEng: e, plans: func(int) domainrepo.WorkPlan {
		visits.Add(1)
		return domainrepo.WorkPlan{}
	}}
	src := &source{}
	src.set(ref("run-1"))
	s := newSup(t, e, i, src, true, nil)
	reqCtx, cancelReq := context.WithCancel(context.Background()) // e.g. an HTTP request
	if err := s.Start(reqCtx); err != nil {
		t.Fatal(err)
	}
	cancelReq()
	before := visits.Load()
	eventually(t, "work continuing after the request context ended", func() bool { return visits.Load() > before+1 })
	stop(t, s)
}

func TestOrderIsRecoverThenExecuteThenAdvance(t *testing.T) {
	e := &fakeEngine{}
	i := &fakeInspector{fakeEng: e, plans: func(n int) domainrepo.WorkPlan {
		if n == 1 {
			return domainrepo.WorkPlan{Recover: []string{"step-1"}, Execute: true}
		}
		return domainrepo.WorkPlan{}
	}}
	src := &source{}
	src.set(ref("run-1"))
	s := newSup(t, e, i, src, true, nil)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "first visit", func() bool { return len(e.snapshot()) >= 3 })
	stop(t, s)
	got := e.snapshot()[:3]
	if got[0] != "reconcile" || got[1] != "execute" || got[2] != "advance" {
		t.Fatalf("order %v", got)
	}
}

func TestWorkerIdlesWhenNothingIsAllowed(t *testing.T) {
	e := &fakeEngine{}
	i := &fakeInspector{fakeEng: e, plans: func(int) domainrepo.WorkPlan { return domainrepo.WorkPlan{Execute: true} }}
	src := &source{}
	src.set(ref("run-1"))
	s := newSup(t, e, i, src, false, nil) // Allowed == nil: the Phase 4 production default
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "several sweeps", func() bool { return i.n.Load() >= 3 })
	stop(t, s)
	for _, c := range e.snapshot() {
		if c == "execute" {
			t.Fatal("a worker without an allowlist executed something")
		}
	}
}

func TestSameRunIsNeverProcessedConcurrently(t *testing.T) {
	e := &fakeEngine{executeFn: func(ctx context.Context) (engine.Result, error) {
		select {
		case <-time.After(100 * time.Millisecond):
		case <-ctx.Done():
		}
		return engine.Result{}, nil
	}}
	i := &fakeInspector{fakeEng: e, plans: func(int) domainrepo.WorkPlan { return domainrepo.WorkPlan{Execute: true} }}
	src := &source{}
	src.set(ref("run-1"))
	s := newSup(t, e, i, src, true, func(c *worker.Config) { c.Concurrency = 4 })
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "repeated visits", func() bool { return i.n.Load() >= 6 })
	stop(t, s)
	if e.maxActive.Load() != 1 {
		t.Fatalf("one Run was executed by %d goroutines at once", e.maxActive.Load())
	}
}

func TestFailuresBackOffAndBenignConflictsDoNot(t *testing.T) {
	var now atomic.Int64
	now.Store(time.Now().UnixNano())
	clock := func() time.Time { return time.Unix(0, now.Load()) }
	var reported atomic.Int32
	e := &fakeEngine{executeFn: func(context.Context) (engine.Result, error) { return engine.Result{}, errors.New("boom") }}
	i := &fakeInspector{fakeEng: e, plans: func(int) domainrepo.WorkPlan { return domainrepo.WorkPlan{Execute: true} }}
	src := &source{}
	src.set(ref("run-1"))
	s := newSup(t, e, i, src, true, func(c *worker.Config) {
		c.Clock = clock
		c.MaxBackoff = time.Hour
		c.OnError = func(run.WorkRef, error) { reported.Add(1) }
	})
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the first failure", func() bool { return reported.Load() == 1 })
	time.Sleep(150 * time.Millisecond)  // many sweeps, none may retry while backing off
	if n := len(e.snapshot()); n != 2 { // execute + the advance that follows a failed execute
		t.Fatalf("run was retried during backoff: %v", e.snapshot())
	}
	now.Add(int64(time.Minute)) // the backoff elapses
	eventually(t, "retry after backoff", func() bool { return reported.Load() == 2 })
	stop(t, s)

	// Lost races are benign: no backoff and no report.
	reported.Store(0)
	e2 := &fakeEngine{executeFn: func(context.Context) (engine.Result, error) { return engine.Result{}, engine.ErrConflict }}
	i2 := &fakeInspector{fakeEng: e2, plans: func(int) domainrepo.WorkPlan { return domainrepo.WorkPlan{Execute: true} }}
	s2 := newSup(t, e2, i2, src, true, func(c *worker.Config) { c.OnError = func(run.WorkRef, error) { reported.Add(1) } })
	if err := s2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "repeated attempts", func() bool { return i2.n.Load() >= 4 })
	stop(t, s2)
	if reported.Load() != 0 {
		t.Fatal("a benign conflict was reported as a failure")
	}
}

func TestStopDrainsInFlightWorkThenCancels(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	var finished atomic.Bool
	e := &fakeEngine{executeFn: func(ctx context.Context) (engine.Result, error) {
		started <- struct{}{}
		select {
		case <-release:
			finished.Store(true)
		case <-ctx.Done():
			return engine.Result{}, ctx.Err()
		}
		return engine.Result{}, nil
	}}
	i := &fakeInspector{fakeEng: e, plans: func(int) domainrepo.WorkPlan { return domainrepo.WorkPlan{Execute: true} }}
	src := &source{}
	src.set(ref("run-1"))

	// Graceful: in-flight work completes within the Stop deadline.
	s := newSup(t, e, i, src, true, nil)
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-started
	go func() { time.Sleep(100 * time.Millisecond); close(release) }()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.Stop(ctx); err != nil || !finished.Load() {
		t.Fatalf("graceful stop: err=%v finished=%v", err, finished.Load())
	}

	// Forced: the deadline expires, in-flight work is cancelled, Stop still returns.
	e2 := &fakeEngine{executeFn: func(ctx context.Context) (engine.Result, error) {
		started <- struct{}{}
		<-ctx.Done()
		return engine.Result{}, ctx.Err()
	}}
	i2 := &fakeInspector{fakeEng: e2, plans: func(int) domainrepo.WorkPlan { return domainrepo.WorkPlan{Execute: true} }}
	s2 := newSup(t, e2, i2, src, true, nil)
	if err := s2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	<-started
	short, cancelShort := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancelShort()
	if err := s2.Stop(short); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("forced stop must report the deadline, got %v", err)
	}
}

func TestSourceFailureIsReportedAndRetried(t *testing.T) {
	var reported atomic.Int32
	e := &fakeEngine{}
	i := &fakeInspector{fakeEng: e, plans: func(int) domainrepo.WorkPlan { return domainrepo.WorkPlan{} }}
	src := &source{err: errors.New("db down")}
	s := newSup(t, e, i, src, true, func(c *worker.Config) { c.OnError = func(run.WorkRef, error) { reported.Add(1) } })
	if err := s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	eventually(t, "two failed sweeps", func() bool { return reported.Load() >= 2 })
	stop(t, s)
}
