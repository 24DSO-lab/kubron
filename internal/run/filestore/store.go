// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filestore implements the single-process durable Run/Step repository.
// Every mutation is serialized by the shared revision coordinator and committed
// through the existing filejournal; this package introduces no transaction layer.
package filestore

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/parentfence"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	run "github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/filejournal"
	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
)

const (
	formatVersion        = 1
	stateFile            = "runs.json"
	maxStateSize         = 32 << 20
	defaultRecoveryLease = 30 * time.Second
)

type Options struct {
	Clock                 func() time.Time
	RecoveryLeaseDuration time.Duration
}

type Store struct {
	root          string
	coord         *revisioncoord.Coordinator
	journal       *filejournal.Journal
	now           func() time.Time
	recoveryLease time.Duration
	processLock   *fileprocesslock.Lock
	ownsLock      bool
	closeMu       sync.Mutex
	closed        bool
	mu            sync.Mutex
	poisoned      bool
	rollouts      autonomy.RolloutStore
}

type stateDoc struct {
	Version         int                         `json:"version"`
	Runs            []run.RunSnapshot           `json:"runs"`
	Steps           []run.StepSnapshot          `json:"steps"`
	Attempts        []run.AttemptSnapshot       `json:"attempts"`
	Creates         []createRecord              `json:"creates"`
	Commands        []commandRecord             `json:"commands"`
	RolloutOutcomes []rolloutOutcome            `json:"rollout_outcomes"`
	RolloutStops    []autonomy.RolloutStopState `json:"rollout_stops"`
}
type createRecord struct {
	Owner  run.OwnerScope     `json:"owner"`
	Key    run.IdempotencyKey `json:"key"`
	Digest run.Digest         `json:"digest"`
	Run    run.RunSnapshot    `json:"run"`
	Steps  []run.StepSnapshot `json:"steps"`
}
type commandRecord struct {
	Owner    run.OwnerScope          `json:"owner"`
	Kind     string                  `json:"kind"`
	ID       run.CommandID           `json:"id"`
	Digest   run.Digest              `json:"digest"`
	Run      *run.RunSnapshot        `json:"run,omitempty"`
	Step     *run.StepSnapshot       `json:"step,omitempty"`
	Lease    *run.LeaseSnapshot      `json:"lease,omitempty"`
	Dispatch *dispatchBoundaryRecord `json:"dispatch,omitempty"`
}

type rolloutOutcome struct {
	Scope       autonomy.RolloutScope           `json:"scope"`
	Revision    uint64                          `json:"revision"`
	RunID       string                          `json:"run_id"`
	StepID      string                          `json:"step_id"`
	StepVersion uint64                          `json:"step_version"`
	PlanDigest  string                          `json:"plan_digest"`
	Outcome     autonomy.RolloutTerminalOutcome `json:"outcome"`
	RecordedAt  time.Time                       `json:"recorded_at"`
}

var _ run.RunRepository = (*Store)(nil)
var _ run.StepRepository = (*Store)(nil)
var _ run.RecoveryRepository = (*Store)(nil)

// Open recovers the shared filejournal before exposing the repository. The caller
// must inject the same Coordinator used by the other File repositories for this root.
func Open(root string, coordinator *revisioncoord.Coordinator, options Options) (*Store, error) {
	if root == "" {
		return nil, run.ErrUnavailable
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, run.ErrUnavailable
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, run.ErrUnavailable
	}
	processLock, err := fileprocesslock.Open(abs)
	if err != nil {
		return nil, run.ErrUnavailable
	}
	return openWithLock(abs, coordinator, options, processLock, true)
}

// OpenWithLock opens Run persistence under the App-owned data-root lock. The caller
// retains lock ownership until all repositories and workers have stopped.
func OpenWithLock(root string, coordinator *revisioncoord.Coordinator, options Options, processLock *fileprocesslock.Lock) (*Store, error) {
	if root == "" || processLock == nil {
		return nil, run.ErrUnavailable
	}
	abs, err := filepath.Abs(root)
	if err != nil || !processLock.Owns(abs) {
		return nil, run.ErrUnavailable
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, run.ErrUnavailable
	}
	return openWithLock(abs, coordinator, options, processLock, false)
}

func openWithLock(abs string, coordinator *revisioncoord.Coordinator, options Options, processLock *fileprocesslock.Lock, ownsLock bool) (*Store, error) {
	if coordinator == nil {
		if ownsLock {
			_ = processLock.Close()
		}
		return nil, run.ErrUnavailable
	}
	opened := false
	defer func() {
		if !opened && ownsLock {
			_ = processLock.Close()
		}
	}()
	now := options.Clock
	if now == nil {
		now = time.Now
	}
	recoveryLease := options.RecoveryLeaseDuration
	if recoveryLease <= 0 {
		recoveryLease = defaultRecoveryLease
	}
	s := &Store{root: abs, coord: coordinator, now: now, recoveryLease: recoveryLease, processLock: processLock, ownsLock: ownsLock}
	err := coordinator.WithExclusive(context.Background(), func(ctx context.Context) error {
		j, e := filejournal.Open(abs)
		if e != nil {
			return run.ErrUnavailable
		}
		s.journal = j
		path := s.path(stateFile)
		info, e := os.Lstat(path)
		if errors.Is(e, os.ErrNotExist) {
			doc := stateDoc{Version: formatVersion, Runs: []run.RunSnapshot{}, Steps: []run.StepSnapshot{}, Attempts: []run.AttemptSnapshot{}, Creates: []createRecord{}, Commands: []commandRecord{}, RolloutOutcomes: []rolloutOutcome{}, RolloutStops: []autonomy.RolloutStopState{}}
			return s.writeInitial(doc)
		}
		if e != nil || !info.Mode().IsRegular() {
			return run.ErrUnavailable
		}
		doc, e := s.read()
		if e != nil || validateDoc(doc) != nil {
			return run.ErrUnavailable
		}
		return nil
	})
	if err != nil {
		return nil, run.ErrUnavailable
	}
	opened = true
	return s, nil
}

// Close releases the OS-backed data-root ownership after the runtime has stopped
// all repository users. It is safe to call more than once.
// SetRolloutStore connects the File Run ledger to the shared-fence rollout history.
func (s *Store) SetRolloutStore(rollouts autonomy.RolloutStore) error {
	if s == nil || rollouts == nil {
		return run.ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return run.ErrUnavailable
	}
	s.rollouts = rollouts
	return nil
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closeMu.Lock()
	defer s.closeMu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if s.processLock == nil || !s.ownsLock {
		return nil
	}
	lock := s.processLock
	s.processLock = nil
	return lock.Close()
}

func (s *Store) path(name string) string { return filepath.Join(s.root, name) }

func (s *Store) read() (stateDoc, error) {
	var doc stateDoc
	if s == nil || s.poisoned {
		return stateDoc{}, run.ErrUnavailable
	}
	raw, err := (atomicfile.OS{}).ReadFile(s.path(stateFile), maxStateSize)
	if err != nil || !atomicfile.DecodeStrict(raw, &doc) {
		return stateDoc{}, run.ErrUnavailable
	}
	// Older File Run ledgers predate the optional rollout stop-state collections.
	if doc.RolloutOutcomes == nil {
		doc.RolloutOutcomes = []rolloutOutcome{}
	}
	if doc.RolloutStops == nil {
		doc.RolloutStops = []autonomy.RolloutStopState{}
	}
	return doc, nil
}

// writeInitial creates the empty repository document during exclusive startup recovery.
// It is not a security-facts mutation and must not advance the shared Plan revision fence.
func (s *Store) writeInitial(doc stateDoc) error {
	if s == nil || s.journal == nil || s.coord == nil || validateDoc(doc) != nil {
		return run.ErrUnavailable
	}
	raw, err := json.Marshal(doc)
	if err != nil || len(raw) > maxStateSize {
		return run.ErrUnavailable
	}
	if err := s.journal.Apply([]filejournal.Change{{Path: stateFile, Data: raw, Mode: 0o600}}); err != nil {
		s.poisoned = true
		return run.ErrUnavailable
	}
	return nil
}

