// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package store

import "testing"

func TestUnavailablePhase3GraphDoesNotOpenIndependentRepositories(t *testing.T) {
	st := WithUnavailablePhase3Graph(NewFile(t.TempDir()))
	if st == nil {
		t.Fatal("unavailable graph wrapper is nil")
	}
	if _, err := OpenTargetBackend(st); err == nil {
		t.Fatal("Target backend must fail closed instead of opening a second file backend")
	}
	if _, err := openAutonomyRepos(st); err == nil {
		t.Fatal("Autonomy repositories must fail closed instead of opening a second file backend")
	}
	if _, ok := phase2Dir(st); !ok {
		t.Fatal("base application store must remain available for unrelated persistence")
	}
}
