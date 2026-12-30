// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filestore provides the standalone Desktop Trigger registry and inbox.
// Source revisions, accepted receipt provenance, leases and terminal handoff records
// share the Phase 3 Revision Coordinator and recoverable filejournal.
package filestore

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/audit"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/filejournal"
	"github.com/24DSO-lab/kubron/internal/trigger"
)

const (
	fileVersion = 1
	fileName    = "trigger-state.json"
	maxFileSize = 16 << 20
	defaultList = 100
	maxList     = 1000
)

type principalReader interface {
	Get(context.Context, identity.PrincipalRef) (identity.Identity, error)
}

type outcomeReader interface {
	GetOutcome(context.Context, string, string) (audit.CriticalOutcome, error)
}

type intentReader interface {
	GetIntent(context.Context, string, string) (audit.CriticalIntent, error)
}

type receiptEntry struct {
	Trigger trigger.Trigger `json:"trigger"`
	Receipt trigger.Receipt `json:"receipt"`
}

type rateWindow struct {
	SourceID    string    `json:"source_id"`
	WindowStart time.Time `json:"window_start"`
	Count       int       `json:"count"`
}

type document struct {
	Version  int              `json:"version"`
	Sources  []trigger.Source `json:"sources"`
	Receipts []receiptEntry   `json:"receipts"`
	Rates    []rateWindow     `json:"rates"`
}

type Store struct {
	mu          sync.Mutex
	coord       *revisioncoord.Coordinator
	journal     *filejournal.Journal
	path        string
	journalPath string
	root        string
	fs          atomicfile.FS
	principals  principalReader
	outcomes    outcomeReader
	intents     intentReader
	clock       func() time.Time
	doc         document
	closed      bool
	poisoned    bool
}

var (
	_ trigger.Registry                    = (*Store)(nil)
	_ trigger.Inbox                       = (*Store)(nil)
	_ trigger.PendingInbox                = (*Store)(nil)
	_ trigger.ReceiptReaderByID           = (*Store)(nil)
	_ trigger.PrincipalProvenanceRegistry = (*Store)(nil)
	_ trigger.SourceMutationRepository    = (*Store)(nil)
)

// Open creates the File Trigger store inside journalRoot. principalReader and outcomes
// must be the same authoritative File identity and Critical Audit readers used by the
// rest of the Phase 3 graph; missing readers make the store unusable.
func Open(root, journalRoot string, coord *revisioncoord.Coordinator,
	principals principalReader, outcomes outcomeReader, intents intentReader) (*Store, error) {
	if root == "" || journalRoot == "" || coord == nil || principals == nil || outcomes == nil || intents == nil {
		return nil, trigger.ErrUnavailable
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, trigger.ErrUnavailable
	}
	absJournalRoot, err := filepath.Abs(journalRoot)
	if err != nil {
		return nil, trigger.ErrUnavailable
	}
	if err := os.MkdirAll(absRoot, 0o700); err != nil {
		return nil, trigger.ErrUnavailable
	}
	path := filepath.Join(absRoot, fileName)
	rel, err := filepath.Rel(absJournalRoot, path)
	if err != nil || rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return nil, trigger.ErrUnavailable
	}
	s := &Store{
		coord: coord, path: path, journalPath: filepath.ToSlash(rel), root: absJournalRoot,
		fs: atomicfile.OS{}, principals: principals, outcomes: outcomes, intents: intents, clock: time.Now,
		doc: document{Version: fileVersion, Sources: []trigger.Source{}, Receipts: []receiptEntry{}, Rates: []rateWindow{}},
	}
	err = coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		journal, err := filejournal.Open(absJournalRoot)
		if err != nil {
			return trigger.ErrUnavailable
		}
		s.journal = journal
		raw, readErr := s.fs.ReadFile(s.path, maxFileSize)
		if errors.Is(readErr, os.ErrNotExist) {
			return s.persist(ctx)
		}
		if readErr != nil || !atomicfile.DecodeStrict(raw, &s.doc) || s.normalize() != nil || validateDoc(s.doc) != nil {
			return trigger.ErrUnavailable
		}
		return nil
	})
	if err != nil {
		return nil, trigger.ErrUnavailable
	}
	return s, nil
}

