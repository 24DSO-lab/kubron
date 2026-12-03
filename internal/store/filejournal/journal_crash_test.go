// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filejournal

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const crashExitCode = 91

func init() {
	if os.Getenv("KUBRON_FILEJOURNAL_HELPER") != "1" {
		return
	}
	crashPoint = func(point string) {
		if os.Getenv("KUBRON_FILEJOURNAL_CRASH_AT") == point {
			os.Exit(crashExitCode)
		}
	}
}

// TestJournalCrashHelper is executed in a separate process by the crash tests below.
func TestJournalCrashHelper(t *testing.T) {
	if os.Getenv("KUBRON_FILEJOURNAL_HELPER") != "1" {
		return
	}
	root := os.Getenv("KUBRON_FILEJOURNAL_ROOT")
	j, err := Open(root)
	if err != nil {
		t.Fatalf("open journal: %v", err)
	}
	if os.Getenv("KUBRON_FILEJOURNAL_MODE") == "apply" {
		if err := j.Apply([]Change{
			{Path: "one.json", Data: []byte("new-one"), Mode: 0o600},
			{Path: "two.json", Data: []byte("new-two"), Mode: 0o600},
		}); err != nil {
			t.Fatalf("apply: %v", err)
		}
	}
}

func TestSubprocessCrashBoundariesRecoverConsistently(t *testing.T) {
	for _, point := range []string{
		"apply_before_intent_durable",
		"apply_after_intent_durable",
		"apply_after_target_0",
		"apply_after_target_1",
		"apply_before_committed",
		"apply_after_committed",
	} {
		t.Run(point, func(t *testing.T) {
			root := newCrashTestStore(t)
			runCrashProcess(t, root, "apply", point)
			assertRecoveredState(t, root)
		})
	}
}

func TestSubprocessCrashDuringRecoveryIsIdempotent(t *testing.T) {
	for _, point := range []string{
		"recover_after_target_0",
		"recover_after_target_1",
		"recover_before_committed",
		"recover_after_committed",
	} {
		t.Run(point, func(t *testing.T) {
			root := newCrashTestStore(t)
			runCrashProcess(t, root, "apply", "apply_after_intent_durable")
			runCrashProcess(t, root, "recover", point)
			assertRecoveredState(t, root)
			// A second independent reopen must be harmless after the interrupted recovery.
			if _, err := Open(root); err != nil {
				t.Fatalf("second reopen: %v", err)
			}
			assertRecoveredState(t, root)
		})
	}
}

func newCrashTestStore(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, data := range map[string]string{
		"one.json": "old-one",
		"two.json": "old-two",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func runCrashProcess(t *testing.T, root, mode, point string) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestJournalCrashHelper$")
	cmd.Env = append(os.Environ(),
		"KUBRON_FILEJOURNAL_HELPER=1",
		"KUBRON_FILEJOURNAL_ROOT="+root,
		"KUBRON_FILEJOURNAL_MODE="+mode,
		"KUBRON_FILEJOURNAL_CRASH_AT="+point,
	)
	err := cmd.Run()
	exitErr, ok := err.(*exec.ExitError)
	if !ok || exitErr.ExitCode() != crashExitCode {
		t.Fatalf("helper exit = %v, want process exit code %d at %s", err, crashExitCode, point)
	}
}

func assertRecoveredState(t *testing.T, root string) {
	t.Helper()
	// A crash leaves the durable intent for the next process. Reopening the
	// journal is the recovery boundary; inspect target files only afterwards.
	if _, err := Open(root); err != nil {
		t.Fatalf("reopen and recover journal: %v", err)
	}
	got := make(map[string]string, 2)
	for _, name := range []string{"one.json", "two.json"} {
		data, err := os.ReadFile(filepath.Join(root, name))
		if err != nil {
			t.Fatalf("read %s: %v", name, err)
		}
		got[name] = string(data)
	}
	oldState := got["one.json"] == "old-one" && got["two.json"] == "old-two"
	newState := got["one.json"] == "new-one" && got["two.json"] == "new-two"
	if !oldState && !newState {
		t.Fatalf("recovery exposed a mixed transaction state: %#v", got)
	}
}
