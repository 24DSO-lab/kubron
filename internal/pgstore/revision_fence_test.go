// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"testing"
)

// TestOrganizationRevisionFenceSecurityWriterInventory ties the revision-vector
// inputs used by Plan validation and dispatch to their database-enforced fence
// triggers. Adding a new security input requires adding its table and resolver
// function here, so an uncovered writer cannot silently rely on a coarse counter.
func TestOrganizationRevisionFenceSecurityWriterInventory(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	rows, err := s.pool.Query(context.Background(), `
		SELECT c.relname, p.proname
		FROM pg_trigger tr
		JOIN pg_class c ON c.oid=tr.tgrelid
		JOIN pg_proc p ON p.oid=tr.tgfoid
		WHERE NOT tr.tgisinternal AND c.relnamespace=current_schema()::regnamespace
		  AND tr.tgname LIKE '%revision_fence%'
	`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	installed := make(map[string]map[string]bool)
	for rows.Next() {
		var table, function string
		if err := rows.Scan(&table, &function); err != nil {
			t.Fatal(err)
		}
		if installed[table] == nil {
			installed[table] = make(map[string]bool)
		}
		installed[table][function] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"organizations":                "kubron_organization_revision_fence",
		"teams":                        "kubron_fence_row_change",
		"users":                        "kubron_fence_row_change",
		"memberships":                  "kubron_fence_team_owned_row_change",
		"group_mappings":               "kubron_fence_team_owned_row_change",
		"helm_repositories":            "kubron_fence_team_owned_row_change",
		"clusters":                     "kubron_fence_row_change",
		"cluster_credentials":          "kubron_fence_row_change",
		"argo_tokens":                  "kubron_fence_cluster_owned_row_change",
		"autonomy_heads":               "kubron_fence_row_change",
		"target_groups":                "kubron_fence_row_change",
		"technical_identities":         "kubron_fence_row_change",
		"identity_credential_bindings": "kubron_fence_row_change",
		"principal_credentials":        "kubron_fence_cluster_owned_row_change",
		"authorization_grants":         "kubron_fence_row_change",
		"authorization_delegations":    "kubron_fence_row_change",
		"local_permission_grants":      "kubron_fence_row_change",
		"trigger_sources":              "kubron_fence_row_change",
	}
	for table, function := range want {
		if !installed[table][function] {
			t.Errorf("security-relevant table %q lacks Organization fence trigger using %q; installed=%v", table, function, installed[table])
		}
	}
}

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
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	fence := readOrganizationFence(t, s)

	teamFence := readOrganizationFence(t, s)
	if _, err := s.pool.Exec(ctx, `INSERT INTO teams (org_id, name) VALUES ($1, 'Fence newly created')`, s.orgID); err != nil {
		t.Fatal(err)
	}
	_ = assertFenceAdvanced(t, s, teamFence, "team insert")

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, org_id, username, password_hash, role, org_role)
		VALUES ('fence-user', $1, 'fence-user', 'hash', 'user', 'member')`, s.orgID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "user insert")
	if _, err := s.pool.Exec(ctx, `UPDATE users SET username='fence-user-renamed' WHERE id='fence-user'`); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "user username update")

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
	_ = assertFenceAdvanced(t, s, fence, "Helm repository insert")

	clusterFence := readOrganizationFence(t, s)
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO clusters (id, team_id, display_name, mode)
		VALUES ('fence-cluster', $1, 'Fence cluster', 'in-cluster')`, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, clusterFence, "cluster insert")

	// Credentials are security-relevant even though the encrypted payload is opaque to
	// PostgreSQL. Exercise insert, rotation and deletion through the database trigger.
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO cluster_credentials
			(cluster_id, owner_kind, owner_id, kind, secret_enc, secret_key_id, enc_format)
		VALUES ('fence-cluster', 'team', $1, 'static', $2, 'key-1', 'envelope-v1')`,
		s.teamID, []byte{1, 2, 3}); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "cluster credential insert")
	if _, err := s.pool.Exec(ctx, `
		UPDATE cluster_credentials SET secret_enc=$1
		WHERE cluster_id='fence-cluster' AND owner_kind='team' AND owner_id=$2`,
		[]byte{4, 5, 6}, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "cluster credential rotation")
	if _, err := s.pool.Exec(ctx, `
		DELETE FROM cluster_credentials
		WHERE cluster_id='fence-cluster' AND owner_kind='team' AND owner_id=$1`, s.teamID); err != nil {
		t.Fatal(err)
	}
	fence = assertFenceAdvanced(t, s, fence, "cluster credential delete")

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
	t.Parallel()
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

func TestOrganizationRevisionFenceTracksOwnerTransfers(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	var secondOrg, secondTeam string
	if err := s.pool.QueryRow(ctx, `INSERT INTO organizations (name) VALUES ('Fence Secondary') RETURNING id`).Scan(&secondOrg); err != nil {
		t.Fatal(err)
	}
	if err := s.pool.QueryRow(ctx, `INSERT INTO teams (org_id, name) VALUES ($1, 'Secondary') RETURNING id`, secondOrg).Scan(&secondTeam); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `
		INSERT INTO users (id, org_id, username, password_hash, role, org_role)
		VALUES ('transfer-user', $1, 'transfer-user', 'hash', 'user', 'member')`, s.orgID); err != nil {
		t.Fatal(err)
	}
	beforeOld := readOrganizationFence(t, s)
	var beforeNew int64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, secondOrg).Scan(&beforeNew); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE users SET org_id=$1 WHERE id='transfer-user'`, secondOrg); err != nil {
		t.Fatal(err)
	}
	afterOld := readOrganizationFence(t, s)
	var afterNew int64
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, secondOrg).Scan(&afterNew); err != nil {
		t.Fatal(err)
	}
	if afterOld <= beforeOld || afterNew <= beforeNew {
		t.Fatalf("user owner transfer did not advance both fences: old %d->%d new %d->%d", beforeOld, afterOld, beforeNew, afterNew)
	}

	if _, err := s.pool.Exec(ctx, `
		INSERT INTO helm_repositories (team_id, name, kind, url)
		VALUES ($1, 'transfer-repo', 'http', 'https://charts.example/')`, s.teamID); err != nil {
		t.Fatal(err)
	}
	beforeOld = readOrganizationFence(t, s)
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, secondOrg).Scan(&beforeNew); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE helm_repositories SET team_id=$1 WHERE team_id=$2 AND name='transfer-repo'`, secondTeam, s.teamID); err != nil {
		t.Fatal(err)
	}
	afterOld = readOrganizationFence(t, s)
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, secondOrg).Scan(&afterNew); err != nil {
		t.Fatal(err)
	}
	if afterOld <= beforeOld || afterNew <= beforeNew {
		t.Fatalf("team-owned writer transfer did not advance both fences: old %d->%d new %d->%d", beforeOld, afterOld, beforeNew, afterNew)
	}

	var movableTeam string
	if err := s.pool.QueryRow(ctx, `INSERT INTO teams (org_id,name) VALUES ($1,'Fence movable team') RETURNING id`, s.orgID).Scan(&movableTeam); err != nil {
		t.Fatal(err)
	}
	beforeOld = readOrganizationFence(t, s)
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, secondOrg).Scan(&beforeNew); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `UPDATE teams SET org_id=$1 WHERE id=$2`, secondOrg, movableTeam); err != nil {
		t.Fatal(err)
	}
	afterOld = readOrganizationFence(t, s)
	if err := s.pool.QueryRow(ctx, `SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, secondOrg).Scan(&afterNew); err != nil {
		t.Fatal(err)
	}
	if afterOld <= beforeOld || afterNew <= beforeNew {
		t.Fatalf("team ownership transfer did not advance both fences: old %d->%d new %d->%d", beforeOld, afterOld, beforeNew, afterNew)
	}
	beforeNew = afterNew
	if _, err := s.pool.Exec(ctx, `DELETE FROM teams WHERE id=$1`, movableTeam); err != nil {
		t.Fatal(err)
	}
	afterNew = readOrganizationFenceForOrg(t, s, secondOrg)
	if afterNew <= beforeNew {
		t.Fatalf("team deletion did not advance organization fence: before=%d after=%d", beforeNew, afterNew)
	}
}

