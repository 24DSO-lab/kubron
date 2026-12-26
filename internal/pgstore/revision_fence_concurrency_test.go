// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/24DSO-lab/kubron/internal/auth"
	"github.com/24DSO-lab/kubron/internal/authorization"
	"github.com/24DSO-lab/kubron/internal/identity"
	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/plan"
)

type fenceWriter func(context.Context, pgx.Tx, *Store, plan.Plan, string) error

type fenceWriterCase struct {
	name  string
	write fenceWriter
}

func organizationRevisionFenceWriters() []fenceWriterCase {
	return []fenceWriterCase{
		{"target-groups", func(ctx context.Context, tx pgx.Tx, _ *Store, p plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE target_groups SET revision=revision+1 WHERE id=$1`, p.Payload.Target.TargetGroupID)
			return err
		}},
		{"autonomy-heads", func(ctx context.Context, tx pgx.Tx, _ *Store, p plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE autonomy_heads SET revision=revision+1 WHERE kind='policy' AND id=$1`, p.Payload.Policy.PolicyRef)
			return err
		}},
		{"users", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			_, err := tx.Exec(ctx, `INSERT INTO users(id,org_id,username,password_hash,role,org_role) VALUES($1,$2,$3,'hash','user','member')`,
				"user-"+suffix, s.orgID, "user-"+suffix)
			return err
		}},
		{"teams", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			_, err := tx.Exec(ctx, `INSERT INTO teams(id,org_id,name) VALUES($1,$2,$3)`, "team-"+suffix, s.orgID, "team-"+suffix)
			return err
		}},
		{"memberships", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			if _, err := tx.Exec(ctx, `INSERT INTO users(id,org_id,username,password_hash,role,org_role) VALUES($1,$2,$3,'hash','user','member')`,
				"user-"+suffix, s.orgID, "user-"+suffix); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `INSERT INTO memberships(user_id,team_id,role) VALUES($1,$2,'user')`, "user-"+suffix, s.teamID)
			return err
		}},
		{"group-mappings", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			_, err := tx.Exec(ctx, `INSERT INTO group_mappings(provider,group_name,team_id,role) VALUES('oidc',$1,$2,'admin')`, "group-"+suffix, s.teamID)
			return err
		}},
		{"helm-repositories", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			if _, err := tx.Exec(ctx, `INSERT INTO helm_repositories(team_id,name,kind,url) VALUES($1,$2,'http','https://fence.example.test')`, s.teamID, "fence-"+suffix); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE helm_repositories SET options=jsonb_set(options,'{fence_test}','true'::jsonb,true) WHERE team_id=$1 AND name=$2`, s.teamID, "fence-"+suffix)
			return err
		}},
		{"clusters", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE clusters SET display_name=display_name || '-fenced' WHERE id='cluster-1'`)
			return err
		}},
		{"cluster-credentials", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `INSERT INTO cluster_credentials(cluster_id,owner_kind,owner_id,kind,secret_enc,secret_key_id,enc_format)
				VALUES('cluster-1','team',$1,'static',$2,'key-fence','envelope-v1')
				ON CONFLICT (cluster_id,owner_kind,owner_id) DO UPDATE SET secret_enc=EXCLUDED.secret_enc,secret_key_id=EXCLUDED.secret_key_id,enc_format=EXCLUDED.enc_format`, s.teamID, []byte{1, 2, 3})
			return err
		}},
		{"argo-tokens", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `INSERT INTO argo_tokens(cluster_id,token_enc,key_id) VALUES('cluster-1',$1,'key-fence') ON CONFLICT(cluster_id) DO UPDATE SET token_enc=EXCLUDED.token_enc,key_id=EXCLUDED.key_id`, []byte{1, 2, 3})
			return err
		}},
		{"technical-identities", func(ctx context.Context, tx pgx.Tx, _ *Store, p plan.Plan, _ string) error {
			var id string
			if err := tx.QueryRow(ctx, `SELECT principal_id FROM technical_identities ORDER BY principal_id LIMIT 1`).Scan(&id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE technical_identities SET revision=revision+1,document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE principal_id=$1`, id)
			return err
		}},
		{"identity-bindings", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE identity_credential_bindings SET revision=revision+1,document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE binding_id=(SELECT binding_id FROM identity_credential_bindings ORDER BY binding_id LIMIT 1)`)
			return err
		}},
		{"authorization-grants", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE authorization_grants SET revision=revision+1,document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE grant_id=(SELECT grant_id FROM authorization_grants ORDER BY grant_id LIMIT 1)`)
			return err
		}},
		{"authorization-delegations", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE authorization_delegations SET revision=revision+1,document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE delegation_id=(SELECT delegation_id FROM authorization_delegations ORDER BY delegation_id LIMIT 1)`)
			return err
		}},
		{"local-permission-grants", func(ctx context.Context, tx pgx.Tx, _ *Store, p plan.Plan, suffix string) error {
			binding := p.Payload.Identities[0]
			principal, err := resolvePlanPrincipalRef(ctx, tx, binding.PrincipalRef, p.Owner, binding.PrincipalRevision)
			if err != nil || principal.Kind != identity.PrincipalService {
				return fmt.Errorf("resolve ServicePrincipal for local permission fixture: %w", err)
			}
			var teamID string
			if err := tx.QueryRow(ctx, `SELECT COALESCE(team_id,'') FROM clusters WHERE id=$1`, binding.ClusterID).Scan(&teamID); err != nil {
				return err
			}
			grant := authorization.LocalPermissionGrant{ID: "local-fence-" + suffix, Revision: 1, Principal: principal,
				PrincipalRevision: binding.PrincipalRevision, Permission: auth.PermOperate, ClusterID: binding.ClusterID, TeamID: teamID,
				State: authorization.LocalPermissionActive, ExpiresAt: time.Now().UTC().Add(time.Hour),
				CreatedBy: identity.ActorRef{Kind: identity.ActorUser, ID: "initiator"}, LastMutationID: "mut-" + suffix, LastAuditEventID: "audit-" + suffix}
			doc, err := json.Marshal(grant)
			if err != nil {
				return err
			}
			_, err = tx.Exec(ctx, `INSERT INTO local_permission_grants
				(grant_id,principal_kind,principal_id,org_id,principal_team_id,principal_revision,permission,cluster_id,team_id,state,revision,document)
				VALUES ($1,'service',$2,$3,'',$4,'operate',$5,$6,'active',1,$7::jsonb)`, grant.ID, principal.ID, principal.OrgID,
				grant.PrincipalRevision, grant.ClusterID, grant.TeamID, string(doc))
			return err
		}},
		{"principal-credentials", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE principal_credentials SET version=version+1 WHERE cluster_id='cluster-1'`)
			return err
		}},
	}
}

func TestOrganizationRevisionFenceSerializesPlanCommitWithEveryTriggerWriter(t *testing.T) {
	t.Parallel()
	writers := organizationRevisionFenceWriters()

	for i, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			ctx := context.Background()
			s := newTestStore(t, keyString("fence"))
			id := fmt.Sprintf("fence-writer-%02d", i)
			p, owner, requestDigest := pgPlanFixture(t, s, id, "audit-"+id)
			appendPlanIntentForTeam(t, s, owner.TeamID, p.AuditEventID, p.ID, requestDigest, "plan-commit", "plan", p.ID, "initiator", p.CommittedAt)
			tx, err := s.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := writer.write(ctx, tx, s, p, id); err != nil {
				_ = tx.Rollback(ctx)
				t.Fatalf("SQL writer %s: %v", writer.name, err)
			}

			repo, err := s.PlanRepository()
			if err != nil {
				_ = tx.Rollback(ctx)
				t.Fatal(err)
			}
			result := make(chan error, 1)
			started := make(chan struct{})
			go func() {
				close(started)
				_, commitErr := repo.CommitPlan(ctx, plan.CommitRequest{Owner: owner, IdempotencyKey: "commit-" + id,
					RequestDigest: requestDigest, ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID})
				result <- commitErr
			}()
			<-started
			waitDeadline := time.Now().Add(5 * time.Second)
			waitingForFence := false
			for time.Now().Before(waitDeadline) {
				select {
				case early := <-result:
					_ = tx.Rollback(ctx)
					t.Fatalf("Plan commit did not wait for %s writer fence (returned early: %v)", writer.name, early)
				default:
				}
				var waiters int
				if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity WHERE datname=current_database() AND wait_event_type='Lock' AND query LIKE '%organization_revision_fences%' AND pid<>pg_backend_pid()`).Scan(&waiters); err == nil && waiters > 0 {
					waitingForFence = true
					break
				}
				time.Sleep(10 * time.Millisecond)
			}
			if !waitingForFence {
				_ = tx.Rollback(ctx)
				t.Fatalf("Plan commit never entered a PostgreSQL lock wait for %s fence", writer.name)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			select {
			case commitErr := <-result:
				if !errors.Is(commitErr, plan.ErrConflict) {
					t.Fatalf("Plan commit after %s mutation must observe advanced fence and conflict, got %v", writer.name, commitErr)
				}
			case <-time.After(5 * time.Second):
				t.Fatalf("Plan commit did not resume after %s writer committed", writer.name)
			}
		})
	}
}

func TestOrganizationRevisionFenceMissingRowFailsClosed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := newTestStore(t, keyString("fence-missing-row"))
	p, owner, requestDigest := pgPlanFixture(t, s, "fence-missing", "audit-fence-missing")
	appendPlanIntentForTeam(t, s, owner.TeamID, p.AuditEventID, p.ID, requestDigest, "plan-commit", "plan", p.ID, "initiator", p.CommittedAt)
	if _, err := s.pool.Exec(ctx, `DELETE FROM organization_revision_fences WHERE organization_id=$1`, owner.OrganizationID); err != nil {
		t.Fatal(err)
	}
	repo, err := s.PlanRepository()
	if err != nil {
		t.Fatal(err)
	}
	_, err = repo.CommitPlan(ctx, plan.CommitRequest{Owner: owner, IdempotencyKey: "commit-fence-missing",
		RequestDigest: requestDigest, ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID})
	if err == nil {
		t.Fatal("Plan commit accepted a missing Organization revision fence")
	}
}