func (s *Store) JournalRoot() string {
	if s == nil {
		return ""
	}
	return s.root
}

func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	return nil
}

func (s *Store) normalize() error {
	if s == nil || s.doc.Version != fileVersion {
		return trigger.ErrUnavailable
	}
	if s.doc.Sources == nil {
		s.doc.Sources = []trigger.Source{}
	}
	if s.doc.Receipts == nil {
		s.doc.Receipts = []receiptEntry{}
	}
	if s.doc.Rates == nil {
		s.doc.Rates = []rateWindow{}
	}
	return nil
}

func validateDoc(d document) error {
	if d.Version != fileVersion || d.Sources == nil || d.Receipts == nil || d.Rates == nil {
		return trigger.ErrUnavailable
	}
	sourceIDs, keyIDs := map[string]bool{}, map[string]bool{}
	for _, source := range d.Sources {
		if source.Validate() != nil || sourceIDs[source.ID] || keyIDs[source.KeyID] {
			return trigger.ErrUnavailable
		}
		sourceIDs[source.ID], keyIDs[source.KeyID] = true, true
	}
	receiptIDs, receiptKeys := map[string]bool{}, map[string]bool{}
	for _, entry := range d.Receipts {
		t, r := entry.Trigger, entry.Receipt
		if t.Validate() != nil || r.ValidateSnapshot() != nil ||
			r.ID != trigger.ReceiptID(r.OrganizationID, r.SourceID, r.TriggerID) ||
			r.ID == "" || r.PayloadDigest != t.PayloadDigest || r.OrganizationID != t.OrganizationID ||
			r.SourceID != t.SourceID || r.TriggerID != t.TriggerID || r.SourceType != t.SourceType ||
			r.KeyID != t.KeyID || r.SourceRevision != t.SourceRevision || r.EventType != t.EventType ||
			r.EventVersion != t.EventVersion || !r.ObservedAt.Equal(t.ObservedAt) ||
			r.TargetReference != t.TargetReference || r.CorrelationID != t.CorrelationID ||
			!r.CreatedAt.Equal(t.AuthenticatedAt) || r.UpdatedAt.Before(r.CreatedAt) ||
			receiptIDs[r.ID] {
			return trigger.ErrUnavailable
		}
		key := r.OrganizationID + "\x00" + r.SourceID + "\x00" + r.TriggerID
		if receiptKeys[key] {
			return trigger.ErrUnavailable
		}
		receiptIDs[r.ID], receiptKeys[key] = true, true
		switch r.State {
		case trigger.ReceiptAccepted:
			if r.FencingEpoch != 0 || r.LeaseOwner != "" || !r.LeaseUntil.IsZero() {
				return trigger.ErrUnavailable
			}
		case trigger.ReceiptProcessing:
			if r.FencingEpoch == 0 || !identity.ValidID(r.LeaseOwner) || r.LeaseUntil.IsZero() {
				return trigger.ErrUnavailable
			}
		case trigger.ReceiptCompleted:
			if r.FencingEpoch == 0 || r.LeaseOwner != "" || !r.LeaseUntil.IsZero() ||
				!identity.ValidID(r.PlanID) || !trigger.ValidDigest(r.PlanDigest) || !identity.ValidID(r.RunID) {
				return trigger.ErrUnavailable
			}
		case trigger.ReceiptRejected:
			if r.FencingEpoch == 0 || r.LeaseOwner != "" || !r.LeaseUntil.IsZero() ||
				!identity.ValidID(r.ReasonCode) || r.PlanID != "" || r.PlanDigest != "" || r.RunID != "" {
				return trigger.ErrUnavailable
			}
		default:
			return trigger.ErrUnavailable
		}
	}
	rateSources := map[string]bool{}
	for _, rate := range d.Rates {
		if !identity.ValidID(rate.SourceID) || rate.WindowStart.IsZero() || rate.Count < 0 ||
			rateSources[rate.SourceID] {
			return trigger.ErrUnavailable
		}
		rateSources[rate.SourceID] = true
	}
	return nil
}