func (s *Store) write(ctx context.Context, doc stateDoc) error {
	if s == nil || s.journal == nil || s.coord == nil || s.coord.RequireHeld(ctx) != nil {
		return run.ErrUnavailable
	}
	if err := validateDoc(doc); err != nil {
		return run.ErrUnavailable
	}
	raw, err := json.Marshal(doc)
	if err != nil || len(raw) > maxStateSize {
		return run.ErrUnavailable
	}
	if _, err := s.coord.Advance(ctx); err != nil {
		s.poisoned = true
		return run.ErrUnavailable
	}
	if err := s.journal.Apply([]filejournal.Change{{Path: stateFile, Data: raw, Mode: 0o600}}); err != nil {
		s.poisoned = true
		return run.ErrUnavailable
	}
	return nil
}

// transact runs a read-modify-write operation under the shared per-store fence.
// A replay/read-only result does not advance the revision or touch the journal.
func transact[T any](s *Store, ctx context.Context, fn func(*stateDoc) (T, bool, error)) (T, error) {
	return transactWithContext(s, ctx, func(_ context.Context, doc *stateDoc) (T, bool, error) {
		return fn(doc)
	})
}

func transactWithContext[T any](s *Store, ctx context.Context, fn func(context.Context, *stateDoc) (T, bool, error)) (T, error) {
	var zero T
	if s == nil || s.coord == nil || ctx == nil {
		return zero, run.ErrUnavailable
	}
	var result T
	err := s.coord.WithExclusive(ctx, func(lockCtx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.closeMu.Lock()
		closed := s.closed
		s.closeMu.Unlock()
		if closed {
			return run.ErrUnavailable
		}
		if _, err := s.coord.Current(lockCtx); err != nil {
			s.poisoned = true
			return run.ErrUnavailable
		}
		doc, err := s.read()
		if err != nil || validateDoc(doc) != nil {
			return run.ErrUnavailable
		}
		value, changed, err := fn(lockCtx, &doc)
		if err != nil {
			return err
		}
		if changed {
			if err := s.write(lockCtx, doc); err != nil {
				return err
			}
		}
		result = value
		return nil
	})
	if err != nil {
		return zero, err
	}
	return result, nil
}

func ownerKey(o run.OwnerScope) string {
	return string(o.Kind) + "\x00" + o.OrganizationID + "\x00" + o.TeamID
}
func idemKey(o run.OwnerScope, key run.IdempotencyKey) string {
	return ownerKey(o) + "\x00" + string(key)
}
func cmdKey(o run.OwnerScope, kind string, id run.CommandID) string {
	return ownerKey(o) + "\x00" + kind + "\x00" + string(id)
}

func validateDoc(d stateDoc) error {
	if d.Version != formatVersion {
		return run.ErrUnavailable
	}
	runs := make(map[run.RunID]run.Run, len(d.Runs))
	steps := make(map[run.StepID]run.Step, len(d.Steps))
	for _, snap := range d.Runs {
		r, err := run.RestoreRun(snap)
		if err != nil {
			return run.ErrUnavailable
		}
		if _, ok := runs[r.ID()]; ok {
			return run.ErrUnavailable
		}
		runs[r.ID()] = r
	}
	for _, snap := range d.Steps {
		st, err := run.RestoreStep(snap)
		if err != nil {
			return run.ErrUnavailable
		}
		if _, ok := steps[st.ID()]; ok {
			return run.ErrUnavailable
		}
		r, ok := runs[st.RunID()]
		if !ok || !r.Owner().Equal(st.Owner()) {
			return run.ErrUnavailable
		}
		steps[st.ID()] = st
	}
	manifestIDs := make(map[run.StepID]bool, len(steps))
	for _, r := range runs {
		ids := r.StepIDs()
		for i, id := range ids {
			st, ok := steps[id]
			if !ok || !st.Owner().Equal(r.Owner()) || st.RunID() != r.ID() || st.Ordinal() != uint32(i) || manifestIDs[id] {
				return run.ErrUnavailable
			}
			manifestIDs[id] = true
		}
	}
	if len(manifestIDs) != len(steps) {
		return run.ErrUnavailable
	}
	attempts := make(map[run.AttemptID]bool, len(d.Attempts))
	attemptNumbers := make(map[string]bool, len(d.Attempts))
	for _, snap := range d.Attempts {
		a, err := run.RestoreAttempt(snap)
		if err != nil || attempts[a.ID()] {
			return run.ErrUnavailable
		}
		st, ok := steps[a.StepID()]
		if !ok || a.Number() > st.Attempt() {
			return run.ErrUnavailable
		}
		numberKey := string(a.StepID()) + "\x00" + strconv.FormatUint(uint64(a.Number()), 10)
		if attemptNumbers[numberKey] {
			return run.ErrUnavailable
		}
		attemptNumbers[numberKey] = true
		attempts[a.ID()] = true
	}
	for _, st := range steps {
		if st.LastAttemptID() != "" && !attempts[st.LastAttemptID()] {
			return run.ErrUnavailable
		}
	}
	createKeys := make(map[string]bool, len(d.Creates))
	for _, rec := range d.Creates {
		key := idemKey(rec.Owner, rec.Key)
		if rec.Owner.Validate() != nil || len(rec.Key) == 0 || len(rec.Key) > 128 || !validDigest(rec.Digest) || createKeys[key] {
			return run.ErrUnavailable
		}
		r, err := run.RestoreRun(rec.Run)
		current, exists := runs[r.ID()]
		if err != nil || !exists || !sameRunIdentity(current, r) || !current.Owner().Equal(rec.Owner) || !r.Owner().Equal(rec.Owner) || r.IdempotencyKey() != rec.Key || r.RequestDigest() != rec.Digest {
			return run.ErrUnavailable
		}
		if len(rec.Steps) != len(rec.Run.StepIDs) {
			return run.ErrUnavailable
		}
		for i, ss := range rec.Steps {
			initial, e := run.RestoreStep(ss)
			currentStep, ok := steps[ss.ID]
			if e != nil || !ok || initial.ID() != rec.Run.StepIDs[i] || !sameStepIdentity(currentStep, initial) {
				return run.ErrUnavailable
			}
		}
		createKeys[key] = true
	}
	if len(createKeys) != len(runs) {
		return run.ErrUnavailable
	}
	commandKeys := make(map[string]bool, len(d.Commands))
	for _, rec := range d.Commands {
		key := cmdKey(rec.Owner, rec.Kind, rec.ID)
		if rec.Owner.Validate() != nil || !validID(string(rec.ID)) || !validID(rec.Kind) || !validDigest(rec.Digest) || commandKeys[key] {
			return run.ErrUnavailable
		}
		switch {
		case rec.Run != nil && rec.Step == nil && rec.Lease == nil && rec.Dispatch == nil:
			r, err := run.RestoreRun(*rec.Run)
			if err != nil || !r.Owner().Equal(rec.Owner) {
				return run.ErrUnavailable
			}
		case rec.Step != nil && rec.Run == nil && rec.Lease == nil && rec.Dispatch == nil:
			st, err := run.RestoreStep(*rec.Step)
			if err != nil || !st.Owner().Equal(rec.Owner) {
				return run.ErrUnavailable
			}
		case rec.Lease != nil && rec.Run == nil && rec.Step == nil && rec.Dispatch == nil:
			if _, err := run.NewLease(rec.Lease.Owner, rec.Lease.ExpiresAt, rec.Lease.FencingToken, rec.Lease.Revision, rec.Lease.Purpose); err != nil {
				return run.ErrUnavailable
			}
		case rec.Dispatch != nil && rec.Run == nil && rec.Step == nil && rec.Lease == nil:
			e := rec.Dispatch.Evidence
			st, err := run.RestoreStep(rec.Dispatch.Step)
			if err != nil || e.CommandID != rec.ID || e.AttemptID == "" || e.RunID == "" ||
				e.StepID == "" || e.PlanID == "" || !validDigest(e.PlanDigest) ||
				!validID(e.ActionID) || e.ActionVersion == 0 || e.IntentAuditEventID == "" ||
				e.BoundaryAt.IsZero() || e.OrganizationFence == 0 || e.ControlsProof.RolloutRevision == 0 ||
				len(e.ControlsProof.Switches) == 0 || e.WorkerID == "" ||
				e.FencingToken == 0 || e.StepVersion == 0 || !st.Owner().Equal(rec.Owner) ||
				st.ID() != e.StepID || st.RunID() != e.RunID || st.LastAttemptID() != e.AttemptID ||
				st.State() != run.StepExecuting || !st.DispatchCommitted() || st.Version() != e.StepVersion ||
				st.ActionID() != e.ActionID || st.ActionVersion() != e.ActionVersion ||
				st.IntentAuditEventID() != e.IntentAuditEventID {
				return run.ErrUnavailable
			}
		default:
			return run.ErrUnavailable
		}
		commandKeys[key] = true
	}
	if d.RolloutOutcomes == nil || d.RolloutStops == nil {
		return run.ErrUnavailable
	}
	rolloutOutcomeKeys := make(map[string]bool, len(d.RolloutOutcomes))
	rolloutLatest := make(map[string]rolloutOutcome, len(d.RolloutOutcomes))
	for _, outcome := range d.RolloutOutcomes {
		if outcome.Scope.Validate() != nil || outcome.Revision == 0 || !validID(outcome.RunID) ||
			!validID(outcome.StepID) || outcome.StepVersion == 0 || !validDigest(run.Digest(outcome.PlanDigest)) ||
			outcome.RecordedAt.IsZero() ||
			(outcome.Outcome != autonomy.RolloutStepFailed && outcome.Outcome != autonomy.RolloutStepUnknown &&
				outcome.Outcome != autonomy.RolloutStepResolved) {
			return run.ErrUnavailable
		}
		key := outcome.Scope.Key() + "\x00" + strconv.FormatUint(outcome.Revision, 10) + "\x00" + outcome.StepID
		versionKey := key + "\x00" + strconv.FormatUint(outcome.StepVersion, 10)
		if rolloutOutcomeKeys[versionKey] {
			return run.ErrUnavailable
		}
		rolloutOutcomeKeys[versionKey] = true
		if previous, ok := rolloutLatest[key]; ok {
			if previous.RunID != outcome.RunID || previous.PlanDigest != outcome.PlanDigest ||
				previous.StepVersion >= outcome.StepVersion {
				return run.ErrUnavailable
			}
		}
		rolloutLatest[key] = outcome
		st, ok := steps[run.StepID(outcome.StepID)]
		if !ok {
			return run.ErrUnavailable
		}
		binding, hasBinding := st.RolloutBinding()
		parent, parentExists := runs[st.RunID()]
		if !hasBinding || !parentExists || binding.Scope != outcome.Scope || binding.Revision != outcome.Revision ||
			binding.PlanDigest != outcome.PlanDigest || parent.PlanDigest() != run.Digest(outcome.PlanDigest) ||
			string(st.RunID()) != outcome.RunID || !st.Owner().Equal(parent.Owner()) {
			return run.ErrUnavailable
		}
	}
	rolloutStopKeys := make(map[string]bool, len(d.RolloutStops))
	for _, stop := range d.RolloutStops {
		if stop.Scope.Validate() != nil || stop.RolloutRevision == 0 || !stop.Stopped ||
			!autonomy.ValidReasonCode(stop.ReasonCode) || stop.At.IsZero() ||
			(stop.FailedSteps == 0 && stop.UnknownOutcomes == 0) {
			return run.ErrUnavailable
		}
		key := stop.Scope.Key() + "\x00" + strconv.FormatUint(stop.RolloutRevision, 10)
		if rolloutStopKeys[key] {
			return run.ErrUnavailable
		}
		rolloutStopKeys[key] = true
		prefix := key + "\x00"
		hasOutcome := false
		for outcomeKey := range rolloutLatest {
			if strings.HasPrefix(outcomeKey, prefix) {
				hasOutcome = true
				break
			}
		}
		if !hasOutcome {
			return run.ErrUnavailable
		}
	}
	return nil
}

