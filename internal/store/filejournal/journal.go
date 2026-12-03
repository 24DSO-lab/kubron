// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package filejournal implements a single-process write-ahead journal for logical
// mutations spanning multiple files. A prepared transaction is always rolled forward.
package filejournal

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	journalDirName = ".file-journal"
	maxIntentSize  = 8 << 20
	maxPayloadSize = 64 << 20
)

var (
	ErrUnavailable = errors.New("file journal unavailable")
	ErrUnsafePath  = errors.New("file journal unsafe path")
)

type Change struct {
	Path   string
	Data   []byte
	Delete bool
	Mode   fs.FileMode
}

type state struct {
	Exists bool   `json:"exists"`
	SHA256 string `json:"sha256,omitempty"`
	Size   int64  `json:"size,omitempty"`
}

type entry struct {
	Path       string `json:"path"`
	Old        state  `json:"old"`
	New        state  `json:"new"`
	StagedFile string `json:"staged_file,omitempty"`
	Mode       uint32 `json:"mode"`
}

type manifest struct {
	Version  int     `json:"version"`
	ID       string  `json:"id"`
	Entries  []entry `json:"entries"`
	Checksum string  `json:"checksum"`
}

type Journal struct {
	root, dir string
	poisoned  bool
}

// crashPoint is a no-op in production and is replaced by subprocess tests to terminate
// the process at durable protocol boundaries.
var crashPoint = func(string) {}

// Open recovers every prepared transaction before returning a usable journal.
// Call it during store construction, before publishing any repository.
func Open(root string) (*Journal, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, ErrUnavailable
	}
	j := &Journal{root: abs, dir: filepath.Join(abs, journalDirName)}
	if err := os.MkdirAll(j.dir, 0o700); err != nil {
		return nil, ErrUnavailable
	}
	if err := syncDirectory(abs); err != nil {
		return nil, ErrUnavailable
	}
	if err := j.Recover(); err != nil {
		return nil, err
	}
	return j, nil
}

// Apply durably applies one logical multi-file operation. The caller must hold the
// shared Revision Coordinator for the complete call.
func (j *Journal) Apply(changes []Change) error {
	if j == nil || j.poisoned || len(changes) == 0 {
		return ErrUnavailable
	}
	id, err := transactionID()
	if err != nil {
		return ErrUnavailable
	}
	txDir := filepath.Join(j.dir, id)
	stagedDir := filepath.Join(txDir, "staged")
	if err := os.MkdirAll(stagedDir, 0o700); err != nil {
		return ErrUnavailable
	}
	if err := syncDirectory(j.dir); err != nil {
		return ErrUnavailable
	}
	crashPoint("apply_after_transaction_directory_durable")

	entries := make([]entry, 0, len(changes))
	seen := map[string]struct{}{}
	sorted := append([]Change(nil), changes...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	for i, c := range sorted {
		rel, target, err := j.target(c.Path)
		if err != nil {
			return err
		}
		if _, ok := seen[rel]; ok {
			return ErrUnsafePath
		}
		seen[rel] = struct{}{}
		old, err := readState(target)
		if err != nil {
			return ErrUnavailable
		}
		e := entry{Path: rel, Old: old, Mode: uint32(c.Mode.Perm())}
		if e.Mode == 0 {
			e.Mode = 0o600
		}
		if !c.Delete {
			if len(c.Data) > maxPayloadSize {
				return ErrUnavailable
			}
			name := fmt.Sprintf("%06d.data", i)
			payloadPath := filepath.Join(stagedDir, name)
			if err := writeNewDurable(payloadPath, c.Data, fs.FileMode(e.Mode)); err != nil {
				return ErrUnavailable
			}
			crashPoint(fmt.Sprintf("apply_after_staged_payload_%d", i))
			sum := sha256.Sum256(c.Data)
			e.New = state{Exists: true, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(c.Data))}
			e.StagedFile = filepath.ToSlash(filepath.Join("staged", name))
		}
		entries = append(entries, e)
	}
	if err := syncDirectory(stagedDir); err != nil {
		return ErrUnavailable
	}
	crashPoint("apply_after_staged_directory_durable")
	if err := syncDirectory(txDir); err != nil {
		return ErrUnavailable
	}
	crashPoint("apply_after_transaction_contents_durable")

	m := manifest{Version: 1, ID: id, Entries: entries}
	if err := sealManifest(&m); err != nil {
		return ErrUnavailable
	}
	raw, err := json.Marshal(m)
	if err != nil || len(raw) > maxIntentSize {
		return ErrUnavailable
	}
	tmp := filepath.Join(txDir, "intent.tmp")
	if err := writeNewDurable(tmp, raw, 0o600); err != nil {
		return ErrUnavailable
	}
	crashPoint("apply_after_intent_file_durable")
	if err := os.Rename(tmp, filepath.Join(txDir, "intent.json")); err != nil {
		return ErrUnavailable
	}
	crashPoint("apply_before_intent_durable")
	if err := syncDirectory(txDir); err != nil {
		j.poisoned = true
		return ErrUnavailable
	}
	crashPoint("apply_after_intent_directory_durable")
	if err := syncDirectory(j.dir); err != nil {
		j.poisoned = true
		return ErrUnavailable
	}
	crashPoint("apply_after_intent_durable")

	if err := j.rollForward(txDir, m, "apply"); err != nil {
		j.poisoned = true
		return err
	}
	return nil
}

