// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filestore is the file implementation of credential.CredentialStore for the desktop and for a
// server without PostgreSQL. Records are kept in one JSON file (mode 0600) with encrypted secrets; every
// write replaces the file atomically.
//
// Writers are serialized per file path inside the process and across processes with a lock file, so two
// Store values over the same path never lose an update.
package filestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

const (
	// formatVersion is the version of a file that holds legacy (user/team) records only: it stays byte-compatible
	// with every earlier release, which can still read and rewrite it.
	formatVersion = 1
	// formatVersionPrincipal is written as soon as the file holds a technical (ScopePrincipal) record. A release that
	// does not know technical records refuses such a file (unsupported format version) instead of reading it and
	// rewriting it without the principal and binding fields of those records: a downgrade fails closed.
	formatVersionPrincipal = 2
	lockTimeout            = 5 * time.Second
	lockStale              = 30 * time.Second
)

type doc struct {
	Version int   `json:"version"`
	Records []rec `json:"records"`
}

type rec struct {
	ClusterID string     `json:"clusterId"`
	Scope     string     `json:"scope"`
	OwnerID   string     `json:"ownerId"`
	Kind      string     `json:"kind"`
	Principal string     `json:"principal,omitempty"`
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	Version   int64      `json:"version"`
	UpdatedAt time.Time  `json:"updatedAt"`
	KeyID     string     `json:"keyId"`
	EncFormat string     `json:"encFormat"`
	SecretEnc []byte     `json:"secretEnc"`

	// Technical (ScopePrincipal) records only. omitempty keeps legacy records byte-identical to earlier releases.
	PrincipalKind    string `json:"principalKind,omitempty"`
	PrincipalID      string `json:"principalId,omitempty"`
	PrincipalOrgID   string `json:"principalOrgId,omitempty"`
	PrincipalTeamID  string `json:"principalTeamId,omitempty"`
	BindingID        string `json:"bindingId,omitempty"`
	LastAuditEventID string `json:"lastAuditEventId,omitempty"`
}

func (r rec) key() credential.Key {
	return credential.Key{ClusterID: r.ClusterID, Scope: credential.Scope(r.Scope), OwnerID: r.OwnerID,
		Principal: identity.PrincipalRef{Kind: identity.PrincipalKind(r.PrincipalKind), ID: r.PrincipalID,
			OrgID: r.PrincipalOrgID, TeamID: r.PrincipalTeamID},
		BindingID: r.BindingID}
}

func (r rec) meta() credential.Meta {
	return credential.Meta{Key: r.key(), Kind: credential.Kind(r.Kind), Principal: r.Principal,
		ExpiresAt: r.ExpiresAt, Version: r.Version, UpdatedAt: r.UpdatedAt, KeyID: r.KeyID, EncFormat: r.EncFormat,
		LastAuditEventID: r.LastAuditEventID}
}

func (r rec) isPrincipal() bool { return credential.Scope(r.Scope) == credential.ScopePrincipal }

var pathLocks sync.Map // absolute path -> *sync.Mutex

// Store implements credential.CredentialStore on a file.
type Store struct {
	coord  *revisioncoord.Coordinator
	path   string
	sealer *credential.Sealer
	now    func() time.Time
}

var (
	_ credential.CredentialStore = (*Store)(nil)
	_ credential.PrincipalStore  = (*Store)(nil)
)

// Option configures the File store.
type Option func(*Store)

// WithRevisionCoordinator injects the shared per-store security revision fence.
func WithRevisionCoordinator(c *revisioncoord.Coordinator) Option {
	return func(s *Store) { s.coord = c }
}

// New returns a Store that keeps its data in path. The directory is created with mode 0700.
func New(path string, sealer *credential.Sealer, options ...Option) (*Store, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve credentials file path: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0o700); err != nil {
		return nil, fmt.Errorf("create credentials directory: %w", err)
	}
	st := &Store{path: abs, sealer: sealer, now: time.Now, coord: revisioncoord.New()}
	for _, option := range options {
		option(st)
	}
	return st, nil
}

func (s *Store) withCoordinator(ctx context.Context, fn func(context.Context) error) error {
	err := s.coord.WithExclusive(ctx, fn)
	if errors.Is(err, context.Canceled) {
		return fmt.Errorf("%w: %w", revisioncoord.ErrUnavailable, err)
	}
	return err
}

func (s *Store) load() (doc, error) {
	raw, err := retryWindows(func() ([]byte, error) { return os.ReadFile(s.path) })
	if errors.Is(err, fs.ErrNotExist) {
		return doc{Version: formatVersion}, nil
	}
	if err != nil {
		return doc{}, fmt.Errorf("read credentials file: %w", err)
	}
	var d doc
	if err := json.Unmarshal(raw, &d); err != nil {
		return doc{}, errors.New("the credentials file is damaged")
	}
	if d.Version != formatVersion && d.Version != formatVersionPrincipal {
		return doc{}, errors.New("the credentials file has an unsupported format version")
	}
	return d, nil
}

