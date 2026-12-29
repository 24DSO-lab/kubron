// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filestore is the durable File implementation of the Phase 3 Plan repositories.
// Plan and tenant-scoped idempotency records are committed by one filejournal transaction.
package filestore

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/store/filejournal"
)

const formatVersion = 2

func validFormatVersion(version int) bool { return version == 1 || version == formatVersion }

type revisionValidator interface {
	ValidateRevisionVector(context.Context, plan.OwnerScope, plan.RevisionVector) error
}

// autonomousCommitValidator rechecks receipt/source/processor/authorization provenance
// while the shared Phase 3 revision fence is held around the Plan+idempotency journal commit.
type autonomousCommitValidator interface {
	ValidateAutonomousPlan(context.Context, plan.AutonomousCommitRequest) error
}

type Options struct {
	Clock func() time.Time
}

type Store struct {
	root                      string
	coord                     *revisioncoord.Coordinator
	journal                   *filejournal.Journal
	revisions                 revisionValidator
	autonomousCommitValidator autonomousCommitValidator
	now                       func() time.Time
	mu                        sync.Mutex
	poisoned                  atomic.Bool
}

type draftDoc struct {
	Version int          `json:"version"`
	Drafts  []plan.Draft `json:"drafts"`
}
type planDoc struct {
	Version int         `json:"version"`
	Plans   []plan.Plan `json:"plans"`
}
type idemDoc struct {
	Version int           `json:"version"`
	Records []idempotency `json:"records"`
}
type approvalDoc struct {
	Version int              `json:"version"`
	Streams []approvalStream `json:"streams"`
}
type idempotency struct {
	Owner         plan.OwnerScope `json:"owner"`
	Key           string          `json:"key"`
	RequestDigest string          `json:"request_digest"`
	PlanID        string          `json:"plan_id"`
	AuditEventID  string          `json:"audit_event_id"`
}
type approvalStream struct {
	Owner  plan.OwnerScope      `json:"owner"`
	PlanID string               `json:"plan_id"`
	Events []plan.ApprovalEvent `json:"events"`
}
type approvalIdemDoc struct {
	Version int            `json:"version"`
	Records []approvalIdem `json:"records"`
}
type approvalIdem struct {
	Owner         plan.OwnerScope `json:"owner"`
	Key           string          `json:"key"`
	RequestDigest string          `json:"request_digest"`
	EventID       string          `json:"event_id"`
	PlanID        string          `json:"plan_id"`
}

var _ plan.DraftRepository = (*Store)(nil)
var _ plan.CommitRepository = (*Store)(nil)
var _ plan.AutonomousCommitRepository = (*Store)(nil)

// Open initializes the journal and completes recovery before the repository is returned.
// A coordinator and revision validator are mandatory: without them CommitPlan fails closed.
func Open(root string, coordinator *revisioncoord.Coordinator, validator revisionValidator, options Options) (*Store, error) {
	if coordinator == nil || validator == nil {
		return nil, plan.ErrUnavailable
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, plan.ErrUnavailable
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, plan.ErrUnavailable
	}
	j, err := filejournal.Open(abs)
	if err != nil {
		return nil, plan.ErrUnavailable
	}
	now := options.Clock
	if now == nil {
		now = time.Now
	}
	s := &Store{root: abs, coord: coordinator, journal: j, revisions: validator, now: now}
	initial := map[string]string{
		"drafts.json":               `{"version":2,"drafts":[]}`,
		"plans.json":                `{"version":2,"plans":[]}`,
		"idempotency.json":          `{"version":2,"records":[]}`,
		"approvals.json":            `{"version":2,"streams":[]}`,
		"approval-idempotency.json": `{"version":2,"records":[]}`,
	}
	changes := make([]filejournal.Change, 0, len(initial))
	for name, contents := range initial {
		path := filepath.Join(abs, name)
		info, err := os.Lstat(path)
		if errors.Is(err, os.ErrNotExist) {
			changes = append(changes, filejournal.Change{Path: name, Data: []byte(contents), Mode: 0o600})
		} else if err != nil || !info.Mode().IsRegular() {
			return nil, plan.ErrUnavailable
		}
	}
	if len(changes) > 0 {
		if err := coordinator.WithExclusive(context.Background(), func(context.Context) error { return j.Apply(changes) }); err != nil {
			return nil, plan.ErrUnavailable
		}
	}
	if err := coordinator.WithExclusive(context.Background(), func(context.Context) error {
		return s.validateState()
	}); err != nil {
		return nil, plan.ErrUnavailable
	}
	return s, nil
}