// Recover is idempotent. An orphan staging directory has no authority because target
// files are never modified before intent.json is durable.
func (j *Journal) Recover() error {
	if j == nil || j.poisoned {
		return ErrUnavailable
	}
	entries, err := os.ReadDir(j.dir)
	if err != nil {
		return ErrUnavailable
	}
	for _, de := range entries {
		if !de.IsDir() || !validTransactionID(de.Name()) {
			return ErrUnavailable
		}
		txDir := filepath.Join(j.dir, de.Name())
		raw, err := os.ReadFile(filepath.Join(txDir, "intent.json"))
		if errors.Is(err, os.ErrNotExist) {
			if err := os.RemoveAll(txDir); err != nil {
				return ErrUnavailable
			}
			if err := syncDirectory(j.dir); err != nil {
				return ErrUnavailable
			}
			continue
		}
		if err != nil || len(raw) > maxIntentSize {
			return ErrUnavailable
		}
		var m manifest
		if err := decodeStrict(raw, &m); err != nil || validateManifest(m, de.Name()) != nil {
			return ErrUnavailable
		}
		if err := j.rollForward(txDir, m, "recover"); err != nil {
			return err
		}
	}
	return nil
}

func (j *Journal) rollForward(txDir string, m manifest, phase string) error {
	for i, e := range m.Entries {
		_, target, err := j.target(e.Path)
		if err != nil {
			return ErrUnavailable
		}
		current, err := readState(target)
		if err != nil {
			return ErrUnavailable
		}
		if current == e.New {
			crashPoint(fmt.Sprintf("%s_before_existing_target_directory_sync_%d", phase, i))
			if err := syncDirectory(filepath.Dir(target)); err != nil {
				return ErrUnavailable
			}
			crashPoint(fmt.Sprintf("%s_after_existing_target_directory_durable_%d", phase, i))
			crashPoint(fmt.Sprintf("%s_after_target_%d", phase, i))
			continue
		}
		if current != e.Old {
			return ErrUnavailable
		}
		if e.New.Exists {
			staged := filepath.Join(txDir, filepath.FromSlash(e.StagedFile))
			data, err := os.ReadFile(staged)
			if err != nil || int64(len(data)) != e.New.Size {
				return ErrUnavailable
			}
			sum := sha256.Sum256(data)
			if hex.EncodeToString(sum[:]) != e.New.SHA256 {
				return ErrUnavailable
			}
			parentInfo, parentErr := os.Stat(filepath.Dir(target))
			if parentErr != nil || !parentInfo.IsDir() {
				return ErrUnavailable
			}
			pathHash := sha256.Sum256([]byte(e.Path))
			tmp := filepath.Join(filepath.Dir(target), ".journal-"+m.ID+"-"+hex.EncodeToString(pathHash[:])+".tmp")
			if err := writeTargetTemp(tmp, data, fs.FileMode(e.Mode), e.New); err != nil {
				return ErrUnavailable
			}
			crashPoint(fmt.Sprintf("%s_after_target_temp_durable_%d", phase, i))
			if err := replaceFile(tmp, target); err != nil {
				_ = os.Remove(tmp)
				return ErrUnavailable
			}
		} else {
			if err := os.Remove(target); err != nil && !errors.Is(err, os.ErrNotExist) {
				return ErrUnavailable
			}
		}
		crashPoint(fmt.Sprintf("%s_before_target_directory_sync_%d", phase, i))
		if err := syncDirectory(filepath.Dir(target)); err != nil {
			return ErrUnavailable
		}
		crashPoint(fmt.Sprintf("%s_after_target_directory_durable_%d", phase, i))
		crashPoint(fmt.Sprintf("%s_after_target_%d", phase, i))
	}
	for _, e := range m.Entries {
		_, target, err := j.target(e.Path)
		if err != nil {
			return ErrUnavailable
		}
		got, err := readState(target)
		if err != nil || got != e.New {
			return ErrUnavailable
		}
	}
	crashPoint(phase + "_before_committed")
	marker := filepath.Join(txDir, "COMMITTED")
	if _, err := os.Stat(marker); errors.Is(err, os.ErrNotExist) {
		_ = os.Remove(marker + ".tmp")
		if err := writeNewDurable(marker+".tmp", []byte(m.ID), 0o600); err != nil {
			return ErrUnavailable
		}
		crashPoint(phase + "_after_committed_marker_file_durable")
		if err := os.Rename(marker+".tmp", marker); err != nil {
			return ErrUnavailable
		}
		crashPoint(phase + "_before_committed_marker_directory_sync")
		if err := syncDirectory(txDir); err != nil {
			return ErrUnavailable
		}
		crashPoint(phase + "_after_committed")
	} else if err != nil {
		return ErrUnavailable
	} else {
		markerData, readErr := os.ReadFile(marker)
		if readErr != nil || string(markerData) != m.ID {
			return ErrUnavailable
		}
		crashPoint(phase + "_before_existing_committed_marker_directory_sync")
		if err := syncDirectory(txDir); err != nil {
			return ErrUnavailable
		}
		crashPoint(phase + "_after_existing_committed_marker_directory_durable")
	}
	crashPoint(phase + "_before_transaction_cleanup")
	if err := os.RemoveAll(txDir); err != nil {
		return ErrUnavailable
	}
	crashPoint(phase + "_after_transaction_cleanup")
	if err := syncDirectory(j.dir); err != nil {
		return ErrUnavailable
	}
	crashPoint(phase + "_after_cleanup_durable")
	return nil
}


