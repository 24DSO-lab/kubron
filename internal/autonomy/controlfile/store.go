// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package controlfile provides durable Desktop Kill Switch and rollout controls.
// All access shares the Phase 3 Revision Coordinator used by dispatch.
package controlfile

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/filejournal"
)

const (
	fileVersion = 1
	maxFileSize = 32 << 20
	fileName    = "controls.json"
)

type document struct {
	Version         int                         `json:"version"`
	KillSwitches    []autonomy.KillSwitchRecord `json:"kill_switches"`
	KillHistory     []autonomy.KillSwitchRecord `json:"kill_history"`
	Rollouts        []autonomy.RolloutRecord    `json:"rollouts"`
	RolloutHistory  []autonomy.RolloutRecord    `json:"rollout_history"`
	RolloutOutcomes []rolloutOutcome            `json:"rollout_outcomes"`
	RolloutStops    []autonomy.RolloutStopState `json:"rollout_stops"`
}

type Store struct {
	mu          sync.Mutex
	coord       *revisioncoord.Coordinator
	path        string
	journalPath string
	journal     *filejournal.Journal
	fs          atomicfile.FS
	doc         document
	poisoned    bool
	outcomes    interface {
		GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error)
		ListPending(context.Context, string, int) ([]audit.CriticalIntent, error)
	}
	fallbackAuditOrg string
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

type KillSwitches struct{ store *Store }
type Rollouts struct{ store *Store }
type Observer struct{ store *Store }

var (
	_ autonomy.KillSwitchStore = (*KillSwitches)(nil)
	_ autonomy.RolloutStore    = (*Rollouts)(nil)
	_ autonomy.ControlsReader  = (*Observer)(nil)
)

func Open(root string, coord *revisioncoord.Coordinator) (*Store, error) {
	return OpenWithJournal(root, root, coord)
}

// OpenWithJournal places Desktop controls under the shared data-root filejournal.
// The controls document can then participate in the same recoverable commit as Run/Step/Attempt.
func OpenWithJournal(root, journalRoot string, coord *revisioncoord.Coordinator) (*Store, error) {
	if root == "" || journalRoot == "" || coord == nil {
		return nil, autonomy.ErrUnavailable
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	absJournalRoot, err := filepath.Abs(journalRoot)
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return nil, autonomy.ErrUnavailable
	}
	rel, err := filepath.Rel(absJournalRoot, filepath.Join(absRoot, fileName))
	if err != nil || rel == "." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil, autonomy.ErrUnavailable
	}
	fs := atomicfile.OS{}
	s := &Store{
		coord: coord, path: filepath.Join(absRoot, fileName), journalPath: filepath.ToSlash(rel),
		fs: fs, doc: document{
			Version: fileVersion, KillSwitches: []autonomy.KillSwitchRecord{},
			KillHistory: []autonomy.KillSwitchRecord{}, Rollouts: []autonomy.RolloutRecord{},
			RolloutHistory: []autonomy.RolloutRecord{}, RolloutOutcomes: []rolloutOutcome{},
			RolloutStops: []autonomy.RolloutStopState{},
		},
	}
	err = coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		journal, err := filejournal.Open(absJournalRoot)
		if err != nil {
			return autonomy.ErrUnavailable
		}
		s.journal = journal
		raw, readErr := s.fs.ReadFile(s.path, maxFileSize)
		if errors.Is(readErr, os.ErrNotExist) {
			initial, marshalErr := json.Marshal(s.doc)
			if marshalErr != nil || len(initial) > maxFileSize {
				return autonomy.ErrUnavailable
			}
			if err := s.journal.Apply([]filejournal.Change{{Path: s.journalPath, Data: initial, Mode: 0o600}}); err != nil {
				return autonomy.ErrUnavailable
			}
			return nil
		}
		if readErr != nil || !atomicfile.DecodeStrict(raw, &s.doc) || s.normalize() != nil || s.validate() != nil {
			return autonomy.ErrUnavailable
		}
		return nil
	})
	if err != nil {
		return nil, autonomy.ErrUnavailable
	}
	return s, nil
}
func (s *Store) KillSwitchStore() autonomy.KillSwitchStore {
	if s == nil {
		return nil
	}
	return &KillSwitches{store: s}
}

