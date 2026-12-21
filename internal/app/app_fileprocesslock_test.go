// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package app

import (
	"context"
	"testing"

	"github.com/24DSO-lab/kubron/internal/store/fileprocesslock"
)

func TestRootAppShutdownReleasesFileProcessOwnership(t *testing.T) {
	root := t.TempDir()
	lock, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatal(err)
	}
	application := NewApp(nil)
	SetFileProcessLock(application, lock)
	application.shutdown(context.Background())

	reopened, err := fileprocesslock.Open(root)
	if err != nil {
		t.Fatalf("root App shutdown retained File ownership: %v", err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatal(err)
	}
}
