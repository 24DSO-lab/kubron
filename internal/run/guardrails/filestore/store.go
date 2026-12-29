// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filestore is a single-process reference adapter for the budget contract.
// It is not an Autonomous execution authority and makes no multi-process/HA claim.
package filestore

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/24DSO-lab/kubron/internal/autonomy"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
	"github.com/24DSO-lab/kubron/internal/run/guardrails"
	"github.com/24DSO-lab/kubron/internal/store/atomicfile"
	"github.com/24DSO-lab/kubron/internal/store/filejournal"
)

const (
	fileName    = "budget-ledger.json"
	fileVersion = 1
	maxFileSize = 64 << 20
)

type Options struct {
	Clock       func() time.Time
	FS          atomicfile.FS
	JournalRoot string // when set, use the data-root journal shared with Run persistence
}
type Store struct {
	path        string
	journalPath string
	journalRoot string
	coord       *revisioncoord.Coordinator
	fs          atomicfile.FS
	writer      atomicfile.Writer
	journal     *filejournal.Journal
	poisoned    bool
}

type frequencyRecord struct {
	Key          string    `json:"key"`
	LastAdmitted time.Time `json:"last_admitted"`
	BudgetID     string    `json:"budget_id"`
	Revision     uint64    `json:"revision"`
}
type document struct {
	Version      int                                `json:"version"`
	Reservations []guardrails.Reservation           `json:"reservations"`
	Transitions  []guardrails.ReservationTransition `json:"transitions"`
	Frequencies  []frequencyRecord                  `json:"frequencies"`
}

func Open(dir string, coord *revisioncoord.Coordinator, options Options) (*Store, error) {
	if dir == "" || coord == nil {
		return nil, guardrails.ErrUnavailable
	}
	fs := options.FS
	if fs == nil {
		fs = atomicfile.OS{}
	}
	if fs.MkdirAll(dir) != nil {
		return nil, guardrails.ErrUnavailable
	}
	now := options.Clock
	if now == nil {
		now = time.Now
	}
	_ = now // injected clock is carried by commands; the adapter never samples wall time itself.
	s := &Store{path: filepath.Join(dir, fileName), coord: coord, fs: fs, writer: atomicfile.Writer{FS: fs}}
	journalRoot := ""
	if options.JournalRoot != "" {
		var err error
		journalRoot, err = filepath.Abs(options.JournalRoot)
		if err != nil {
			return nil, guardrails.ErrUnavailable
		}
		statePath, err := filepath.Abs(s.path)
		if err != nil {
			return nil, guardrails.ErrUnavailable
		}
		rel, err := filepath.Rel(journalRoot, statePath)
		if err != nil || rel == "." || rel == ".." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return nil, guardrails.ErrUnavailable
		}
		s.journalPath = filepath.ToSlash(rel)
		s.journalRoot = journalRoot
	} else {
		atomicfile.CleanTemps(fs, dir)
	}
	err := coord.WithExclusive(context.Background(), func(ctx context.Context) error {
		if journalRoot != "" {
			journal, err := filejournal.Open(journalRoot)
			if err != nil {
				return guardrails.ErrUnavailable
			}
			s.journal = journal
		}
		_, err := fs.ReadFile(s.path, maxFileSize)
		if errors.Is(err, os.ErrNotExist) {
			return s.write(document{Version: fileVersion, Reservations: []guardrails.Reservation{}, Transitions: []guardrails.ReservationTransition{}, Frequencies: []frequencyRecord{}})
		}
		if err != nil {
			return guardrails.ErrUnavailable
		}
		_, err = s.read()
		return err
	})
	if err != nil {
		return nil, guardrails.ErrUnavailable
	}
	return s, nil
}

// JournalRoot reports the canonical root used for shared multi-file transactions.
func (s *Store) JournalRoot() string {
	if s == nil {
		return ""
	}
	return s.journalRoot
}

