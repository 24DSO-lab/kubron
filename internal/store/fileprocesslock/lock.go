// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

// Package fileprocesslock provides exclusive OS-backed ownership of a File data root.
// The lock file is intentionally persistent: deleting it after unlock can split
// contenders across different inodes and is therefore unsafe.
package fileprocesslock

import (
	"errors"
	"os"
	"path/filepath"
	"sync"
)

const lockFileName = ".kubron-process.lock"

var (
	ErrUnavailable = errors.New("file data root is unavailable")
	ErrAlreadyHeld = errors.New("file data root is already owned by another process")
)

// Lock owns one data root until Close. A process must retain the returned value
// for the complete lifetime of every repository opened below that root.
type Lock struct {
	file   *os.File
	root   string
	mu     sync.Mutex
	closed bool
}

// Open acquires a non-blocking exclusive OS lock for root. Ambiguous filesystem
// state and unsupported platforms fail closed.
func Open(root string) (*Lock, error) {
	if root == "" {
		return nil, ErrUnavailable
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, ErrUnavailable
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, ErrUnavailable
	}
	lock, err := openPlatform(filepath.Join(abs, lockFileName))
	if err != nil {
		return nil, err
	}
	lock.root = abs
	return lock, nil
}

// Owns reports whether this live lock owns exactly root. It is used by runtime
// composition to prove that all repositories share the same process boundary.
func (l *Lock) Owns(root string) bool {
	if l == nil || root == "" {
		return false
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	return !l.closed && l.file != nil && l.root == abs
}

// Close releases ownership. It is safe to call more than once.
func (l *Lock) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.closed {
		return nil
	}
	l.closed = true
	if l.file == nil {
		return nil
	}
	unlockErr := unlockPlatform(l.file)
	closeErr := l.file.Close()
	if unlockErr != nil || closeErr != nil {
		return ErrUnavailable
	}
	return nil
}