func (s *Store) save(ctx context.Context, d doc) error {
	if _, err := s.coord.Advance(ctx); err != nil {
		return revisioncoord.ErrUnavailable
	}
	d.Version = formatVersion
	for _, r := range d.Records {
		if r.isPrincipal() {
			d.Version = formatVersionPrincipal
			break
		}
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(s.path), ".credentials-*.tmp")
	if err != nil {
		return fmt.Errorf("write credentials file: %w", err)
	}
	name := tmp.Name()
	ok := false
	defer func() {
		if !ok {
			_ = os.Remove(name)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil && !isWindowsChmod(err) {
		_ = tmp.Close()
		return fmt.Errorf("write credentials file: %w", err)
	}
	if _, err := tmp.Write(raw); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write credentials file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write credentials file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("write credentials file: %w", err)
	}
	if _, err := retryWindows(func() (struct{}, error) { return struct{}{}, os.Rename(name, s.path) }); err != nil {
		return fmt.Errorf("write credentials file: %w", err)
	}
	ok = true
	if d, err := os.Open(filepath.Dir(s.path)); err == nil { // make the rename durable (best effort)
		_ = d.Sync()
		_ = d.Close()
	}
	return nil
}

func isWindowsChmod(error) bool { return os.PathSeparator == '\\' }

// retryWindows repeats a file operation for a short while on Windows. There a rename over a file that
// another process (or another Store instance) has open for reading fails with a sharing violation or
// "access denied", and a read that races a rename fails the same way; both pass within milliseconds.
// Elsewhere the operation runs once. A missing file is returned at once (the caller handles it).
func retryWindows[T any](op func() (T, error)) (T, error) {
	v, err := op()
	if err == nil || runtime.GOOS != "windows" || errors.Is(err, fs.ErrNotExist) {
		return v, err
	}
	deadline := time.Now().Add(2 * time.Second)
	for delay := time.Millisecond; time.Now().Before(deadline); delay = min(delay*2, 50*time.Millisecond) {
		time.Sleep(delay)
		if v, err = op(); err == nil || errors.Is(err, fs.ErrNotExist) {
			return v, err
		}
	}
	return v, err
}

// lock serializes writers of the same file: a mutex inside the process and a lock file between processes.
func (s *Store) lock(ctx context.Context) (func(), error) {
	mu, _ := pathLocks.LoadOrStore(s.path, &sync.Mutex{})
	m := mu.(*sync.Mutex)
	m.Lock()
	lockPath := s.path + ".lock"
	deadline := time.Now().Add(lockTimeout)
	for {
		f, err := os.OpenFile(lockPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			_ = f.Close()
			return func() { _ = os.Remove(lockPath); m.Unlock() }, nil
		}
		if !errors.Is(err, fs.ErrExist) {
			m.Unlock()
			return nil, fmt.Errorf("lock credentials file: %w", err)
		}
		if fi, serr := os.Stat(lockPath); serr == nil && time.Since(fi.ModTime()) > lockStale {
			_ = os.Remove(lockPath) // left behind by a crashed process
			continue
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			m.Unlock()
			return nil, errors.New("the credentials file is locked by another process")
		}
		select {
		case <-ctx.Done():
		case <-time.After(10 * time.Millisecond):
		}
	}
}

func (s *Store) find(d doc, k credential.Key) int {
	return slices.IndexFunc(d.Records, func(r rec) bool { return r.key() == k })
}

// Get implements credential.CredentialStore.
func (s *Store) Get(ctx context.Context, k credential.Key) (credential.Record, error) {
	if s.coord == nil {
		return credential.Record{}, revisioncoord.ErrUnavailable
	}
	if !s.coord.Held(ctx) {
		var out credential.Record
		err := s.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = s.Get(locked, k); return err })
		return out, err
	}
	if err := k.ValidateAny(); err != nil {
		return credential.Record{}, err
	}
	d, err := s.load()
	if err != nil {
		return credential.Record{}, err
	}
	i := s.find(d, k)
	if i < 0 {
		return credential.Record{}, credential.ErrNotFound
	}
	plain, err := s.sealer.Open(k, d.Records[i].SecretEnc, d.Records[i].KeyID, d.Records[i].EncFormat)
	if err != nil {
		return credential.Record{}, err
	}
	return credential.Record{Meta: d.Records[i].meta(), Secret: plain}, nil
}