func sameRunIdentity(current, initial run.Run) bool {
	if current.ID() != initial.ID() || !current.Owner().Equal(initial.Owner()) || current.PlanID() != initial.PlanID() ||
		current.PlanDigest() != initial.PlanDigest() || current.PlanSchemaVersion() != initial.PlanSchemaVersion() ||
		current.Initiator() != initial.Initiator() || current.Trigger() != initial.Trigger() || current.RequestedBy() != initial.RequestedBy() ||
		current.CorrelationRef() != initial.CorrelationRef() || current.IdempotencyKey() != initial.IdempotencyKey() ||
		current.RequestDigest() != initial.RequestDigest() || current.RequestCanonicalizationVersion() != initial.RequestCanonicalizationVersion() ||
		current.RequestDigestAlgorithm() != initial.RequestDigestAlgorithm() || !current.CreatedAt().Equal(initial.CreatedAt()) ||
		!current.ExpiresAt().Equal(initial.ExpiresAt()) || current.ManifestDigest() != initial.ManifestDigest() {
		return false
	}
	a, b := current.StepIDs(), initial.StepIDs()
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func sameStepIdentity(current, initial run.Step) bool {
	return current.ID() == initial.ID() && current.Owner().Equal(initial.Owner()) && current.RunID() == initial.RunID() &&
		current.Ordinal() == initial.Ordinal() && current.ActionID() == initial.ActionID() && current.ActionVersion() == initial.ActionVersion() &&
		current.InputDigest() == initial.InputDigest() && current.InputRef() == initial.InputRef() &&
		current.TargetBindingRef() == initial.TargetBindingRef() && current.TargetBindingDigest() == initial.TargetBindingDigest() &&
		current.IdentityBindingRef() == initial.IdentityBindingRef() && current.IdentityBindingDigest() == initial.IdentityBindingDigest() &&
		current.CreatedAt().Equal(initial.CreatedAt())
}

func validID(s string) bool {
	if s == "" || len(s) > 128 {
		return false
	}
	for i, r := range s {
		if r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' {
			continue
		}
		if i > 0 && strings.ContainsRune("._:@+=/-", r) {
			continue
		}
		return false
	}
	return true
}
func validDigest(d run.Digest) bool {
	if len(d) != 71 || !strings.HasPrefix(string(d), "sha256:") {
		return false
	}
	_, err := hex.DecodeString(string(d)[7:])
	return err == nil
}
func validIdempotencyKey(key run.IdempotencyKey) bool {
	s := string(key)
	return len(s) >= 1 && len(s) <= 128 && utf8.ValidString(s) && strings.TrimSpace(s) != ""
}

func findRun(d *stateDoc, owner run.OwnerScope, id run.RunID) (int, run.Run, error) {
	for i, snap := range d.Runs {
		r, err := run.RestoreRun(snap)
		if err != nil {
			return -1, run.Run{}, run.ErrUnavailable
		}
		if r.ID() == id {
			if !r.Owner().Equal(owner) {
				return -1, run.Run{}, run.ErrNotFound
			}
			return i, r, nil
		}
	}
	return -1, run.Run{}, run.ErrNotFound
}
func findStep(d *stateDoc, owner run.OwnerScope, id run.StepID) (int, run.Step, error) {
	for i, snap := range d.Steps {
		st, err := run.RestoreStep(snap)
		if err != nil {
			return -1, run.Step{}, run.ErrUnavailable
		}
		if st.ID() == id {
			if !st.Owner().Equal(owner) {
				return -1, run.Step{}, run.ErrNotFound
			}
			return i, st, nil
		}
	}
	return -1, run.Step{}, run.ErrNotFound
}
func storeRun(d *stateDoc, i int, r run.Run)    { d.Runs[i] = r.Snapshot() }
func storeStep(d *stateDoc, i int, st run.Step) { d.Steps[i] = st.Snapshot() }
func findCommand(d *stateDoc, owner run.OwnerScope, kind string, id run.CommandID) *commandRecord {
	for i := range d.Commands {
		if d.Commands[i].Owner.Equal(owner) && d.Commands[i].Kind == kind && d.Commands[i].ID == id {
			return &d.Commands[i]
		}
	}
	return nil
}
func replayCheck(rec *commandRecord, digest run.Digest) error {
	if rec == nil {
		return run.ErrNotFound
	}
	if rec.Digest != digest {
		return run.ErrIdempotencyConflict
	}
	return nil
}
func saveCommand(d *stateDoc, rec commandRecord) { d.Commands = append(d.Commands, rec) }

