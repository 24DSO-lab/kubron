// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package worker is the background runtime of the Durable Run Engine. It discovers Runs that
// need attention and drives them exclusively through the shared Engine; it never executes an
// Action itself, never owns a lease (the Engine and repositories do), and never depends on an
// HTTP request, a browser session or the logged-in user.
//
// Lifecycle is deterministic: Start returns only once every goroutine is running or reports an
// error with nothing left running; Stop stops new work, drains in-flight items until its
// context ends, then cancels them, and returns only after every goroutine has exited. After a
// restart the first sweep runs immediately, which is the recovery pass.
package worker

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/run/engine"
	"github.com/24DSO-lab/kubron/internal/run/engine/domainrepo"
)

// Executor is the shared Engine. It is the only way a Step is executed or recovered.
type Executor interface {
	ExecuteNext(ctx context.Context, req engine.Request) (engine.Result, error)
	ReconcileStep(ctx context.Context, owner plan.OwnerScope, runID, stepID, workerID string, lease time.Duration) (engine.Step, error)
}

// Inspector decides what a Run needs and advances its aggregate (domainrepo.Repository).
type Inspector interface {
	Inspect(ctx context.Context, owner plan.OwnerScope, runID string, allowed func(plan.ActionRef) bool) (domainrepo.WorkPlan, error)
	AdvanceRun(ctx context.Context, owner plan.OwnerScope, runID string) (engine.Run, error)
}

type Config struct {
	Executor  Executor
	Inspector Inspector
	Source    run.WorkSource
	// Allowed reports whether an Action may be executed. Nil allows nothing: the worker idles.
	Allowed func(plan.ActionRef) bool

	WorkerID      string        // unique per process; see NewWorkerID
	Concurrency   int           // 0 selects 2; at most 16
	PollInterval  time.Duration // 0 selects 2s; at least 20ms
	LeaseDuration time.Duration // execution lease, 0 selects 30s
	RecoveryLease time.Duration // reconciliation lease, 0 selects 30s
	PageSize      int           // 0 selects 100
	MaxBackoff    time.Duration // 0 selects 5m
	Clock         func() time.Time
	// OnError receives non-benign failures for logging/metrics. It must not block.
	OnError func(ref run.WorkRef, err error)
}

// NewWorkerID returns a process-unique, valid opaque worker identifier.
func NewWorkerID(prefix string) (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	if prefix == "" {
		prefix = "worker"
	}
	return prefix + "-" + hex.EncodeToString(b), nil
}

type state int

const (
	stateNew state = iota
	stateRunning
	stateStopped
)

type Supervisor struct {
	cfg Config

	mu       sync.Mutex
	st       state
	scanCtx  context.Context
	scanStop context.CancelFunc
	runStop  context.CancelFunc
	runCtx   context.Context
	work     chan run.WorkRef
	wg       sync.WaitGroup
	scanDone chan struct{}

	inflight map[string]struct{}
	backoff  map[string]backoffState
}

type backoffState struct {
	next     time.Time
	failures int
}

func New(cfg Config) (*Supervisor, error) {
	if cfg.Executor == nil || cfg.Inspector == nil || cfg.Source == nil {
		return nil, errors.New("run worker: executor, inspector and work source are required")
	}
	if cfg.WorkerID == "" {
		return nil, errors.New("run worker: worker id is required")
	}
	if cfg.Concurrency == 0 {
		cfg.Concurrency = 2
	}
	if cfg.Concurrency < 1 || cfg.Concurrency > 16 {
		return nil, errors.New("run worker: concurrency out of range")
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 2 * time.Second
	}
	if cfg.PollInterval < 20*time.Millisecond {
		return nil, errors.New("run worker: poll interval too small")
	}
	if cfg.LeaseDuration == 0 {
		cfg.LeaseDuration = 30 * time.Second
	}
	if cfg.RecoveryLease == 0 {
		cfg.RecoveryLease = 30 * time.Second
	}
	if cfg.PageSize == 0 {
		cfg.PageSize = 100
	}
	if cfg.PageSize < 1 || cfg.PageSize > 500 {
		return nil, errors.New("run worker: page size out of range")
	}
	if cfg.MaxBackoff == 0 {
		cfg.MaxBackoff = 5 * time.Minute
	}
	if cfg.Clock == nil {
		cfg.Clock = time.Now
	}
	return &Supervisor{cfg: cfg, inflight: map[string]struct{}{}, backoff: map[string]backoffState{}}, nil
}

