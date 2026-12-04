// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"testing"
)

func readOrganizationFence(t *testing.T, s *Store) int64 {
	t.Helper()
	var revision int64
	if err := s.pool.QueryRow(context.Background(),
		`SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, s.orgID,
	).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

func assertFenceAdvanced(t *testing.T, s *Store, before int64, operation string) int64 {
	t.Helper()
	after := readOrganizationFence(t, s)
	if after <= before {
		t.Fatalf("%s did not advance organization revision fence: before=%d after=%d", operation, before, after)
	}
	return after
}

func TestOrganizationRevisionFenceCoversSecurityWriters(t *testing.T) {
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	fence := readOrganizationFence(t, s)

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, org_id, username, password_hash, role, org_role)
		VALUES ('fence-user', $1, 'fence-user', 'hash', 'user', 'member')`, s.orgID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "user insert")

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO memberships (user_id, team_id, role) VALUES ('fence-user', $1, 'user')`, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "membership insert")

	if _, err := s.pool.Exec(ctx, `UPDATE memberships SET role='admin' WHERE user_id='fence-user' AND team_id=$1`, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "membership update")

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO group_mappings (provider, group_name, team_id, role)
		VALUES ('oidc', 'kubron-admins', $1, 'admin')`, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "group mapping insert")

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO helm_repositories (team_id, name, kind, url)
		VALUES ($1, 'stable', 'http', 'https://charts.example/')`, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "Helm repository insert")

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO clusters (id, team_id, display_name, mode)
		VALUES ('fence-cluster', $1, 'Fence cluster', 'in-cluster')`, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = readOrganizationFence(t, s)
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO argo_tokens (cluster_id, token_enc, key_id)
		VALUES ('fence-cluster', $1, 'key-1')`, []byte{1}); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "Argo token insert")

	// User deletion cascades membership removal. Both the principal mutation and its
	// dependent authorization mutation remain inside the same transaction/fence.
	if _, err := s.pool.Exec(ctx, `DELETE FROM users WHERE id='fence-user'`); err != nil {
		t.Fatal(err)
	}
	_ = assertFenceAdvanced(t, s, fence, "user delete")
}

func TestOrganizationRevisionFenceRollsBackWithDomainMutation(t *testing.T) {
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, org_id, username, password_hash, role, org_role)
		VALUES ('rollback-user', $1, 'rollback-user', 'hash', 'user', 'member')`, s.orgID); err != nil {
		t.Fatal(err)
	}
	before := readOrganizationFence(t, s)
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE users SET disabled=true WHERE id='rollback-user'`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if after := readOrganizationFence(t, s); after != before {
		t.Fatalf("rolled-back user mutation advanced fence: before=%d after=%d", before, after)
	}
}