func (s *Store) ResolveCreateRunIdempotency(ctx context.Context, owner run.OwnerScope, key run.IdempotencyKey, digest run.Digest) (run.CreateRunReceipt, error) {
	if owner.Validate() != nil || !validIdempotencyKey(key) || !validDigest(digest) {
		return run.CreateRunReceipt{}, run.ErrInvalid
	}
	return transact(s, ctx, func(d *stateDoc) (run.CreateRunReceipt, bool, error) {
		for _, rec := range d.Creates {
			if idemKey(rec.Owner, rec.Key) == idemKey(owner, key) {
				if rec.Digest != digest {
					return run.CreateRunReceipt{}, false, run.ErrIdempotencyConflict
				}
				r, e := run.RestoreRun(rec.Run)
				if e != nil {
					return run.CreateRunReceipt{}, false, run.ErrUnavailable
				}
				steps := make([]run.Step, len(rec.Steps))
				for i, snap := range rec.Steps {
					steps[i], e = run.RestoreStep(snap)
					if e != nil {
						return run.CreateRunReceipt{}, false, run.ErrUnavailable
					}
				}
				receipt, e := run.NewCreateRunReceipt(r, steps, true)
				return receipt, false, e
			}
		}
		return run.CreateRunReceipt{}, false, run.ErrNotFound
	})
}

func (s *Store) CreateRun(ctx context.Context, req run.CreateRunRequest) (run.CreateRunReceipt, error) {
	if err := req.Validate(); err != nil {
		return run.CreateRunReceipt{}, err
	}
	return transact(s, ctx, func(d *stateDoc) (run.CreateRunReceipt, bool, error) {
		for _, rec := range d.Creates {
			if idemKey(rec.Owner, rec.Key) == idemKey(req.Run.Owner(), req.IdempotencyKey) {
				if rec.Digest != req.RequestDigest {
					return run.CreateRunReceipt{}, false, run.ErrIdempotencyConflict
				}
				r, e := run.RestoreRun(rec.Run)
				if e != nil {
					return run.CreateRunReceipt{}, false, run.ErrUnavailable
				}
				ss := make([]run.Step, len(rec.Steps))
				for i, x := range rec.Steps {
					ss[i], e = run.RestoreStep(x)
					if e != nil {
						return run.CreateRunReceipt{}, false, run.ErrUnavailable
					}
				}
				out, e := run.NewCreateRunReceipt(r, ss, true)
				return out, false, e
			}
		}
		for _, snap := range d.Runs {
			if snap.ID == req.Run.ID() {
				return run.CreateRunReceipt{}, false, run.ErrIdempotencyConflict
			}
		}
		if err := parentfence.CheckFileCreation(ctx, s.root, req.Run.Owner(), req.IdempotencyKey, s.now().UTC()); err != nil {
			return run.CreateRunReceipt{}, false, err
		}
		for _, st := range req.Steps {
			for _, snap := range d.Steps {
				if snap.ID == st.ID() {
					return run.CreateRunReceipt{}, false, run.ErrIdempotencyConflict
				}
			}
		}
		d.Runs = append(d.Runs, req.Run.Snapshot())
		steps := make([]run.StepSnapshot, len(req.Steps))
		for i, st := range req.Steps {
			d.Steps = append(d.Steps, st.Snapshot())
			steps[i] = st.Snapshot()
		}
		d.Creates = append(d.Creates, createRecord{Owner: req.Run.Owner(), Key: req.IdempotencyKey, Digest: req.RequestDigest, Run: req.Run.Snapshot(), Steps: steps})
		out, err := run.NewCreateRunReceipt(req.Run, req.Steps, false)
		return out, true, err
	})
}

func (s *Store) GetRun(ctx context.Context, owner run.OwnerScope, id run.RunID) (run.Run, error) {
	if owner.Validate() != nil || id == "" {
		return run.Run{}, run.ErrInvalid
	}
	return transact(s, ctx, func(d *stateDoc) (run.Run, bool, error) { _, r, err := findRun(d, owner, id); return r, false, err })
}
func (s *Store) GetStep(ctx context.Context, owner run.OwnerScope, id run.StepID) (run.Step, error) {
	if owner.Validate() != nil || id == "" {
		return run.Step{}, run.ErrInvalid
	}
	return transact(s, ctx, func(d *stateDoc) (run.Step, bool, error) { _, st, err := findStep(d, owner, id); return st, false, err })
}

// GetAttempt returns an immutable attempt only through its tenant-scoped owning Step.
func (s *Store) GetAttempt(ctx context.Context, owner run.OwnerScope, stepID run.StepID, attemptID run.AttemptID) (run.Attempt, error) {
	if owner.Validate() != nil || stepID == "" || attemptID == "" {
		return run.Attempt{}, run.ErrInvalid
	}
	return transact(s, ctx, func(d *stateDoc) (run.Attempt, bool, error) {
		if _, _, err := findStep(d, owner, stepID); err != nil {
			return run.Attempt{}, false, err
		}
		for _, snapshot := range d.Attempts {
			if snapshot.ID == attemptID && snapshot.StepID == stepID {
				attempt, err := run.RestoreAttempt(snapshot)
				return attempt, false, err
			}
		}
		return run.Attempt{}, false, run.ErrNotFound
	})
}

func (s *Store) ListRuns(ctx context.Context, owner run.OwnerScope, filter run.RunFilter, cursor run.PageCursor, limit int) ([]run.Run, run.PageCursor, error) {
	if owner.Validate() != nil || limit < 1 || limit > 100 || (!cursor.CreatedAt.IsZero() != (cursor.ID != "")) ||
		(!filter.CreatedAfter.IsZero() && !filter.CreatedBefore.IsZero() && filter.CreatedAfter.After(filter.CreatedBefore)) {
		return nil, run.PageCursor{}, run.ErrInvalid
	}
	type result struct {
		items []run.Run
		next  run.PageCursor
	}
	res, err := transact(s, ctx, func(d *stateDoc) (result, bool, error) {
		items := make([]run.Run, 0)
		for _, snap := range d.Runs {
			r, e := run.RestoreRun(snap)
			if e != nil {
				return result{}, false, run.ErrUnavailable
			}
			if !r.Owner().Equal(owner) {
				continue
			}
			if filter.PlanID != "" && r.PlanID() != filter.PlanID {
				continue
			}
			if !filter.CreatedAfter.IsZero() && !r.CreatedAt().After(filter.CreatedAfter) {
				continue
			}
			if !filter.CreatedBefore.IsZero() && r.CreatedAt().After(filter.CreatedBefore) {
				continue
			}
			if len(filter.States) > 0 {
				ok := false
				for _, state := range filter.States {
					if r.State() == state {
						ok = true
						break
					}
				}
				if !ok {
					continue
				}
			}
			if !cursor.CreatedAt.IsZero() && !(r.CreatedAt().Before(cursor.CreatedAt) || (r.CreatedAt().Equal(cursor.CreatedAt) && string(r.ID()) < cursor.ID)) {
				continue
			}
			items = append(items, r)
		}
		sort.Slice(items, func(i, j int) bool {
			if items[i].CreatedAt().Equal(items[j].CreatedAt()) {
				return items[i].ID() > items[j].ID()
			}
			return items[i].CreatedAt().After(items[j].CreatedAt())
		})
		var next run.PageCursor
		hasMore := len(items) > limit
		if hasMore {
			items = items[:limit]
		}
		if hasMore && len(items) > 0 {
			last := items[len(items)-1]
			next = run.PageCursor{CreatedAt: last.CreatedAt(), ID: string(last.ID())}
		}
		return result{items, next}, false, nil
	})
	return res.items, res.next, err
}

func (s *Store) ListSteps(ctx context.Context, owner run.OwnerScope, runID run.RunID, cursor run.PageCursor, limit int) ([]run.Step, run.PageCursor, error) {
	if owner.Validate() != nil || limit < 1 || limit > 100 || (!cursor.CreatedAt.IsZero() != (cursor.ID != "")) {
		return nil, run.PageCursor{}, run.ErrInvalid
	}
	type result struct {
		items []run.Step
		next  run.PageCursor
	}
	res, err := transact(s, ctx, func(d *stateDoc) (result, bool, error) {
		_, r, e := findRun(d, owner, runID)
		if e != nil {
			return result{}, false, e
		}
		items := make([]run.Step, 0, len(r.StepIDs()))
		after := cursor.ID == ""
		foundCursor := cursor.ID == ""
		for _, id := range r.StepIDs() {
			_, st, e := findStep(d, owner, id)
			if e != nil {
				return result{}, false, run.ErrUnavailable
			}
			if !after {
				if string(st.ID()) == cursor.ID {
					after = true
					foundCursor = true
				}
				continue
			}
			items = append(items, st)
		}
		if !foundCursor {
			return result{}, false, run.ErrInvalid
		}
		var next run.PageCursor
		hasMore := len(items) > limit
		if hasMore {
			items = items[:limit]
		}
		if hasMore && len(items) > 0 {
			last := items[len(items)-1]
			next = run.PageCursor{CreatedAt: last.CreatedAt(), ID: string(last.ID())}
		}
		return result{items, next}, false, nil
	})
	return res.items, res.next, err
}

