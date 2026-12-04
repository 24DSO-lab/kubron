// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestPrincipalCredentialsAreTypedFencedAndSharedAcrossStores(t *testing.T) {
	s := newTestStore(t, keyString("principal-credentials"))
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `INSERT INTO clusters (id,team_id,display_name,mode)
		VALUES ('principal-cred-cluster',$1,'Principal credential fixture','in-cluster')`, s.teamID); err != nil {
		t.Fatal(err)
	}
	principal := identity.PrincipalRef{
		Kind: identity.PrincipalTeam, ID: "team-principal-1", OrgID: s.orgID, TeamID: s.teamID,
	}
	key := credential.Key{ClusterID: "principal-cred-cluster", Scope: credential.ScopePrincipal,
		Principal: principal, BindingID: "binding-principal-1"}
	store := s.Credentials()
	before := int64(0)
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, s.orgID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	rec := credential.Record{Meta: credential.Meta{Key: key, Kind: credential.KindStatic,
		LastAuditEventID: "audit-credential-assignment"}, Secret: []byte("opaque-secret")}
	meta, err := store.Put(ctx, rec, 0)
	if err != nil || meta.Version != 1 {
		t.Fatalf("create technical credential: %#v, %v", meta, err)
	}
	var after int64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, s.orgID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after <= before {
		t.Fatalf("technical credential mutation did not advance Organization fence: %d -> %d", before, after)
	}

	second, err := Open(ctx, os.Getenv("KUBRON_TEST_DATABASE_URL"), s.keys)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	if err := second.Init(ctx); err != nil {
		t.Fatal(err)
	}
	otherStore := second.Credentials()
	got, err := otherStore.Get(ctx, key)
	if err != nil || string(got.Secret) != "opaque-secret" || got.LastAuditEventID != rec.LastAuditEventID {
		t.Fatalf("second Store did not resolve typed credential: %#v, %v", got.Meta, err)
	}
	listed, err := otherStore.(credential.PrincipalStore).ListPrincipal(ctx, principal)
	if err != nil || len(listed) != 1 || listed[0].Key != key {
		t.Fatalf("ListPrincipal lost typed key fields: %#v, %v", listed, err)
	}

	rec.Secret = []byte("rotated-secret")
	if _, err := store.Put(ctx, rec, 0); !errors.Is(err, credential.ErrVersionConflict) {
		t.Fatalf("stale create must conflict, got %v", err)
	}
	meta, err = store.Put(ctx, rec, 1)
	if err != nil || meta.Version != 2 {
		t.Fatalf("versioned rotation failed: %#v, %v", meta, err)
	}
	if err := otherStore.DeleteIfVersion(ctx, key, 1); !errors.Is(err, credential.ErrVersionConflict) {
		t.Fatalf("stale delete must conflict, got %v", err)
	}
	if err := otherStore.DeleteIfVersion(ctx, key, 2); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, key); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("deleted technical credential remains visible: %v", err)
	}
}