func (s *Store) RolloutStore() autonomy.RolloutStore {
	if s == nil {
		return nil
	}
	return &Rollouts{store: s}
}

// AutonomousRolloutEvidence exposes only the read-only rollout facts needed by Plan composition.
// Mutation and control authority remain behind the Autonomy service boundary.
func (s *Store) AutonomousRolloutEvidence() autonomy.RolloutEvidenceReader {
	if s == nil {
		return nil
	}
	return &Rollouts{store: s}
}

// NewControlsService keeps the concrete File stores behind the Autonomy package boundary.
// Callers supply only the session-bound access policy and Critical Audit recorder.
func (s *Store) Service(access autonomy.ControlsAccess, recorder audit.CriticalRecorder,
	deploymentID, auditOrganizationID string) (*autonomy.ControlsService, error) {
	if s == nil || access == nil || recorder == nil {
		return nil, autonomy.ErrUnavailable
	}
	return autonomy.NewControlsService(autonomy.ControlsDeps{
		KillSwitches: s.KillSwitchStore(), Rollouts: s.RolloutStore(), Access: access, Audit: recorder,
		DeploymentID: deploymentID, DeploymentAuditOrganizationID: auditOrganizationID,
	})
}

// EvaluateDispatchControls resolves the complete local controls snapshot and evaluates it
// against the expected proof. The caller must hold the shared revision fence.
func (s *Store) EvaluateDispatchControls(ctx context.Context, facts autonomy.DispatchFacts,
	expected *autonomy.ControlsProof) (autonomy.ControlsProof, error) {
	if s == nil || s.coord == nil || !s.coord.Held(ctx) {
		return autonomy.ControlsProof{}, autonomy.ErrUnavailable
	}
	scopes, err := facts.KillScopes()
	if err != nil {
		return autonomy.ControlsProof{}, err
	}
	rolloutScope := autonomy.RolloutScope{DeploymentID: facts.DeploymentID,
		OrganizationID: facts.Organization, ClusterID: facts.Cluster}
	snapshot, err := s.ControlsReader().Observe(ctx, scopes, rolloutScope)
	if err != nil {
		return autonomy.ControlsProof{}, err
	}
	return autonomy.EvaluateDispatchControls(facts, snapshot, expected)
}

// EvaluateKillSwitchControls resolves the complete local Kill Switch snapshot under
// the shared revision fence. It is the preflight/boundary path for non-Autonomous dispatch.
func (s *Store) EvaluateKillSwitchControls(ctx context.Context, facts autonomy.DispatchFacts,
	expected *autonomy.ControlsProof) (autonomy.ControlsProof, error) {
	if s == nil || s.coord == nil {
		return autonomy.ControlsProof{}, autonomy.ErrUnavailable
	}
	scopes, err := facts.KillScopes()
	if err != nil {
		return autonomy.ControlsProof{}, err
	}
	rolloutScope := autonomy.RolloutScope{DeploymentID: facts.DeploymentID,
		OrganizationID: facts.Organization, ClusterID: facts.Cluster}
	snapshot, err := (&Observer{store: s}).Observe(ctx, scopes, rolloutScope)
	if err != nil {
		return autonomy.ControlsProof{}, err
	}
	return autonomy.EvaluateKillSwitchControls(facts, snapshot, expected)
}

