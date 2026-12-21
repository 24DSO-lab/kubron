// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

//go:build darwin || dragonfly || freebsd || linux || netbsd || openbsd

package fileprocesslock

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

func openPlatform(path string) (*Lock, error) {
	fd, err := unix.Open(path, unix.O_CREAT|unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0o600)
	if err != nil {
		return nil, ErrUnavailable
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || f.Chmod(0o600) != nil {
		_ = f.Close()
		return nil, ErrUnavailable
	}
	if err := unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = f.Close()
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) || errors.Is(err, unix.EACCES) {
			return nil, ErrAlreadyHeld
		}
		return nil, ErrUnavailable
	}
	return &Lock{file: f}, nil
}

func unlockPlatform(f *os.File) error { return unix.Flock(int(f.Fd()), unix.LOCK_UN) }