// Put implements credential.CredentialStore.
func (s *Store) Put(ctx context.Context, r credential.Record, expected int64) (credential.Meta, error) {
	if s.coord == nil {
		return credential.Meta{}, revisioncoord.ErrUnavailable
	}
	if !s.coord.Held(ctx) {
		var out credential.Meta
		err := s.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = s.Put(locked, r, expected); return err })
		return out, err
	}
	if err := r.ValidateAny(); err != nil {
		return credential.Meta{}, err
	}
	blob, keyID, err := s.sealer.Seal(r.Key, r.Secret)
	if err != nil {
		return credential.Meta{}, err
	}
	unlock, err := s.lock(ctx)
	if err != nil {
		return credential.Meta{}, err
	}
	defer unlock()
	d, err := s.load()
	if err != nil {
		return credential.Meta{}, err
	}
	i := s.find(d, r.Key)
	next := rec{ClusterID: r.ClusterID, Scope: string(r.Scope), OwnerID: r.OwnerID, Kind: string(r.Kind),
		Principal: r.Principal, ExpiresAt: r.ExpiresAt, KeyID: keyID, EncFormat: credential.EncEnvelopeV1, SecretEnc: blob,
		UpdatedAt: s.now().UTC().Truncate(time.Microsecond), LastAuditEventID: r.LastAuditEventID}
	if r.Scope == credential.ScopePrincipal {
		next.PrincipalKind, next.PrincipalID = string(r.Key.Principal.Kind), r.Key.Principal.ID
		next.PrincipalOrgID, next.PrincipalTeamID, next.BindingID = r.Key.Principal.OrgID, r.Key.Principal.TeamID, r.BindingID
	}
	switch {
	case i < 0 && (expected == 0 || expected == credential.AnyVersion):
		next.Version = 1
		d.Records = append(d.Records, next)
	case i >= 0 && (expected == credential.AnyVersion || expected == d.Records[i].Version):
		next.Version = d.Records[i].Version + 1
		d.Records[i] = next
	default:
		return credential.Meta{}, credential.ErrVersionConflict
	}
	if err := s.save(ctx, d); err != nil {
		return credential.Meta{}, err
	}
	return next.meta(), nil
}

// Delete implements credential.CredentialStore.
func (s *Store) Delete(ctx context.Context, k credential.Key) error {
	if s.coord == nil {
		return revisioncoord.ErrUnavailable
	}
	if !s.coord.Held(ctx) {
		return s.withCoordinator(ctx, func(locked context.Context) error { return s.Delete(locked, k) })
	}
	if err := k.ValidateAny(); err != nil {
		return err
	}
	_, err := s.revoke(ctx, func(r rec) bool { return r.key() == k })
	return err
}

// DeleteIfVersion implements credential.CredentialStore. The version check and deletion share one file lock.
func (s *Store) DeleteIfVersion(ctx context.Context, k credential.Key, expectedVersion int64) error {
	if s.coord == nil {
		return revisioncoord.ErrUnavailable
	}
	if !s.coord.Held(ctx) {
		return s.withCoordinator(ctx, func(locked context.Context) error { return s.DeleteIfVersion(locked, k, expectedVersion) })
	}
	if err := k.ValidateAny(); err != nil {
		return err
	}
	unlock, err := s.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	d, err := s.load()
	if err != nil {
		return err
	}
	for i, r := range d.Records {
		if r.key() != k {
			continue
		}
		if r.Version != expectedVersion {
			return credential.ErrVersionConflict
		}
		d.Records = append(d.Records[:i], d.Records[i+1:]...)
		return s.save(ctx, d)
	}
	return credential.ErrVersionConflict
}

// List implements credential.CredentialStore.
func (s *Store) List(ctx context.Context, ownerID string) ([]credential.Meta, error) {
	if s.coord == nil {
		return nil, revisioncoord.ErrUnavailable
	}
	if !s.coord.Held(ctx) {
		var out []credential.Meta
		err := s.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = s.List(locked, ownerID); return err })
		return out, err
	}
	d, err := s.load()
	if err != nil {
		return nil, err
	}
	var out []credential.Meta
	for _, r := range d.Records {
		if r.OwnerID == ownerID && !r.isPrincipal() { // technical records have no owner id: see ListPrincipal
			out = append(out, r.meta())
		}
	}
	slices.SortFunc(out, func(a, b credential.Meta) int {
		if c := strings.Compare(a.ClusterID, b.ClusterID); c != 0 {
			return c
		}
		return strings.Compare(string(a.Scope), string(b.Scope))
	})
	return out, nil
}

