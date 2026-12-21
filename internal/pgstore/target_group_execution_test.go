// Copyright 2026 The Kubron Authors
// SPDX-License-Identifier: Apache-2.0

package pgstore

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/24DSO-lab/kubron/internal/plan"
)

// These tests pin the execution-time TargetGroup/Target evidence that the SecurityGate requests
// through Facts.ValidateExecutionFacts (Web: PlanRepository.ValidateForExecution). The validator
// is the single existing mechanism; the Autonomous gate calls it on every dispatch attempt. Every
// mutation below happens after the Plan was committed, so each case proves a fail-closed denial on
// stale or inconsistent evidence. The external resolvers behind these facts belong to Lane A/E.

func committedForExecution(t *testing.T, id string) (*Store, plan.Plan, plan.OwnerScope, *PlanRepository) {
	t.Helper()
	s := newTestStore(t, keyString("k1"))
	p, owner, digest := pgPlanFixture(t, s, id, "audit-"+id)
	repo := commitPGPlan(t, s, p, owner, digest, id+"-key")
	if err := repo.ValidateForExecution(context.Background(), owner, p); err != nil {
		t.Fatalf("a fresh Plan must validate: %v", err)
	}
	return s, p, owner, repo
}

func TestExecutionFactsDenyStaleOrInconsistentTargetGroupEvidence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	cases := []struct {
		name   string
		mutate func(t *testing.T, s *Store, p plan.Plan)
		want   error
	}{
		{"group revision advanced", func(t *testing.T, s *Store, p plan.Plan) {
			mustExec(t, s, `UPDATE target_groups SET revision=revision+1 WHERE id=$1`, p.Payload.Target.TargetGroupID)
		}, plan.ErrConflict},
		{"group deactivated", func(t *testing.T, s *Store, p plan.Plan) {
			mustExec(t, s, `UPDATE target_groups SET state='deactivated' WHERE id=$1`, p.Payload.Target.TargetGroupID)
		}, plan.ErrConflict},
		{"group no longer visible to the owner scope", func(t *testing.T, s *Store, p plan.Plan) {
			mustExec(t, s, `UPDATE target_groups SET visible_to=ARRAY['o|another-org|']::text[] WHERE id=$1`, p.Payload.Target.TargetGroupID)
		}, plan.ErrConflict},
		{"snapshot removed", func(t *testing.T, s *Store, p plan.Plan) {
			mustExecUnguarded(t, s, `DELETE FROM target_snapshots WHERE id=$1`, p.Payload.Target.SnapshotRef)
		}, plan.ErrUnavailable},
		{"snapshot bound to another group revision", func(t *testing.T, s *Store, p plan.Plan) {
			mustExecUnguarded(t, s, `UPDATE target_snapshots SET group_revision=group_revision+1 WHERE id=$1`, p.Payload.Target.SnapshotRef)
		}, nil},
		{"snapshot owned by another tenant", func(t *testing.T, s *Store, p plan.Plan) {
			mustExecUnguarded(t, s, `UPDATE target_snapshots SET owner_org_id='org-other' WHERE id=$1`, p.Payload.Target.SnapshotRef)
		}, nil},
		{"snapshot target UID replaced", func(t *testing.T, s *Store, p plan.Plan) {
			rewriteSnapshot(t, s, p, "uid-"+strings.TrimPrefix(p.ID, "plan-"), "uid-another-object")
		}, nil},
		{"snapshot target name replaced", func(t *testing.T, s *Store, p plan.Plan) {
			rewriteSnapshot(t, s, p, `"workload"`, `"other-workload"`)
		}, nil},
		{"snapshot cluster replaced", func(t *testing.T, s *Store, p plan.Plan) {
			rewriteSnapshot(t, s, p, `"cluster-1"`, `"cluster-2"`)
		}, nil},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, p, owner, repo := committedForExecution(t, "exec-evidence-"+string(rune('a'+i)))
			tc.mutate(t, s, p)
			err := repo.ValidateForExecution(ctx, owner, p)
			if err == nil {
				t.Fatalf("stale evidence was accepted")
			}
			if tc.want != nil && !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
		})
	}
}