func (s *Store) read() (document, error) {
	var d document
	raw, err := s.fs.ReadFile(s.path, maxFileSize)
	if err != nil || !atomicfile.DecodeStrict(raw, &d) || d.Version != fileVersion {
		return document{}, trigger.ErrUnavailable
	}
	if d.Sources == nil || d.Receipts == nil || d.Rates == nil {
		return document{}, trigger.ErrUnavailable
	}
	return d, nil
}

func (s *Store) persist(ctx context.Context) error {
	if s == nil || s.journal == nil || s.coord == nil || s.coord.RequireHeld(ctx) != nil ||
		s.closed || s.poisoned || validateDoc(s.doc) != nil {
		return trigger.ErrUnavailable
	}
	raw, err := json.Marshal(s.doc)
	if err != nil || len(raw) > maxFileSize {
		s.poisoned = true
		return trigger.ErrUnavailable
	}
	if _, err := s.coord.Advance(ctx); err != nil {
		s.poisoned = true
		return trigger.ErrUnavailable
	}
	if err := s.journal.Apply([]filejournal.Change{{Path: s.journalPath, Data: raw, Mode: 0o600}}); err != nil {
		s.poisoned = true
		return trigger.ErrUnavailable
	}
	return nil
}

func (s *Store) with(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.coord == nil || ctx == nil || ctx.Err() != nil {
		return trigger.ErrUnavailable
	}
	run := func(locked context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.closed || s.poisoned {
			return trigger.ErrUnavailable
		}
		doc, err := s.read()
		if err != nil || validateDoc(doc) != nil {
			s.poisoned = true
			return trigger.ErrUnavailable
		}
		s.doc = doc
		return fn(locked)
	}
	if s.coord.Held(ctx) {
		return run(ctx)
	}
	if err := s.coord.WithExclusive(ctx, run); err != nil {
		if errors.Is(err, trigger.ErrInvalid) || errors.Is(err, trigger.ErrConflict) ||
			errors.Is(err, trigger.ErrNotFound) || errors.Is(err, trigger.ErrUnauthenticated) ||
			errors.Is(err, trigger.ErrSourceDisabled) || errors.Is(err, trigger.ErrRateLimited) {
			return err
		}
		return trigger.ErrUnavailable
	}
	return nil
}

func cloneSource(source trigger.Source) (trigger.Source, error) {
	raw, err := json.Marshal(source)
	if err != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	var out trigger.Source
	if json.Unmarshal(raw, &out) != nil || out.Validate() != nil {
		return trigger.Source{}, trigger.ErrUnavailable
	}
	return out, nil
}

func (s *Store) GetPrincipalProvenance(ctx context.Context, ref identity.PrincipalRef) (trigger.PrincipalProvenance, error) {
	if s == nil || ref.Kind != identity.PrincipalService || ref.Validate() != nil {
		return trigger.PrincipalProvenance{}, trigger.ErrInvalid
	}
	principal, err := s.principals.Get(ctx, ref)
	if err != nil || principal.Validate() != nil || principal.Ref != ref {
		return trigger.PrincipalProvenance{}, trigger.ErrSourceDisabled
	}
	if !identity.ValidID(principal.LastAuditEventID) {
		return trigger.PrincipalProvenance{}, trigger.ErrSourceDisabled
	}
	outcome, err := s.outcomes.GetOutcome(ctx, ref.OrgID, principal.LastAuditEventID)
	if err != nil || outcome.EventID != principal.LastAuditEventID ||
		outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != principal.Revision {
		return trigger.PrincipalProvenance{}, trigger.ErrSourceDisabled
	}
	return trigger.PrincipalProvenance{State: principal.State, AuditEventID: principal.LastAuditEventID}, nil
}