// Start launches the scanner and workers. The workers' lifetime is independent of ctx: ctx is
// only checked so that a caller that is already cancelled starts nothing. A Supervisor can be
// started once.
func (s *Supervisor) Start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch s.st {
	case stateRunning:
		return errors.New("run worker: already started")
	case stateStopped:
		return errors.New("run worker: stopped supervisors cannot be restarted")
	}
	s.scanCtx, s.scanStop = context.WithCancel(context.Background())
	s.runCtx, s.runStop = context.WithCancel(context.Background())
	s.work = make(chan run.WorkRef, s.cfg.Concurrency*2)
	s.scanDone = make(chan struct{})
	for i := 0; i < s.cfg.Concurrency; i++ {
		s.wg.Add(1)
		go s.workerLoop()
	}
	go s.scanLoop()
	s.st = stateRunning
	return nil
}

// Stop stops discovering work, lets in-flight items finish until ctx ends, then cancels them.
// It returns after every goroutine has exited (ctx.Err() if it had to cancel in-flight work).
// Stop is idempotent and is a no-op for a Supervisor that was never started.
func (s *Supervisor) Stop(ctx context.Context) error {
	s.mu.Lock()
	switch s.st {
	case stateNew:
		s.st = stateStopped
		s.mu.Unlock()
		return nil
	case stateStopped:
		s.mu.Unlock()
		return nil
	}
	s.st = stateStopped
	s.scanStop()
	s.mu.Unlock()

	<-s.scanDone // the scanner owns the work channel and closes it when it exits
	drained := make(chan struct{})
	go func() { s.wg.Wait(); close(drained) }()
	select {
	case <-drained:
		s.runStop()
		return nil
	case <-ctx.Done():
		s.runStop() // interrupt in-flight Engine calls; recovery completes them next start
		<-drained
		return ctx.Err()
	}
}

func key(r run.WorkRef) string {
	return string(r.Owner.Kind) + "\x00" + r.Owner.OrganizationID + "\x00" + r.Owner.TeamID + "\x00" + string(r.RunID)
}

func (s *Supervisor) scanLoop() {
	defer close(s.scanDone)
	defer close(s.work)
	timer := time.NewTimer(0) // the first sweep is immediate: this is the restart recovery pass
	defer timer.Stop()
	for {
		select {
		case <-s.scanCtx.Done():
			return
		case <-timer.C:
		}
		s.sweep()
		timer.Reset(s.cfg.PollInterval)
	}
}

func (s *Supervisor) sweep() {
	var cursor run.WorkCursor
	for {
		if s.scanCtx.Err() != nil {
			return
		}
		refs, next, err := s.cfg.Source.ListWork(s.scanCtx, cursor, s.cfg.PageSize)
		if err != nil {
			if s.scanCtx.Err() == nil {
				s.report(run.WorkRef{}, fmt.Errorf("list work: %w", err))
			}
			return
		}
		for _, ref := range refs {
			if !s.eligible(ref) {
				continue
			}
			select {
			case s.work <- ref:
			case <-s.scanCtx.Done():
				s.release(ref)
				return
			default:
				s.release(ref) // queue full: the next sweep offers it again
			}
		}
		if len(refs) < s.cfg.PageSize {
			return
		}
		cursor = next
	}
}

// eligible marks ref in flight unless it is already being processed or is backing off.
func (s *Supervisor) eligible(ref run.WorkRef) bool {
	k := key(ref)
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, busy := s.inflight[k]; busy {
		return false
	}
	if b, ok := s.backoff[k]; ok && s.cfg.Clock().Before(b.next) {
		return false
	}
	s.inflight[k] = struct{}{}
	return true
}

