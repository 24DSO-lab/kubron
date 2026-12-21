// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/base64"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/credential"
	"github.com/24DSO-lab/kubron/internal/identity"
)

func TestPrincipalCredentialsAreTypedFencedAndSharedAcrossStores(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("principal-credentials"))
	ctx := context.Background()
	fixture, _, _ := pgPlanFixture(t, s, "principal-credential-plan", "audit-principal-credential")
	if len(fixture.Payload.Identities) != 1 {
		t.Fatalf("fixture must have one exact technical identity binding: %#v", fixture.Payload.Identities)
	}
	binding := fixture.Payload.Identities[0]
	raw, err := base64.RawURLEncoding.DecodeString(binding.PrincipalRef)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(string(raw), "\x00")
	if len(parts) != 2 {
		t.Fatalf("invalid typed principal reference: %q", raw)
	}
	principal := identity.PrincipalRef{Kind: identity.PrincipalKind(parts[0]), ID: parts[1], OrgID: fixture.Owner.OrganizationID}
	if principal.Kind == identity.PrincipalTeam {
		principal.TeamID = fixture.Owner.TeamID
	}
	if err := principal.Validate(); err != nil {
		t.Fatal(err)
	}
	key := credential.Key{ClusterID: binding.ClusterID, Scope: credential.ScopePrincipal,
		Principal: principal, BindingID: binding.CredentialBindingRef}
	store := s.Credentials()
	before := int64(0)
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, s.orgID).Scan(&before); err != nil {
		t.Fatal(err)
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
	if err != nil || string(got.Secret) != "fixture-only-secret" {
		t.Fatalf("second Store did not resolve typed credential: %#v, %v", got.Meta, err)
	}
	listed, err := otherStore.ListPrincipal(ctx, principal)
	if err != nil || len(listed) != 1 || listed[0].Key != key {
		t.Fatalf("ListPrincipal lost typed key fields: %#v, %v", listed, err)
	}

	got.Secret = []byte("rotated-secret")
	meta, err := store.Put(ctx, got, 1)
	if err != nil || meta.Version != 2 {
		t.Fatalf("versioned rotation failed: %#v, %v", meta, err)
	}
	var after int64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, s.orgID).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if after <= before {
		t.Fatalf("technical credential mutation did not advance Organization fence: %d -> %d", before, after)
	}
	// A legacy wildcard revoke must never cross the tagged-union boundary into
	// ScopePrincipal records. Technical credentials require an exact typed filter.
	if revoked, err := store.Revoke(ctx, credential.RevokeFilter{ClusterID: key.ClusterID}); err != nil || revoked != 0 {
		t.Fatalf("legacy cluster-wide revoke touched technical credentials: revoked=%d err=%v", revoked, err)
	}
	if _, err := otherStore.Get(ctx, key); err != nil {
		t.Fatalf("legacy revoke made technical credential unavailable: %v", err)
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
	// The exact typed filter remains the supported way to revoke a technical record.
	got.Meta = credential.Meta{Key: key, Kind: credential.KindStatic, LastAuditEventID: "audit-principal-credential"}
	got.Secret = []byte("recreated-secret")
	if _, err := store.Put(ctx, got, 0); err != nil {
		t.Fatalf("recreate technical credential for exact revoke: %v", err)
	}
	revoked, err := store.Revoke(ctx, credential.RevokeFilter{
		ClusterID: key.ClusterID, Scope: credential.ScopePrincipal, Principal: principal, BindingID: key.BindingID,
	})
	if err != nil || revoked != 1 {
		t.Fatalf("exact typed revoke = %d, %v; want one record", revoked, err)
	}
	if _, err := store.Get(ctx, key); !errors.Is(err, credential.ErrNotFound) {
		t.Fatalf("exact typed revoke left technical credential visible: %v", err)
	}
}