func TestOrganizationRevisionFenceMissingFailsClosedForDomainWriter(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()
	if _, err := s.pool.Exec(ctx, `DELETE FROM organization_revision_fences WHERE organization_id=$1`, s.orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO teams (org_id,name) VALUES ($1,'must-not-commit-without-fence')`, s.orgID); err == nil {
		t.Fatal("domain writer committed after its organization fence disappeared")
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM organization_revision_fences WHERE organization_id=$1`, s.orgID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	if count != 0 {
		t.Fatalf("domain writer silently recreated missing organization fence: count=%d", count)
	}
}

func readOrganizationFenceForOrg(t *testing.T, s *Store, orgID string) int64 {
	t.Helper()
	var revision int64
	if err := s.pool.QueryRow(context.Background(),
		`SELECT revision FROM organization_revision_fences WHERE organization_id=$1`, orgID,
	).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	return revision
}

func TestOrganizationRevisionFenceRejectsUnresolvedOwners(t *testing.T) {
	t.Parallel()
	s := newTestStore(t, keyString("k1"))
	ctx := context.Background()

	if _, err := s.pool.Exec(ctx, `
		CREATE TEMP TABLE fence_probe_team_owned (team_id text NOT NULL);
		CREATE TRIGGER fence_probe_team_owned_fence
		BEFORE INSERT OR UPDATE OR DELETE ON fence_probe_team_owned
		FOR EACH ROW EXECUTE FUNCTION kubron_fence_team_owned_row_change();
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO fence_probe_team_owned(team_id) VALUES ('missing-team')`); pgCode(err) != "23514" {
		t.Fatalf("team-owned writer with unresolved owner must fail closed, got %v", err)
	}

	if _, err := s.pool.Exec(ctx, `
		CREATE TEMP TABLE fence_probe_cluster_owned (cluster_id text NOT NULL);
		CREATE TRIGGER fence_probe_cluster_owned_fence
		BEFORE INSERT OR UPDATE OR DELETE ON fence_probe_cluster_owned
		FOR EACH ROW EXECUTE FUNCTION kubron_fence_cluster_owned_row_change();
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO fence_probe_cluster_owned(cluster_id) VALUES ('missing-cluster')`); pgCode(err) != "23514" {
		t.Fatalf("cluster-owned writer with unresolved owner must fail closed, got %v", err)
	}
}