func (s *Store) TransitionRun(ctx context.Context, c run.TransitionRunCommand) (run.TransitionRunReceipt, error) {
	if err := c.Validate(); err != nil {
		return run.TransitionRunReceipt{}, err
	}
	return transact(s, ctx, func(d *stateDoc) (run.TransitionRunReceipt, bool, error) {
		if rec := findCommand(d, c.Owner, "transition_run", c.CommandID); rec != nil {
			if e := replayCheck(rec, c.CommandDigest); e != nil {
				return run.TransitionRunReceipt{}, false, e
			}
			r, e := run.RestoreRun(*rec.Run)
			if e != nil {
				return run.TransitionRunReceipt{}, false, run.ErrUnavailable
			}
			out, e := run.NewTransitionRunReceipt(r, c.CommandID, true)
			return out, false, e
		}
		i, r, e := findRun(d, c.Owner, c.RunID)
		if e != nil {
			return run.TransitionRunReceipt{}, false, e
		}
		next, e := r.Transition(c.ExpectedVersion, c.Transition)
		if e != nil {
			return run.TransitionRunReceipt{}, false, e
		}
		storeRun(d, i, next)
		snap := next.Snapshot()
		saveCommand(d, commandRecord{Owner: c.Owner, Kind: "transition_run", ID: c.CommandID, Digest: c.CommandDigest, Run: &snap})
		out, e := run.NewTransitionRunReceipt(next, c.CommandID, false)
		return out, true, e
	})
}

func (s *Store) RequestCancel(ctx context.Context, c run.CancelRunCommand) (run.CancelRunReceipt, error) {
	if err := c.Validate(); err != nil {
		return run.CancelRunReceipt{}, err
	}
	return transact(s, ctx, func(d *stateDoc) (run.CancelRunReceipt, bool, error) {
		if rec := findCommand(d, c.Owner, "cancel_run", c.CommandID); rec != nil {
			if e := replayCheck(rec, c.CommandDigest); e != nil {
				return run.CancelRunReceipt{}, false, e
			}
			r, e := run.RestoreRun(*rec.Run)
			if e != nil {
				return run.CancelRunReceipt{}, false, run.ErrUnavailable
			}
			out, e := run.NewCancelRunReceipt(r, c.CommandID, true)
			return out, false, e
		}
		i, r, e := findRun(d, c.Owner, c.RunID)
		if e != nil {
			return run.CancelRunReceipt{}, false, e
		}
		next, e := r.RequestCancel(c.ExpectedVersion, c.ReasonCode, c.RequestedAt)
		if e != nil {
			return run.CancelRunReceipt{}, false, e
		}
		storeRun(d, i, next)
		snap := next.Snapshot()
		saveCommand(d, commandRecord{Owner: c.Owner, Kind: "cancel_run", ID: c.CommandID, Digest: c.CommandDigest, Run: &snap})
		out, e := run.NewCancelRunReceipt(next, c.CommandID, false)
		return out, true, e
	})
}

func (s *Store) ClaimStep(ctx context.Context, c run.ClaimStepCommand) (run.ClaimStepReceipt, error) {
	if err := c.Validate(); err != nil {
		return run.ClaimStepReceipt{}, err
	}
	return transact(s, ctx, func(d *stateDoc) (run.ClaimStepReceipt, bool, error) {
		if rec := findCommand(d, c.Owner, "claim_step", c.CommandID); rec != nil {
			if e := replayCheck(rec, c.CommandDigest); e != nil {
				return run.ClaimStepReceipt{}, false, e
			}
			st, e := run.RestoreStep(*rec.Step)
			if e != nil {
				return run.ClaimStepReceipt{}, false, run.ErrUnavailable
			}
			out, e := run.NewClaimStepReceipt(st, c.CommandID, true)
			return out, false, e
		}
		runIndex, r, e := findRun(d, c.Owner, c.RunID)
		if e != nil {
			return run.ClaimStepReceipt{}, false, e
		}
		if r.State() == run.RunCancelRequested {
			return run.ClaimStepReceipt{}, false, run.ErrRunNotDispatchable
		}
		i, st, e := findStep(d, c.Owner, c.StepID)
		if e != nil {
			return run.ClaimStepReceipt{}, false, e
		}
		if st.RunID() != c.RunID {
			return run.ClaimStepReceipt{}, false, run.ErrNotFound
		}
		now := s.now().UTC()
		if r.State() == run.RunQueued {
			started, transitionErr := run.NewRunTransition(run.RunRunning, "", now)
			if transitionErr != nil {
				return run.ClaimStepReceipt{}, false, transitionErr
			}
			r, transitionErr = r.Transition(r.Version(), started)
			if transitionErr != nil {
				return run.ClaimStepReceipt{}, false, transitionErr
			}
			storeRun(d, runIndex, r)
		}
		next, e := st.Claim(c.ExpectedVersion, c.WorkerID, now.Add(c.LeaseDuration), now, r.State(), c.Purpose)
		if e != nil {
			return run.ClaimStepReceipt{}, false, e
		}
		storeStep(d, i, next)
		snap := next.Snapshot()
		saveCommand(d, commandRecord{Owner: c.Owner, Kind: "claim_step", ID: c.CommandID, Digest: c.CommandDigest, Step: &snap})
		out, e := run.NewClaimStepReceipt(next, c.CommandID, false)
		return out, true, e
	})
}

func (s *Store) RenewLease(ctx context.Context, c run.RenewLeaseCommand) (run.RenewLeaseReceipt, error) {
	if err := c.Validate(); err != nil {
		return run.RenewLeaseReceipt{}, err
	}
	return transact(s, ctx, func(d *stateDoc) (run.RenewLeaseReceipt, bool, error) {
		if rec := findCommand(d, c.Owner, "renew_lease", c.CommandID); rec != nil {
			if e := replayCheck(rec, c.CommandDigest); e != nil {
				return run.RenewLeaseReceipt{}, false, e
			}
			l, e := run.NewLease(rec.Lease.Owner, rec.Lease.ExpiresAt, rec.Lease.FencingToken, rec.Lease.Revision, rec.Lease.Purpose)
			if e != nil {
				return run.RenewLeaseReceipt{}, false, run.ErrUnavailable
			}
			out, e := run.NewRenewLeaseReceipt(l, c.CommandID, true)
			return out, false, e
		}
		i, st, e := findStep(d, c.Owner, c.StepID)
		if e != nil {
			return run.RenewLeaseReceipt{}, false, e
		}
		now := s.now().UTC()
		next, e := st.RenewLease(c.WorkerID, c.FencingToken, c.ExpectedLeaseRevision, now.Add(c.LeaseDuration), now)
		if e != nil {
			return run.RenewLeaseReceipt{}, false, e
		}
		storeStep(d, i, next)
		l := next.Lease()
		ls := run.LeaseSnapshot{Owner: l.Owner(), ExpiresAt: l.ExpiresAt(), FencingToken: l.FencingToken(), Revision: l.Revision(), Purpose: l.Purpose()}
		saveCommand(d, commandRecord{Owner: c.Owner, Kind: "renew_lease", ID: c.CommandID, Digest: c.CommandDigest, Lease: &ls})
		out, e := run.NewRenewLeaseReceipt(l, c.CommandID, false)
		return out, true, e
	})
}

