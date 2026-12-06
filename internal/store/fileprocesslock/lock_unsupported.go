// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

//go:build !darwin && !dragonfly && !freebsd && !linux && !netbsd && !openbsd && !windows

package fileprocesslock

import "os"

func openPlatform(string) (*Lock, error) { return nil, ErrUnavailable }
func unlockPlatform(*os.File) error      { return ErrUnavailable }