func (s *Store) verifySourceAudit(ctx context.Context, source trigger.Source) error {
	if s == nil || s.outcomes == nil || source.Validate() != nil {
		return trigger.ErrUnavailable
	}
	outcome, err := s.outcomes.GetOutcome(ctx, source.OrganizationID, source.LastAuditEventID)
	if err != nil || outcome.EventID != source.LastAuditEventID ||
		outcome.Result != audit.CriticalSucceeded || outcome.ResourceRevision != source.Revision {
		return trigger.ErrUnavailable
	}
	return nil
}

func sourceAutonomousReady(source trigger.Source) bool {
	if len(source.TargetBindings) == 0 {
		return false
	}
	for _, event := range source.AllowedEvents {
		candidates := source.Mappings[event.Type+"@"+event.Version]
		if len(candidates) != 1 || !candidates[0].HasStaticPlanMapping() {
			return false
		}
	}
	return true
}

func (s *Store) sourceByKeyLocked(ctx context.Context, keyID string) (trigger.Source, error) {
	for _, source := range s.doc.Sources {
		if source.KeyID != keyID {
			continue
		}
		if source.Validate() != nil {
			return trigger.Source{}, trigger.ErrUnavailable
		}
		if source.State != trigger.SourceEnabled || !sourceAutonomousReady(source) {
			return trigger.Source{}, trigger.ErrSourceDisabled
		}
		if err := s.verifySourceAudit(ctx, source); err != nil {
			return trigger.Source{}, trigger.ErrSourceDisabled
		}
		principal, err := s.GetPrincipalProvenance(ctx, source.Principal)
		if err != nil || principal.State != identity.IdentityActive {
			return trigger.Source{}, trigger.ErrSourceDisabled
		}
		return cloneSource(source)
	}
	return trigger.Source{}, trigger.ErrNotFound
}

func (s *Store) GetSourceByKeyID(ctx context.Context, keyID string) (out trigger.Source, err error) {
	if !identity.ValidID(keyID) {
		return out, trigger.ErrInvalid
	}
	err = s.with(ctx, func(locked context.Context) error {
		var readErr error
		out, readErr = s.sourceByKeyLocked(locked, keyID)
		return readErr
	})
	return
}

func (s *Store) GetSourceForManagement(ctx context.Context, orgID, sourceID string) (out trigger.Source, err error) {
	if !identity.ValidID(orgID) || !identity.ValidID(sourceID) {
		return out, trigger.ErrInvalid
	}
	err = s.with(ctx, func(locked context.Context) error {
		for _, source := range s.doc.Sources {
			if source.OrganizationID == orgID && source.ID == sourceID {
				if err := s.verifySourceAudit(locked, source); err != nil {
					return trigger.ErrUnavailable
				}
				out, err = cloneSource(source)
				return err
			}
		}
		return trigger.ErrNotFound
	})
	return
}

func (s *Store) ListSources(ctx context.Context, orgID string) (out []trigger.Source, err error) {
	if !identity.ValidID(orgID) {
		return nil, trigger.ErrInvalid
	}
	err = s.with(ctx, func(context.Context) error {
		out = make([]trigger.Source, 0)
		for _, source := range s.doc.Sources {
			if source.OrganizationID != orgID {
				continue
			}
			if err := s.verifySourceAudit(ctx, source); err != nil {
				return trigger.ErrUnavailable
			}
			cloned, cloneErr := cloneSource(source)
			if cloneErr != nil {
				return cloneErr
			}
			out = append(out, cloned)
		}
		sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
		return nil
	})
	return
}