func (s *Store) RecordStepIntent(ctx context.Context, c run.RecordStepIntentCommand) (run.TransitionStepReceipt, error) {
	if err := c.Validate(); err != nil {
		return run.TransitionStepReceipt{}, err
	}
	return transactWithContext(s, ctx, func(locked context.Context, d *stateDoc) (run.TransitionStepReceipt, bool, error) {
		if rec := findCommand(d, c.Owner, "record_step_intent", c.CommandID); rec != nil {
			if e := replayCheck(rec, c.CommandDigest); e != nil {
				return run.TransitionStepReceipt{}, false, e
			}
			st, e := run.RestoreStep(*rec.Step)
			if e != nil {
				return run.TransitionStepReceipt{}, false, run.ErrUnavailable
			}
			out, e := run.NewTransitionStepReceipt(st, c.CommandID, true)
			return out, false, e
		}
		i, st, e := findStep(d, c.Owner, c.StepID)
		if e != nil {
			return run.TransitionStepReceipt{}, false, e
		}
		l := st.Lease()
		now := s.now().UTC()
		if l.Empty() || l.Owner() != c.WorkerID || l.FencingToken() != c.FencingToken || l.Revision() != c.LeaseRevision || !now.Before(l.ExpiresAt()) {
			return run.TransitionStepReceipt{}, false, run.ErrLeaseLost
		}
		next, e := st.RecordIntent(c.ExpectedVersion, c.Attempt, c.AuditEventID, c.RecordedAt)
		if e != nil {
			return run.TransitionStepReceipt{}, false, e
		}
		storeStep(d, i, next)
		for _, a := range d.Attempts {
			if a.ID == c.Attempt.ID() {
				return run.TransitionStepReceipt{}, false, run.ErrIdempotencyConflict
			}
		}
		d.Attempts = append(d.Attempts, c.Attempt.Snapshot())
		snap := next.Snapshot()
		saveCommand(d, commandRecord{Owner: c.Owner, Kind: "record_step_intent", ID: c.CommandID, Digest: c.CommandDigest, Step: &snap})
		out, e := run.NewTransitionStepReceipt(next, c.CommandID, false)
		return out, true, e
	})
}

func (s *Store) TransitionStep(ctx context.Context, c run.TransitionStepCommand) (run.TransitionStepReceipt, error) {
	if err := c.Validate(); err != nil {
		return run.TransitionStepReceipt{}, err
	}
	return transactWithContext(s, ctx, func(locked context.Context, d *stateDoc) (run.TransitionStepReceipt, bool, error) {
		if rec := findCommand(d, c.Owner, "transition_step", c.CommandID); rec != nil {
			if e := replayCheck(rec, c.CommandDigest); e != nil {
				return run.TransitionStepReceipt{}, false, e
			}
			st, e := run.RestoreStep(*rec.Step)
			if e != nil {
				return run.TransitionStepReceipt{}, false, run.ErrUnavailable
			}
			out, e := run.NewTransitionStepReceipt(st, c.CommandID, true)
			return out, false, e
		}
		i, st, e := findStep(d, c.Owner, c.StepID)
		if e != nil {
			return run.TransitionStepReceipt{}, false, e
		}
		if c.Transition.Target() == run.StepExecuting {
			_, parent, parentErr := findRun(d, c.Owner, st.RunID())
			if parentErr != nil {
				return run.TransitionStepReceipt{}, false, parentErr
			}
			if parent.State() != run.RunQueued && parent.State() != run.RunRunning {
				return run.TransitionStepReceipt{}, false, run.ErrRunNotDispatchable
			}
			if parentfence.IsChild(parent.IdempotencyKey()) {
				if err := parentfence.CheckFile(s.root, parent.Owner(), parent.IdempotencyKey()); err != nil {
					return run.TransitionStepReceipt{}, false, err
				}
			}
		}
		if c.WorkerID != "" {
			l := st.Lease()
			recovery, hasRecovery := transitionRecoveryLease(c.Transition)
			if l.Empty() && hasRecovery {
				var le error
				l, le = run.NewLease(recovery.Owner, recovery.ExpiresAt, recovery.FencingToken, recovery.Revision, recovery.Purpose)
				if le != nil {
					return run.TransitionStepReceipt{}, false, run.ErrInvalid
				}
			}
			if l.Empty() || l.Owner() != c.WorkerID || l.FencingToken() != c.FencingToken || l.Revision() != c.LeaseRevision || !s.now().UTC().Before(l.ExpiresAt()) {
				return run.TransitionStepReceipt{}, false, run.ErrLeaseLost
			}
		}
		next, e := st.Transition(c.ExpectedVersion, c.Transition)
		if e != nil {
			return run.TransitionStepReceipt{}, false, e
		}
		storeStep(d, i, next)
		if err := s.recordRolloutOutcome(locked, d, next); err != nil {
			return run.TransitionStepReceipt{}, false, err
		}
		if a, ok := c.Transition.Attempt(); ok {
			updated := false
			for j, old := range d.Attempts {
				if old.ID == a.ID() {
					d.Attempts[j] = a.Snapshot()
					updated = true
					break
				}
			}
			if !updated {
				return run.TransitionStepReceipt{}, false, run.ErrInvalid
			}
		}
		snap := next.Snapshot()
		saveCommand(d, commandRecord{Owner: c.Owner, Kind: "transition_step", ID: c.CommandID, Digest: c.CommandDigest, Step: &snap})
		out, e := run.NewTransitionStepReceipt(next, c.CommandID, false)
		return out, true, e
	})
}

func rolloutOutcomeForStep(state run.StepState) (autonomy.RolloutTerminalOutcome, bool) {
	switch state {
	case run.StepFailed:
		return autonomy.RolloutStepFailed, true
	case run.StepUnknown:
		return autonomy.RolloutStepUnknown, true
	case run.StepSucceeded, run.StepBlocked:
		return autonomy.RolloutStepResolved, true
	default:
		return "", false
	}
}

// recordRolloutOutcome serializes a terminal Step version into the same Run journal commit.
// The shared revision fence is already held, so rollout mutations and dispatch cannot interleave.
func (s *Store) recordRolloutOutcome(ctx context.Context, doc *stateDoc, step run.Step) error {
	binding, ok := step.RolloutBinding()
	if !ok {
		return nil
	}
	outcome, terminal := rolloutOutcomeForStep(step.State())
	if !terminal {
		return nil
	}
	if s == nil || doc == nil || s.rollouts == nil || s.coord.RequireHeld(ctx) != nil ||
		binding.Validate() != nil || binding.StepID != string(step.ID()) ||
		binding.Action.ID != step.ActionID() || binding.Action.Version != step.ActionVersion() ||
		binding.Scope.OrganizationID != step.Owner().OrganizationID || step.RunID() == "" {
		return run.ErrUnavailable
	}
	_, parent, parentErr := findRun(doc, step.Owner(), step.RunID())
	if parentErr != nil || parent.PlanDigest() != run.Digest(binding.PlanDigest) {
		return run.ErrUnavailable
	}
	history, err := s.rollouts.History(ctx, binding.Scope, binding.Revision-1, 1)
	if err != nil || len(history) != 1 || history[0].Revision != binding.Revision ||
		history[0].Config.Validate() != nil || history[0].Config.Stage == autonomy.RolloutObserveOnly {
		return run.ErrUnavailable
	}
	config := history[0].Config
	actionAllowed, targetAllowed := false, false
	for _, action := range config.Actions {
		if action == binding.Action {
			actionAllowed = true
			break
		}
	}
	for _, target := range config.Targets {
		if target == binding.Target {
			targetAllowed = true
			break
		}
	}
	if !actionAllowed || !targetAllowed {
		return run.ErrUnavailable
	}
	now := s.now().UTC().Round(0)
	if now.IsZero() {
		return run.ErrUnavailable
	}
	for _, previous := range doc.RolloutOutcomes {
		if previous.Scope == binding.Scope && previous.Revision == binding.Revision && now.Before(previous.RecordedAt) {
			return run.ErrUnavailable
		}
	}
	record := rolloutOutcome{
		Scope: binding.Scope, Revision: binding.Revision, RunID: string(step.RunID()),
		StepID: string(step.ID()), StepVersion: step.Version(), PlanDigest: binding.PlanDigest,
		Outcome: outcome, RecordedAt: now,
	}
	key := record.Scope.Key() + "\x00" + strconv.FormatUint(record.Revision, 10) + "\x00" + record.StepID
	for _, previous := range doc.RolloutOutcomes {
		prevKey := previous.Scope.Key() + "\x00" + strconv.FormatUint(previous.Revision, 10) + "\x00" + previous.StepID
		if prevKey != key {
			continue
		}
		if previous.RunID != record.RunID || previous.PlanDigest != record.PlanDigest ||
			previous.StepVersion > record.StepVersion {
			return run.ErrVersionConflict
		}
		if previous.StepVersion == record.StepVersion {
			if previous.Outcome != record.Outcome {
				return run.ErrVersionConflict
			}
			return nil
		}
	}
	doc.RolloutOutcomes = append(doc.RolloutOutcomes, record)
	return updateRolloutStopState(doc, config, record)
}