func TestExecutionFactsDenyTamperedPlanTargetBinding(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, p, owner, repo := committedForExecution(t, "exec-tamper")
	for name, mutate := range map[string]func(*plan.Plan){
		"group revision": func(p *plan.Plan) { p.Payload.Target.TargetGroupRevision++ },
		"snapshot digest": func(p *plan.Plan) {
			p.Payload.Target.SnapshotDigest = plan.Digest([]byte("another snapshot"))
		},
		"snapshot ref":  func(p *plan.Plan) { p.Payload.Target.SnapshotRef = "snapshot-other" },
		"group id":      func(p *plan.Plan) { p.Payload.Target.TargetGroupID = "group-other" },
		"cluster ident": func(p *plan.Plan) { p.Payload.Identities[0].ClusterID = "cluster-2" },
	} {
		t.Run(name, func(t *testing.T) {
			tampered := p
			tampered.Payload.Identities = append([]plan.IdentityBinding(nil), p.Payload.Identities...)
			mutate(&tampered)
			if err := repo.ValidateForExecution(ctx, owner, tampered); err == nil {
				t.Fatal("a Plan whose target binding no longer matches its digest/snapshot was accepted")
			}
		})
	}
	otherTenant := plan.OwnerScope{Kind: plan.OwnerOrganization, OrganizationID: owner.OrganizationID + "-other"}
	if err := repo.ValidateForExecution(ctx, otherTenant, p); err == nil {
		t.Fatal("a foreign tenant validated the Plan")
	}
	otherTeam := plan.OwnerScope{Kind: plan.OwnerTeam, OrganizationID: owner.OrganizationID, TeamID: "team-other"}
	if err := repo.ValidateForExecution(ctx, otherTeam, p); err == nil {
		t.Fatal("a foreign Team validated the Plan")
	}
}

func mustExec(t *testing.T, s *Store, sql string, args ...any) {
	t.Helper()
	if _, err := s.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// rewriteSnapshot edits the stored immutable snapshot document in place, as a tampered or
// corrupted store would, leaving its group, revision and owner columns untouched.
func rewriteSnapshot(t *testing.T, s *Store, p plan.Plan, from, to string) {
	t.Helper()
	var doc string
	if err := s.pool.QueryRow(context.Background(), `SELECT doc::text FROM target_snapshots WHERE id=$1`, p.Payload.Target.SnapshotRef).Scan(&doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(doc, from) {
		t.Fatalf("snapshot document does not contain %q: %s", from, doc)
	}
	mustExecUnguarded(t, s, `UPDATE target_snapshots SET doc=$2::jsonb WHERE id=$1`, p.Payload.Target.SnapshotRef, strings.ReplaceAll(doc, from, to))
}

// mustExecUnguarded simulates a corrupted or tampered store: snapshots are immutable through the
// application and a database trigger, so the guard is lifted for the single statement.
func mustExecUnguarded(t *testing.T, s *Store, sql string, args ...any) {
	t.Helper()
	ctx := context.Background()
	mustExec(t, s, `ALTER TABLE target_snapshots DISABLE TRIGGER USER`)
	defer mustExec(t, s, `ALTER TABLE target_snapshots ENABLE TRIGGER USER`)
	if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
		t.Fatal(err)
	}
}

func TestTargetSnapshotsAreImmutableInTheDatabase(t *testing.T) {
	t.Parallel()
	s, p, _, _ := committedForExecution(t, "exec-immutable")
	if _, err := s.pool.Exec(context.Background(), `UPDATE target_snapshots SET doc=doc WHERE id=$1`, p.Payload.Target.SnapshotRef); err == nil {
		t.Fatal("a committed Plan's TargetSnapshot must be immutable")
	}
}
