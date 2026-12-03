// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package filestore

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/plan"
	"github.com/24DSO-lab/kubron/internal/revisioncoord"
)

func TestJournalApplyFailurePoisonsStoreUntilReopen(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation requires elevated privileges on Windows")
	}
	now := time.Now().UTC().Truncate(time.Second)
	root := t.TempDir()
	s, err := Open(root, revisioncoord.New(), testRevisionValidator{}, Options{Clock: func() time.Time { return now }})
	if err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "plans.json")
	if err := os.Remove(target); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, target); err != nil {
		t.Fatal(err)
	}

	p := validCommittedPlan(t, now)
	req := plan.CommitRequest{
		Owner: p.Owner, IdempotencyKey: "poison-key", RequestDigest: plan.Digest([]byte("poison-request")),
		ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID,
	}
	if _, err := s.CommitPlan(context.Background(), req); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("CommitPlan through symlink = %v, want unavailable", err)
	}
	if _, err := s.GetPlan(context.Background(), p.Owner, p.ID); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("read after failed journal apply = %v, want unavailable", err)
	}
	if _, err := Open(root, revisioncoord.New(), testRevisionValidator{}, Options{}); !errors.Is(err, plan.ErrUnavailable) {
		t.Fatalf("reopen accepted a symlinked state document: %v", err)
	}
}
