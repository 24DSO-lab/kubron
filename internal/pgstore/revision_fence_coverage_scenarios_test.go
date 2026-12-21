// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/plan"
)

func fcUser(t *testing.T, q fenceExecer, s *Store, id string) {
	t.Helper()
	mustExecFence(t, q, `INSERT INTO users(id,org_id,username,password_hash,role,org_role) VALUES($1,$2,$1,'hash','user','member')`, id, s.orgID)
}

func fcTeam(t *testing.T, q fenceExecer, s *Store, id string) {
	t.Helper()
	mustExecFence(t, q, `INSERT INTO teams(id,org_id,name) VALUES($1,$2,$1)`, id, s.orgID)
}

func fcCluster(t *testing.T, q fenceExecer, sfx string) string {
	t.Helper()
	id := "cl-" + sfx
	mustCloneRow(t, q, "clusters", "id='cluster-1'", map[string]any{"id": id, "display_name": "Fence " + sfx}, nil)
	return id
}

func fcClusterCred(t *testing.T, q fenceExecer, s *Store, cluster string) {
	t.Helper()
	mustExecFence(t, q, `INSERT INTO cluster_credentials(cluster_id,owner_kind,owner_id,kind,secret_enc,secret_key_id,enc_format)
		VALUES($1,'team',$2,'static',$3,'key-fence','envelope-v1')`, cluster, s.teamID, []byte{1, 2, 3})
}

func fcArgo(t *testing.T, q fenceExecer, cluster string) {
	t.Helper()
	mustExecFence(t, q, `INSERT INTO argo_tokens(cluster_id,token_enc,key_id) VALUES($1,$2,'key-fence')`, cluster, []byte{1})
}

// fcBindingAndPrincipalCredential clones the fixture binding and principal credential onto cluster.
func fcBindingAndPrincipalCredential(t *testing.T, q fenceExecer, cluster, sfx string) string {
	t.Helper()
	binding := "b-" + sfx
	mustCloneRow(t, q, "identity_credential_bindings", "true", map[string]any{"binding_id": binding, "cluster_id": cluster}, map[string]string{"ID": binding, "ClusterID": cluster})
	mustCloneRow(t, q, "principal_credentials", "true", map[string]any{"cluster_id": cluster, "binding_id": binding}, nil)
	return binding
}

func fcBindingOnly(t *testing.T, q fenceExecer, cluster, sfx string) string {
	t.Helper()
	binding := "b-" + sfx
	mustCloneRow(t, q, "identity_credential_bindings", "true", map[string]any{"binding_id": binding, "cluster_id": cluster}, map[string]string{"ID": binding, "ClusterID": cluster})
	return binding
}

func fcExec(sql string, args func(sfx string, s *Store) []any) fenceWrite {
	return func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, sfx string) error {
		_, err := tx.Exec(ctx, sql, args(sfx, s)...)
		return err
	}
}

func fcSfx(prefix string) func(string, *Store) []any {
	return func(sfx string, _ *Store) []any { return []any{prefix + sfx} }
}