func (s *Supervisor) release(ref run.WorkRef) {
	s.mu.Lock()
	delete(s.inflight, key(ref))
	s.mu.Unlock()
}

func (s *Supervisor) workerLoop() {
	defer s.wg.Done()
	for ref := range s.work {
		if s.scanCtx.Err() == nil { // after Stop begins, queued items are dropped, not started
			s.process(ref)
		}
		s.release(ref)
	}
}

const maxStepsPerVisit = 64

func (s *Supervisor) process(ref run.WorkRef) {
	ctx := s.runCtx
	for i := 0; i < maxStepsPerVisit && ctx.Err() == nil; i++ {
		progressed, err := s.visit(ctx, ref)
		if err != nil {
			s.fail(ref, err)
			return
		}
		if !progressed {
			s.succeed(ref)
			return
		}
	}
	s.succeed(ref)
}

// visit performs one round for a Run: recovery, then execution, then aggregate advance.
func (s *Supervisor) visit(ctx context.Context, ref run.WorkRef) (bool, error) {
	owner, runID := ref.Owner, string(ref.RunID)
	work, err := s.cfg.Inspector.Inspect(ctx, owner, runID, s.cfg.Allowed)
	if err != nil {
		return false, fmt.Errorf("inspect: %w", err)
	}
	progressed := false
	for _, stepID := range work.Recover {
		if _, err := s.cfg.Executor.ReconcileStep(ctx, owner, runID, stepID, s.cfg.WorkerID, s.cfg.RecoveryLease); err != nil {
			if benign(err) {
				continue
			}
			return progressed, fmt.Errorf("reconcile: %w", err)
		}
		progressed = true
	}
	if work.Execute {
		res, err := s.cfg.Executor.ExecuteNext(ctx, engine.Request{Owner: owner, RunID: runID, WorkerID: s.cfg.WorkerID, LeaseDuration: s.cfg.LeaseDuration})
		switch {
		case err == nil:
			progressed = progressed || res.Dispatched || res.Step.ID != ""
		case benign(err):
		default:
			// The Engine already recorded the durable outcome (blocked/unknown); the aggregate
			// still has to follow it, and the error is reported once for backoff and logging.
			if _, aerr := s.cfg.Inspector.AdvanceRun(ctx, owner, runID); aerr != nil && !benign(aerr) {
				return progressed, fmt.Errorf("execute: %w; advance: %v", err, aerr)
			}
			return progressed, fmt.Errorf("execute: %w", err)
		}
	}
	before := progressed
	if _, err := s.cfg.Inspector.AdvanceRun(ctx, owner, runID); err != nil {
		if benign(err) {
			return before, nil
		}
		return before, fmt.Errorf("advance: %w", err)
	}
	return progressed, nil
}

// benign errors mean "someone else got there first": no backoff, no report.
func benign(err error) bool {
	return errors.Is(err, engine.ErrConflict) || errors.Is(err, engine.ErrFenced) || errors.Is(err, engine.ErrNotFound)
}

func (s *Supervisor) succeed(ref run.WorkRef) {
	s.mu.Lock()
	delete(s.backoff, key(ref))
	s.mu.Unlock()
}

func (s *Supervisor) fail(ref run.WorkRef, err error) {
	if s.runCtx.Err() != nil {
		return // shutting down: not a failure of the Run
	}
	k := key(ref)
	s.mu.Lock()
	b := s.backoff[k]
	b.failures++
	delay := s.cfg.PollInterval
	for i := 1; i < b.failures && delay < s.cfg.MaxBackoff; i++ {
		delay *= 2
	}
	if delay > s.cfg.MaxBackoff {
		delay = s.cfg.MaxBackoff
	}
	b.next = s.cfg.Clock().Add(delay)
	s.backoff[k] = b
	s.mu.Unlock()
	s.report(ref, err)
}

func (s *Supervisor) report(ref run.WorkRef, err error) {
	if s.cfg.OnError != nil {
		s.cfg.OnError(ref, err)
	}
}
