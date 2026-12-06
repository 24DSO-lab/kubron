// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package fileprocesslock

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestExclusiveOwnershipAndRelease(t *testing.T) {
	root := t.TempDir()
	first, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Open(root); !errors.Is(err, ErrAlreadyHeld) {
		t.Fatalf("second open error = %v, want ErrAlreadyHeld", err)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	second, err := Open(root)
	if err != nil {
		t.Fatalf("open after release: %v", err)
	}
	if err := second.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestExclusiveOwnershipAcrossProcesses(t *testing.T) {
	if os.Getenv("KUBRON_FILE_LOCK_CHILD") == "1" {
		_, err := Open(os.Getenv("KUBRON_FILE_LOCK_ROOT"))
		if errors.Is(err, ErrAlreadyHeld) {
			os.Exit(0)
		}
		os.Exit(2)
	}
	root := filepath.Clean(t.TempDir())
	lock, err := Open(root)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	cmd := exec.Command(os.Args[0], "-test.run=^TestExclusiveOwnershipAcrossProcesses$")
	cmd.Env = append(os.Environ(), "KUBRON_FILE_LOCK_CHILD=1", "KUBRON_FILE_LOCK_ROOT="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child did not observe exclusive lock: %v: %s", err, out)
	}
}

func TestOwnershipReleasedWhenProcessExitsWithoutClose(t *testing.T) {
	if os.Getenv("KUBRON_FILE_LOCK_CRASH_CHILD") == "1" {
		if _, err := Open(os.Getenv("KUBRON_FILE_LOCK_ROOT")); err != nil {
			os.Exit(3)
		}
		os.Exit(0) // Simulate process termination without calling Close.
	}
	root := filepath.Clean(t.TempDir())
	cmd := exec.Command(os.Args[0], "-test.run=^TestOwnershipReleasedWhenProcessExitsWithoutClose$")
	cmd.Env = append(os.Environ(), "KUBRON_FILE_LOCK_CRASH_CHILD=1", "KUBRON_FILE_LOCK_ROOT="+root)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("child could not acquire lock: %v: %s", err, out)
	}
	lock, err := Open(root)
	if err != nil {
		t.Fatalf("OS did not release process lock after crash/exit: %v", err)
	}
	if err := lock.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestSymlinkLockFileFailsClosed(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("not a lock"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(root, lockFileName)); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := Open(root); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("symlink lock file should fail closed, got %v", err)
	}
}