func (s *Store) ControlsReader() autonomy.ControlsReader {
	if s == nil {
		return nil
	}
	return &Observer{store: s}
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

// PrepareStepOutcome returns the controls-document replacement for the same filejournal
// transaction that commits the terminal Run Step. It does not persist independently.
func (s *Store) PrepareStepOutcome(ctx context.Context, step run.Step, at time.Time) (change filejournal.Change, changed bool, err error) {
	binding, hasBinding := step.RolloutBinding()
	if !hasBinding {
		return change, false, nil
	}
	outcome, terminal := rolloutOutcomeForStep(step.State())
	if !terminal {
		return change, false, nil
	}
	if s == nil || s.coord == nil || s.coord.RequireHeld(ctx) != nil || binding.Validate() != nil ||
		binding.StepID != string(step.ID()) || binding.Action.ID != step.ActionID() ||
		binding.Action.Version != step.ActionVersion() || binding.Scope.OrganizationID != step.Owner().OrganizationID ||
		step.RunID() == "" || !validPlanDigest(binding.PlanDigest) || at.IsZero() {
		return change, false, autonomy.ErrUnavailable
	}
	at = at.UTC().Round(0)
	err = s.with(ctx, func(context.Context) error {
		var config *autonomy.RolloutConfig
		for i := range s.doc.RolloutHistory {
			record := &s.doc.RolloutHistory[i]
			if record.Config.Scope == binding.Scope && record.Revision == binding.Revision {
				config = &record.Config
				break
			}
		}
		if config == nil || config.Validate() != nil || config.Stage == autonomy.RolloutObserveOnly {
			return autonomy.ErrUnavailable
		}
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
			return autonomy.ErrUnavailable
		}
		for _, previous := range s.doc.RolloutOutcomes {
			if previous.Scope == binding.Scope && previous.Revision == binding.Revision {
				if at.Before(previous.RecordedAt) {
					return autonomy.ErrUnavailable
				}
			}
		}
		record := rolloutOutcome{
			Scope: binding.Scope, Revision: binding.Revision, RunID: string(step.RunID()),
			StepID: string(step.ID()), StepVersion: step.Version(), PlanDigest: binding.PlanDigest,
			Outcome: outcome, RecordedAt: at,
		}
		key := record.Scope.Key() + "\x00" + strconv.FormatUint(record.Revision, 10) + "\x00" + record.StepID
		for _, previous := range s.doc.RolloutOutcomes {
			previousKey := previous.Scope.Key() + "\x00" + strconv.FormatUint(previous.Revision, 10) + "\x00" + previous.StepID
			if previousKey != key {
				continue
			}
			if previous.RunID != record.RunID || previous.PlanDigest != record.PlanDigest ||
				previous.StepVersion > record.StepVersion {
				return autonomy.ErrInvalid
			}
			if previous.StepVersion == record.StepVersion {
				if previous.Outcome != record.Outcome {
					return autonomy.ErrInvalid
				}
				return nil
			}
		}
		s.doc.RolloutOutcomes = append(s.doc.RolloutOutcomes, record)
		updateRolloutStopState(&s.doc, *config, record)
		if s.normalize() != nil || s.validate() != nil {
			return autonomy.ErrUnavailable
		}
		raw, marshalErr := json.Marshal(s.doc)
		if marshalErr != nil || len(raw) > maxFileSize {
			return autonomy.ErrUnavailable
		}
		change = filejournal.Change{Path: s.journalPath, Data: raw, Mode: 0o600}
		changed = true
		return nil
	})
	return change, changed, err
}