func (s *Store) PutSource(ctx context.Context, source trigger.Source, expectedRevision uint64,
	actor identity.ActorRef, mutationID, auditEventID string) (out trigger.Source, err error) {
	if source.Validate() != nil || actor.Validate() != nil || actor.Kind != identity.ActorUser ||
		!identity.ValidID(mutationID) || !identity.ValidID(auditEventID) ||
		source.MutationID != mutationID || source.LastAuditEventID != auditEventID {
		return out, trigger.ErrInvalid
	}
	err = s.with(ctx, func(locked context.Context) error {
		index := -1
		var current trigger.Source
		for i, stored := range s.doc.Sources {
			if stored.KeyID == source.KeyID &&
				(stored.ID != source.ID || stored.OrganizationID != source.OrganizationID) {
				return trigger.ErrConflict
			}
			if stored.ID == source.ID && stored.OrganizationID == source.OrganizationID {
				index, current = i, stored
			}
		}
		if expectedRevision == 0 {
			if index >= 0 || source.Revision != 1 {
				return trigger.ErrConflict
			}
		} else if index < 0 || current.Revision != expectedRevision ||
			expectedRevision == ^uint64(0) || source.Revision != expectedRevision+1 ||
			!source.CreatedAt.Equal(current.CreatedAt) {
			return trigger.ErrConflict
		}
		if index >= 0 && current.State == trigger.SourceRevoked && source.State != trigger.SourceRevoked {
			return trigger.ErrConflict
		}
		digest, digestErr := trigger.MutationDigest(source)
		intent, intentErr := s.intents.GetIntent(locked, source.OrganizationID, auditEventID)
		if digestErr != nil || intentErr != nil || intent.EventID != auditEventID ||
			intent.MutationID != mutationID || intent.RequestDigest != digest ||
			intent.ActorKind != string(actor.Kind) || intent.ActorID != actor.ID ||
			intent.Action != "trigger.source.put" || intent.ResourceType != "trigger_source" ||
			intent.ResourceID != source.ID || intent.ExpectedRevision != expectedRevision {
			return trigger.ErrInvalid
		}
		if index >= 0 {
			if err := s.verifySourceAudit(locked, current); err != nil {
				return trigger.ErrUnavailable
			}
		}
		if source.State == trigger.SourceEnabled {
			if !sourceAutonomousReady(source) {
				return trigger.ErrInvalid
			}
			principal, principalErr := s.GetPrincipalProvenance(locked, source.Principal)
			if principalErr != nil || principal.State != identity.IdentityActive {
				return trigger.ErrInvalid
			}
		}
		cloned, cloneErr := cloneSource(source)
		if cloneErr != nil {
			return cloneErr
		}
		if index >= 0 {
			s.doc.Sources[index] = cloned
		} else {
			s.doc.Sources = append(s.doc.Sources, cloned)
		}
		if err := s.persist(locked); err != nil {
			return err
		}
		out = cloned
		return nil
	})
	return
}

func (s *Store) findReceipt(orgID, sourceID, triggerID string) (int, receiptEntry, error) {
	for i, entry := range s.doc.Receipts {
		r := entry.Receipt
		if r.OrganizationID == orgID && r.SourceID == sourceID && r.TriggerID == triggerID {
			return i, entry, nil
		}
	}
	return -1, receiptEntry{}, trigger.ErrNotFound
}

func (s *Store) sourceMatchesReceipt(ctx context.Context, receipt trigger.Receipt) error {
	source, err := s.sourceByKeyLocked(ctx, receipt.KeyID)
	if err != nil {
		return trigger.ErrSourceDisabled
	}
	digest, err := source.MappingDigest()
	if err != nil || source.OrganizationID != receipt.OrganizationID || source.ID != receipt.SourceID ||
		source.SourceType != receipt.SourceType || source.KeyID != receipt.KeyID ||
		source.Revision != receipt.SourceRevision || digest != receipt.MappingDigest ||
		source.Principal != receipt.SourcePrincipal || source.MutationID != receipt.SourceMutationID ||
		source.LastAuditEventID != receipt.SourceAuditID {
		return trigger.ErrSourceDisabled
	}
	principal, err := s.GetPrincipalProvenance(ctx, receipt.SourcePrincipal)
	if err != nil || principal.State != identity.IdentityActive ||
		principal.AuditEventID != receipt.SourcePrincipalAuditID {
		return trigger.ErrSourceDisabled
	}
	return nil
}

