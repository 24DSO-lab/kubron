// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package credential_test

import (
	"errors"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestTokenAtVersionEnforcesPlanBoundCredentialVersion(t *testing.T) {
	tr := newTechRig(t)
	sub, _ := tr.principal(identity.PrincipalService, "svc-version")
	tr.provision(sub, "alice", pwCanary)
	// Warm the broker's version-tagged token cache; a future refresh that rotates
	// the stored record must invalidate the old Plan version.
	if _, err := tr.token(sub); err != nil {
		t.Fatalf("warm technical token: %v", err)
	}
	metas, err := tr.svc.ListPrincipal(bg, sub.Principal)
	if err != nil || len(metas) != 1 {
		t.Fatalf("ListPrincipal: %+v %v", metas, err)
	}
	version := uint64(metas[0].Version)
	if _, err := tr.svc.TokenAtVersion(bg, sub, desc, version); err != nil {
		t.Fatalf("pinned token: %v", err)
	}
	if _, err := tr.svc.TokenAtVersion(bg, sub, desc, version+1); !errors.Is(err, credential.ErrVersionConflict) {
		t.Fatalf("version mismatch must fail closed, got %v", err)
	}

	key := metas[0].Key
	if err := tr.store.Delete(bg, key); err != nil {
		t.Fatal(err)
	}
	if _, err := tr.svc.TokenAtVersion(bg, sub, desc, version); !errors.Is(err, credential.ErrChallengeRequired) {
		t.Fatalf("missing credential must fail closed, got %v", err)
	}
}

func TestTokenAtVersionRejectsExpiredCredential(t *testing.T) {
	tr := newTechRig(t)
	sub, _ := tr.principal(identity.PrincipalService, "svc-expired")
	tr.provision(sub, "alice", pwCanary)
	if _, err := tr.token(sub); err != nil {
		t.Fatalf("warm technical token: %v", err)
	}
	metas, err := tr.svc.ListPrincipal(bg, sub.Principal)
	if err != nil || len(metas) != 1 {
		t.Fatalf("ListPrincipal: %+v %v", metas, err)
	}
	meta := metas[0]
	expired := tr.clk.Now().Add(-time.Minute)
	rec, err := tr.store.Get(bg, meta.Key)
	if err != nil {
		t.Fatal(err)
	}
	rec.ExpiresAt = &expired
	updated, err := tr.store.Put(bg, rec, meta.Version)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tr.svc.TokenAtVersion(bg, sub, desc, uint64(updated.Version)); !errors.Is(err, credential.ErrVersionConflict) {
		t.Fatalf("expired credential must fail closed, got %v", err)
	}
}

func TestTokenAtVersionRejectsCredentialRotationDuringAcquisition(t *testing.T) {
	tr := newTechRig(t)
	sub, _ := tr.principal(identity.PrincipalService, "svc-rotation")
	tr.provision(sub, "alice", pwCanary)
	metas, err := tr.svc.ListPrincipal(bg, sub.Principal)
	if err != nil || len(metas) != 1 {
		t.Fatalf("ListPrincipal: %+v %v", metas, err)
	}
	pinned := uint64(metas[0].Version)
	if _, err := tr.svc.TokenAtVersion(bg, sub, desc, pinned); !errors.Is(err, credential.ErrVersionConflict) {
		t.Fatalf("a credential rotation must invalidate the old Plan version, got %v", err)
	}
	updated, err := tr.svc.ListPrincipal(bg, sub.Principal)
	if err != nil || len(updated) != 1 || uint64(updated[0].Version) == pinned {
		t.Fatalf("expected authoritative credential version to advance: %+v %v", updated, err)
	}
}