func updateRolloutStopState(doc *document, config autonomy.RolloutConfig, latest rolloutOutcome) {
	for _, existing := range doc.RolloutStops {
		if existing.Scope == latest.Scope && existing.RolloutRevision == latest.Revision && existing.Stopped {
			return
		}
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
	if failed < uint64(config.Stop.MaxFailedSteps) && unknown < uint64(config.Stop.MaxUnknownOutcomes) {
		return
	}
	reason := "max_failed_steps"
	if unknown >= uint64(config.Stop.MaxUnknownOutcomes) {
		reason = "max_unknown_outcomes"
	}
	doc.RolloutStops = append(doc.RolloutStops, autonomy.RolloutStopState{
		Scope: latest.Scope, RolloutRevision: latest.Revision, Stopped: true,
		ReasonCode: reason, FailedSteps: failed, UnknownOutcomes: unknown, At: latest.RecordedAt,
	})
}

// StopState returns the durable latch for an exact rollout revision.
func (s *Store) StopState(ctx context.Context, scope autonomy.RolloutScope, revision uint64) (out autonomy.RolloutStopState, err error) {
	if s == nil || scope.Validate() != nil || revision == 0 {
		return out, autonomy.ErrInvalid
	}
	err = s.with(ctx, func(context.Context) error {
		found := false
		for _, record := range s.doc.RolloutHistory {
			if record.Config.Scope == scope && record.Revision == revision {
				found = true
				break
			}
		}
		if !found {
			return autonomy.ErrUnavailable
		}
		out = autonomy.RolloutStopState{Scope: scope, RolloutRevision: revision}
		for _, stop := range s.doc.RolloutStops {
			if stop.Scope == scope && stop.RolloutRevision == revision {
				out = stop
				break
			}
		}
		return nil
	})
	return
}

// IsStopped implements the Run dispatch boundary's revision-fenced stop-state reader.
func (s *Store) IsStopped(ctx context.Context, deploymentID, organizationID, clusterID string, revision uint64) (bool, error) {
	state, err := s.StopState(ctx, autonomy.RolloutScope{
		DeploymentID: deploymentID, OrganizationID: organizationID, ClusterID: clusterID,
	}, revision)
	if err != nil {
		return false, err
	}
	return state.Stopped, nil
}

// SetAuditReader binds the Critical Audit outcome source before dispatch workers start.
// A control record without a confirmed succeeded outcome is never included in a trusted snapshot.
func (s *Store) SetAuditReader(reader interface {
	GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error)
	ListPending(context.Context, string, int) ([]audit.CriticalIntent, error)
}, fallbackOrganizationID string) error {
	if s == nil || reader == nil || fallbackOrganizationID == "" {
		return autonomy.ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.outcomes = reader
	s.fallbackAuditOrg = fallbackOrganizationID
	return nil
}

func validPlanDigest(value string) bool {
	if !strings.HasPrefix(value, "sha256:") || len(value) != len("sha256:")+64 {
		return false
	}
	_, err := hex.DecodeString(strings.TrimPrefix(value, "sha256:"))
	return err == nil
}

func (s *Store) normalize() error {
	if s == nil || s.doc.Version != fileVersion {
		return autonomy.ErrUnavailable
	}
	if s.doc.KillSwitches == nil {
		s.doc.KillSwitches = []autonomy.KillSwitchRecord{}
	}
	if s.doc.KillHistory == nil {
		s.doc.KillHistory = []autonomy.KillSwitchRecord{}
	}
	if s.doc.Rollouts == nil {
		s.doc.Rollouts = []autonomy.RolloutRecord{}
	}
	if s.doc.RolloutHistory == nil {
		s.doc.RolloutHistory = []autonomy.RolloutRecord{}
	}
	if s.doc.RolloutOutcomes == nil {
		s.doc.RolloutOutcomes = []rolloutOutcome{}
	}
	if s.doc.RolloutStops == nil {
		s.doc.RolloutStops = []autonomy.RolloutStopState{}
	}
	return nil
}

func (s *Store) validate() error {
	if s == nil || s.doc.Version != fileVersion || s.doc.KillSwitches == nil ||
		s.doc.KillHistory == nil || s.doc.Rollouts == nil || s.doc.RolloutHistory == nil {
		return autonomy.ErrUnavailable
	}
	killHeads := map[string]autonomy.KillSwitchRecord{}
	rolloutHeads := map[string]autonomy.RolloutRecord{}
	events := map[string]bool{}
	for _, rec := range s.doc.KillHistory {
		if rec.Validate() != nil || rec.Revision == 0 || events[rec.AuditEventID] {
			return autonomy.ErrUnavailable
		}
		events[rec.AuditEventID] = true
		key := rec.Scope.Key()
		prev, ok := killHeads[key]
		if (!ok && rec.Revision != 1) || (ok && rec.Revision != prev.Revision+1) {
			return autonomy.ErrUnavailable
		}
		killHeads[key] = rec
	}
	if len(killHeads) != len(s.doc.KillSwitches) {
		return autonomy.ErrUnavailable
	}
	for _, rec := range s.doc.KillSwitches {
		head, ok := killHeads[rec.Scope.Key()]
		if rec.Validate() != nil || rec.Revision == 0 || !ok || head != rec {
			return autonomy.ErrUnavailable
		}
	}
	for _, rec := range s.doc.RolloutHistory {
		if rec.Validate() != nil || rec.Revision == 0 || events[rec.AuditEventID] {
			return autonomy.ErrUnavailable
		}
		events[rec.AuditEventID] = true
		key := rec.Config.Scope.Key()
		prev, ok := rolloutHeads[key]
		if (!ok && rec.Revision != 1) || (ok && rec.Revision != prev.Revision+1) {
			return autonomy.ErrUnavailable
		}
		rolloutHeads[key] = rec
	}
	if len(rolloutHeads) != len(s.doc.Rollouts) {
		return autonomy.ErrUnavailable
	}
	for _, rec := range s.doc.Rollouts {
		head, ok := rolloutHeads[rec.Config.Scope.Key()]
		if rec.Validate() != nil || rec.Revision == 0 || !ok || !sameRollout(head, rec) {
			return autonomy.ErrUnavailable
		}
	}
	outcomeVersions := make(map[string]bool, len(s.doc.RolloutOutcomes))
	outcomeLatest := make(map[string]rolloutOutcome, len(s.doc.RolloutOutcomes))
	for _, outcome := range s.doc.RolloutOutcomes {
		if outcome.Scope.Validate() != nil || outcome.Revision == 0 || outcome.RunID == "" || outcome.StepID == "" ||
			outcome.StepVersion == 0 || !validPlanDigest(outcome.PlanDigest) || outcome.RecordedAt.IsZero() ||
			(outcome.Outcome != autonomy.RolloutStepFailed && outcome.Outcome != autonomy.RolloutStepUnknown &&
				outcome.Outcome != autonomy.RolloutStepResolved) {
			return autonomy.ErrUnavailable
		}
		historyFound := false
		for _, record := range s.doc.RolloutHistory {
			if record.Config.Scope == outcome.Scope && record.Revision == outcome.Revision &&
				record.Config.Validate() == nil && record.Config.Stage != autonomy.RolloutObserveOnly {
				historyFound = true
				break
			}
		}
		if !historyFound {
			return autonomy.ErrUnavailable
		}
		key := outcome.Scope.Key() + "\x00" + strconv.FormatUint(outcome.Revision, 10) + "\x00" + outcome.StepID
		versionKey := key + "\x00" + strconv.FormatUint(outcome.StepVersion, 10)
		if outcomeVersions[versionKey] {
			return autonomy.ErrUnavailable
		}
		outcomeVersions[versionKey] = true
		if previous, ok := outcomeLatest[key]; ok {
			if previous.RunID != outcome.RunID || previous.PlanDigest != outcome.PlanDigest ||
				previous.StepVersion >= outcome.StepVersion {
				return autonomy.ErrUnavailable
			}
		}
		outcomeLatest[key] = outcome
	}
	stopKeys := make(map[string]bool, len(s.doc.RolloutStops))
	for _, stop := range s.doc.RolloutStops {
		if stop.Scope.Validate() != nil || stop.RolloutRevision == 0 || !stop.Stopped ||
			!autonomy.ValidReasonCode(stop.ReasonCode) || stop.At.IsZero() ||
			(stop.FailedSteps == 0 && stop.UnknownOutcomes == 0) {
			return autonomy.ErrUnavailable
		}
		key := stop.Scope.Key() + "\x00" + strconv.FormatUint(stop.RolloutRevision, 10)
		if stopKeys[key] {
			return autonomy.ErrUnavailable
		}
		stopKeys[key] = true
		prefix := key + "\x00"
		found := false
		for outcomeKey := range outcomeLatest {
			if strings.HasPrefix(outcomeKey, prefix) {
				found = true
				break
			}
		}
		if !found {
			return autonomy.ErrUnavailable
		}
	}
	return nil
}

func (s *Store) persist(ctx context.Context) error {
	if s == nil || s.coord == nil || s.journal == nil || s.coord.RequireHeld(ctx) != nil || s.poisoned {
		return autonomy.ErrUnavailable
	}
	if err := s.normalize(); err != nil || s.validate() != nil {
		s.poisoned = true
		return autonomy.ErrUnavailable
	}
	raw, err := json.Marshal(s.doc)
	if err != nil || len(raw) > maxFileSize {
		s.poisoned = true
		return autonomy.ErrUnavailable
	}
	if _, err := s.coord.Advance(ctx); err != nil {
		s.poisoned = true
		return autonomy.ErrUnavailable
	}
	if err := s.journal.Apply([]filejournal.Change{{Path: s.journalPath, Data: raw, Mode: 0o600}}); err != nil {
		s.poisoned = true
		return autonomy.ErrUnavailable
	}
	return nil
}

func (s *Store) with(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.coord == nil || ctx == nil || ctx.Err() != nil {
		return autonomy.ErrUnavailable
	}
	run := func(locked context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.poisoned {
			return autonomy.ErrUnavailable
		}
		raw, readErr := s.fs.ReadFile(s.path, maxFileSize)
		if readErr != nil || !atomicfile.DecodeStrict(raw, &s.doc) || s.normalize() != nil || s.validate() != nil {
			s.poisoned = true
			return autonomy.ErrUnavailable
		}
		return fn(locked)
	}
	if s.coord.Held(ctx) {
		return run(ctx)
	}
	err := s.coord.WithExclusive(ctx, run)
	if err != nil {
		if errors.Is(err, autonomy.ErrInvalid) || errors.Is(err, autonomy.ErrConflict) ||
			errors.Is(err, autonomy.ErrNotFound) || errors.Is(err, autonomy.ErrForbidden) {
			return err
		}
		return autonomy.ErrUnavailable
	}
	return nil
}

func (r *KillSwitches) Apply(ctx context.Context, cmd autonomy.KillSwitchCommand) (out autonomy.KillSwitchRecord, err error) {
	if r == nil || r.store == nil || cmd.Validate() != nil {
		return out, autonomy.ErrInvalid
	}
	s := r.store
	err = s.with(ctx, func(locked context.Context) error {
		for _, prev := range s.doc.KillHistory {
			if prev.AuditEventID == cmd.EventID {
				if prev.Scope != cmd.Scope || prev.Active != cmd.Active || prev.Actor != cmd.Actor || prev.ReasonCode != cmd.ReasonCode {
					return autonomy.ErrInvalid
				}
				out = prev
				return nil
			}
		}
		for _, prev := range s.doc.RolloutHistory {
			if prev.AuditEventID == cmd.EventID {
				return autonomy.ErrInvalid
			}
		}
		cur := autonomy.KillSwitchRecord{Scope: cmd.Scope}
		for _, prev := range s.doc.KillSwitches {
			if prev.Scope == cmd.Scope {
				cur = prev
				break
			}
		}
		if cur.Revision != cmd.ExpectedRevision || cur.Active == cmd.Active || cur.Revision == ^uint64(0) {
			return autonomy.ErrInvalid
		}
		out = autonomy.KillSwitchRecord{
			Scope: cmd.Scope, Active: cmd.Active, Revision: cur.Revision + 1, Actor: cmd.Actor,
			At: time.Now().UTC(), ReasonCode: cmd.ReasonCode, AuditEventID: cmd.EventID,
		}
		s.doc.KillHistory = append(s.doc.KillHistory, out)
		s.doc.KillSwitches = upsertKill(s.doc.KillSwitches, out)
		return s.persist(locked)
	})
	return out, err
}

func (r *KillSwitches) Read(ctx context.Context, scope autonomy.KillSwitchScope) (out autonomy.KillSwitchRecord, err error) {
	if r == nil || r.store == nil || scope.Validate() != nil {
		return out, autonomy.ErrInvalid
	}
	err = r.store.with(ctx, func(context.Context) error {
		out = autonomy.KillSwitchRecord{Scope: scope}
		for _, prev := range r.store.doc.KillSwitches {
			if prev.Scope == scope {
				out = prev
				break
			}
		}
		return nil
	})
	return
}

func (r *KillSwitches) ByEvent(ctx context.Context, scope autonomy.KillSwitchScope, id string) (out autonomy.KillSwitchRecord, err error) {
	if r == nil || r.store == nil || scope.Validate() != nil || id == "" {
		return out, autonomy.ErrInvalid
	}
	err = r.store.with(ctx, func(context.Context) error {
		for _, prev := range r.store.doc.KillHistory {
			if prev.Scope == scope && prev.AuditEventID == id {
				out = prev
				return nil
			}
		}
		return autonomy.ErrNotFound
	})
	return
}

// ScopeByAuditEvent is the recovery lookup used by ControlsService after a crash between
// the durable control mutation and its Critical Audit outcome.
func (r *KillSwitches) ScopeByAuditEvent(ctx context.Context, eventID string) (out autonomy.KillSwitchScope, err error) {
	if r == nil || r.store == nil || eventID == "" {
		return out, autonomy.ErrInvalid
	}
	err = r.store.with(ctx, func(context.Context) error {
		for _, record := range r.store.doc.KillHistory {
			if record.AuditEventID == eventID {
				out = record.Scope
				return nil
			}
		}
		return autonomy.ErrNotFound
	})
	return
}

func (r *KillSwitches) History(ctx context.Context, scope autonomy.KillSwitchScope, after uint64, limit int) (out []autonomy.KillSwitchRecord, err error) {
	if r == nil || r.store == nil || scope.Validate() != nil || limit < 1 || limit > 500 {
		return nil, autonomy.ErrInvalid
	}
	err = r.store.with(ctx, func(context.Context) error {
		for _, prev := range r.store.doc.KillHistory {
			if prev.Scope == scope && prev.Revision > after {
				out = append(out, prev)
				if len(out) == limit {
					break
				}
			}
		}
		return nil
	})
	return
}

func (r *Rollouts) Apply(ctx context.Context, cmd autonomy.RolloutCommand) (out autonomy.RolloutRecord, err error) {
	if r == nil || r.store == nil || cmd.Validate() != nil {
		return out, autonomy.ErrInvalid
	}
	s := r.store
	err = s.with(ctx, func(locked context.Context) error {
		for _, prev := range s.doc.RolloutHistory {
			if prev.AuditEventID == cmd.EventID {
				if prev.Config.Scope != cmd.Config.Scope || !sameConfig(prev.Config, cmd.Config.Canonical()) ||
					prev.Actor != cmd.Actor || prev.ReasonCode != cmd.ReasonCode {
					return autonomy.ErrInvalid
				}
				out = prev
				return nil
			}
		}
		for _, prev := range s.doc.KillHistory {
			if prev.AuditEventID == cmd.EventID {
				return autonomy.ErrInvalid
			}
		}
		cur := autonomy.RolloutRecord{Config: autonomy.RolloutConfig{Scope: cmd.Config.Scope}}
		for _, prev := range s.doc.Rollouts {
			if prev.Config.Scope == cmd.Config.Scope {
				cur = prev
				break
			}
		}
		if cur.Revision != cmd.ExpectedRevision || cur.Revision == ^uint64(0) {
			return autonomy.ErrConflict
		}
		out = autonomy.RolloutRecord{
			Config: cmd.Config.Canonical(), Revision: cur.Revision + 1, Actor: cmd.Actor,
			At: time.Now().UTC(), ReasonCode: cmd.ReasonCode, AuditEventID: cmd.EventID,
		}
		s.doc.RolloutHistory = append(s.doc.RolloutHistory, out)
		s.doc.Rollouts = upsertRollout(s.doc.Rollouts, out)
		return s.persist(locked)
	})
	return out, err
}

func (r *Rollouts) Read(ctx context.Context, scope autonomy.RolloutScope) (out autonomy.RolloutRecord, err error) {
	if r == nil || r.store == nil || scope.Validate() != nil {
		return out, autonomy.ErrInvalid
	}
	err = r.store.with(ctx, func(context.Context) error {
		out = autonomy.RolloutRecord{Config: autonomy.RolloutConfig{Scope: scope}}
		for _, prev := range r.store.doc.Rollouts {
			if prev.Config.Scope == scope {
				out = prev
				break
			}
		}
		return nil
	})
	return
}

func (r *Rollouts) ByEvent(ctx context.Context, scope autonomy.RolloutScope, id string) (out autonomy.RolloutRecord, err error) {
	if r == nil || r.store == nil || scope.Validate() != nil || id == "" {
		return out, autonomy.ErrInvalid
	}
	err = r.store.with(ctx, func(context.Context) error {
		for _, prev := range r.store.doc.RolloutHistory {
			if prev.Config.Scope == scope && prev.AuditEventID == id {
				out = prev
				return nil
			}
		}
		return autonomy.ErrNotFound
	})
	return
}

// ScopeByAuditEvent is the recovery lookup used by the rollout Critical Audit reconciler.
func (r *Rollouts) ScopeByAuditEvent(ctx context.Context, eventID string) (out autonomy.RolloutScope, err error) {
	if r == nil || r.store == nil || eventID == "" {
		return out, autonomy.ErrInvalid
	}
	err = r.store.with(ctx, func(context.Context) error {
		for _, record := range r.store.doc.RolloutHistory {
			if record.AuditEventID == eventID {
				out = record.Config.Scope
				return nil
			}
		}
		return autonomy.ErrNotFound
	})
	return
}

func (r *Rollouts) History(ctx context.Context, scope autonomy.RolloutScope, after uint64, limit int) (out []autonomy.RolloutRecord, err error) {
	if r == nil || r.store == nil || scope.Validate() != nil || limit < 1 || limit > 500 {
		return nil, autonomy.ErrInvalid
	}
	err = r.store.with(ctx, func(context.Context) error {
		for _, prev := range r.store.doc.RolloutHistory {
			if prev.Config.Scope == scope && prev.Revision > after {
				out = append(out, prev)
				if len(out) == limit {
					break
				}
			}
		}
		return nil
	})
	return
}

func (o *Observer) Observe(ctx context.Context, scopes []autonomy.KillSwitchScope, rollout autonomy.RolloutScope) (out autonomy.ControlsSnapshot, err error) {
	if o == nil || o.store == nil || len(scopes) == 0 || rollout.Validate() != nil {
		return out, autonomy.ErrInvalid
	}
	err = o.store.with(ctx, func(context.Context) error {
		out.Switches = make([]autonomy.KillSwitchRecord, 0, len(scopes))
		seen := map[string]bool{}
		for _, scope := range scopes {
			if scope.Validate() != nil || seen[scope.Key()] {
				return autonomy.ErrInvalid
			}
			seen[scope.Key()] = true
			rec := autonomy.KillSwitchRecord{Scope: scope}
			for _, stored := range o.store.doc.KillSwitches {
				if stored.Scope == scope {
					rec = stored
					break
				}
			}
			out.Switches = append(out.Switches, rec)
		}
		out.Rollout = autonomy.RolloutRecord{Config: autonomy.RolloutConfig{Scope: rollout}}
		for _, stored := range o.store.doc.Rollouts {
			if stored.Config.Scope == rollout {
				out.Rollout = stored
				break
			}
		}
		if o.store.outcomes == nil {
			return autonomy.ErrUnavailable
		}
		pending, pendingErr := o.store.outcomes.ListPending(ctx, o.store.fallbackAuditOrg, audit.CriticalMaxPending)
		if pendingErr != nil || len(pending) >= audit.CriticalMaxPending {
			return autonomy.ErrUnavailable
		}
		for _, intent := range pending {
			if intent.ResourceType == "autonomy_kill_switch" || intent.ResourceType == "autonomy_rollout" {
				return autonomy.ErrUnavailable
			}
		}
		for _, record := range out.Switches {
			if record.Revision == 0 {
				continue
			}
			orgID := record.Scope.OrganizationID
			if orgID == "" {
				orgID = o.store.fallbackAuditOrg
			}
			outcome, auditErr := o.store.outcomes.GetOutcome(ctx, orgID, record.AuditEventID)
			if auditErr != nil || outcome.EventID != record.AuditEventID ||
				outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != record.Revision {
				return autonomy.ErrUnavailable
			}
		}
		if out.Rollout.Revision > 0 {
			outcome, auditErr := o.store.outcomes.GetOutcome(ctx, out.Rollout.Config.Scope.OrganizationID, out.Rollout.AuditEventID)
			if auditErr != nil || outcome.EventID != out.Rollout.AuditEventID ||
				outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != out.Rollout.Revision {
				return autonomy.ErrUnavailable
			}
		}
		return nil
	})
	return out, err
}

func upsertKill(all []autonomy.KillSwitchRecord, next autonomy.KillSwitchRecord) []autonomy.KillSwitchRecord {
	for i := range all {
		if all[i].Scope == next.Scope {
			all[i] = next
			return all
		}
	}
	return append(all, next)
}

func upsertRollout(all []autonomy.RolloutRecord, next autonomy.RolloutRecord) []autonomy.RolloutRecord {
	for i := range all {
		if all[i].Config.Scope == next.Config.Scope {
			all[i] = next
			return all
		}
	}
	return append(all, next)
}

func sameRollout(a, b autonomy.RolloutRecord) bool {
	return sameConfig(a.Config, b.Config) && a.Revision == b.Revision && a.Actor == b.Actor &&
		a.At.Equal(b.At) && a.ReasonCode == b.ReasonCode && a.AuditEventID == b.AuditEventID
}

func sameConfig(a, b autonomy.RolloutConfig) bool {
	x, errX := json.Marshal(a.Canonical())
	y, errY := json.Marshal(b.Canonical())
	return errX == nil && errY == nil && string(x) == string(y)
}
