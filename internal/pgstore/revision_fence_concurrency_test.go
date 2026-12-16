// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/24DSO-lab/kubron/internal/plan"
)

type fenceWriter func(context.Context, pgx.Tx, *Store, plan.Plan, string) error

func TestOrganizationRevisionFenceSerializesPlanCommitWithEveryTriggerWriter(t *testing.T) {
	writers := []struct {
		name string
		write fenceWriter
	}{
		{"target-groups", func(ctx context.Context, tx pgx.Tx, _ *Store, p plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE target_groups SET revision=revision+1 WHERE id=$1`, p.Payload.Target.TargetGroupID); return err
		}},
		{"autonomy-heads", func(ctx context.Context, tx pgx.Tx, _ *Store, p plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE autonomy_heads SET revision=revision+1 WHERE kind='policy' AND id=$1`, p.Payload.Policy.PolicyRef); return err
		}},
		{"users", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			_, err := tx.Exec(ctx, `INSERT INTO users(id,org_id,username,password_hash,role,org_role) VALUES($1,$2,$3,'hash','user','member')`,
				"user-"+suffix, s.orgID, "user-"+suffix); return err
		}},
		{"teams", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			_, err := tx.Exec(ctx, `INSERT INTO teams(id,org_id,name) VALUES($1,$2,$3)`, "team-"+suffix, s.orgID, "team-"+suffix); return err
		}},
		{"memberships", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			if _, err := tx.Exec(ctx, `INSERT INTO users(id,org_id,username,password_hash,role,org_role) VALUES($1,$2,$3,'hash','user','member')`,
				"user-"+suffix, s.orgID, "user-"+suffix); err != nil { return err }
			_, err := tx.Exec(ctx, `INSERT INTO memberships(user_id,team_id,role) VALUES($1,$2,'user')`, "user-"+suffix, s.teamID); return err
		}},
		{"group-mappings", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			_, err := tx.Exec(ctx, `INSERT INTO group_mappings(provider,group_name,team_id,role) VALUES('oidc',$1,$2,'admin')`, "group-"+suffix, s.teamID); return err
		}},
		{"helm-repositories", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, suffix string) error {
			_, err := tx.Exec(ctx, `INSERT INTO helm_repositories(team_id,name,kind,url) VALUES($1,$2,'http','https://charts.example/')`, s.teamID, "repo-"+suffix); return err
		}},
		{"clusters", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE clusters SET display_name=display_name || '-fenced' WHERE id='cluster-1'`); return err
		}},
		{"cluster-credentials", func(ctx context.Context, tx pgx.Tx, s *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `INSERT INTO cluster_credentials(cluster_id,owner_kind,owner_id,kind,secret_enc,secret_key_id,enc_format)
				VALUES('cluster-1','team',$1,'static',$2,'key-fence','envelope-v1')`, s.teamID, []byte{1,2,3}); return err
		}},
		{"argo-tokens", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `INSERT INTO argo_tokens(cluster_id,token_enc,key_id) VALUES('cluster-1',$1,'key-fence')`, []byte{1,2,3}); return err
		}},
		{"technical-identities", func(ctx context.Context, tx pgx.Tx, _ *Store, p plan.Plan, _ string) error {
			var id string
			if err := tx.QueryRow(ctx, `SELECT principal_id FROM technical_identities WHERE principal_kind='service' AND principal_id LIKE 'principal-%' ORDER BY principal_id DESC LIMIT 1`).Scan(&id); err != nil { return err }
			_, err := tx.Exec(ctx, `UPDATE technical_identities SET revision=revision+1,document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE principal_id=$1`, id)
			return err
		}},
		{"identity-bindings", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE identity_credential_bindings SET revision=revision+1,document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE binding_id LIKE 'credential-%'`); return err
		}},
		{"authorization-grants", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE authorization_grants SET revision=revision+1,document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE grant_id LIKE 'grant-%'`); return err
		}},
		{"authorization-delegations", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE authorization_delegations SET revision=revision+1,document=jsonb_set(document,'{Revision}',to_jsonb(revision+1)) WHERE delegation_id LIKE 'delegation-%'`); return err
		}},
		{"principal-credentials", func(ctx context.Context, tx pgx.Tx, _ *Store, _ plan.Plan, _ string) error {
			_, err := tx.Exec(ctx, `UPDATE principal_credentials SET version=version+1 WHERE cluster_id='cluster-1'`); return err
		}},
	}

	for i, writer := range writers {
		t.Run(writer.name, func(t *testing.T) {
			ctx := context.Background()
			s := newTestStore(t, keyString("fence-concurrency-"+writer.name))
			id := fmt.Sprintf("fence-writer-%02d", i)
			p, owner, requestDigest := pgPlanFixture(t, s, id, "audit-"+id)
			appendPlanIntentForTeam(t, s, owner.TeamID, p.AuditEventID, p.ID, requestDigest, "plan-commit", "plan", p.ID, "initiator", p.CommittedAt)
			tx, err := s.pool.Begin(ctx)
			if err != nil { t.Fatal(err) }
			if err := writer.write(ctx, tx, s, p, id); err != nil { _ = tx.Rollback(ctx); t.Fatalf("SQL writer %s: %v", writer.name, err) }

			repo, err := s.PlanRepository()
			if err != nil { _ = tx.Rollback(ctx); t.Fatal(err) }
			result := make(chan error, 1)
			go func() {
				_, commitErr := repo.CommitPlan(ctx, plan.CommitRequest{Owner: owner, IdempotencyKey: "commit-"+id,
					RequestDigest: requestDigest, ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID})
				result <- commitErr
			}()
			select {
			case early := <-result:
				_ = tx.Rollback(ctx)
				t.Fatalf("Plan commit did not wait for %s writer fence (returned early: %v)", writer.name, early)
			case <-time.After(75 * time.Millisecond):
			}
			if err := tx.Commit(ctx); err != nil { t.Fatal(err) }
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
	ctx := context.Background()
	s := newTestStore(t, keyString("fence-missing-row"))
	p, owner, requestDigest := pgPlanFixture(t, s, "fence-missing", "audit-fence-missing")
	appendPlanIntentForTeam(t, s, owner.TeamID, p.AuditEventID, p.ID, requestDigest, "plan-commit", "plan", p.ID, "initiator", p.CommittedAt)
	if _, err := s.pool.Exec(ctx, `DELETE FROM organization_revision_fences WHERE organization_id=$1`, owner.OrganizationID); err != nil { t.Fatal(err) }
	repo, err := s.PlanRepository()
	if err != nil { t.Fatal(err) }
	_, err = repo.CommitPlan(ctx, plan.CommitRequest{Owner: owner, IdempotencyKey: "commit-fence-missing",
		RequestDigest: requestDigest, ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID})
	if err == nil { t.Fatal("Plan commit accepted a missing Organization revision fence") }
}

func TestOrganizationDeleteSerializesWithPlanCommit(t *testing.T) {
	ctx := context.Background()
	s := newTestStore(t, keyString("fence-org-delete"))
	p, owner, requestDigest := pgPlanFixture(t, s, "fence-org-delete-plan", "audit-fence-org-delete-plan")
	appendPlanIntentForTeam(t, s, owner.TeamID, p.AuditEventID, p.ID, requestDigest, "plan-commit", "plan", p.ID, "initiator", p.CommittedAt)
	tx, err := s.pool.Begin(ctx)
	if err != nil { t.Fatal(err) }
	if _, err := tx.Exec(ctx, `DELETE FROM organizations WHERE id=$1`, owner.OrganizationID); err != nil { _ = tx.Rollback(ctx); t.Fatal(err) }
	repo, err := s.PlanRepository()
	if err != nil { _ = tx.Rollback(ctx); t.Fatal(err) }
	result := make(chan error, 1)
	go func() {
		_, commitErr := repo.CommitPlan(ctx, plan.CommitRequest{Owner: owner, IdempotencyKey: "commit-org-delete",
			RequestDigest: requestDigest, ExpectedRevisions: p.Payload.Revisions, Plan: p, AuditEventID: p.AuditEventID})
		result <- commitErr
	}()
	select {
	case early := <-result:
		_ = tx.Rollback(ctx)
		t.Fatalf("Plan commit did not wait for Organization delete fence (returned early: %v)", early)
	case <-time.After(75 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil { t.Fatal(err) }
	select {
	case commitErr := <-result:
		if !errors.Is(commitErr, plan.ErrNotFound) && !errors.Is(commitErr, plan.ErrUnavailable) {
			t.Fatalf("Plan commit after Organization deletion must fail closed, got %v", commitErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Plan commit did not resume after Organization delete")
	}
}
