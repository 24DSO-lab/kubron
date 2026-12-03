// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

//go:build windows

package filejournal

import "errors"

// Windows directory-entry durability is not claimed until a supported directory
// flush primitive is available. Refuse journal commits rather than silently downgrade
// the crash-durability contract.
func syncDirectory(string) error { return errors.New("directory durability is unsupported on this platform") }