func ownerKey(owner plan.OwnerScope) string {
	return string(owner.Kind) + "\x00" + owner.OrganizationID + "\x00" + owner.TeamID
}

func ownerPlanKey(owner plan.OwnerScope, id string) string {
	return ownerKey(owner) + "\x00" + id
}

// validateState verifies cross-file invariants after journal recovery and before the
// repository is exposed. A syntactically valid but semantically inconsistent document
// is not treated as an empty or partially usable store.
func (s *Store) validateState() error {
	var drafts draftDoc
	var plans planDoc
	var idem idemDoc
	var approvals approvalDoc
	var approvalIdem approvalIdemDoc
	if err := readJSON(s.path("drafts.json"), &drafts); err != nil {
		return plan.ErrUnavailable
	}
	if err := readJSON(s.path("plans.json"), &plans); err != nil {
		return plan.ErrUnavailable
	}
	if err := readJSON(s.path("idempotency.json"), &idem); err != nil {
		return plan.ErrUnavailable
	}
	if err := readJSON(s.path("approvals.json"), &approvals); err != nil {
		return plan.ErrUnavailable
	}
	if err := readJSON(s.path("approval-idempotency.json"), &approvalIdem); err != nil {
		return plan.ErrUnavailable
	}
	if !validFormatVersion(drafts.Version) || !validFormatVersion(plans.Version) || !validFormatVersion(idem.Version) ||
		!validFormatVersion(approvals.Version) || !validFormatVersion(approvalIdem.Version) {
		return plan.ErrUnavailable
	}

	draftIDs := make(map[string]bool, len(drafts.Drafts))
	for _, draft := range drafts.Drafts {
		if draft.Validate() != nil {
			return plan.ErrUnavailable
		}
		key := ownerPlanKey(draft.Owner, draft.ID)
		if draftIDs[key] {
			return plan.ErrUnavailable
		}
		draftIDs[key] = true
	}

	plansByOwnerID := make(map[string]plan.Plan, len(plans.Plans))
	plansByID := make(map[string]bool, len(plans.Plans))
	for _, p := range plans.Plans {
		if p.Validate() != nil || plansByID[p.ID] {
			return plan.ErrUnavailable
		}
		plansByID[p.ID] = true
		plansByOwnerID[ownerPlanKey(p.Owner, p.ID)] = p
	}

	idempotencyKeys := make(map[string]bool, len(idem.Records))
	idempotencyPlans := make(map[string]bool, len(idem.Records))
	for _, record := range idem.Records {
		if record.Owner.Validate() != nil {
			return plan.ErrUnavailable
		}
		key := ownerKey(record.Owner) + "\x00" + record.Key
		p, ok := plansByOwnerID[ownerPlanKey(record.Owner, record.PlanID)]
		if !validKey(record.Key) || !validDigest(record.RequestDigest) || !validID(record.PlanID) ||
			!validID(record.AuditEventID) || idempotencyKeys[key] || idempotencyPlans[record.PlanID] ||
			!ok || p.AuditEventID != record.AuditEventID {
			return plan.ErrUnavailable
		}
		idempotencyKeys[key] = true
		idempotencyPlans[record.PlanID] = true
	}
	if len(idempotencyPlans) != len(plans.Plans) {
		return plan.ErrUnavailable
	}

	streamsByKey := make(map[string]approvalStream, len(approvals.Streams))
	eventIDs := make(map[string]bool)
	for _, stream := range approvals.Streams {
		if stream.Owner.Validate() != nil || !validID(stream.PlanID) || len(stream.Events) == 0 {
			return plan.ErrUnavailable
		}
		key := ownerPlanKey(stream.Owner, stream.PlanID)
		p, ok := plansByOwnerID[key]
		if !ok || streamsByKey[key].PlanID != "" {
			return plan.ErrUnavailable
		}
		for _, event := range stream.Events {
			if plan.ValidateApprovalForPlan(p, event) != nil || eventIDs[event.ID] {
				return plan.ErrUnavailable
			}
			eventIDs[event.ID] = true
		}
		// Validate the historical append-only transition sequence independently
		// of today's clock; expired Plans must remain readable for audit/history.
		if _, err := plan.EffectiveApproval(p, stream.Events, p.CommittedAt); err != nil {
			return plan.ErrUnavailable
		}
		streamsByKey[key] = stream
	}

	approvalKeys := make(map[string]bool, len(approvalIdem.Records))
	approvalEvents := make(map[string]bool, len(approvalIdem.Records))
	for _, record := range approvalIdem.Records {
		if record.Owner.Validate() != nil || !validKey(record.Key) || !validDigest(record.RequestDigest) ||
			!validID(record.PlanID) || !validID(record.EventID) {
			return plan.ErrUnavailable
		}
		key := ownerKey(record.Owner) + "\x00" + record.Key
		eventKey := ownerPlanKey(record.Owner, record.PlanID) + "\x00" + record.EventID
		if approvalKeys[key] || approvalEvents[eventKey] {
			return plan.ErrUnavailable
		}
		stream, ok := streamsByKey[ownerPlanKey(record.Owner, record.PlanID)]
		if !ok {
			return plan.ErrUnavailable
		}
		found := false
		for _, event := range stream.Events {
			if event.ID == record.EventID {
				found = true
				break
			}
		}
		if !found {
			return plan.ErrUnavailable
		}
		approvalKeys[key] = true
		approvalEvents[eventKey] = true
	}
	if len(approvalEvents) != len(eventIDs) {
		return plan.ErrUnavailable
	}
	return nil
}

