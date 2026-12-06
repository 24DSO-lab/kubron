// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package fileprocesslock

import (
	"golang.org/x/sys/windows"
	"os"
)

func openPlatform(path string) (*Lock, error) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, ErrUnavailable
	}
	h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_ALWAYS,
		windows.FILE_ATTRIBUTE_HIDDEN|windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return nil, ErrUnavailable
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(h, &info); err != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0 {
		_ = windows.CloseHandle(h)
		return nil, ErrUnavailable
	}
	var overlapped windows.Overlapped
	err = windows.LockFileEx(h, windows.LOCKFILE_EXCLUSIVE_LOCK|windows.LOCKFILE_FAIL_IMMEDIATELY, 0, 1, 0, &overlapped)
	if err != nil {
		_ = windows.CloseHandle(h)
		if err == windows.ERROR_LOCK_VIOLATION {
			return nil, ErrAlreadyHeld
		}
		return nil, ErrUnavailable
	}
	f := os.NewFile(uintptr(h), path)
	if f == nil {
		_ = windows.UnlockFileEx(h, 0, 1, 0, &overlapped)
		_ = windows.CloseHandle(h)
		return nil, ErrUnavailable
	}
	return &Lock{file: f}, nil
}

func unlockPlatform(f *os.File) error {
	var overlapped windows.Overlapped
	return windows.UnlockFileEx(windows.Handle(f.Fd()), 0, 1, 0, &overlapped)
}