func writeTargetTemp(path string, data []byte, mode fs.FileMode, expected fileState) error {
	if info, err := os.Lstat(path); err == nil {
		if !info.Mode().IsRegular() {
			return ErrUnavailable
		}
		existing, readErr := os.ReadFile(path)
		sum := sha256.Sum256(existing)
		if readErr == nil && int64(len(existing)) == expected.Size && hex.EncodeToString(sum[:]) == expected.SHA256 {
			if err := os.Chmod(path, mode|0o200); err != nil {
				return ErrUnavailable
			}
			f, openErr := os.OpenFile(path, os.O_RDWR, 0)
			if openErr != nil {
				return ErrUnavailable
			}
			chmodErr := f.Chmod(mode)
			syncErr := f.Sync()
			closeErr := f.Close()
			if chmodErr != nil || syncErr != nil || closeErr != nil {
				return ErrUnavailable
			}
			return nil
		}
		if readErr != nil {
			return ErrUnavailable
		}
		if err := os.Remove(path); err != nil {
			return ErrUnavailable
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return ErrUnavailable
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return ErrUnavailable
	}
	if err := f.Chmod(mode); err != nil {
		_ = f.Close()
		_ = os.Remove(path)
		return ErrUnavailable
	}
	n, writeErr := f.Write(data)
	if writeErr == nil && n != len(data) {
		writeErr = io.ErrShortWrite
	}
	if writeErr == nil {
		writeErr = f.Sync()
	}
	closeErr := f.Close()
	if writeErr != nil || closeErr != nil {
		_ = os.Remove(path)
		return ErrUnavailable
	}
	return nil
}

func (j *Journal) target(path string) (string, string, error) {
	if path == "" || filepath.IsAbs(path) || strings.Contains(path, "\\") {
		return "", "", ErrUnsafePath
	}
	clean := filepath.Clean(filepath.FromSlash(path))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || clean != filepath.FromSlash(path) {
		return "", "", ErrUnsafePath
	}
	target := filepath.Join(j.root, clean)
	rel, err := filepath.Rel(j.root, target)
	if err != nil {
		return "", "", ErrUnsafePath
	}
	parts := strings.Split(rel, string(filepath.Separator))
	p := j.root
	for i := 0; i < len(parts)-1; i++ {
		p = filepath.Join(p, parts[i])
		info, err := os.Lstat(p)
		if err == nil && info.Mode()&os.ModeSymlink != 0 {
			return "", "", ErrUnsafePath
		}
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", "", ErrUnsafePath
		}
	}
	if !strings.HasPrefix(target, j.root+string(filepath.Separator)) {
		return "", "", ErrUnsafePath
	}
	parentInfo, parentErr := os.Stat(filepath.Dir(target))
	if parentErr != nil || !parentInfo.IsDir() {
		return "", "", ErrUnsafePath
	}
	if info, err := os.Lstat(target); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", "", ErrUnsafePath
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", "", ErrUnavailable
	}
	return filepath.ToSlash(clean), target, nil
}

