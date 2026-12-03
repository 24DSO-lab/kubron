// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !windows

package filejournal

import "os"

func syncDirectory(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func replaceFile(oldPath, newPath string) error { return os.Rename(oldPath, newPath) }
