// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filejournal

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestApplyCommitsAllFilesAndRecoveryIsIdempotent(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "one.json"), []byte("old-one"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "two.json"), []byte("old-two"), 0o600); err != nil {
		t.Fatal(err)
	}
	j, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Apply([]Change{
		{Path: "one.json", Data: []byte("new-one"), Mode: 0o600},
		{Path: "two.json", Data: []byte("new-two"), Mode: 0o600},
	}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"one.json": "new-one", "two.json": "new-two"} {
		got, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != want {
			t.Fatalf("%s = %q, want %q", name, got, want)
		}
	}
	if err := j.Recover(); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root); err != nil {
		t.Fatal(err)
	}
}

func TestApplyRejectsUnsafeAndDuplicatePaths(t *testing.T) {
	j, err := Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := j.Apply([]Change{{Path: "../escape", Data: []byte("x")}}); err == nil {
		t.Fatal("expected unsafe path error")
	}
	if err := j.Apply([]Change{{Path: "same", Data: []byte("x")}, {Path: "same", Data: []byte("y")}}); err == nil {
		t.Fatal("expected duplicate path error")
	}
}

func TestRecoveryRollsForwardEveryPartialReplacement(t *testing.T) {
	for replaced := 0; replaced <= 2; replaced++ {
		t.Run(string(rune('0'+replaced)), func(t *testing.T) {
			root := t.TempDir()
			old := [][]byte{[]byte("old-a"), []byte("old-b")}
			next := [][]byte{[]byte("new-a"), []byte("new-b")}
			for i, name := range []string{"a.json", "b.json"} {
				if err := os.WriteFile(filepath.Join(root, name), old[i], 0o600); err != nil {
					t.Fatal(err)
				}
			}
			txID := "00112233445566778899aabbccddeeff"
			txDir := filepath.Join(root, journalDirName, txID)
			stageDir := filepath.Join(txDir, "staged")
			if err := os.MkdirAll(stageDir, 0o700); err != nil {
				t.Fatal(err)
			}
			entries := make([]entry, 0, 2)
			for i, name := range []string{"a.json", "b.json"} {
				oldState, _ := readState(filepath.Join(root, name))
				sum := sha256.Sum256(next[i])
				stageName := fmt.Sprintf("%06d.data", i)
				if err := writeNewDurable(filepath.Join(stageDir, stageName), next[i], 0o600); err != nil {
					t.Fatal(err)
				}
				entries = append(entries, entry{Path: name, Old: oldState, New: state{Exists: true, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(next[i]))}, StagedFile: filepath.ToSlash(filepath.Join("staged", stageName)), Mode: 0o600})
			}
			if err := syncDirectory(stageDir); err != nil {
				t.Fatal(err)
			}
			if err := syncDirectory(txDir); err != nil {
				t.Fatal(err)
			}
			m := manifest{Version: 1, ID: txID, Entries: entries}
			if err := sealManifest(&m); err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(m)
			if err := writeNewDurable(filepath.Join(txDir, "intent.tmp"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Rename(filepath.Join(txDir, "intent.tmp"), filepath.Join(txDir, "intent.json")); err != nil {
				t.Fatal(err)
			}
			if err := syncDirectory(txDir); err != nil {
				t.Fatal(err)
			}
			if err := syncDirectory(filepath.Join(root, journalDirName)); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < replaced; i++ {
				path := filepath.Join(root, entries[i].Path)
				tmp := path + ".recovery-test"
				if err := writeNewDurable(tmp, next[i], 0o600); err != nil {
					t.Fatal(err)
				}
				if err := replaceFile(tmp, path); err != nil {
					t.Fatal(err)
				}
				if err := syncDirectory(root); err != nil {
					t.Fatal(err)
				}
			}
			j, err := Open(root)
			if err != nil {
				t.Fatal(err)
			}
			if err := j.Recover(); err != nil {
				t.Fatal(err)
			}
			for i, name := range []string{"a.json", "b.json"} {
				got, err := os.ReadFile(filepath.Join(root, name))
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, next[i]) {
					t.Fatalf("%s = %q, want %q", name, got, next[i])
				}
			}
		})
	}
}

func TestRecoveryFailsClosedOnCorruptIntent(t *testing.T) {
	root := t.TempDir()
	tx := filepath.Join(root, journalDirName, "00112233445566778899aabbccddeeff")
	if err := os.MkdirAll(tx, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tx, "intent.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root); err == nil {
		t.Fatal("expected corrupt intent to fail closed")
	}
}
func TestWriteTargetTempRebuildsIncompleteTemp(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, ".journal-test.tmp")
	if err := os.WriteFile(path, []byte("partial"), 0o600); err != nil {
		t.Fatal(err)
	}
	data := []byte("complete replacement")
	sum := sha256.Sum256(data)
	expected := fileState{Exists: true, Size: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	if err := writeTargetTemp(path, data, 0o600, expected); err != nil {
		t.Fatalf("rebuild incomplete temp: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Fatalf("replacement temp = %q, want %q", got, data)
	}
}