func updateRolloutStopState(doc *stateDoc, config autonomy.RolloutConfig, latest rolloutOutcome) error {
	var existing *autonomy.RolloutStopState
	for i := range doc.RolloutStops {
		state := &doc.RolloutStops[i]
		if state.Scope == latest.Scope && state.RolloutRevision == latest.Revision {
			existing = state
			break
		}
	}
	if existing != nil && existing.Stopped {
		return nil
	}
	byStep := make(map[string]rolloutOutcome)
	for _, outcome := range doc.RolloutOutcomes {
		if outcome.Scope != latest.Scope || outcome.Revision != latest.Revision {
			continue
		}
		previous, ok := byStep[outcome.StepID]
		if !ok || outcome.StepVersion > previous.StepVersion {
			byStep[outcome.StepID] = outcome
		}
	}
	window := time.Duration(config.Stop.WindowSeconds) * time.Second
	cutoff := latest.RecordedAt.Add(-window)
	var failed, unknown uint64
	for _, outcome := range byStep {
		if !outcome.RecordedAt.After(cutoff) || outcome.RecordedAt.After(latest.RecordedAt) {
			continue
		}
		switch outcome.Outcome {
		case autonomy.RolloutStepFailed:
			failed++
		case autonomy.RolloutStepUnknown:
			unknown++
		}
	}
	stopped := failed >= uint64(config.Stop.MaxFailedSteps) || unknown >= uint64(config.Stop.MaxUnknownOutcomes)
	if !stopped {
		return nil
	}
	reason := "max_failed_steps"
	if unknown >= uint64(config.Stop.MaxUnknownOutcomes) {
		reason = "max_unknown_outcomes"
	}
	state := autonomy.RolloutStopState{
		Scope: latest.Scope, RolloutRevision: latest.Revision, Stopped: true,
		ReasonCode: reason, FailedSteps: failed, UnknownOutcomes: unknown, At: latest.RecordedAt,
	}
	if existing != nil {
		*existing = state
	} else {
		doc.RolloutStops = append(doc.RolloutStops, state)
	}
	return nil
}

// StopState reads the durable monotonic stop latch for one exact rollout revision.
func (s *Store) rolloutStopState(ctx context.Context, doc *stateDoc, scope autonomy.RolloutScope, revision uint64) (autonomy.RolloutStopState, error) {
	if s == nil || doc == nil || s.rollouts == nil || s.coord.RequireHeld(ctx) != nil ||
		scope.Validate() != nil || revision == 0 || revision > uint64(^uint64(0)>>1) {
		return autonomy.RolloutStopState{}, autonomy.ErrInvalid
	}
	history, err := s.rollouts.History(ctx, scope, revision-1, 1)
	if err != nil || len(history) != 1 || history[0].Revision != revision || history[0].Config.Validate() != nil {
		return autonomy.RolloutStopState{}, autonomy.ErrUnavailable
	}
	out := autonomy.RolloutStopState{Scope: scope, RolloutRevision: revision}
	for _, state := range doc.RolloutStops {
		if state.Scope == scope && state.RolloutRevision == revision {
			out = state
			break
		}
	}
	return out, nil
}

func (s *Store) StopState(ctx context.Context, scope autonomy.RolloutScope, revision uint64) (autonomy.RolloutStopState, error) {
	if s == nil || scope.Validate() != nil || revision == 0 || revision > uint64(^uint64(0)>>1) || s.rollouts == nil {
		return autonomy.RolloutStopState{}, autonomy.ErrInvalid
	}
	return transactWithContext(s, ctx, func(locked context.Context, doc *stateDoc) (autonomy.RolloutStopState, bool, error) {
		out, err := s.rolloutStopState(locked, doc, scope, revision)
		return out, false, err
	})
}

func (s *Store) UpdateOutcomeSummary(ctx context.Context, c run.UpdateOutcomeSummaryCommand) (run.TransitionRunReceipt, error) {
	if err := c.Validate(); err != nil {
		return run.TransitionRunReceipt{}, err
	}
	return transact(s, ctx, func(d *stateDoc) (run.TransitionRunReceipt, bool, error) {
		if rec := findCommand(d, c.Owner, "update_outcome_summary", c.CommandID); rec != nil {
			if e := replayCheck(rec, c.CommandDigest); e != nil {
				return run.TransitionRunReceipt{}, false, e
			}
			r, e := run.RestoreRun(*rec.Run)
			if e != nil {
				return run.TransitionRunReceipt{}, false, run.ErrUnavailable
			}
			out, e := run.NewTransitionRunReceipt(r, c.CommandID, true)
			return out, false, e
		}
		i, r, e := findRun(d, c.Owner, c.RunID)
		if e != nil {
			return run.TransitionRunReceipt{}, false, e
		}
		if len(c.StepOutcomes) != len(r.StepIDs()) {
			return run.TransitionRunReceipt{}, false, run.ErrInvalid
		}
		actual := make([]run.Step, 0, len(r.StepIDs()))
		byID := make(map[run.StepID]run.Step, len(c.StepOutcomes))
		for _, o := range c.StepOutcomes {
			_, st, e := findStep(d, c.Owner, o.StepID)
			if e != nil {
				return run.TransitionRunReceipt{}, false, e
			}
			if st.Version() != o.ExpectedVersion || st.State() != o.State {
				return run.TransitionRunReceipt{}, false, run.ErrVersionConflict
			}
			byID[o.StepID] = st
		}
		for _, id := range r.StepIDs() {
			st, ok := byID[id]
			if !ok {
				return run.TransitionRunReceipt{}, false, run.ErrInvalid
			}
			actual = append(actual, st)
		}
		next, e := r.UpdateOutcomeSummaryFromSteps(c.ExpectedVersion, actual, c.UpdatedAt)
		if e != nil {
			return run.TransitionRunReceipt{}, false, e
		}
		if next.Outcome() != c.Summary {
			return run.TransitionRunReceipt{}, false, run.ErrInvalid
		}
		storeRun(d, i, next)
		snap := next.Snapshot()
		saveCommand(d, commandRecord{Owner: c.Owner, Kind: "update_outcome_summary", ID: c.CommandID, Digest: c.CommandDigest, Run: &snap})
		out, e := run.NewTransitionRunReceipt(next, c.CommandID, false)
		return out, true, e
	})
}