func (s *Store) Accept(ctx context.Context, event trigger.Trigger) (out trigger.Receipt, err error) {
	if event.Validate() != nil {
		return out, trigger.ErrInvalid
	}
	limited := false
	err = s.with(ctx, func(locked context.Context) error {
		if _, existing, readErr := s.findReceipt(event.OrganizationID, event.SourceID, event.TriggerID); readErr == nil {
			if existing.Receipt.PayloadDigest != event.PayloadDigest {
				return trigger.ErrConflict
			}
			out = existing.Receipt
			out.Replay = true
			return nil
		}
		source, sourceErr := s.sourceByKeyLocked(locked, event.KeyID)
		if sourceErr != nil || source.ID != event.SourceID || source.OrganizationID != event.OrganizationID ||
			source.SourceType != event.SourceType || source.Revision != event.SourceRevision {
			return trigger.ErrUnauthenticated
		}
		allowed := false
		for _, candidate := range source.AllowedEvents {
			if candidate.Type == event.EventType && candidate.Version == event.EventVersion {
				allowed = true
				break
			}
		}
		if !allowed {
			return trigger.ErrInvalid
		}
		mappingDigest, digestErr := source.MappingDigest()
		if digestErr != nil {
			return trigger.ErrUnavailable
		}
		principal, principalErr := s.GetPrincipalProvenance(locked, source.Principal)
		if principalErr != nil || principal.State != identity.IdentityActive {
			return trigger.ErrSourceDisabled
		}
		now := s.now().UTC()
		window := now.Truncate(time.Minute)
		rateIndex := -1
		for i, rate := range s.doc.Rates {
			if rate.SourceID == source.ID {
				rateIndex = i
				break
			}
		}
		count := 1
		if rateIndex >= 0 && s.doc.Rates[rateIndex].WindowStart.Equal(window) {
			count = s.doc.Rates[rateIndex].Count + 1
			s.doc.Rates[rateIndex].Count = count
		} else if rateIndex >= 0 {
			s.doc.Rates[rateIndex] = rateWindow{SourceID: source.ID, WindowStart: window, Count: count}
		} else {
			s.doc.Rates = append(s.doc.Rates, rateWindow{SourceID: source.ID, WindowStart: window, Count: count})
		}
		if count > source.RateLimitPerMinute {
			limited = true
			return s.persist(locked)
		}
		out = trigger.Receipt{
			ID:             trigger.ReceiptID(event.OrganizationID, event.SourceID, event.TriggerID),
			OrganizationID: event.OrganizationID, SourceID: event.SourceID, TriggerID: event.TriggerID,
			PayloadDigest: event.PayloadDigest, State: trigger.ReceiptAccepted,
			CreatedAt: event.AuthenticatedAt.UTC(), UpdatedAt: event.AuthenticatedAt.UTC(),
			SourceType: source.SourceType, KeyID: source.KeyID, SourceRevision: source.Revision,
			MappingDigest: mappingDigest, SourcePrincipal: source.Principal,
			SourceMutationID: source.MutationID, SourceAuditID: source.LastAuditEventID,
			SourcePrincipalAuditID: principal.AuditEventID, EventType: event.EventType, EventVersion: event.EventVersion,
			ObservedAt: event.ObservedAt.UTC(), TargetReference: event.TargetReference, CorrelationID: event.CorrelationID,
		}
		if out.ValidateSnapshot() != nil {
			return trigger.ErrInvalid
		}
		s.doc.Receipts = append(s.doc.Receipts, receiptEntry{Trigger: event, Receipt: out})
		return s.persist(locked)
	})
	if err != nil {
		return trigger.Receipt{}, err
	}
	if limited {
		return trigger.Receipt{}, trigger.ErrRateLimited
	}
	return out, nil
}

func (s *Store) Get(ctx context.Context, orgID, sourceID, triggerID string) (out trigger.Receipt, err error) {
	if !identity.ValidID(orgID) || !identity.ValidID(sourceID) || !identity.ValidID(triggerID) {
		return out, trigger.ErrInvalid
	}
	err = s.with(ctx, func(context.Context) error {
		_, entry, readErr := s.findReceipt(orgID, sourceID, triggerID)
		if readErr != nil {
			return readErr
		}
		out = entry.Receipt
		return nil
	})
	return
}