// ListPrincipal implements credential.PrincipalStore: the records of one technical principal, without decrypting.
// Legacy records never appear here, whatever their owner id.
func (s *Store) ListPrincipal(ctx context.Context, principal identity.PrincipalRef) ([]credential.Meta, error) {
	if s.coord == nil {
		return nil, revisioncoord.ErrUnavailable
	}
	if !s.coord.Held(ctx) {
		var out []credential.Meta
		err := s.withCoordinator(ctx, func(locked context.Context) error {
			var err error
			out, err = s.ListPrincipal(locked, principal)
			return err
		})
		return out, err
	}
	if !principal.IsTechnical() || principal.Validate() != nil {
		return nil, credential.ErrInvalidKey
	}
	d, err := s.load()
	if err != nil {
		return nil, err
	}
	var out []credential.Meta
	for _, r := range d.Records {
		if r.isPrincipal() && r.key().Principal == principal {
			out = append(out, r.meta())
		}
	}
	slices.SortFunc(out, func(a, b credential.Meta) int {
		if c := strings.Compare(a.ClusterID, b.ClusterID); c != 0 {
			return c
		}
		return strings.Compare(a.BindingID, b.BindingID)
	})
	return out, nil
}

// Revoke implements credential.CredentialStore.
func (s *Store) Revoke(ctx context.Context, f credential.RevokeFilter) (int, error) {
	if s.coord == nil {
		return 0, revisioncoord.ErrUnavailable
	}
	if f.IsPrincipal() {
		if err := f.ValidatePrincipal(); err != nil {
			return 0, err
		}
	}
	if !s.coord.Held(ctx) {
		var out int
		err := s.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = s.Revoke(locked, f); return err })
		return out, err
	}
	return s.revoke(ctx, func(r rec) bool { return f.Matches(r.key()) })
}

func (s *Store) revoke(ctx context.Context, match func(rec) bool) (int, error) {
	unlock, err := s.lock(ctx)
	if err != nil {
		return 0, err
	}
	defer unlock()
	d, err := s.load()
	if err != nil {
		return 0, err
	}
	before := len(d.Records)
	d.Records = slices.DeleteFunc(d.Records, match)
	n := before - len(d.Records)
	if n == 0 {
		return 0, nil
	}
	return n, s.save(ctx, d)
}

// Rekey re-encrypts every record with the current master key (and the envelope format). Records that
// cannot be read are left untouched and listed in the report; the error is then ErrRekeyIncomplete.
func (s *Store) Rekey(ctx context.Context) (credential.RekeyReport, error) {
	if s.coord == nil {
		return credential.RekeyReport{}, revisioncoord.ErrUnavailable
	}
	if !s.coord.Held(ctx) {
		var out credential.RekeyReport
		err := s.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = s.Rekey(locked); return err })
		return out, err
	}
	unlock, err := s.lock(ctx)
	if err != nil {
		return credential.RekeyReport{}, err
	}
	defer unlock()
	d, err := s.load()
	if err != nil {
		return credential.RekeyReport{}, err
	}
	rep := credential.RekeyReport{Total: len(d.Records)}
	for i, r := range d.Records {
		out, id, changed, err := s.sealer.Rewrap(r.key(), r.SecretEnc, r.KeyID, r.EncFormat)
		if err != nil {
			rep.Failed = append(rep.Failed, r.key())
			continue
		}
		if changed {
			d.Records[i].SecretEnc, d.Records[i].KeyID, d.Records[i].EncFormat = out, id, credential.EncEnvelopeV1
			rep.Changed++
		}
	}
	if rep.Changed > 0 {
		if err := s.save(ctx, d); err != nil {
			return rep, err
		}
	}
	if len(rep.Failed) > 0 {
		return rep, credential.ErrRekeyIncomplete
	}
	return rep, nil
}

// CheckReport is the outcome of Verify.
type CheckReport struct {
	Total      int              // records examined
	Technical  int              // of them, technical (ScopePrincipal) records
	Unreadable []credential.Key // records that cannot be decrypted with the current key ring and their own key identity
}

// Verify decrypts every record (legacy and technical) with its own key identity and reports the ones that cannot be
// read. Nothing is written and no secret is returned. An unreadable record is reported, never treated as absent.
func (s *Store) Verify(ctx context.Context) (CheckReport, error) {
	if s.coord == nil {
		return CheckReport{}, revisioncoord.ErrUnavailable
	}
	if !s.coord.Held(ctx) {
		var out CheckReport
		err := s.withCoordinator(ctx, func(locked context.Context) error { var err error; out, err = s.Verify(locked); return err })
		return out, err
	}
	d, err := s.load()
	if err != nil {
		return CheckReport{}, err
	}
	rep := CheckReport{Total: len(d.Records)}
	for _, r := range d.Records {
		if r.isPrincipal() {
			rep.Technical++
		}
		plain, err := s.sealer.Open(r.key(), r.SecretEnc, r.KeyID, r.EncFormat)
		if err != nil {
			rep.Unreadable = append(rep.Unreadable, r.key())
			continue
		}
		clear(plain)
	}
	return rep, nil
}