func fenceCoverageScenarios() []fenceScenario {
	// docPath names the document key that mirrors the cloned key column.
	clone := func(table, key, prefix, docPath string) fenceWrite {
		return func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, sfx string) error {
			var doc map[string]string
			if docPath != "" {
				doc = map[string]string{docPath: prefix + sfx}
			}
			return cloneRow(ctx, tx, table, "true", map[string]any{key: prefix + sfx}, doc)
		}
	}
	prepClone := func(table, key, prefix, docPath string) fencePrepare {
		return func(t *testing.T, ctx context.Context, s *Store, _ plan.Plan, sfx string) {
			var doc map[string]string
			if docPath != "" {
				doc = map[string]string{docPath: prefix + sfx}
			}
			mustCloneRow(t, s.pool, table, "true", map[string]any{key: prefix + sfx}, doc)
		}
	}
	return []fenceScenario{
		// INSERT
		{"insert/target-groups", nil, clone("target_groups", "id", "tg-", "")},
		{"insert/autonomy-heads", nil, clone("autonomy_heads", "id", "ah-", "")},
		{"insert/users", nil, func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, sfx string) error {
			_, err := tx.Exec(ctx, `INSERT INTO users(id,org_id,username,password_hash,role,org_role) VALUES($1,$2,$1,'hash','user','member')`, "u-"+sfx, s.orgID)
			return err
		}},
		{"insert/teams", nil, func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, sfx string) error {
			_, err := tx.Exec(ctx, `INSERT INTO teams(id,org_id,name) VALUES($1,$2,$1)`, "t-"+sfx, s.orgID)
			return err
		}},
		{"insert/memberships", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcUser(t, s.pool, s, "u-"+sfx)
		},
			func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, sfx string) error {
				_, err := tx.Exec(ctx, `INSERT INTO memberships(user_id,team_id,role) VALUES($1,$2,'user')`, "u-"+sfx, s.teamID)
				return err
			}},
		{"insert/group-mappings", nil, func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, sfx string) error {
			_, err := tx.Exec(ctx, `INSERT INTO group_mappings(provider,group_name,team_id,role) VALUES('oidc',$1,$2,'admin')`, "g-"+sfx, s.teamID)
			return err
		}},
		{"insert/helm-repositories", nil, func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, sfx string) error {
			_, err := tx.Exec(ctx, `INSERT INTO helm_repositories(team_id,name,kind,url) VALUES($1,$2,'http','https://fence.example.test')`, s.teamID, "h-"+sfx)
			return err
		}},
		{"insert/clusters", nil, func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, sfx string) error {
			return cloneRow(ctx, tx, "clusters", "id='cluster-1'", map[string]any{"id": "cl-" + sfx, "display_name": "Fence " + sfx}, nil)
		}},
		{"insert/cluster-credentials", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) { fcCluster(t, s.pool, sfx) },
			func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, sfx string) error {
				_, err := tx.Exec(ctx, `INSERT INTO cluster_credentials(cluster_id,owner_kind,owner_id,kind,secret_enc,secret_key_id,enc_format)
					VALUES($1,'team',$2,'static',$3,'key-fence','envelope-v1')`, "cl-"+sfx, s.teamID, []byte{1})
				return err
			}},
		{"insert/argo-tokens", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) { fcCluster(t, s.pool, sfx) },
			func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, sfx string) error {
				_, err := tx.Exec(ctx, `INSERT INTO argo_tokens(cluster_id,token_enc,key_id) VALUES($1,$2,'key-fence')`, "cl-"+sfx, []byte{1})
				return err
			}},
		{"insert/technical-identities", nil, clone("technical_identities", "principal_id", "p-", "Ref,ID")},
		{"insert/identity-bindings", nil, func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, sfx string) error {
			return cloneRow(ctx, tx, "identity_credential_bindings", "true", map[string]any{"binding_id": "b-" + sfx, "cluster_id": "cl-" + sfx}, map[string]string{"ID": "b-" + sfx, "ClusterID": "cl-" + sfx})
		}},
		{"insert/authorization-grants", nil, clone("authorization_grants", "grant_id", "gr-", "ID")},
		{"insert/authorization-delegations", nil, clone("authorization_delegations", "delegation_id", "dl-", "ID")},
		{"insert/principal-credentials", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			c := fcCluster(t, s.pool, sfx)
			fcBindingOnly(t, s.pool, c, sfx)
		}, func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, sfx string) error {
			return cloneRow(ctx, tx, "principal_credentials", "true", map[string]any{"cluster_id": "cl-" + sfx, "binding_id": "b-" + sfx}, nil)
		}},

		// DELETE
		{"delete/target-groups", prepClone("target_groups", "id", "tg-", ""), fcExec(`DELETE FROM target_groups WHERE id=$1`, fcSfx("tg-"))},
		{"delete/autonomy-heads", prepClone("autonomy_heads", "id", "ah-", ""), fcExec(`DELETE FROM autonomy_heads WHERE id=$1`, fcSfx("ah-"))},
		{"delete/users", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcUser(t, s.pool, s, "u-"+sfx)
		},
			fcExec(`DELETE FROM users WHERE id=$1`, fcSfx("u-"))},
		{"delete/teams", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcTeam(t, s.pool, s, "t-"+sfx)
		},
			fcExec(`DELETE FROM teams WHERE id=$1`, fcSfx("t-"))},
		{"delete/memberships", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcUser(t, s.pool, s, "u-"+sfx)
			mustExecFence(t, s.pool, `INSERT INTO memberships(user_id,team_id,role) VALUES($1,$2,'user')`, "u-"+sfx, s.teamID)
		}, fcExec(`DELETE FROM memberships WHERE user_id=$1`, fcSfx("u-"))},
		{"delete/group-mappings", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			mustExecFence(t, s.pool, `INSERT INTO group_mappings(provider,group_name,team_id,role) VALUES('oidc',$1,$2,'admin')`, "g-"+sfx, s.teamID)
		}, fcExec(`DELETE FROM group_mappings WHERE group_name=$1`, fcSfx("g-"))},
		{"delete/helm-repositories", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			mustExecFence(t, s.pool, `INSERT INTO helm_repositories(team_id,name,kind,url) VALUES($1,$2,'http','https://fence.example.test')`, s.teamID, "h-"+sfx)
		}, fcExec(`DELETE FROM helm_repositories WHERE name=$1`, fcSfx("h-"))},
		{"delete/clusters", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) { fcCluster(t, s.pool, sfx) },
			fcExec(`DELETE FROM clusters WHERE id=$1`, fcSfx("cl-"))},
		{"delete/cluster-credentials", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcClusterCred(t, s.pool, s, fcCluster(t, s.pool, sfx))
		}, fcExec(`DELETE FROM cluster_credentials WHERE cluster_id=$1`, fcSfx("cl-"))},
		{"delete/argo-tokens", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcArgo(t, s.pool, fcCluster(t, s.pool, sfx))
		}, fcExec(`DELETE FROM argo_tokens WHERE cluster_id=$1`, fcSfx("cl-"))},
		{"delete/technical-identities", prepClone("technical_identities", "principal_id", "p-", "Ref,ID"),
			fcExec(`DELETE FROM technical_identities WHERE principal_id=$1`, fcSfx("p-"))},
		{"delete/identity-bindings", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcBindingOnly(t, s.pool, "cl-"+sfx, sfx)
		}, fcExec(`DELETE FROM identity_credential_bindings WHERE binding_id=$1`, fcSfx("b-"))},
		{"delete/authorization-grants", prepClone("authorization_grants", "grant_id", "gr-", "ID"),
			fcExec(`DELETE FROM authorization_grants WHERE grant_id=$1`, fcSfx("gr-"))},
		{"delete/authorization-delegations", prepClone("authorization_delegations", "delegation_id", "dl-", "ID"),
			fcExec(`DELETE FROM authorization_delegations WHERE delegation_id=$1`, fcSfx("dl-"))},
		{"delete/principal-credentials", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcBindingAndPrincipalCredential(t, s.pool, fcCluster(t, s.pool, sfx), sfx)
		}, fcExec(`DELETE FROM principal_credentials WHERE binding_id=$1`, fcSfx("b-"))},

		// CASCADE: the parent trigger is the fence boundary; child triggers skip invisible owners.
		{"cascade/user-memberships", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcUser(t, s.pool, s, "u-"+sfx)
			mustExecFence(t, s.pool, `INSERT INTO memberships(user_id,team_id,role) VALUES($1,$2,'user')`, "u-"+sfx, s.teamID)
		}, fcExec(`DELETE FROM users WHERE id=$1`, fcSfx("u-"))},
		{"cascade/team-children", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			team := "t-" + sfx
			fcTeam(t, s.pool, s, team)
			fcUser(t, s.pool, s, "u-"+sfx)
			mustExecFence(t, s.pool, `INSERT INTO memberships(user_id,team_id,role) VALUES($1,$2,'user')`, "u-"+sfx, team)
			mustExecFence(t, s.pool, `INSERT INTO group_mappings(provider,group_name,team_id,role) VALUES('oidc',$1,$2,'admin')`, "g-"+sfx, team)
			mustExecFence(t, s.pool, `INSERT INTO helm_repositories(team_id,name,kind,url) VALUES($1,$2,'http','https://fence.example.test')`, team, "h-"+sfx)
		}, fcExec(`DELETE FROM teams WHERE id=$1`, fcSfx("t-"))},
		{"cascade/cluster-children", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			c := fcCluster(t, s.pool, sfx)
			fcClusterCred(t, s.pool, s, c)
			fcArgo(t, s.pool, c)
			fcBindingAndPrincipalCredential(t, s.pool, c, sfx)
		}, fcExec(`DELETE FROM clusters WHERE id=$1`, fcSfx("cl-"))},

		// MAINTENANCE / reconciliation SQL shapes (re-encryption, key-id rotation, no-op rewrite).
		{"maintenance/reencrypt-cluster-credentials", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcClusterCred(t, s.pool, s, fcCluster(t, s.pool, sfx))
		}, fcExec(`UPDATE cluster_credentials SET secret_enc=$2,secret_key_id='key-next' WHERE cluster_id=$1`,
			func(sfx string, _ *Store) []any { return []any{"cl-" + sfx, []byte{9}} })},
		{"maintenance/reencrypt-argo-tokens", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcArgo(t, s.pool, fcCluster(t, s.pool, sfx))
		}, fcExec(`UPDATE argo_tokens SET token_enc=$2,key_id='key-next' WHERE cluster_id=$1`,
			func(sfx string, _ *Store) []any { return []any{"cl-" + sfx, []byte{9}} })},
		{"maintenance/reencrypt-principal-credentials", nil,
			fcExec(`UPDATE principal_credentials SET secret_enc=$1,secret_key_id='key-next' WHERE cluster_id='cluster-1'`,
				func(string, *Store) []any { return []any{[]byte{9}} })},
		{"maintenance/rewrite-cluster-kubeconfig", nil,
			fcExec(`UPDATE clusters SET key_id=key_id WHERE id='cluster-1'`, func(string, *Store) []any { return nil })},
		{"maintenance/upsert-conflict-update", func(t *testing.T, _ context.Context, s *Store, _ plan.Plan, sfx string) {
			fcClusterCred(t, s.pool, s, fcCluster(t, s.pool, sfx))
		}, func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, sfx string) error {
			_, err := tx.Exec(ctx, `INSERT INTO cluster_credentials(cluster_id,owner_kind,owner_id,kind,secret_enc,secret_key_id,enc_format)
				VALUES($1,'team',$2,'static',$3,'key-next','envelope-v1')
				ON CONFLICT (cluster_id,owner_kind,owner_id) DO UPDATE SET secret_enc=EXCLUDED.secret_enc`, "cl-"+sfx, s.teamID, []byte{7})
			return err
		}},
	}
}