func (s *Store) Lookup(ctx context.Context, event trigger.Trigger) (out trigger.Receipt, err error) {
	if event.Validate() != nil {
		return out, trigger.ErrInvalid
	}
	out, err = s.Get(ctx, event.OrganizationID, event.SourceID, event.TriggerID)
	if err != nil {
		return out, err
	}
	if out.PayloadDigest != event.PayloadDigest {
		return trigger.Receipt{}, trigger.ErrConflict
	}
	return out, nil
}

func (s *Store) GetReceiptByID(ctx context.Context, orgID, receiptID string) (out trigger.Receipt, err error) {
	if !identity.ValidID(orgID) || !identity.ValidID(receiptID) {
		return out, trigger.ErrInvalid
	}
	err = s.with(ctx, func(context.Context) error {
		for _, entry := range s.doc.Receipts {
			if entry.Receipt.OrganizationID == orgID && entry.Receipt.ID == receiptID {
				out = entry.Receipt
				return nil
			}
		}
		return trigger.ErrNotFound
	})
	return
}

// ListReceiptsBySource возвращает все receipts для заданного источника, от новых к старым.
func (s *Store) ListReceiptsBySource(ctx context.Context, orgID, sourceID string, limit int) (out []trigger.Receipt, err error) {
	if !identity.ValidID(orgID) || !identity.ValidID(sourceID) {
		return nil, trigger.ErrInvalid
	}
	if limit <= 0 {
		limit = defaultList
	}
	if limit > maxList {
		limit = maxList
	}
	err = s.with(ctx, func(context.Context) error {
		out = make([]trigger.Receipt, 0)
		for i := len(s.doc.Receipts) - 1; i >= 0; i-- {
			r := s.doc.Receipts[i].Receipt
			if r.OrganizationID == orgID && r.SourceID == sourceID {
				out = append(out, r)
				if len(out) == limit {
					break
				}
			}
		}
		return nil
	})
	return
}

func (s *Store) ListPending(ctx context.Context, limit int) (out []trigger.Receipt, err error) {
	if limit <= 0 {
		limit = defaultList
	}
	if limit > maxList {
		limit = maxList
	}
	err = s.with(ctx, func(context.Context) error {
		now := s.now().UTC()
		for _, entry := range s.doc.Receipts {
			r := entry.Receipt
			if r.State == trigger.ReceiptAccepted ||
				(r.State == trigger.ReceiptProcessing && !r.LeaseUntil.After(now)) {
				out = append(out, r)
			}
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].CreatedAt.Equal(out[j].CreatedAt) {
				return out[i].ID < out[j].ID
			}
			return out[i].CreatedAt.Before(out[j].CreatedAt)
		})
		if len(out) > limit {
			out = out[:limit]
		}
		return nil
	})
	return
}

func (s *Store) Claim(ctx context.Context, orgID, sourceID, triggerID, worker string, lease time.Duration) (out trigger.Receipt, err error) {
	if !identity.ValidID(orgID) || !identity.ValidID(sourceID) || !identity.ValidID(triggerID) ||
		!identity.ValidID(worker) || lease <= 0 || lease > 5*time.Minute {
		return out, trigger.ErrInvalid
	}
	err = s.with(ctx, func(locked context.Context) error {
		index, entry, readErr := s.findReceipt(orgID, sourceID, triggerID)
		if readErr != nil {
			return readErr
		}
		r := entry.Receipt
		// Claim is the durable fencing boundary, not the authorization decision. A
		// disabled/revoked/changed Source must still be claimable so the worker can
		// record a terminal rejection under this epoch instead of leaving it pending
		// forever. ProcessingContext performs the authoritative Source check before
		// any Plan/Run operation.
		now := s.now().UTC()
		if r.State != trigger.ReceiptAccepted &&
			!(r.State == trigger.ReceiptProcessing && !r.LeaseUntil.After(now)) {
			return trigger.ErrConflict
		}
		if r.FencingEpoch == ^uint64(0) {
			return trigger.ErrUnavailable
		}
		r.State = trigger.ReceiptProcessing
		r.LeaseOwner = worker
		r.LeaseUntil = now.Add(lease)
		r.FencingEpoch++
		r.UpdatedAt = now
		if r.ValidateSnapshot() != nil {
			return trigger.ErrUnavailable
		}
		entry.Receipt = r
		s.doc.Receipts[index] = entry
		if err := s.persist(locked); err != nil {
			return err
		}
		out = r
		return nil
	})
	return
}