func readState(path string) (state, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return state{}, nil
	}
	if err != nil {
		return state{}, err
	}
	sum := sha256.Sum256(b)
	return state{Exists: true, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(b))}, nil
}

func writeNewDurable(path string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, werr := f.Write(data)
	if werr == nil && n != len(data) {
		werr = io.ErrShortWrite
	}
	if werr == nil {
		werr = f.Sync()
	}
	cerr := f.Close()
	if werr != nil {
		_ = os.Remove(path)
		return werr
	}
	return cerr
}

func sealManifest(m *manifest) error {
	m.Checksum = ""
	b, err := json.Marshal(m)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(b)
	m.Checksum = hex.EncodeToString(sum[:])
	return nil
}
func validateManifest(m manifest, id string) error {
	if m.Version != 1 || m.ID != id || !validTransactionID(id) || len(m.Entries) == 0 {
		return ErrUnavailable
	}
	want := m.Checksum
	if err := sealManifest(&m); err != nil || m.Checksum != want {
		return ErrUnavailable
	}
	seen := map[string]bool{}
	for i, e := range m.Entries {
		if e.Path == "" || filepath.IsAbs(e.Path) || filepath.Clean(filepath.FromSlash(e.Path)) != filepath.FromSlash(e.Path) || strings.HasPrefix(e.Path, "../") || strings.Contains(e.Path, "\\") || seen[e.Path] {
			return ErrUnavailable
		}
		seen[e.Path] = true
		if e.Old.Exists && (len(e.Old.SHA256) != 64 || e.Old.Size < 0) {
			return ErrUnavailable
		}
		if e.New.Exists {
			if len(e.New.SHA256) != 64 || e.StagedFile != fmt.Sprintf("staged/%06d.data", i) || e.New.Size < 0 {
				return ErrUnavailable
			}
		} else if e.StagedFile != "" {
			return ErrUnavailable
		}
	}
	return nil
}
func decodeStrict(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	var extra any
	if err := d.Decode(&extra); !errors.Is(err, io.EOF) {
		return ErrUnavailable
	}
	return nil
}
func transactionID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}
func validTransactionID(s string) bool {
	if len(s) != 32 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

var _ = fmt.Sprintf
