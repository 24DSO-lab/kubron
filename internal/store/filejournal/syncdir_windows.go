// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package filejournal

import (
	"golang.org/x/sys/windows"
)

func syncDirectory(path string) error {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	h, err := windows.CreateFile(name,
		windows.GENERIC_READ|windows.GENERIC_WRITE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE,
		nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return err
	}
	//nolint:errcheck // G104: ошибка CloseHandle на дескрипторе директории не критична для целостности данных;
	// FlushFileBuffers уже выполнен, ошибка закрытия дескриптора не откатывает запись.
	defer windows.CloseHandle(h)
	return windows.FlushFileBuffers(h)
}

func replaceFile(oldPath, newPath string) error {
	oldName, err := windows.UTF16PtrFromString(oldPath)
	if err != nil {
		return err
	}
	newName, err := windows.UTF16PtrFromString(newPath)
	if err != nil {
		return err
	}
	return windows.MoveFileEx(oldName, newName, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
}