func (s *Store) with(ctx context.Context, fn func(context.Context) error) error {
	if s == nil || s.coord == nil || s.journal == nil {
		return plan.ErrUnavailable
	}
	if s.coord.Held(ctx) {
		if s.poisoned.Load() {
			return plan.ErrUnavailable
		}
		return fn(ctx)
	}
	err := s.coord.WithExclusive(ctx, func(locked context.Context) error {
		if s.poisoned.Load() {
			return plan.ErrUnavailable
		}
		return fn(locked)
	})
	if errors.Is(err, context.Canceled) {
		return plan.ErrUnavailable
	}
	return err
}

// SetAutonomousCommitValidator installs the mandatory transaction-fenced proof for
// trigger-backed Plan commits. It is a startup-only dependency; absence denies Autonomous.
func (s *Store) SetAutonomousCommitValidator(validator interface {
	ValidateAutonomousPlan(context.Context, plan.AutonomousCommitRequest) error
}) error {
	if s == nil || validator == nil {
		return plan.ErrUnavailable
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.poisoned.Load() {
		return plan.ErrUnavailable
	}
	// Worker composition may be retried after a lease expires or a late dependency
	// becomes available. Preserve the first trusted validator; never replace the
	// authority already guarding durable Autonomous Plan commits.
	if s.autonomousCommitValidator != nil {
		return nil
	}
	s.autonomousCommitValidator = validator
	return nil
}

// CommitAutonomousPlan is the File/Desktop counterpart of the PostgreSQL transaction
// boundary. The validator and CommitPlan run under the same shared revision fence, and
// CommitPlan journals the Plan and idempotency record together. It deliberately refuses
// Autonomous writes until a production validator has been composed.
func (s *Store) CommitAutonomousPlan(ctx context.Context, req plan.AutonomousCommitRequest) (plan.CommitReceipt, error) {
	if s == nil || req.Plan.Validate() != nil ||
		req.Plan.Payload.Autonomous == nil ||
		req.Plan.Payload.Provenance.TriggerKind != plan.TriggerKindAutonomous {
		return plan.CommitReceipt{}, plan.ErrInvalid
	}
	var out plan.CommitReceipt
	err := s.with(ctx, func(locked context.Context) error {
		s.mu.Lock()
		validator := s.autonomousCommitValidator
		s.mu.Unlock()
		if validator == nil {
			return plan.ErrUnavailable
		}
		if err := validator.ValidateAutonomousPlan(locked, req); err != nil {
			return err
		}
		var err error
		out, err = s.CommitPlan(locked, req.CommitRequest)
		return err
	})
	if err != nil {
		return plan.CommitReceipt{}, err
	}
	return out, nil
}

func (s *Store) path(name string) string { return filepath.Join(s.root, name) }

func readJSON[T any](path string, dst *T) error {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return plan.ErrUnavailable
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return plan.ErrUnavailable
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(dst); err != nil {
		return plan.ErrUnavailable
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return plan.ErrUnavailable
	}
	return nil
}
func marshal(v any) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, plan.ErrUnavailable
	}
	return b, nil
}
func validID(v string) bool {
	if v == "" || len(v) > 128 {
		return false
	}
	for i, r := range v {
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
func validKey(v string) bool {
	if v == "" || len(v) > 128 {
		return false
	}
	return !strings.ContainsAny(v, "/\\\x00")
}
func validDigest(v string) bool {
	if len(v) != 71 || !strings.HasPrefix(v, "sha256:") {
		return false
	}
	_, err := hex.DecodeString(v[7:])
	return err == nil
}
func sameOwner(a, b plan.OwnerScope) bool { return a.Equal(b) }

func (s *Store) CreateDraft(ctx context.Context, d plan.Draft) error {
	return s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if err := d.Validate(); err != nil {
			return err
		}
		var doc draftDoc
		if err := readJSON(s.path("drafts.json"), &doc); err != nil {
			return err
		}
		if doc.Version == 0 {
			doc.Version = formatVersion
		}
		if !validFormatVersion(doc.Version) {
			return plan.ErrUnavailable
		}
		for _, old := range doc.Drafts {
			if old.ID == d.ID && sameOwner(old.Owner, d.Owner) {
				return plan.ErrConflict
			}
		}
		doc.Drafts = append(doc.Drafts, d)
		b, err := marshal(doc)
		if err != nil {
			return err
		}
		if err := s.journal.Apply([]filejournal.Change{{Path: "drafts.json", Data: b, Mode: 0o600}}); err != nil {
			s.poisoned.Store(true)
			return plan.ErrUnavailable
		}
		return nil
	})
}
func (s *Store) GetDraft(ctx context.Context, owner plan.OwnerScope, id string) (out plan.Draft, err error) {
	err = s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var doc draftDoc
		if err := readJSON(s.path("drafts.json"), &doc); err != nil {
			return err
		}
		if !validFormatVersion(doc.Version) {
			return plan.ErrUnavailable
		}
		for _, d := range doc.Drafts {
			if d.ID == id && sameOwner(d.Owner, owner) {
				out = d
				return nil
			}
		}
		return plan.ErrNotFound
	})
	return
}
func (s *Store) UpdateDraft(ctx context.Context, owner plan.OwnerScope, id string, expected uint64, next plan.Draft) (out plan.Draft, err error) {
	err = s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var doc draftDoc
		if err := readJSON(s.path("drafts.json"), &doc); err != nil {
			return err
		}
		if !validFormatVersion(doc.Version) {
			return plan.ErrUnavailable
		}
		found := false
		for i, d := range doc.Drafts {
			if d.ID == id && sameOwner(d.Owner, owner) {
				if d.Revision != expected {
					return plan.ErrConflict
				}
				if !sameOwner(next.Owner, owner) || next.ID != id || next.Revision != expected+1 {
					return plan.ErrInvalid
				}
				if err := next.Validate(); err != nil {
					return err
				}
				doc.Drafts[i] = next
				out = next
				found = true
				break
			}
		}
		if !found {
			return plan.ErrNotFound
		}
		b, err := marshal(doc)
		if err != nil {
			return err
		}
		if err := s.journal.Apply([]filejournal.Change{{Path: "drafts.json", Data: b, Mode: 0o600}}); err != nil {
			s.poisoned.Store(true)
			return plan.ErrUnavailable
		}
		return nil
	})
	return
}