func (s *Store) Complete(ctx context.Context, orgID, sourceID, triggerID, worker string,
	epoch uint64, planID, planDigest, runID string) (trigger.Receipt, error) {
	if !identity.ValidID(orgID) || !identity.ValidID(sourceID) || !identity.ValidID(triggerID) ||
		!identity.ValidID(worker) || epoch == 0 || !identity.ValidID(planID) ||
		!trigger.ValidDigest(planDigest) || !identity.ValidID(runID) {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	return s.finish(ctx, orgID, sourceID, triggerID, worker, epoch, trigger.ReceiptCompleted, "", planID, planDigest, runID)
}

func (s *Store) Reject(ctx context.Context, orgID, sourceID, triggerID, worker string,
	epoch uint64, reason string) (trigger.Receipt, error) {
	if !identity.ValidID(reason) {
		return trigger.Receipt{}, trigger.ErrInvalid
	}
	return s.finish(ctx, orgID, sourceID, triggerID, worker, epoch, trigger.ReceiptRejected, reason, "", "", "")
}

func (s *Store) finish(ctx context.Context, orgID, sourceID, triggerID, worker string,
	epoch uint64, state trigger.ReceiptState, reason, planID, planDigest, runID string) (out trigger.Receipt, err error) {
	err = s.with(ctx, func(locked context.Context) error {
		index, entry, readErr := s.findReceipt(orgID, sourceID, triggerID)
		if readErr != nil {
			return readErr
		}
		r := entry.Receipt
		if state == trigger.ReceiptCompleted {
			if err := s.sourceMatchesReceipt(locked, r); err != nil {
				return err
			}
		}
		if r.State == state {
			if state == trigger.ReceiptCompleted && r.PlanID == planID && r.PlanDigest == planDigest && r.RunID == runID ||
				state == trigger.ReceiptRejected && r.ReasonCode == reason {
				out = r
				return nil
			}
			return trigger.ErrConflict
		}
		now := s.now().UTC()
		if r.State != trigger.ReceiptProcessing || r.LeaseOwner != worker ||
			r.FencingEpoch != epoch || !r.LeaseUntil.After(now) {
			return trigger.ErrConflict
		}
		r.State, r.UpdatedAt = state, now
		r.LeaseOwner, r.LeaseUntil = "", time.Time{}
		r.ReasonCode, r.PlanID, r.PlanDigest, r.RunID = reason, planID, planDigest, runID
		if validateReceiptState(r) != nil {
			return trigger.ErrInvalid
		}
		entry.Receipt = r
		s.doc.Receipts[index] = entry
		if err := s.persist(locked); err != nil {
			return err
		}
		out = r
		return nil
	})
	return
}

func validateReceiptState(r trigger.Receipt) error {
	if r.ValidateSnapshot() != nil {
		return trigger.ErrInvalid
	}
	switch r.State {
	case trigger.ReceiptCompleted:
		if r.FencingEpoch == 0 || !identity.ValidID(r.PlanID) || !trigger.ValidDigest(r.PlanDigest) || !identity.ValidID(r.RunID) {
			return trigger.ErrInvalid
		}
	case trigger.ReceiptRejected:
		if r.FencingEpoch == 0 || !identity.ValidID(r.ReasonCode) || r.PlanID != "" || r.PlanDigest != "" || r.RunID != "" {
			return trigger.ErrInvalid
		}
	default:
		return trigger.ErrInvalid
	}
	return nil
}

func (s *Store) now() time.Time {
	if s != nil && s.clock != nil {
		return s.clock().UTC()
	}
	return time.Now().UTC()
}