// ReconcileInterrupted serializes a recovery classification and preserves the
// original Attempt. It never turns an expired post-dispatch lease into executable work.
func (s *Store) ReconcileInterrupted(ctx context.Context, c run.ReconcileCommand) (run.ReconcileReceipt, error) {
	if err := c.Validate(); err != nil {
		return run.ReconcileReceipt{}, err
	}
	return transactWithContext(s, ctx, func(locked context.Context, d *stateDoc) (run.ReconcileReceipt, bool, error) {
		if rec := findCommand(d, c.Owner, "reconcile_step", c.CommandID); rec != nil {
			if e := replayCheck(rec, c.CommandDigest); e != nil {
				return run.ReconcileReceipt{}, false, e
			}
			st, e := run.RestoreStep(*rec.Step)
			if e != nil {
				return run.ReconcileReceipt{}, false, run.ErrUnavailable
			}
			out, e := run.NewReconcileReceipt(st, c.CommandID, true)
			return out, false, e
		}
		ri, r, e := findRun(d, c.Owner, c.RunID)
		if e != nil {
			return run.ReconcileReceipt{}, false, e
		}
		if r.Version() != c.ExpectedRunVersion {
			return run.ReconcileReceipt{}, false, run.ErrVersionConflict
		}
		si, st, e := findStep(d, c.Owner, c.StepID)
		if e != nil {
			return run.ReconcileReceipt{}, false, e
		}
		if st.RunID() != c.RunID || st.Version() != c.ExpectedStepVersion {
			return run.ReconcileReceipt{}, false, run.ErrVersionConflict
		}
		now := c.ReconciledAt.UTC()
		leaseUntil := c.LeaseUntil
		if leaseUntil.IsZero() {
			leaseUntil = now.Add(s.recoveryLease)
		}
		var next run.Step
		// Recovery classification is itself durable and observable. The caller must
		// perform a second fenced reconciliation to settle interrupted as pending or unknown.
		if st.State() != run.StepInterrupted && st.State() != run.StepUnknown {
			if c.Outcome != run.StepInterrupted {
				return run.ReconcileReceipt{}, false, run.ErrInvalidTransition
			}
			old := st.Lease()
			if old.Empty() || old.Purpose() != run.LeaseExecution || now.Before(old.ExpiresAt()) {
				return run.ReconcileReceipt{}, false, run.ErrLeaseLost
			}
			lease, le := run.NewLease(c.WorkerID, leaseUntil, c.FencingToken, c.LeaseRevision, run.LeaseReconciliation)
			if le != nil || c.FencingToken <= st.LastFencingToken() || c.LeaseRevision <= st.LeaseRevision() {
				return run.ReconcileReceipt{}, false, run.ErrLeaseLost
			}
			tr, te := run.NewStepTransition(run.StepInterrupted, c.ReasonCode, now)
			if te != nil {
				return run.ReconcileReceipt{}, false, te
			}
			tr = tr.WithVerification(c.EvidenceRef, c.AuditEventID).WithRecoveryLease(lease)
			next, te = st.Transition(c.ExpectedStepVersion, tr)
			if te != nil {
				return run.ReconcileReceipt{}, false, te
			}
		} else if st.State() == run.StepInterrupted {
			l := st.Lease()
			if l.Empty() || l.Purpose() != run.LeaseReconciliation {
				return run.ReconcileReceipt{}, false, run.ErrLeaseLost
			}
			takeover := !now.Before(l.ExpiresAt())
			if !takeover {
				if l.Owner() != c.WorkerID || l.FencingToken() != c.FencingToken || l.Revision() != c.LeaseRevision {
					return run.ReconcileReceipt{}, false, run.ErrLeaseLost
				}
			} else if c.FencingToken <= st.LastFencingToken() || c.LeaseRevision <= st.LeaseRevision() {
				return run.ReconcileReceipt{}, false, run.ErrLeaseLost
			}
			if (st.DispatchCommitted() && c.Outcome != run.StepUnknown) ||
				(!st.DispatchCommitted() && c.Outcome != run.StepPending) {
				return run.ReconcileReceipt{}, false, run.ErrInvalidTransition
			}
			tr, te := run.NewStepTransition(c.Outcome, c.ReasonCode, now)
			if te != nil {
				return run.ReconcileReceipt{}, false, te
			}
			tr = tr.WithVerification(c.EvidenceRef, c.AuditEventID)
			if takeover {
				recoveryLease, leaseErr := run.NewLease(c.WorkerID, leaseUntil, c.FencingToken, c.LeaseRevision, run.LeaseReconciliation)
				if leaseErr != nil {
					return run.ReconcileReceipt{}, false, leaseErr
				}
				tr = tr.WithRecoveryLease(recoveryLease)
			}
			next, te = st.Transition(c.ExpectedStepVersion, tr)
			if te != nil {
				return run.ReconcileReceipt{}, false, te
			}
		} else {
			var (
				l  run.Lease
				le error
			)
			l, le = run.NewLease(c.WorkerID, leaseUntil, c.FencingToken, c.LeaseRevision, run.LeaseReconciliation)
			if le != nil || c.FencingToken <= st.LastFencingToken() || c.LeaseRevision <= st.LeaseRevision() {
				return run.ReconcileReceipt{}, false, run.ErrLeaseLost
			}
			if c.Outcome != run.StepBlocked && c.Outcome != run.StepSucceeded && c.Outcome != run.StepFailed {
				return run.ReconcileReceipt{}, false, run.ErrInvalidTransition
			}
			tr, te := run.NewStepTransition(c.Outcome, c.ReasonCode, now)
			if te != nil {
				return run.ReconcileReceipt{}, false, te
			}
			tr = tr.WithVerification(c.EvidenceRef, c.AuditEventID).WithRecoveryLease(l)
			if c.Outcome == run.StepSucceeded || c.Outcome == run.StepFailed {
				tr, te = attachAttemptEvidence(d, st, tr, c.EvidenceRef, c.ReasonCode)
				if te != nil {
					return run.ReconcileReceipt{}, false, te
				}
			}
			next, te = st.Transition(c.ExpectedStepVersion, tr)
			if te != nil {
				return run.ReconcileReceipt{}, false, te
			}
		}
		storeStep(d, si, next)
		if err := s.recordRolloutOutcome(locked, d, next); err != nil {
			return run.ReconcileReceipt{}, false, err
		}
		_ = ri
		snap := next.Snapshot()
		saveCommand(d, commandRecord{Owner: c.Owner, Kind: "reconcile_step", ID: c.CommandID, Digest: c.CommandDigest, Step: &snap})
		out, e := run.NewReconcileReceipt(next, c.CommandID, false)
		return out, true, e
	})
}

func transitionRecoveryLease(t run.StepTransition) (run.LeaseSnapshot, bool) {
	raw, err := json.Marshal(t)
	if err != nil {
		return run.LeaseSnapshot{}, false
	}
	var v struct {
		RecoveryLease *run.LeaseSnapshot `json:"recovery_lease"`
	}
	if json.Unmarshal(raw, &v) != nil || v.RecoveryLease == nil {
		return run.LeaseSnapshot{}, false
	}
	return *v.RecoveryLease, true
}

// attachAttemptEvidence binds a reconciliation decision to the already durable
// provider outcome for the original Attempt. It never fabricates a provider result.
func attachAttemptEvidence(d *stateDoc, step run.Step, transition run.StepTransition, verificationRef, reasonCode string) (run.StepTransition, error) {
	if step.LastAttemptID() == "" {
		return transition, run.ErrInvalidTransition
	}
	for _, snapshot := range d.Attempts {
		if snapshot.ID != step.LastAttemptID() {
			continue
		}
		attempt, err := run.RestoreAttempt(snapshot)
		if err != nil {
			return transition, run.ErrUnavailable
		}
		if attempt.DispatchCommittedAt().IsZero() || attempt.VerificationRef() != "" {
			return transition, run.ErrInvalidTransition
		}
		if attempt.OutcomeRef() == "" {
			// ADR-0046 §5 (unknown -> succeeded/failed): without a durable provider response the
			// fresh reconciliation evidence becomes the Attempt outcome. A provider result is
			// never invented; the evidence reference says what proved the outcome. PostgreSQL does
			// the same, so both backends reconcile identically.
			code := reasonCode
			if code == "" {
				code = "verified"
			}
			if attempt, err = attempt.WithOutcome(verificationRef, "", code); err != nil {
				return transition, run.ErrInvalidTransition
			}
		}
		if attempt.OutcomeRef() == "" || attempt.ResultCode() == "" {
			return transition, run.ErrInvalidTransition
		}
		updated := transition.WithAttemptOutcome(attempt, attempt.OutcomeRef(), verificationRef, attempt.ResultCode())
		if _, ok := updated.Attempt(); !ok {
			return transition, run.ErrInvalidTransition
		}
		return updated, nil
	}
	return transition, run.ErrInvalidTransition
}

// ListWork implements run.WorkSource for the Desktop worker runtime.
func (s *Store) ListWork(ctx context.Context, after run.WorkCursor, limit int) ([]run.WorkRef, run.WorkCursor, error) {
	if limit < 1 || limit > 500 {
		return nil, run.WorkCursor{}, run.ErrInvalid
	}
	type item struct {
		ref     run.WorkRef
		updated time.Time
	}
	items, err := transact(s, ctx, func(d *stateDoc) ([]item, bool, error) {
		var out []item
		for _, snap := range d.Runs {
			r, e := run.RestoreRun(snap)
			if e != nil {
				return nil, false, run.ErrUnavailable
			}
			switch r.State() {
			case run.RunQueued, run.RunRunning, run.RunCancelRequested, run.RunInterrupted, run.RunUnknown:
			default:
				continue
			}
			u := r.UpdatedAt().UTC()
			if u.Before(after.UpdatedAt) || (u.Equal(after.UpdatedAt) && string(r.ID()) <= string(after.RunID)) {
				continue
			}
			out = append(out, item{run.WorkRef{Owner: r.Owner(), RunID: r.ID()}, u})
		}
		return out, false, nil
	})
	if err != nil {
		return nil, run.WorkCursor{}, err
	}
	sort.Slice(items, func(i, j int) bool {
		if !items[i].updated.Equal(items[j].updated) {
			return items[i].updated.Before(items[j].updated)
		}
		return items[i].ref.RunID < items[j].ref.RunID
	})
	if len(items) > limit {
		items = items[:limit]
	}
	refs := make([]run.WorkRef, 0, len(items))
	next := after
	for _, it := range items {
		refs = append(refs, it.ref)
		next = run.WorkCursor{UpdatedAt: it.updated, RunID: it.ref.RunID}
	}
	return refs, next, nil
}

var _ run.WorkSource = (*Store)(nil)