func (s *Store) CommitPlan(ctx context.Context, req plan.CommitRequest) (out plan.CommitReceipt, err error) {
	err = s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !validKey(req.IdempotencyKey) || !validDigest(req.RequestDigest) || !sameOwner(req.Owner, req.Plan.Owner) || req.AuditEventID != req.Plan.AuditEventID {
			return plan.ErrInvalid
		}
		if err := req.Plan.Validate(); err != nil {
			return err
		}
		expectedBytes, _ := json.Marshal(req.ExpectedRevisions)
		planBytes, _ := json.Marshal(req.Plan.Payload.Revisions)
		if !bytes.Equal(expectedBytes, planBytes) {
			return plan.ErrConflict
		}
		var plans planDoc
		var keys idemDoc
		if err := readJSON(s.path("plans.json"), &plans); err != nil {
			return err
		}
		if err := readJSON(s.path("idempotency.json"), &keys); err != nil {
			return err
		}
		if !validFormatVersion(plans.Version) || !validFormatVersion(keys.Version) {
			return plan.ErrUnavailable
		}
		for _, r := range keys.Records {
			if sameOwner(r.Owner, req.Owner) && r.Key == req.IdempotencyKey {
				if r.RequestDigest != req.RequestDigest {
					return plan.ErrConflict
				}
				for _, p := range plans.Plans {
					if p.ID == r.PlanID && sameOwner(p.Owner, req.Owner) {
						out = plan.CommitReceipt{Plan: p, AuditEventID: r.AuditEventID, RequestDigest: r.RequestDigest, Replayed: true}
						return nil
					}
				}
				return plan.ErrUnavailable
			}
		}
		if err := s.revisions.ValidateRevisionVector(ctx, req.Owner, req.ExpectedRevisions); err != nil {
			return err
		}
		for _, p := range plans.Plans {
			if p.ID == req.Plan.ID {
				return plan.ErrConflict
			}
		}
		plans.Plans = append(plans.Plans, req.Plan)
		keys.Records = append(keys.Records, idempotency{Owner: req.Owner, Key: req.IdempotencyKey, RequestDigest: req.RequestDigest, PlanID: req.Plan.ID, AuditEventID: req.AuditEventID})
		pb, e := marshal(plans)
		if e != nil {
			return e
		}
		kb, e := marshal(keys)
		if e != nil {
			return e
		}
		if e = s.journal.Apply([]filejournal.Change{{Path: "plans.json", Data: pb, Mode: 0o600}, {Path: "idempotency.json", Data: kb, Mode: 0o600}}); e != nil {
			s.poisoned.Store(true)
			return plan.ErrUnavailable
		}
		out = plan.CommitReceipt{Plan: req.Plan, AuditEventID: req.AuditEventID, RequestDigest: req.RequestDigest}
		return nil
	})
	return
}
func (s *Store) GetCommitByIdempotency(ctx context.Context, owner plan.OwnerScope, key string) (out plan.CommitReceipt, err error) {
	err = s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var keys idemDoc
		var plans planDoc
		if err := readJSON(s.path("idempotency.json"), &keys); err != nil {
			return err
		}
		if err := readJSON(s.path("plans.json"), &plans); err != nil {
			return err
		}
		if !validFormatVersion(keys.Version) || !validFormatVersion(plans.Version) {
			return plan.ErrUnavailable
		}
		for _, r := range keys.Records {
			if sameOwner(r.Owner, owner) && r.Key == key {
				for _, p := range plans.Plans {
					if p.ID == r.PlanID && sameOwner(p.Owner, owner) {
						out = plan.CommitReceipt{Plan: p, AuditEventID: r.AuditEventID, RequestDigest: r.RequestDigest, Replayed: true}
						return nil
					}
				}
				return plan.ErrUnavailable
			}
		}
		return plan.ErrNotFound
	})
	return
}
func (s *Store) GetPlan(ctx context.Context, owner plan.OwnerScope, id string) (out plan.Plan, err error) {
	err = s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var doc planDoc
		if err := readJSON(s.path("plans.json"), &doc); err != nil {
			return err
		}
		if !validFormatVersion(doc.Version) {
			return plan.ErrUnavailable
		}
		for _, p := range doc.Plans {
			if p.ID == id && sameOwner(p.Owner, owner) {
				out = p
				return nil
			}
		}
		return plan.ErrNotFound
	})
	return
}
func (s *Store) GetApprovalByIdempotency(ctx context.Context, owner plan.OwnerScope, key string) (out plan.ApprovalReceipt, err error) {
	err = s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var idem approvalIdemDoc
		var streams approvalDoc
		if err := readJSON(s.path("approval-idempotency.json"), &idem); err != nil {
			return err
		}
		if err := readJSON(s.path("approvals.json"), &streams); err != nil {
			return err
		}
		if !validFormatVersion(idem.Version) || !validFormatVersion(streams.Version) {
			return plan.ErrUnavailable
		}
		for _, r := range idem.Records {
			if sameOwner(r.Owner, owner) && r.Key == key {
				for _, st := range streams.Streams {
					if st.PlanID == r.PlanID && sameOwner(st.Owner, owner) {
						for _, e := range st.Events {
							if e.ID == r.EventID {
								out = plan.ApprovalReceipt{Event: e, RequestDigest: r.RequestDigest}
								return nil
							}
						}
					}
				}
				return plan.ErrUnavailable
			}
		}
		return plan.ErrNotFound
	})
	return
}
func (s *Store) AppendApproval(ctx context.Context, owner plan.OwnerScope, key, digest string, event plan.ApprovalEvent) (out plan.ApprovalReceipt, err error) {
	err = s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		if !validKey(key) || !validDigest(digest) || !sameOwner(owner, event.Owner) {
			return plan.ErrInvalid
		}
		var plans planDoc
		var streams approvalDoc
		var idem approvalIdemDoc
		if err := readJSON(s.path("plans.json"), &plans); err != nil {
			return err
		}
		if err := readJSON(s.path("approvals.json"), &streams); err != nil {
			return err
		}
		if err := readJSON(s.path("approval-idempotency.json"), &idem); err != nil {
			return err
		}
		if !validFormatVersion(plans.Version) || !validFormatVersion(streams.Version) || !validFormatVersion(idem.Version) {
			return plan.ErrUnavailable
		}
		for _, r := range idem.Records {
			if sameOwner(r.Owner, owner) && r.Key == key {
				if r.RequestDigest != digest {
					return plan.ErrConflict
				}
				for _, st := range streams.Streams {
					if st.PlanID == r.PlanID && sameOwner(st.Owner, owner) {
						for _, e := range st.Events {
							if e.ID == r.EventID {
								out = plan.ApprovalReceipt{Event: e, RequestDigest: digest}
								return nil
							}
						}
					}
				}
				return plan.ErrUnavailable
			}
		}
		var committed *plan.Plan
		for i := range plans.Plans {
			if plans.Plans[i].ID == event.PlanID && sameOwner(plans.Plans[i].Owner, owner) {
				committed = &plans.Plans[i]
				break
			}
		}
		if committed == nil || plan.ValidateApprovalForPlan(*committed, event) != nil {
			return plan.ErrApproval
		}
		idx := -1
		for i := range streams.Streams {
			if streams.Streams[i].PlanID == event.PlanID && sameOwner(streams.Streams[i].Owner, owner) {
				idx = i
				break
			}
		}
		var events []plan.ApprovalEvent
		for _, stream := range streams.Streams {
			for _, existing := range stream.Events {
				if existing.ID == event.ID {
					return plan.ErrConflict
				}
			}
		}
		if idx >= 0 {
			events = append(events, streams.Streams[idx].Events...)
		}
		now := s.now()
		if event.Decision == plan.DecisionRevoke {
			var target *plan.ApprovalEvent
			transitioned := map[string]bool{}
			for i := range events {
				e := events[i]
				if e.ID == event.RevokesEventID {
					copy := e
					target = &copy
				}
				if e.Decision == plan.DecisionRevoke || e.Decision == plan.DecisionExpire {
					transitioned[e.RevokesEventID] = true
				}
			}
			if target == nil || target.Decision != plan.DecisionApprove || target.PlanID != event.PlanID || target.PlanDigest != event.PlanDigest || !sameOwner(target.Owner, event.Owner) || transitioned[target.ID] || (!target.ExpiresAt.IsZero() && !now.Before(target.ExpiresAt)) || !now.Before(committed.Payload.Expiry.CommitExpiresAt) || (!committed.Payload.Expiry.ApprovalExpiresAt.IsZero() && !now.Before(committed.Payload.Expiry.ApprovalExpiresAt)) {
				return plan.ErrApproval
			}
		}
		if !event.ExpiresAt.IsZero() && !now.Before(event.ExpiresAt) {
			return plan.ErrApproval
		}
		events = append(events, event)
		if idx < 0 {
			streams.Streams = append(streams.Streams, approvalStream{Owner: owner, PlanID: event.PlanID, Events: events})
		} else {
			streams.Streams[idx].Events = events
		}
		idem.Records = append(idem.Records, approvalIdem{Owner: owner, Key: key, RequestDigest: digest, EventID: event.ID, PlanID: event.PlanID})
		sb, e := marshal(streams)
		if e != nil {
			return e
		}
		ib, e := marshal(idem)
		if e != nil {
			return e
		}
		if e = s.journal.Apply([]filejournal.Change{{Path: "approvals.json", Data: sb, Mode: 0o600}, {Path: "approval-idempotency.json", Data: ib, Mode: 0o600}}); e != nil {
			s.poisoned.Store(true)
			return plan.ErrUnavailable
		}
		out = plan.ApprovalReceipt{Event: event, RequestDigest: digest}
		return nil
	})
	return
}
func (s *Store) ListApprovals(ctx context.Context, owner plan.OwnerScope, planID string) (out []plan.ApprovalEvent, err error) {
	err = s.with(ctx, func(ctx context.Context) error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var doc approvalDoc
		if err := readJSON(s.path("approvals.json"), &doc); err != nil {
			return err
		}
		if !validFormatVersion(doc.Version) {
			return plan.ErrUnavailable
		}
		for _, st := range doc.Streams {
			if st.PlanID == planID && sameOwner(st.Owner, owner) {
				out = append([]plan.ApprovalEvent(nil), st.Events...)
				return nil
			}
		}
		out = []plan.ApprovalEvent{}
		return nil
	})
	return
}