func (s *Store) Reserve(ctx context.Context, cmd guardrails.ReservationCommand) (guardrails.ReservationReceipt, error) {
	if s == nil || cmd.Validate() != nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	targetDigest, err := cmd.Target.Digest()
	if err != nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	var receipt guardrails.ReservationReceipt
	err = s.coord.WithExclusive(ctx, func(locked context.Context) error {
		doc, err := s.read()
		if err != nil {
			return err
		}
		keys := make([]guardrails.ReservationKey, 0, len(cmd.Charges))
		for _, charge := range cmd.Charges {
			key := cmd.KeyBase
			key.Action = cmd.Action
			key.TargetDigest = targetDigest
			key.Owner = charge.Rule.Owner
			key.BudgetID = charge.Rule.ID
			key.BudgetRevision = charge.Rule.Revision
			key.Dimension = charge.Rule.Dimension
			keys = append(keys, key)
		}
		existing := 0
		for _, key := range keys {
			if find(doc.Reservations, key) >= 0 {
				existing++
			}
		}
		if existing > 0 {
			if existing != len(keys) {
				return guardrails.ErrUnavailable
			}
			for _, key := range keys {
				i := find(doc.Reservations, key)
				got := doc.Reservations[i]
				if got.Action != cmd.Action || got.PolicyRevision != cmd.PolicyRevision || got.Amount != cmd.Charges[len(receipt.Reservations)].Amount || got.TargetDigest != targetDigest || got.Rule != cmd.Charges[len(receipt.Reservations)].Rule || !got.Window.StartUTC.Equal(cmd.Charges[len(receipt.Reservations)].Window.StartUTC) || !got.Window.EndUTC.Equal(cmd.Charges[len(receipt.Reservations)].Window.EndUTC) || got.Window.TimeZone != cmd.Charges[len(receipt.Reservations)].Window.TimeZone || got.Window.TzdataID != cmd.Charges[len(receipt.Reservations)].Window.TzdataID {
					return guardrails.ErrConflict
				}
				receipt.Reservations = append(receipt.Reservations, got)
			}
			receipt.Replayed = true
			guardrails.SortReservations(receipt.Reservations)
			return nil
		}
		for i, charge := range cmd.Charges {
			if err := checkAllowance(doc, charge, keys[i], cmd.At); err != nil {
				return err
			}
		}
		for i, charge := range cmd.Charges {
			key := keys[i]
			id, err := newID()
			if err != nil {
				return guardrails.ErrUnavailable
			}
			targetDigest := cmdTargetDigest(charge.TargetDigest, targetDigest)
			state := guardrails.ReservationReserved
			charged := charge.Rule.Dimension != autonomy.BudgetConcurrentRuns && charge.Rule.Dimension != autonomy.BudgetActionAttempts
			if charged {
				state = guardrails.ReservationConsumed
			}
			reservation := guardrails.Reservation{ID: id, Key: key, Rule: charge.Rule, Action: cmd.Action, TargetDigest: targetDigest, PolicyRevision: cmd.PolicyRevision, Amount: charge.Amount, Window: charge.Window, State: state, Charged: charged, CreatedAt: cmd.At.UTC(), UpdatedAt: cmd.At.UTC(), AuditRef: cmd.AuditRef}
			doc.Reservations = append(doc.Reservations, reservation)
			doc.Transitions = append(doc.Transitions, guardrails.ReservationTransition{ReservationID: id, From: "", To: state, At: cmd.At.UTC(), EvidenceRef: cmd.AuditRef, ReasonCode: "budget_reserved"})
			if charge.Rule.Dimension == autonomy.BudgetMinimumInterval {
				doc.Frequencies = upsertFrequency(doc.Frequencies, frequencyRecord{Key: charge.Frequency.Key(), LastAdmitted: cmd.At.UTC(), BudgetID: charge.Rule.ID, Revision: charge.Rule.Revision})
			}
			receipt.Reservations = append(receipt.Reservations, reservation)
		}
		guardrails.SortReservations(receipt.Reservations)
		if _, err := s.coord.Advance(locked); err != nil {
			return guardrails.ErrUnavailable
		}
		return s.write(doc)
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapError(err)
	}
	return receipt, nil
}

// PrepareDispatchConsume builds the Budget ledger replacement for an atomic dispatch.
// The caller MUST hold this store's shared Revision Coordinator exclusively and include the
// returned change in the same filejournal.Apply as the Run/Step/Attempt and receipt changes.
// This method never writes independently; a crash is recovered by the shared data-root journal.
func (s *Store) PrepareDispatchConsume(ctx context.Context, keys []guardrails.ReservationKey, at time.Time, evidenceRef string) (filejournal.Change, []string, error) {
	if s == nil || ctx == nil || s.coord == nil || s.journal == nil || s.journalPath == "" || s.coord.RequireHeld(ctx) != nil ||
		len(keys) == 0 || at.IsZero() || evidenceRef == "" {
		return filejournal.Change{}, nil, guardrails.ErrInvalid
	}
	doc, err := s.read()
	if err != nil {
		return filejournal.Change{}, nil, err
	}
	seen := make(map[string]bool, len(keys))
	indices := make([]int, 0, len(keys))
	refs := make([]string, 0, len(keys))
	for _, key := range keys {
		if key.Validate() != nil || key.Dimension != autonomy.BudgetActionAttempts || seen[key.Digest()] {
			return filejournal.Change{}, nil, guardrails.ErrInvalid
		}
		seen[key.Digest()] = true
		i := find(doc.Reservations, key)
		if i < 0 {
			return filejournal.Change{}, nil, guardrails.ErrNotFound
		}
		reservation := doc.Reservations[i]
		if reservation.State != guardrails.ReservationReserved || reservation.Charged || at.Before(reservation.UpdatedAt) {
			return filejournal.Change{}, nil, guardrails.ErrConflict
		}
		indices = append(indices, i)
		refs = append(refs, reservation.ID)
	}
	for _, i := range indices {
		reservation := doc.Reservations[i]
		doc.Reservations[i].State = guardrails.ReservationConsumed
		doc.Reservations[i].Charged = true
		doc.Reservations[i].UpdatedAt = at.UTC()
		doc.Transitions = append(doc.Transitions, guardrails.ReservationTransition{
			ReservationID: reservation.ID, From: reservation.State, To: guardrails.ReservationConsumed,
			At: at.UTC(), EvidenceRef: evidenceRef, ReasonCode: "dispatch_boundary_committed",
		})
	}
	if err := validateDocument(doc); err != nil {
		return filejournal.Change{}, nil, guardrails.ErrUnavailable
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return filejournal.Change{}, nil, guardrails.ErrUnavailable
	}
	return filejournal.Change{Path: s.journalPath, Data: raw, Mode: 0o600}, refs, nil
}

func (s *Store) Get(ctx context.Context, keys []guardrails.ReservationKey) (guardrails.ReservationReceipt, error) {
	if s == nil || len(keys) == 0 {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	var out guardrails.ReservationReceipt
	err := s.coord.WithExclusive(ctx, func(context.Context) error {
		doc, err := s.read()
		if err != nil {
			return err
		}
		for _, key := range keys {
			if key.Validate() != nil {
				return guardrails.ErrInvalid
			}
			i := find(doc.Reservations, key)
			if i < 0 {
				return guardrails.ErrNotFound
			}
			out.Reservations = append(out.Reservations, doc.Reservations[i])
		}
		guardrails.SortReservations(out.Reservations)
		return nil
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapError(err)
	}
	return out, nil
}

func (s *Store) Settle(ctx context.Context, cmd guardrails.SettlementCommand) (guardrails.ReservationReceipt, error) {
	if s == nil || cmd.Validate() != nil {
		return guardrails.ReservationReceipt{}, guardrails.ErrInvalid
	}
	var out guardrails.ReservationReceipt
	err := s.coord.WithExclusive(ctx, func(locked context.Context) error {
		doc, err := s.read()
		if err != nil {
			return err
		}
		indices := make([]int, 0, len(cmd.Keys))
		for _, key := range cmd.Keys {
			if key.Validate() != nil {
				return guardrails.ErrInvalid
			}
			i := find(doc.Reservations, key)
			if i < 0 {
				return guardrails.ErrNotFound
			}
			indices = append(indices, i)
		}
		for _, i := range indices {
			r := doc.Reservations[i]
			if cmd.At.Before(r.UpdatedAt) {
				return guardrails.ErrInvalid
			}
			_, ok := nextState(r, cmd)
			if !ok {
				return guardrails.ErrConflict
			}
		}
		for _, i := range indices {
			r := doc.Reservations[i]
			next, _ := nextState(r, cmd)
			if next == r.State {
				out.Reservations = append(out.Reservations, r)
				continue
			}
			doc.Reservations[i].State = next
			if r.Key.Dimension == autonomy.BudgetActionAttempts && (cmd.Kind == guardrails.SettlementDispatchCommitted || cmd.Kind == guardrails.SettlementUnknown || cmd.Kind == guardrails.SettlementReconciledDispatched || cmd.Kind == guardrails.SettlementReconciledNotDispatched) {
				doc.Reservations[i].Charged = true
			}
			if r.Key.Dimension == autonomy.BudgetConcurrentRuns && cmd.Kind == guardrails.SettlementRunTerminal {
				doc.Reservations[i].Charged = false
			}
			doc.Reservations[i].UpdatedAt = cmd.At.UTC()
			doc.Transitions = append(doc.Transitions, guardrails.ReservationTransition{ReservationID: r.ID, From: r.State, To: next, At: cmd.At.UTC(), EvidenceRef: cmd.EvidenceRef, ReasonCode: string(cmd.Kind)})
			out.Reservations = append(out.Reservations, doc.Reservations[i])
		}
		if _, err := s.coord.Advance(locked); err != nil {
			return guardrails.ErrUnavailable
		}
		return s.write(doc)
	})
	if err != nil {
		return guardrails.ReservationReceipt{}, mapError(err)
	}
	guardrails.SortReservations(out.Reservations)
	return out, nil
}

func nextState(r guardrails.Reservation, cmd guardrails.SettlementCommand) (guardrails.ReservationState, bool) {
	switch cmd.Kind {
	case guardrails.SettlementDispatchCommitted:
		if r.Key.Dimension == autonomy.BudgetActionAttempts && (r.State == guardrails.ReservationReserved || r.State == guardrails.ReservationConsumed) {
			return guardrails.ReservationConsumed, true
		}
	case guardrails.SettlementPreDispatchBlocked:
		if r.Key.Dimension == autonomy.BudgetActionAttempts && (r.State == guardrails.ReservationReserved || r.State == guardrails.ReservationReleased) {
			return guardrails.ReservationReleased, true
		}
	case guardrails.SettlementUnknown:
		if (r.Key.Dimension == autonomy.BudgetActionAttempts || r.Key.Dimension == autonomy.BudgetConcurrentRuns) && (r.State == guardrails.ReservationReserved || r.State == guardrails.ReservationHeldUnknown) {
			return guardrails.ReservationHeldUnknown, true
		}
	case guardrails.SettlementReconciledDispatched:
		if r.State == guardrails.ReservationHeldUnknown || r.State == guardrails.ReservationConsumed {
			return guardrails.ReservationConsumed, true
		}
	case guardrails.SettlementReconciledNotDispatched:
		if r.Key.Dimension == autonomy.BudgetActionAttempts && (r.State == guardrails.ReservationHeldUnknown || r.State == guardrails.ReservationReleased) {
			return guardrails.ReservationReleased, true
		}
	case guardrails.SettlementRunTerminal:
		if r.Key.Dimension == autonomy.BudgetConcurrentRuns && (r.State == guardrails.ReservationReserved || r.State == guardrails.ReservationHeldUnknown || r.State == guardrails.ReservationConsumed || r.State == guardrails.ReservationReleased) {
			return guardrails.ReservationReleased, true
		}
	}
	return r.State, false
}

func cmdTargetDigest(chargeDigest, commandDigest string) string {
	if chargeDigest != "" {
		return chargeDigest
	}
	return commandDigest
}

func checkAllowance(doc document, c guardrails.BudgetCharge, key guardrails.ReservationKey, at time.Time) error {
	var used uint64
	targets := map[string]bool{}
	for _, r := range doc.Reservations {
		if r.Key.BudgetID != key.BudgetID || r.Key.BudgetRevision != key.BudgetRevision || r.Key.Owner != key.Owner || r.Key.Dimension != key.Dimension {
			continue
		}
		if c.Rule.Window.Kind != autonomy.BudgetWindowNone && (!r.Window.StartUTC.Equal(c.Window.StartUTC) || !r.Window.EndUTC.Equal(c.Window.EndUTC)) {
			continue
		}
		switch key.Dimension {
		case autonomy.BudgetUniqueTargets:
			if r.Charged {
				targets[r.TargetDigest] = true
			}
		case autonomy.BudgetBlastRadius, autonomy.BudgetMinimumInterval:
			continue
		case autonomy.BudgetConcurrentRuns:
			if r.State != guardrails.ReservationReleased {
				used += r.Amount
			}
		case autonomy.BudgetActionAttempts:
			if r.Charged || r.State == guardrails.ReservationReserved {
				used += r.Amount
			}
		default:
			if r.Charged {
				used += r.Amount
			}
		}
	}
	switch key.Dimension {
	case autonomy.BudgetBlastRadius:
		if c.Amount > c.Rule.Limit {
			return guardrails.ErrExhausted
		}
	case autonomy.BudgetUniqueTargets:
		if !targets[c.TargetDigest] && uint64(len(targets))+c.Amount > c.Rule.Limit {
			return guardrails.ErrExhausted
		}
	case autonomy.BudgetMinimumInterval:
		for _, f := range doc.Frequencies {
			if f.Key == c.Frequency.Key() && f.BudgetID == c.Rule.ID && f.Revision == c.Rule.Revision && at.Sub(f.LastAdmitted) < c.Rule.Window.Duration {
				return guardrails.ErrExhausted
			}
		}
	default:
		if used+c.Amount > c.Rule.Limit {
			return guardrails.ErrExhausted
		}
	}
	return nil
}

func upsertFrequency(xs []frequencyRecord, v frequencyRecord) []frequencyRecord {
	for i := range xs {
		if xs[i].Key == v.Key && xs[i].BudgetID == v.BudgetID && xs[i].Revision == v.Revision {
			xs[i] = v
			return xs
		}
	}
	return append(xs, v)
}
func find(xs []guardrails.Reservation, key guardrails.ReservationKey) int {
	for i := range xs {
		if xs[i].Key == key {
			return i
		}
	}
	return -1
}
func newID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
func (s *Store) read() (document, error) {
	if s.poisoned || (s.journal == nil && s.writer.Poisoned()) {
		return document{}, guardrails.ErrUnavailable
	}
	raw, err := s.fs.ReadFile(s.path, maxFileSize)
	if err != nil {
		return document{}, guardrails.ErrUnavailable
	}
	var d document
	if !atomicfile.DecodeStrict(raw, &d) || d.Version != fileVersion || d.Reservations == nil || d.Transitions == nil || d.Frequencies == nil || validateDocument(d) != nil {
		return document{}, guardrails.ErrUnavailable
	}
	return d, nil
}
func (s *Store) write(d document) error {
	raw, err := json.Marshal(d)
	if err != nil {
		return guardrails.ErrUnavailable
	}
	if s.journal != nil {
		if err := s.journal.Apply([]filejournal.Change{{Path: s.journalPath, Data: raw, Mode: 0o600}}); err != nil {
			s.poisoned = true
			return guardrails.ErrUnavailable
		}
		return nil
	}
	if !s.writer.Replace(s.path, raw) {
		return guardrails.ErrUnavailable
	}
	return nil
}
func mapError(err error) error {
	switch {
	case errors.Is(err, guardrails.ErrInvalid):
		return guardrails.ErrInvalid
	case errors.Is(err, guardrails.ErrExhausted):
		return guardrails.ErrExhausted
	case errors.Is(err, guardrails.ErrConflict):
		return guardrails.ErrConflict
	case errors.Is(err, guardrails.ErrNotFound):
		return guardrails.ErrNotFound
	default:
		return guardrails.ErrUnavailable
	}
}

var _ guardrails.BudgetRepository = (*Store)(nil)

func validateDocument(d document) error {
	seen := map[string]bool{}
	for _, r := range d.Reservations {
		if r.ID == "" || r.Key.Validate() != nil || r.Rule.Validate() != nil || r.Action.Validate() != nil || r.Amount == 0 || r.CreatedAt.IsZero() || r.UpdatedAt.Before(r.CreatedAt) || r.AuditRef == "" {
			return guardrails.ErrUnavailable
		}
		if r.State != guardrails.ReservationReserved && r.State != guardrails.ReservationConsumed && r.State != guardrails.ReservationReleased && r.State != guardrails.ReservationHeldUnknown {
			return guardrails.ErrUnavailable
		}
		k := r.Key.Digest()
		if seen[k] {
			return guardrails.ErrUnavailable
		}
		seen[k] = true
	}
	for _, tr := range d.Transitions {
		if tr.ReservationID == "" || tr.At.IsZero() || tr.To == "" {
			return guardrails.ErrUnavailable
		}
	}
	for _, f := range d.Frequencies {
		if f.Key == "" || f.BudgetID == "" || f.Revision == 0 || f.LastAdmitted.IsZero() {
			return guardrails.ErrUnavailable
		}
	}
	return nil
}
